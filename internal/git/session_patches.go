package git

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"tangbao/internal/winproc"
)

// ApplySessionPatches operates only on the working tree. git apply validates
// the whole patch set before writing and rejects unsafe paths and conflicts.
func ApplySessionPatches(ctx context.Context, dir string, patches []string, reverse bool) error {
	if len(patches) == 0 {
		return nil
	}
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("工作区路径无效")
	}
	args := []string{"apply", "--whitespace=nowarn"}
	root := dir
	find := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--show-toplevel")
	winproc.Hide(find)
	if out, err := find.Output(); err == nil {
		root = filepath.Clean(strings.TrimSpace(string(out)))
		prefix, err := filepath.Rel(root, dir)
		if err != nil || !filepath.IsLocal(prefix) {
			return fmt.Errorf("工作区超出仓库范围")
		}
		if prefix != "." {
			args = append(args, "--directory="+filepath.ToSlash(prefix))
		}
	}
	if reverse {
		args = append(args, "--reverse")
	}
	var data strings.Builder
	for _, p := range patches {
		data.WriteString(strings.TrimRight(p, "\n"))
		data.WriteByte('\n')
	}
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.autocrlf=false", "-C", root}, args...)...)
	winproc.Hide(cmd)
	cmd.Stdin = strings.NewReader(data.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("无法应用引擎的文件差异：%w %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
