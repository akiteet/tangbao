package nativeui

import (
	"context"
	"encoding/json"
	"fmt"

	"tangbao/internal/acphost"
	"tangbao/internal/events"
)

type codeCapabilityResult struct {
	choices acphost.CapabilityChoices
	err     error
}
type codeCapabilityEntry struct {
	inbox  chan codeCapabilityResult
	latest *codeCapabilityResult
}
type codeCapabilityDirectory struct {
	cwd     string
	ctx     context.Context
	cancel  context.CancelFunc
	entries map[string]*codeCapabilityEntry
}

func (d *codeCapabilityDirectory) close() {
	if d.cancel != nil {
		d.cancel()
	}
	*d = codeCapabilityDirectory{}
}

// All presentation state is owned by the UI. Background readers publish at
// most a disk value, a refreshed value and an error to their own entry.
func (a *App) syncCodeCapabilities() {
	svc := a.deps.ACP
	if svc == nil {
		return
	}
	task := a.activeCodeTask()
	cwd := a.code.activeProject
	var active *codeSession
	if task != nil {
		cwd = task.effectiveCwd()
		if task.TabID != "" && task.ActiveTermTabID == "" && !a.code.hasMainOverlay(&a.code.files) {
			sess := a.ensureCodeSession(task.TabID)
			active = sess
		}
	}
	d := &a.code.capabilities
	if d.cwd != cwd {
		d.close()
		if cwd == "" {
			return
		}
		d.cwd = cwd
		d.ctx, d.cancel = context.WithCancel(context.Background())
		d.entries = make(map[string]*codeCapabilityEntry)
	}
	if cwd == "" {
		return
	}
	for _, eng := range a.code.engines {
		if !eng.Available {
			continue
		}
		var chat acphost.CapabilitySource
		if eng.SupportsChatUI() {
			chat = eng.CapabilitySource(acphost.ChatCapabilities)
			if chat.Protocol != "" {
				selected := active != nil && eng.ID == task.EngineID
				item := a.scheduleCodeCapability(eng, acphost.ChatCapabilities, chat.Protocol, selected)
				if selected {
					if item.latest != nil && active.catalogResult != item.latest && !active.liveCapabilities {
						active.catalogResult = item.latest
						if item.latest.err != nil {
							active.lastError = item.latest.err.Error()
						} else if err := active.applyCachedChoices(item.latest.choices); err != nil {
							active.lastError = err.Error()
						}
					}
					if active.preparedEngine != eng.ID && !active.starting {
						active.preparedEngine = eng.ID
						a.startCodeACPSession(task, eng)
					}
				}
			}
		}
		cli := eng.CapabilitySource(acphost.TerminalCapabilities)
		if cli.Protocol != "" && cli.Protocol != chat.Protocol {
			a.scheduleCodeCapability(eng, acphost.TerminalCapabilities, cli.Protocol, false)
		}
	}
}

func (a *App) scheduleCodeCapability(engine acphost.EngineInfo, surface acphost.CapabilitySurface, protocol string, live bool) *codeCapabilityEntry {
	d := &a.code.capabilities
	key := engine.ID + "\x00" + protocol
	item := d.entries[key]
	if item == nil {
		item = &codeCapabilityEntry{inbox: make(chan codeCapabilityResult, 3)}
		d.entries[key] = item
		svc, cwd, ctx, win := a.deps.ACP, d.cwd, d.ctx, a.win
		go func() {
			publish := func(result codeCapabilityResult) {
				select {
				case item.inbox <- result:
				case <-ctx.Done():
					return
				}
				if win != nil {
					win.Invalidate()
				}
			}
			var err error
			if live {
				var choices acphost.CapabilityChoices
				var found bool
				choices, found, err = svc.CachedCapabilities(engine.ID, cwd)
				if found {
					publish(codeCapabilityResult{choices: choices})
				}
			} else {
				err = svc.BrowseCapabilities(ctx, engine, cwd, surface, func(choices acphost.CapabilityChoices) { publish(codeCapabilityResult{choices: choices}) })
			}
			if err != nil && ctx.Err() == nil {
				publish(codeCapabilityResult{err: err})
			}
		}()
	}
	for {
		select {
		case result := <-item.inbox:
			item.latest = &result
		default:
			return item
		}
	}
}

func (s *codeSession) applyCachedChoices(choices acphost.CapabilityChoices) error {
	var commands []codeSlashCommand
	if len(choices.Commands) > 0 {
		if err := json.Unmarshal(choices.Commands, &commands); err != nil {
			return fmt.Errorf("读取引擎命令: %w", err)
		}
	}
	s.availableCommands = commands
	s.acpModels = &events.ACPModels{AvailableModels: choices.Models}
	s.acpModes = &events.ACPModes{AvailableModes: choices.Modes, CanSetMode: len(choices.Modes) > 0}
	s.configOptions = choices.Options
	return nil
}
