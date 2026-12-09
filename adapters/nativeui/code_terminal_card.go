package nativeui

import (
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"tangbao/adapters/nativeui/cds"
)

// ---------- Terminal Card (Async Ghostty) ----------

func (a *App) startCodeTerminalInit() {
	if a.code.termClosed.Load() || a.code.termState != codeTermIdle {
		return
	}
	dir := a.activeTaskCwd()
	a.code.termDir = dir
	gen := a.code.termGen.Add(1)
	isDark := a.effectiveDark()
	accent := a.accentColorValue()
	lightTheme, darkTheme := terminalThemePair(accent)
	env := terminalThemeEnv(isDark)

	newTerm := a.code.newTerm
	if newTerm == nil {
		if a.win == nil {
			a.code.termState = codeTermFailed
			return
		}
		newTerm = func(dir string) (*terminal.Terminal, error) {
			return terminal.New(terminal.Options{
				Env:       env,
				Font:      terminal.Font{Family: cds.FontMono, Size: cds.TextCaption},
				Theme:     lightTheme,
				DarkTheme: darkTheme,
				Cursor:    terminal.CursorBar,
				Dir:       dir,
			})
		}
	}

	apply := func(term *terminal.Terminal, err error) {
		if a.code.termClosed.Load() || a.code.termGen.Load() != gen || !sameCodePath(dir, a.activeTaskCwd()) {
			if term != nil {
				if a.win == nil {
					_ = term.Close()
				} else {
					go func(t *terminal.Terminal) { _ = t.Close() }(term)
				}
			}
			if a.code.termGen.Load() == gen {
				a.code.termState = codeTermIdle
			}
			return
		}
		if err != nil {
			if term != nil {
				if a.win == nil {
					_ = term.Close()
				} else {
					go func(t *terminal.Terminal) { _ = t.Close() }(term)
				}
			}
			a.code.termErr = err.Error()
			a.code.termState = codeTermFailed
		} else if term == nil {
			a.code.termErr = "未能创建终端实例"
			a.code.termState = codeTermFailed
		} else {
			if isDark {
				term.UseTheme(darkTheme)
				a.code.termTheme = newTerminalThemeStamp(cds.DarkPaletteWithAccent(accent))
			} else {
				term.UseTheme(lightTheme)
				a.code.termTheme = newTerminalThemeStamp(cds.LightPaletteWithAccent(accent))
			}
			a.code.term = term
			a.code.termState = codeTermReady
		}
	}
	if a.win == nil {
		apply(newTerm(dir)) // An injected headless factory runs synchronously.
		return
	}

	a.code.termState = codeTermLoading
	go func() {
		term, err := newTerm(dir)
		if a.code.termClosed.Load() || a.code.termGen.Load() != gen {
			if term != nil {
				_ = term.Close()
			}
			return
		}
		// Keep ownership reachable by closeCode even if the UI callback is dropped.
		if prev := a.code.termPending.Swap(term); prev != nil {
			_ = prev.Close()
		}
		if a.code.termClosed.Load() || a.code.termGen.Load() != gen {
			if pending := a.code.termPending.Swap(nil); pending != nil {
				_ = pending.Close()
			}
			return
		}
		a.runOnUI(func() {
			if a.code.termGen.Load() != gen {
				if pending := a.code.termPending.Swap(nil); pending != nil {
					go func(t *terminal.Terminal) { _ = t.Close() }(pending)
				}
				return
			}
			apply(a.code.termPending.Swap(nil), err)
		})
	}()
}

func (a *App) closeCodeTerminal() {
	a.code.dockTerminalHandle.CancelFocus()
	a.code.termGen.Add(1)
	if pending := a.code.termPending.Swap(nil); pending != nil {
		if a.win == nil {
			_ = pending.Close()
		} else {
			go func(t *terminal.Terminal) { _ = t.Close() }(pending)
		}
	}
	if term := a.code.term; term != nil {
		a.code.term = nil
		if a.win == nil {
			_ = term.Close()
		} else {
			go func(t *terminal.Terminal) { _ = t.Close() }(term)
		}
	}
	a.code.termErr = ""
	a.code.termDir = ""
	a.code.termTheme = terminalThemeStamp{}
	a.code.termState = codeTermIdle
}

func (a *App) resetCodeTerminal() {
	if a.code.termState == codeTermLoading {
		return
	}
	a.closeCodeTerminal()
	if a.code.dockTerminal {
		a.startCodeTerminalInit()
	}
}

func (a *App) codeTerminalCard(c *ui.Context, pal cds.Palette) {
	if !sameCodePath(a.code.termDir, a.activeTaskCwd()) && a.code.termState != codeTermIdle {
		a.resetCodeTerminal()
	}
	if a.code.termState == codeTermIdle {
		a.startCodeTerminalInit()
	}
	if a.code.termState == codeTermReady && a.code.term != nil {
		syncTerminalTheme(a.code.term, pal, &a.code.termTheme)
	}

	title := "本地终端"
	if a.code.termDir != "" {
		title = "终端 · " + a.projectDisplayName(a.code.termDir)
	}

	a.renderTerminalDockCardBody(
		c,
		pal,
		title,
		a.code.termState == codeTermLoading,
		a.code.termState == codeTermReady,
		a.code.term,
		&a.code.dockTerminalHandle,
		a.code.termErr,
		a.win == nil,
		"",
		func() {
			a.resetCodeTerminal()
			a.code.dockTerminalHandle.Focus()
		},
		func() {
			a.code.dockTerminal = false
			a.closeCodeTerminal()
		},
	)
}
