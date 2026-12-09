package tools

import (
    "context"
    "encoding/json"
    "fmt"
    "io"
    "os"
    "os/exec"
    "path/filepath"
    "regexp"
    "runtime"
    "strings"
    "testing"
    "time"
)

func TestS0AConfinedTools(t *testing.T) {
    root, outside, skills := t.TempDir(), t.TempDir(), t.TempDir()
    secret := filepath.Join(outside, "secret.txt")
    if err := os.WriteFile(secret, []byte("secret"), 0600); err != nil { t.Fatal(err) }
    skill := filepath.Join(skills, "demo", "SKILL.md")
    if err := os.MkdirAll(filepath.Dir(skill), 0700); err != nil { t.Fatal(err) }
    if err := os.WriteFile(skill, []byte("skill"), 0600); err != nil { t.Fatal(err) }
    base := goToolRoot{root: root, files: &FilesService{}, snapshots: &FileSnapshots{}, skillRoots: []string{skills}}
    encode := func(v any) json.RawMessage { b, err := json.Marshal(v); if err != nil { t.Fatal(err) }; return b }
    ctx := WithToolState(context.Background(), &TurnToolState{PermissionMode: func() string { return "bypassPermissions" }})
    for _, path := range []string{secret, "../secret.txt", "sub/../secret.txt"} {
        for _, tool := range []struct { name string; run func(context.Context, json.RawMessage) (string, error); input any }{
            {"read", (readTool{base}).Run, map[string]any{"path": path}},
            {"write", (writeTool{base}).Run, map[string]any{"path": path, "content": "changed"}},
            {"edit", (editTool{base}).Run, map[string]any{"path": path, "oldText": "secret", "newText": "changed"}},
            {"list", (listTool{base}).Run, map[string]any{"path": path}},
            {"grep", (grepTool{base}).Run, map[string]any{"path": path, "pattern": "secret"}},
        } {
            if _, err := tool.run(ctx, encode(tool.input)); err == nil { t.Errorf("%s accepted %q", tool.name, path) }
        }
        if p, _ := (writeTool{base}).LedgerFile(encode(map[string]string{"path": path, "content": "x"})); p != "" { t.Errorf("ledger accepted %q", path) }
    }
    if got, err := (readTool{base}).Run(ctx, encode(map[string]string{"path": skill})); err != nil || got != "skill" { t.Fatalf("skill read = %q, %v", got, err) }
    if _, err := (writeTool{base}).Run(ctx, encode(map[string]string{"path": skill, "content": "changed"})); err == nil { t.Fatal("write allowed in global skills") }
    if _, err := (editTool{base}).Run(ctx, encode(map[string]string{"path": skill, "oldText": "skill", "newText": "changed"})); err == nil { t.Fatal("edit allowed in global skills") }
    if p, _ := (writeTool{base}).LedgerFile(encode(map[string]string{"path": skill, "content": "changed"})); p != "" { t.Fatal("ledger allowed in global skills") }
    if _, err := (writeTool{base}).Run(ctx, encode(map[string]string{"path": "new/deep/file", "content": "ok"})); err != nil { t.Fatalf("nested write: %v", err) }
    t.Run("symlinks", func(t *testing.T) {
        link := filepath.Join(root, "escape")
        if err := os.Symlink(outside, link); err != nil { t.Skipf("symlink unavailable: %v", err) }
        fileLink := filepath.Join(root, "file-link")
        if err := os.Symlink(secret, fileLink); err != nil { t.Fatal(err) }
        for _, path := range []string{filepath.Join(link, "secret.txt"), filepath.Join(link, "new", "file"), fileLink} {
            if _, err := base.confinedPath(path); err == nil { t.Errorf("accepted symlink escape %s", path) }
            if _, err := (readTool{base}).Run(ctx, encode(map[string]string{"path": path})); err == nil { t.Errorf("read accepted %s", path) }
            if _, err := (writeTool{base}).Run(ctx, encode(map[string]string{"path": path, "content": "changed"})); err == nil { t.Errorf("write accepted %s", path) }
        }
        skillLink := filepath.Join(skills, "escape")
        if err := os.Symlink(outside, skillLink); err != nil { t.Fatal(err) }
        if _, err := (readTool{base}).Run(ctx, encode(map[string]string{"path": filepath.Join(skillLink, "secret.txt")})); err == nil { t.Fatal("skill symlink escaped whitelist") }
    })
}

func TestS0ARegistryClosesRealBackgroundTree(t *testing.T) {
    if runtime.GOOS != "windows" { t.Skip("native terminal shell is Windows-specific") }
    shell, _, err := resolveTerminalShell()
    if err != nil || strings.EqualFold(filepath.Base(shell), "cmd.exe") { t.Skip("PowerShell unavailable") }
    reg, err := newGoToolRegistry(t.TempDir(), &FilesService{}, &GitService{}, &TerminalService{}, nil)
    if err != nil { t.Fatal(err) }
    tool, ok := reg.Get("bash"); if !ok { t.Fatal("bash not registered") }
    closer, ok := tool.(io.Closer); if !ok { t.Fatal("bash wrapper hides closer") }
    defer closer.Close()
    wrapped := tool.(goRecoverableCloser)
    commands := wrapped.Tool.(bashTool).commands
    command := `$p = Start-Process -FilePath (Get-Process -Id $PID).Path -ArgumentList '-NoProfile','-Command','Start-Sleep 300' -PassThru; Write-Output ('CHILD=' + $p.Id); Start-Sleep 300`
    input, _ := json.Marshal(map[string]string{"command": command})
    ctx := WithToolState(context.Background(), &TurnToolState{PermissionMode: func() string { return "bypassPermissions" }})
    out, err := tool.Run(ctx, input)
    if err != nil { t.Fatal(err) }
    match := regexp.MustCompile(`ID=(bash-\d+)`).FindStringSubmatch(out)
    child := regexp.MustCompile(`CHILD=(\d+)`).FindStringSubmatch(out)
    if len(match) != 2 || len(child) != 2 { t.Fatalf("background command did not start child: %s", out) }
    p, err := commands.get(match[1]); if err != nil { t.Fatal(err) }
    pid, path := p.cmd.Process.Pid, p.output.path
    if _, err := os.Stat(path); err != nil { t.Fatal(err) }
    closed := make(chan error, 1)
    go func() { closed <- closer.Close() }()
    select { case err := <-closed: if err != nil { t.Fatal(err) }; case <-time.After(10*time.Second): t.Fatal("Close blocked") }
    select { case <-p.done: default: t.Fatal("command goroutine still running") }
    if _, err := os.Stat(path); !os.IsNotExist(err) { t.Fatalf("output still present: %v", err) }
    if err := closer.Close(); err != nil { t.Fatalf("second Close: %v", err) }
    for _, id := range []string{fmt.Sprint(pid), child[1]} {
        result, err := exec.Command("tasklist", "/FI", "PID eq "+id, "/FO", "CSV", "/NH").Output()
        if err != nil { t.Fatal(err) }
        if strings.Contains(string(result), `"`+id+`"`) { t.Fatalf("process %s survived: %s", id, result) }
    }
    if _, err := (bashTool{goToolRoot{root: t.TempDir(), commands: commands}}).Run(ctx, input); err == nil { t.Fatal("closed registry accepted command") }
}
