package nativeui

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	myterminal "github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"tangbao/adapters/nativeui/cds"
	"tangbao/internal/git"
)

type themeTestPipe struct {
	r   *io.PipeReader
	w   *io.PipeWriter
	mu  sync.Mutex
	buf []byte
}

func newThemeTestPipe() *themeTestPipe {
	r, w := io.Pipe()
	return &themeTestPipe{r: r, w: w}
}

func (p *themeTestPipe) Read(b []byte) (int, error) { return p.r.Read(b) }

func (p *themeTestPipe) Write(b []byte) (int, error) {
	p.mu.Lock()
	p.buf = append(p.buf, b...)
	p.mu.Unlock()
	return len(b), nil
}

func (p *themeTestPipe) Close() error {
	_ = p.w.Close()
	return p.r.Close()
}

func (p *themeTestPipe) take(term *myterminal.Terminal) string {
	// Flush inputQueue ordering by sending a synchronous probe barrier or short wait.
	deadline := time.Now().Add(300 * time.Millisecond)
	var prev int
	stable := 0
	for time.Now().Before(deadline) {
		p.mu.Lock()
		n := len(p.buf)
		p.mu.Unlock()
		if n > 0 && n == prev {
			stable++
			if stable >= 3 {
				break
			}
		} else {
			prev = n
			stable = 0
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = term
	p.mu.Lock()
	out := string(p.buf)
	p.buf = nil
	p.mu.Unlock()
	return out
}

func newHeadlessTestTerminal(t *testing.T, pal cds.Palette) (*myterminal.Terminal, *themeTestPipe) {
	t.Helper()
	pipe := newThemeTestPipe()
	lightTheme, darkTheme := terminalThemePair(pal.Brand)
	term, err := myterminal.New(myterminal.Options{
		Conn:      pipe,
		Theme:     lightTheme,
		DarkTheme: darkTheme,
	})
	if err != nil {
		t.Skipf("ghostty-vt unavailable in test environment: %v", err)
	}
	t.Cleanup(func() { _ = term.Close() })
	return term, pipe
}

func TestInspectTerminalSnapshotModes(t *testing.T) {
	cases := []struct {
		name            string
		snap            string
		wantColorScheme bool
		wantTUI         bool
	}{
		{
			name:            "idle cmd and powershell",
			snap:            "\x1b[?12h\x1b[?1004h",
			wantColorScheme: false,
			wantTUI:         false,
		},
		{
			name:            "idle bash with bracketed paste",
			snap:            "\x1b[?12h\x1b[?1004h\x1b[?2004h",
			wantColorScheme: false,
			wantTUI:         false,
		},
		{
			name:            "omp TUI with kitty clipboard 5522",
			snap:            "\x1b[?12h\x1b[?1004h\x1b[?2004h\x1b[?5522h",
			wantColorScheme: false,
			wantTUI:         true,
		},
		{
			name:            "combined private modes with 5522",
			snap:            "\x1b[?1004;2004;5522h",
			wantColorScheme: false,
			wantTUI:         true,
		},
		{
			name:            "TUI exited and reset 5522",
			snap:            "\x1b[?5522h\x1b[?5522l",
			wantColorScheme: false,
			wantTUI:         false,
		},
		{
			name:            "alt screen TUI",
			snap:            "\x1b[?1049h",
			wantColorScheme: false,
			wantTUI:         true,
		},
		{
			name:            "mouse tracking TUI",
			snap:            "\x1b[?1006h",
			wantColorScheme: false,
			wantTUI:         true,
		},
		{
			name:            "in-band resize TUI",
			snap:            "\x1b[?2048h",
			wantColorScheme: false,
			wantTUI:         true,
		},
		{
			name:            "kitty keyboard protocol pushed",
			snap:            "\x1b[>5u",
			wantColorScheme: false,
			wantTUI:         true,
		},
		{
			name:            "kitty keyboard protocol pushed then popped",
			snap:            "\x1b[>5u\x1b[<u",
			wantColorScheme: false,
			wantTUI:         false,
		},
		{
			name:            "mode 2031 subscribed alongside TUI",
			snap:            "\x1b[?2031h\x1b[?5522h",
			wantColorScheme: true,
			wantTUI:         true,
		},
		{
			name:            "combined mode 2031 subscribed",
			snap:            "\x1b[?2004;2031;5522h",
			wantColorScheme: true,
			wantTUI:         true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := inspectTerminalSnapshotModes([]byte(tc.snap))
			if got.colorScheme != tc.wantColorScheme || got.interactiveTUI != tc.wantTUI {
				t.Fatalf("inspectTerminalSnapshotModes(%q) = %+v, want colorScheme=%v interactiveTUI=%v",
					tc.snap, got, tc.wantColorScheme, tc.wantTUI)
			}
		})
	}
}

func TestSyncTerminalThemeUpdatesMountedViewAndOSC11(t *testing.T) {
	lightClay := cds.LightPaletteWithAccent(cds.ClayEmphasized)
	darkClay := cds.DarkPaletteWithAccent(cds.ClayEmphasized)
	darkOcean := cds.DarkPaletteWithAccent(ui.Hex("#2563eb"))

	term, pipe := newHeadlessTestTerminal(t, lightClay)
	var stamp terminalThemeStamp
	applyInitialTerminalTheme(term, false, cds.ClayEmphasized, &stamp)

	curPal := lightClay
	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(cds.ThemeWithAccent(curPal.Dark, curPal.Brand))
		syncTerminalThemeForOS(term, curPal, &stamp, "windows")
		myterminal.View(c, term).Fill()
	}, 640, 320)
	tt.Frame()

	assertOSC11 := func(wantBg ui.Color, wantScheme int) {
		t.Helper()
		pipe.take(term)
		term.Feed([]byte("\x1b]11;?\x1b\\\x1b[?996n"))
		got := pipe.take(term)
		wantOSC := fmt.Sprintf("\x1b]11;rgb:%04x/%04x/%04x\x1b\\",
			uint16(wantBg.R)*257, uint16(wantBg.G)*257, uint16(wantBg.B)*257)
		if !strings.Contains(got, wantOSC) {
			t.Fatalf("OSC 11 reply = %q, want substring %q", got, wantOSC)
		}
		wantDSR := fmt.Sprintf("\x1b[?997;%dn", wantScheme)
		if !strings.Contains(got, wantDSR) {
			t.Fatalf("CSI ?996n reply = %q, want substring %q", got, wantDSR)
		}
	}

	// 1. Starts in Light Clay.
	assertOSC11(lightClay.SheetBg, 2)

	// 2. Switch Light -> Dark Clay.
	curPal = darkClay
	tt.Frame()
	assertOSC11(darkClay.SheetBg, 1)

	// 3. Switch Accent Dark Clay -> Dark Ocean while mounted in View:
	// SetTheme must update Options.DarkTheme so terminal.View does not overwrite
	// the new accent-tinted SheetBg back to stale Dark Clay on the next frame!
	curPal = darkOcean
	tt.Frame()
	tt.Frame()
	assertOSC11(darkOcean.SheetBg, 1)

	// 4. Switch Dark Ocean -> Light Clay.
	curPal = lightClay
	tt.Frame()
	assertOSC11(lightClay.SheetBg, 2)
}

func TestSyncTerminalThemeColorSchemeNotificationSafety(t *testing.T) {
	lightPal := cds.LightPalette()
	darkPal := cds.DarkPalette()

	t.Run("windows TUI without 2031 receives 997 reports on toggle", func(t *testing.T) {
		term, pipe := newHeadlessTestTerminal(t, lightPal)
		var stamp terminalThemeStamp
		applyInitialTerminalTheme(term, false, lightPal.Brand, &stamp)
		// Simulate omp on Windows ConPTY: 5522h enabled, 2031h NOT enabled.
		term.Feed([]byte("\x1b[?1004h\x1b[?2004h\x1b[?5522h"))
		pipe.take(term)

		syncTerminalThemeForOS(term, darkPal, &stamp, "windows")
		if got := pipe.take(term); got != "\x1b[?997;1n" {
			t.Fatalf("Light->Dark on Windows TUI = %q, want %q", got, "\x1b[?997;1n")
		}
		// Repeated sync with same dark palette must NOT resend.
		syncTerminalThemeForOS(term, darkPal, &stamp, "windows")
		if got := pipe.take(term); got != "" {
			t.Fatalf("unchanged theme resent %q", got)
		}
		syncTerminalThemeForOS(term, lightPal, &stamp, "windows")
		if got := pipe.take(term); got != "\x1b[?997;2n" {
			t.Fatalf("Dark->Light on Windows TUI = %q, want %q", got, "\x1b[?997;2n")
		}
	})

	t.Run("idle shell receives zero unsolicited bytes on toggle", func(t *testing.T) {
		term, pipe := newHeadlessTestTerminal(t, lightPal)
		var stamp terminalThemeStamp
		applyInitialTerminalTheme(term, false, lightPal.Brand, &stamp)
		// Simulate idle Git Bash / PowerShell / CMD (focus + bracketed paste only).
		term.Feed([]byte("\x1b[?12h\x1b[?1004h\x1b[?2004h"))
		pipe.take(term)

		syncTerminalThemeForOS(term, darkPal, &stamp, "windows")
		if got := pipe.take(term); got != "" {
			t.Fatalf("idle shell received unsolicited bytes on Light->Dark: %q", got)
		}
		syncTerminalThemeForOS(term, lightPal, &stamp, "windows")
		if got := pipe.take(term); got != "" {
			t.Fatalf("idle shell received unsolicited bytes on Dark->Light: %q", got)
		}
	})

	t.Run("mode 2031 subscribed terminal gets single report without duplicate", func(t *testing.T) {
		term, pipe := newHeadlessTestTerminal(t, lightPal)
		var stamp terminalThemeStamp
		applyInitialTerminalTheme(term, false, lightPal.Brand, &stamp)
		term.Feed([]byte("\x1b[?2031h\x1b[?5522h"))
		pipe.take(term)

		syncTerminalThemeForOS(term, darkPal, &stamp, "windows")
		got := pipe.take(term)
		if got != "\x1b[?997;1n" {
			t.Fatalf("mode 2031 terminal received %q, want single %q (snapshot=%q)",
				got, "\x1b[?997;1n", string(term.Snapshot()))
		}
	})
}

func TestAppGlobalLightDarkSwitchUpdatesBackgroundTerminalsAndNativeSurfaces(t *testing.T) {
	lightPal := cds.LightPalette()

	botTerm, botPipe := newHeadlessTestTerminal(t, lightPal)
	codeDockTerm, codeDockPipe := newHeadlessTestTerminal(t, lightPal)
	hiddenTabTerm, hiddenTabPipe := newHeadlessTestTerminal(t, lightPal)

	dir := t.TempDir()
	app := NewApp(Deps{Dir: dir})
	app.themeMode = int(cds.ThemeLight)
	app.workspace = cds.WorkspaceChat // Code workspace and its terminal tabs are NOT visible!

	applyInitialTerminalTheme(botTerm, false, lightPal.Brand, &app.bot.termTheme)
	applyInitialTerminalTheme(codeDockTerm, false, lightPal.Brand, &app.code.termTheme)
	tab := &codeWorkspaceTermTab{ID: "tab-omp", Title: "omp", state: codeTermReady, term: hiddenTabTerm}
	applyInitialTerminalTheme(hiddenTabTerm, false, lightPal.Brand, &tab.termTheme)

	app.bot.term = botTerm
	app.code.term = codeDockTerm
	app.code.termState = codeTermReady
	app.code.termTabsByTask["task-1"] = []*codeWorkspaceTermTab{tab}

	// Simulate omp TUI running in the hidden Code tab, and Mode 2031 subscribed in docks.
	botTerm.Feed([]byte("\x1b[?2031h"))
	codeDockTerm.Feed([]byte("\x1b[?2031h"))
	hiddenTabTerm.Feed([]byte("\x1b[?5522h"))
	botPipe.take(botTerm)
	codeDockPipe.take(codeDockTerm)
	hiddenTabPipe.take(hiddenTabTerm)

	// Also populate Bot markdown, Diff editor, and File preview editor in Light mode.
	app.bot.showDiff = true
	app.bot.diffProject = dir
	app.bot.diffCheckedDir = dir
	app.bot.diffEntries = []git.Entry{{Path: "main.go", Status: " M"}}
	app.bot.setActiveDiffData("main.go", "", "package main\n", "package main\nvar x = 1\n", false, nil)
	app.bot.files.projectDir = dir
	app.bot.files.selectedPath = "main.go"
	app.bot.files.previewEditor = editor.State{
		Font:     ui.Font{Family: cds.FontMono, Size: cds.TextCode},
		Buffer:   editor.NewBuffer("package main\n"),
		ReadOnly: true,
	}

	var autoObs []string
	app.SetThemeObserver(func(mode string) { autoObs = append(autoObs, mode) })

	var lastPal cds.Palette
	var lastUITheme *ui.Theme
	tt := ui.NewTester(func(c *ui.Context) {
		app.View(c)
		lastPal, lastUITheme, _, _ = app.resolvePaletteAndTheme(c)
		_ = app.ensureBotMarkdownOpts(lastPal)
		app.bot.renderMainPane(app, c, lastPal, &app.bot.files, dir, "", 320, 960, nil)
		app.bot.renderMainPane(app, c, lastPal, nil, dir, "", 320, 960, nil)
	}, 1100, 700)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()

	if lastPal.Dark || lastUITheme.Dark {
		t.Fatal("expected initial Light mode")
	}
	if app.bot.mdOpts.Theme.CodeBlockBackground != lightPal.Surface0 {
		t.Fatalf("light markdown CodeBlockBackground = %+v, want %+v", app.bot.mdOpts.Theme.CodeBlockBackground, lightPal.Surface0)
	}
	if app.bot.files.previewEditor.Theme == nil || app.bot.files.previewEditor.Theme.Background != lightPal.SheetBg {
		t.Fatalf("light previewEditor theme bg mismatch: %+v", app.bot.files.previewEditor.Theme)
	}
	if app.bot.diffState.Theme == nil || app.bot.diffState.Theme.Background != lightPal.SheetBg {
		t.Fatalf("light diffState theme bg mismatch: %+v", app.bot.diffState.Theme)
	}

	// Switch Light -> Dark while staying in Chat workspace (Code tabs hidden!).
	app.themeMode = int(cds.ThemeDark)
	tt.Frame()

	darkPal := cds.DarkPalette()
	if !lastPal.Dark || !lastUITheme.Dark {
		t.Fatal("expected Dark mode after switch")
	}
	if app.bot.mdOpts.Theme.CodeBlockBackground != darkPal.Surface0 || app.bot.mdOpts.Theme.Text != darkPal.TextPrimary {
		t.Fatalf("dark markdown theme did not update: %+v", app.bot.mdOpts.Theme)
	}
	if app.bot.files.previewEditor.Theme == nil || app.bot.files.previewEditor.Theme.Background != darkPal.SheetBg {
		t.Fatalf("dark previewEditor theme did not update: %+v", app.bot.files.previewEditor.Theme)
	}
	if app.bot.diffState.Theme == nil || app.bot.diffState.Theme.Background != darkPal.SheetBg {
		t.Fatalf("dark diffState theme did not update: %+v", app.bot.diffState.Theme)
	}

	// Verify ALL 3 terminals (including hidden Code dock & hidden Code tab!) received dark notification.
	for name, tc := range map[string]struct {
		term  *myterminal.Terminal
		pipe  *themeTestPipe
		stamp terminalThemeStamp
	}{
		"botDock":   {botTerm, botPipe, app.bot.termTheme},
		"codeDock":  {codeDockTerm, codeDockPipe, app.code.termTheme},
		"hiddenTab": {hiddenTabTerm, hiddenTabPipe, tab.termTheme},
	} {
		if !tc.stamp.synced || !tc.stamp.dark || tc.stamp.bg != darkPal.SheetBg {
			t.Fatalf("%s stamp not updated to dark: %+v", name, tc.stamp)
		}
		if got := tc.pipe.take(tc.term); got != "\x1b[?997;1n" {
			t.Fatalf("%s received %q on Light->Dark, want %q", name, got, "\x1b[?997;1n")
		}
	}

	// Verify ThemeAuto notifies observer when OS appearance flips dark -> light.
	app.themeMode = int(cds.ThemeAuto)
	tt.SetDark(true)
	tt.Frame()
	autoObs = nil
	tt.SetDark(false)
	tt.Frame()
	if len(autoObs) != 1 || autoObs[0] != "system" {
		t.Fatalf("expected ThemeAuto OS flip to notify themeObserver(\"system\"), got %v", autoObs)
	}
	if got := hiddenTabPipe.take(hiddenTabTerm); got != "\x1b[?997;2n" {
		t.Fatalf("hiddenTab on Auto Dark->Light received %q, want %q", got, "\x1b[?997;2n")
	}
}
