package nativeui

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"tangbao/internal/tangma"
)

func TestUpdaterStartupSilentCheckAndLeftSidebarPill(t *testing.T) {
	var checks atomic.Int32
	app, tt := newTestApp(t)
	app.deps.Version = "0.1.0"
	app.deps.CheckAppUpdate = func(ctx context.Context) (*AppUpdateResult, error) {
		checks.Add(1)
		return &AppUpdateResult{
			Available: true,
			Version:   "0.2.0",
			Notes:     "优化热更新与稳定性",
			Install:   func(context.Context) error { return nil },
		}, nil
	}

	waitFrame(t, tt, func() bool {
		return app.settings.appUpdateStartupChecked && !app.settings.appUpdateChecking && app.settings.appUpdate != nil
	})
	if checks.Load() != 1 {
		t.Fatalf("expected startup silent check to run exactly once, got %d", checks.Load())
	}

	has(t, tt, "新版本 v0.2.0")
	has(t, tt, "设置")

	pillRect := findRect(t, tt, "新版本 v0.2.0")
	settingsRect := findRect(t, tt, "设置")
	if pillRect.X+pillRect.W > settingsRect.X {
		t.Fatalf("expected update pill to sit to the LEFT of settings button, pill=%+v settings=%+v", pillRect, settingsRect)
	}

	// Clicking the update pill opens Settings directly on the About tab.
	click(t, tt, "新版本 v0.2.0")
	tt.Frame()
	if !app.settingsOpen || app.settings.category != settingsCatAbout {
		t.Fatalf("expected clicking update pill to open Settings About tab, open=%v cat=%d", app.settingsOpen, app.settings.category)
	}
	has(t, tt, "版本与热更新")
	has(t, tt, "下载并安装 v0.2.0")

	// Collapsed sidebar shows accented settings rail button that opens Settings About.
	app.SetSettingsOpen(false)
	app.settings.category = settingsCatGeneralAppearance
	app.sidebarCollapsed = true
	tt.Frame()
	click(t, tt, "设置 · 发现新版本 v0.2.0")
	tt.Frame()
	if !app.settingsOpen || app.settings.category != settingsCatAbout {
		t.Fatalf("expected collapsed rail settings button to open About tab, open=%v cat=%d", app.settingsOpen, app.settings.category)
	}
}

func TestUpdaterStartupSilentFailureAndManualCheckMessages(t *testing.T) {
	mode := "err"
	app, tt := newTestApp(t)
	app.deps.Version = "0.1.0"
	app.deps.CheckAppUpdate = func(ctx context.Context) (*AppUpdateResult, error) {
		switch mode {
		case "err":
			return nil, errors.New("manifest unreachable")
		case "unconfigured":
			return &AppUpdateResult{Unconfigured: true}, nil
		case "disabled":
			return &AppUpdateResult{Disabled: true}, nil
		default:
			return &AppUpdateResult{}, nil
		}
	}

	waitFrame(t, tt, func() bool {
		return app.settings.appUpdateStartupChecked && !app.settings.appUpdateChecking
	})
	if app.settings.appUpdateStatus != "" || app.settings.appUpdate != nil {
		t.Fatalf("startup silent failure must stay silent, status=%q update=%+v", app.settings.appUpdateStatus, app.settings.appUpdate)
	}
	if tt.HasText("新版本") || tt.HasText("检查失败") {
		t.Fatalf("unexpected update error or pill on startup: %v", tt.Texts())
	}

	app.openSettingsAbout()
	tt.Frame()

	mode = "unconfigured"
	click(t, tt, "检查更新")
	waitFrame(t, tt, func() bool { return !app.settings.appUpdateChecking })
	has(t, tt, "暂未发布在线更新源")

	mode = "disabled"
	click(t, tt, "检查更新")
	waitFrame(t, tt, func() bool { return !app.settings.appUpdateChecking })
	has(t, tt, "当前构建未启用在线更新")

	mode = "latest"
	click(t, tt, "检查更新")
	waitFrame(t, tt, func() bool { return !app.settings.appUpdateChecking })
	has(t, tt, "当前已是最新版本")
}

func TestUpdaterSettingsAboutInstallAndRelaunch(t *testing.T) {
	var relaunched atomic.Bool
	app, tt := newTestApp(t)
	app.deps.Version = "0.1.0"
	app.deps.RelaunchApp = func() error {
		relaunched.Store(true)
		return nil
	}
	app.deps.CheckAppUpdate = func(ctx context.Context) (*AppUpdateResult, error) {
		return &AppUpdateResult{
			Available: true,
			Version:   "0.3.0",
			InstallWithProgress: func(_ context.Context, onProgress func(downloaded, total int64)) error {
				if onProgress != nil {
					onProgress(50, 100)
					onProgress(100, 100)
				}
				return nil
			},
		}, nil
	}

	waitFrame(t, tt, func() bool {
		return app.settings.appUpdateStartupChecked && !app.settings.appUpdateChecking && app.settings.appUpdate != nil
	})
	app.openSettingsAbout()
	tt.Frame()

	has(t, tt, "检查更新")
	has(t, tt, "下载并安装 v0.3.0")
	click(t, tt, "下载并安装 v0.3.0")
	waitFrame(t, tt, func() bool { return !app.settings.appUpdateInstalling && app.settings.appUpdateReady })

	has(t, tt, "更新已就绪，重启应用生效")
	has(t, tt, "立即重启")
	click(t, tt, "立即重启")
	if !relaunched.Load() {
		t.Fatal("expected clicking 立即重启 to invoke RelaunchApp")
	}

	// Expanded sidebar pill also switches to 重启更新 when ready.
	app.SetSettingsOpen(false)
	tt.Frame()
	has(t, tt, "重启更新")
}

func TestLegacyPersonaWithDisabledMCPFrontmatterLoadsCleanly(t *testing.T) {
	legacy := "---\nname: \"旧版伙伴\"\npermission_mode: ask\ndisabled_mcp_servers:\n  - \"github\"\ndisabled_skills:\n  - \"code-review\"\n---\nhello\n"
	spec, err := tangma.LoadCompanionSpec("legacy-companion", legacy)
	if err != nil {
		t.Fatalf("LoadCompanionSpec failed on legacy frontmatter: %v", err)
	}
	if len(spec.DisabledSkills) != 1 || spec.DisabledSkills[0] != "code-review" {
		t.Fatalf("unexpected DisabledSkills: %v", spec.DisabledSkills)
	}
}
