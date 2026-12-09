package nativeui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
)

func assertRectInside(t *testing.T, outer, inner ui.Rect, name string) {
	t.Helper()
	if inner.W <= 0 || inner.H <= 0 {
		t.Fatalf("%s has non-positive size: %+v", name, inner)
	}
	if inner.X < outer.X-1 || inner.Y < outer.Y-1 ||
		inner.X+inner.W > outer.X+outer.W+1 ||
		inner.Y+inner.H > outer.Y+outer.H+1 {
		t.Fatalf("%s (%+v) overflows modal panel (%+v)", name, inner, outer)
	}
}

func TestModalOverflowContainment(t *testing.T) {
	var lines []string
	for i := 1; i <= 20; i++ {
		lines = append(lines, fmt.Sprintf("error line %d: Cannot find module C:\\Users\\example\\node_modules\\very_long_package_name\\dist\\index.js", i))
	}
	longErr := strings.Join(lines, "\n")

	t.Run("engine_modal_with_20_line_error", func(t *testing.T) {
		app, _ := newTestApp(t)
		app.settings.acpCustomEditing = true
		app.settings.acpEngineIsBuiltin = true
		app.settings.acpCustomID = "codebuddy"
		app.settings.acpCustomCommand = `C:\Users\example\.bun\bin\cbc.exe`

		// 1. Without error: form input and footer buttons must render inside modal bounds.
		view := ui.NewTester(func(c *ui.Context) {
			pal, _, dark := cds.Resolve(c, cds.ThemeLight)
			c.SetTheme(cds.Theme(dark))
			ui.Box(c).Fill().Children(func() {
				app.renderEngineModal(c, pal)
			})
		}, 1024, 640)
		view.Frame()

		panel := findRect(t, view, "编辑内置引擎启动配置")
		cmdInput := findRect(t, view, "内置引擎启动命令")
		assertRectInside(t, panel, cmdInput, "启动命令输入框(无报错)")
		assertRectInside(t, panel, findRect(t, view, "保存配置"), "保存配置按钮(无报错)")
		assertRectInside(t, panel, findRect(t, view, "取消"), "取消按钮(无报错)")

		// 2. With 20-line multiline error: body remains visible and footer stays inside modal.
		app.settings.acpCustomError = longErr
		view.Frame()

		panelErr := findRect(t, view, "编辑内置引擎启动配置")
		cmdInputErr := findRect(t, view, "内置引擎启动命令")
		assertRectInside(t, panelErr, cmdInputErr, "启动命令输入框(20行报错)")
		saveBtn := findRect(t, view, "保存配置")
		cancelBtn := findRect(t, view, "取消")
		assertRectInside(t, panelErr, saveBtn, "保存配置按钮(20行报错)")
		assertRectInside(t, panelErr, cancelBtn, "取消按钮(20行报错)")

		// Clicking cancel inside bounded modal still closes modal cleanly.
		click(t, view, "取消")
		if app.settings.acpCustomEditing {
			t.Fatal("expected 取消 click to close engine modal")
		}
	})

	t.Run("provider_modal_with_20_line_error", func(t *testing.T) {
		app, _ := newTestApp(t)
		app.settings.editing = true
		app.settings.editingNew = true
		app.settings.providerDraft.ID = "openai-test"
		app.settings.providerDraft.Name = "OpenAI Test"

		view := ui.NewTester(func(c *ui.Context) {
			pal, _, dark := cds.Resolve(c, cds.ThemeLight)
			c.SetTheme(cds.Theme(dark))
			ui.Box(c).Fill().Children(func() {
				app.renderProviderModal(c, pal)
			})
		}, 1024, 640)
		view.Frame()

		panel := findRect(t, view, "添加供应商")
		assertRectInside(t, panel, findRect(t, view, "保存"), "保存按钮(无报错)")
		assertRectInside(t, panel, findRect(t, view, "关闭"), "关闭按钮(无报错)")

		app.settings.providerModalError = longErr
		view.Frame()

		panelErr := findRect(t, view, "添加供应商")
		assertRectInside(t, panelErr, findRect(t, view, "保存"), "保存按钮(20行报错)")
		assertRectInside(t, panelErr, findRect(t, view, "关闭"), "关闭按钮(20行报错)")

		click(t, view, "关闭")
		if app.settings.editing {
			t.Fatal("expected 关闭 click to close provider modal")
		}
	})
}
