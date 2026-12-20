package nativeui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"tangbao/internal/resources"
	"tangbao/internal/tangma"
)

func TestAuditFixesDrawerAsyncPaletteAndGitBashEnv(t *testing.T) {
	// 1. ensureDrawerPluginSnapshot must load skills asynchronously via ensureBotSkills.
	dir := t.TempDir()
	if err := tangma.EnsureDefaultCompanion(dir); err != nil {
		t.Fatal(err)
	}
	skillSvc := &resources.Service{
		Dir:      dir,
		Settings: func() (map[string]any, error) { return map[string]any{}, nil },
	}
	if _, err := skillSvc.SaveSkill("global", "", "async-skill", "异步加载测试", "# Body", false); err != nil {
		t.Fatal(err)
	}
	app, _ := newTestAppInDir(t, dir)
	app.deps.Skills = skillSvc
	app.bot.drawerPluginsDirty = true
	slug := app.bot.companions[0].Spec.Slug
	app.ensureDrawerPluginSnapshot(slug)
	if len(app.bot.drawerSkills) != 0 {
		t.Fatalf("expected ensureDrawerPluginSnapshot not to load synchronously, got %+v", app.bot.drawerSkills)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		app.drainBotUI()
		if !app.bot.skillsLoading && !app.bot.skillsDirty {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	app.ensureDrawerPluginSnapshot(slug)
	if len(app.bot.drawerSkills) != 1 || app.bot.drawerSkills[0].Name != "async-skill" {
		t.Fatalf("expected async-skill after drainBotUI, got %+v", app.bot.drawerSkills)
	}

	// 2. Command palette wording must not leak "代码任务".
	found := false
	for _, it := range app.paletteItems() {
		if it.ID == cmdWorkspaceCode {
			found = true
			if it.Subtitle != "打开项目与代码工作区" || strings.Contains(it.Subtitle, "代码任务") {
				t.Fatalf("unexpected cmdWorkspaceCode subtitle: %q", it.Subtitle)
			}
		}
	}
	if !found {
		t.Fatal("cmdWorkspaceCode missing from paletteItems")
	}

	// 3. Git Bash login shell must receive CHERE_INVOKING=1 so cwd is preserved.
	bashEnv := appendShellEnvForCmd(nil, []string{`C:\Program Files\Git\bin\bash.exe`, "--login", "-i"})
	if !slices.Contains(bashEnv, "CHERE_INVOKING=1") {
		t.Fatalf("expected CHERE_INVOKING=1 for Git Bash, got %v", bashEnv)
	}
	pwshEnv := appendShellEnvForCmd(nil, []string{`C:\Program Files\PowerShell\7\pwsh.exe`})
	if slices.Contains(pwshEnv, "CHERE_INVOKING=1") {
		t.Fatalf("unexpected CHERE_INVOKING=1 for pwsh, got %v", pwshEnv)
	}
}
