package nativeui

import (
	myterminal "github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"os"
	"path/filepath"
	"strings"
	"tangbao/adapters/nativeui/cds"
)

func (a *App) renderBotTerminalCard(c *ui.Context, pal cds.Palette) {
	cwd := a.resolveTerminalCwd()
	if a.bot.termCwd != "" && cwd != "" && a.bot.termCwd != cwd && !a.bot.termLoading {
		a.startBotTerminal()
	}
	title := "本地终端"
	if cwd != "" {
		title = "终端 · " + a.projectDisplayName(cwd)
	}
	a.mu.RLock()
	headless := a.win == nil
	a.mu.RUnlock()

	ready := !a.bot.termLoading && a.bot.term != nil
	if ready {
		syncTerminalTheme(a.bot.term, pal, &a.bot.termTheme)
	}
	a.renderTerminalDockCardBody(
		c,
		pal,
		title,
		a.bot.termLoading,
		ready,
		a.bot.term,
		&a.bot.dockTerminalHandle,
		a.bot.termErr,
		headless,
		"终端需在桌面窗口中使用",
		func() {
			a.startBotTerminal()
			a.bot.dockTerminalHandle.Focus()
		},
		func() {
			a.bot.dockTerminal = false
			a.stopBotTerminal()
		},
	)
}

func (a *App) resolveTerminalCwd() string {
	slug := a.bot.activeCompanion
	for _, bz := range a.bot.companions {
		if bz.Spec.Slug != slug {
			continue
		}
		for _, r := range bz.Spec.WorkspaceRoots {
			if !filepath.IsAbs(r) {
				r = filepath.Join(filepath.Dir(bz.PersonaPath), r)
			}
			if info, err := os.Stat(r); err == nil && info.IsDir() {
				return r
			}
		}
		break
	}
	if d := strings.TrimSpace(a.deps.Dir); d != "" {
		if info, err := os.Stat(d); err == nil && info.IsDir() {
			return d
		}
	}
	if d := a.companionRootDir(); d != "" && a.bot.activeCompanion != "" {
		return filepath.Join(d, a.bot.activeCompanion)
	}
	return ""
}

func (a *App) startBotTerminal() {
	a.stopBotTerminal()
	a.mu.RLock()
	win := a.win
	closed := a.closed
	a.mu.RUnlock()
	if win == nil || closed {
		return
	}
	cwd := a.resolveTerminalCwd()
	if cwd == "" {
		a.bot.termErr = "未找到可用的终端工作目录，请先配置工作区目录。"
		return
	}
	gen := a.bot.termGen
	a.bot.termCwd = cwd
	a.bot.termLoading = true
	a.bot.termErr = ""
	isDark := a.effectiveDark()
	accent := a.accentColorValue()
	lightTheme, darkTheme := terminalThemePair(accent)
	shellCmd := a.preferredInteractiveShellCmd()
	env := appendShellEnvForCmd(terminalThemeEnv(isDark), shellCmd)
	go func() {
		term, err := myterminal.New(myterminal.Options{
			Command:   shellCmd,
			Dir:       cwd,
			Env:       env,
			Font:      myterminal.Font{Family: cds.FontMono, Size: cds.TextCaption},
			Theme:     lightTheme,
			DarkTheme: darkTheme,
			Cursor:    myterminal.CursorBar,
		})
		a.mu.RLock()
		closed := a.closed
		a.mu.RUnlock()
		if closed {
			if term != nil {
				_ = term.Close()
			}
			return
		}
		win.Update(func() {
			a.mu.RLock()
			closed := a.closed
			a.mu.RUnlock()
			if closed || a.bot.termGen != gen {
				if term != nil {
					_ = term.Close()
				}
				return
			}
			a.bot.termLoading = false
			if err != nil {
				a.bot.termErr = "Ghostty/终端库不可用：" + err.Error()
			} else {
				applyInitialTerminalTheme(term, a.effectiveDark(), a.accentColorValue(), &a.bot.termTheme)
				a.bot.term = term
			}
			win.Invalidate()
		})
	}()
}

func (a *App) stopBotTerminal() {
	a.bot.dockTerminalHandle.CancelFocus()
	a.bot.termGen++
	a.bot.termLoading = false
	a.bot.termTheme = terminalThemeStamp{}
	a.bot.termErr = ""
	a.bot.termCwd = ""
	if term := a.bot.term; term != nil {
		a.bot.term = nil
		if a.win == nil {
			_ = term.Close()
		} else {
			go func(t *myterminal.Terminal) { _ = t.Close() }(term)
		}
	}
}
