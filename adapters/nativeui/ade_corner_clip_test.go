package nativeui

import (
	"image/color"
	"io"
	"testing"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/codedb"
)

type stubTermConn struct {
	data []byte
	pos  int
	done chan struct{}
}

func newStubTermConn(initial string) *stubTermConn {
	return &stubTermConn{data: []byte(initial), done: make(chan struct{})}
}

func (s *stubTermConn) Read(p []byte) (int, error) {
	if s.pos < len(s.data) {
		n := copy(p, s.data[s.pos:])
		s.pos += n
		return n, nil
	}
	<-s.done
	return 0, io.EOF
}

func (s *stubTermConn) Write(p []byte) (int, error) { return len(p), nil }

func (s *stubTermConn) Close() error {
	select {
	case <-s.done:
	default:
		close(s.done)
	}
	return nil
}

func rgbNear(got color.RGBA, want ui.Color, tol int) bool {
	diff := func(a, b uint8) int {
		d := int(a) - int(b)
		if d < 0 {
			return -d
		}
		return d
	}
	return diff(got.R, want.R) <= tol && diff(got.G, want.G) <= tol && diff(got.B, want.B) <= tol
}

// assertFloatingSheetCornersClean verifies that all four outer corner tips of
// the FloatingSheet bounding box (outside the 12px rounded curve) show the
// outer CanvasBg (plus subtle drop shadow) rather than bleeding opaque interior
// colors from tab chips, Chat UI, Terminal, or TUI panes.
func assertFloatingSheetCornersClean(t *testing.T, label string, tt *ui.Tester, sheet ui.Rect, canvasBg ui.Color, forbidden ...ui.Color) {
	t.Helper()
	img := tt.Image()
	if img == nil {
		t.Fatalf("%s: nil rendered image", label)
	}
	x0 := int(sheet.X)
	y0 := int(sheet.Y)
	x1 := int(sheet.X+sheet.W) - 1
	y1 := int(sheet.Y+sheet.H) - 1
	corners := []struct {
		name string
		x, y int
	}{
		{"top-left", x0, y0},
		{"top-right", x1, y0},
		{"bottom-right", x1, y1},
		{"bottom-left", x0, y1},
	}
	for _, c := range corners {
		px := img.RGBAAt(c.x, c.y)
		// Drop shadow on FloatingSheet is subtle (alpha <= ~0.12), so corner
		// tips outside the 12px radius stay close to CanvasBg.
		if !rgbNear(px, canvasBg, 28) {
			t.Errorf("%s %s corner (%d,%d): got %+v, expected near CanvasBg %+v (sheet=%+v)", label, c.name, c.x, c.y, px, canvasBg, sheet)
		}
		for _, bad := range forbidden {
			if bad.A == 255 && !rgbNear(color.RGBA{R: bad.R, G: bad.G, B: bad.B, A: 255}, canvasBg, 10) && rgbNear(px, bad, 3) {
				t.Errorf("%s %s corner (%d,%d): bled forbidden interior color %+v (got %+v)", label, c.name, c.x, c.y, bad, px)
			}
		}
	}
}

func TestADEFloatingSheetFourRoundedCorners(t *testing.T) {
	themes := []struct {
		name string
		mode cds.ThemeMode
	}{
		{"light", cds.ThemeLight},
		{"dark", cds.ThemeDark},
	}

	for _, th := range themes {
		t.Run(th.name, func(t *testing.T) {
			app, tt := newTestApp(t)
			tt.SetPreferences(ui.Preferences{ReduceMotion: true})
			app.themeMode = int(th.mode)
			app.ensureCodeInit()
			app.workspace = cds.WorkspaceCode
			app.code.activeProject = app.deps.Dir

			// Create a real in-memory terminal with bright TUI-style bottom
			// status bar content to exercise terminal.View + nested Clip().
			conn := newStubTermConn("\x1b[42;30m  TUI STATUS BAR  \x1b[0m\r\n")
			term, err := terminal.New(terminal.Options{Conn: conn})
			if err != nil {
				t.Fatalf("terminal.New: %v", err)
			}
			t.Cleanup(func() {
				_ = conn.Close()
				term.Close()
			})

			task := codeTask{
				ID:              "task-corners",
				TabID:           "sess-chat",
				ActiveSessionID: "sess-chat",
				ProjectPath:     app.deps.Dir,
				Title:           "Corner Clip Test",
				Sessions: []codedb.TaskSession{
					{ID: "sess-chat", TaskID: "task-corners", EngineID: "claude", Title: "Chat Tab"},
				},
			}
			app.code.tasks = []codeTask{task}
			app.code.activeTaskID = task.ID
			sess := app.ensureCodeSession("sess-chat")
			sess.items = []*codeChatItem{
				{id: 1, kind: codeItemUser, text: "Check four rounded corners"},
				{id: 2, kind: codeItemAssistant, text: "All four rounded corners stay crisp.", done: true},
			}
			termTab := &codeWorkspaceTermTab{
				ID:       "term-tui",
				Title:    "TUI Terminal",
				Dir:      app.deps.Dir,
				EngineID: "claude",
				state:    codeTermReady,
				term:     term,
			}
			app.code.termTabsByTask[task.ID] = []*codeWorkspaceTermTab{termTab}

			pal := cds.LightPaletteWithAccent(app.accentColorValue())
			if th.mode == cds.ThemeDark {
				pal = cds.DarkPaletteWithAccent(app.accentColorValue())
			}

			// 1. Chat UI mode (tab bar + chat scroll list + composer).
			tt.Frame()
			tabBar := findRect(t, tt, "工作区标签栏")
			chatBody := findRect(t, tt, "代码对话区")
			// FloatingSheet encloses tabBar (top) and bodyBox (bottom) with 1px border.
			sheet := ui.Rect{
				X: tabBar.X - 1,
				Y: tabBar.Y - 1,
				W: tabBar.W + 2,
				H: (chatBody.Y + chatBody.H) - tabBar.Y + 2,
			}
			assertFloatingSheetCornersClean(t, "chat-"+th.name, tt, sheet, pal.CanvasBg, pal.SheetBg, pal.Surface0, pal.Brand)

			// 2. Terminal / TUI mode (tab bar + terminal.View with nested Clip()).
			activeTask := app.activeCodeTask()
			activeTask.ActiveTermTabID = termTab.ID
			if activeTask.paneRoot != nil {
				activeTask.paneRoot.ActiveTabID = termTab.ID
			}
			tt.Frame()
			tabBar = findRect(t, tt, "工作区标签栏")
			termPane := findRect(t, tt, "工作区终端标签")
			findRect(t, tt, "Terminal")
			sheet = ui.Rect{
				X: tabBar.X - 1,
				Y: tabBar.Y - 1,
				W: tabBar.W + 2,
				H: (termPane.Y + termPane.H) - tabBar.Y + 2,
			}
			assertFloatingSheetCornersClean(t, "terminal-"+th.name, tt, sheet, pal.CanvasBg, pal.SheetBg, pal.Surface0, pal.Brand)

			// 3. Split pane mode (Chat UI on left FloatingSheet, Terminal/TUI on right FloatingSheet).
			app.splitPane(activeTask, activeTask.paneRoot.ID, splitHorizontal, false, "sess-chat")
			tt.Frame()
			chatBody = findRect(t, tt, "代码对话区")
			termPane = findRect(t, tt, "工作区终端标签")
			leftSheet := ui.Rect{
				X: termPane.X - 1,
				Y: tabBar.Y - 1,
				W: termPane.W + 2,
				H: (termPane.Y + termPane.H) - tabBar.Y + 2,
			}
			rightSheet := ui.Rect{
				X: chatBody.X - 1,
				Y: tabBar.Y - 1,
				W: chatBody.W + 2,
				H: (chatBody.Y + chatBody.H) - tabBar.Y + 2,
			}
			assertFloatingSheetCornersClean(t, "split-terminal-"+th.name, tt, leftSheet, pal.CanvasBg, pal.SheetBg, pal.Surface0, pal.Brand)
			assertFloatingSheetCornersClean(t, "split-chat-"+th.name, tt, rightSheet, pal.CanvasBg, pal.SheetBg, pal.Surface0, pal.Brand)
		})
	}
}
