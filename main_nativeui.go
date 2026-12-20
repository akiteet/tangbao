package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"tangbao/adapters/nativeui"
	"tangbao/agent"
	"tangbao/internal/acphost"
	"tangbao/internal/adeview"
	"tangbao/internal/approval"
	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
	"tangbao/internal/events"
	"tangbao/internal/git"
	"tangbao/internal/indexdb"
	"tangbao/internal/platform"
	modelcatalog "tangbao/internal/provider"
	"tangbao/internal/resources"
	"tangbao/internal/storage"
	"tangbao/internal/tangma"
	"tangbao/internal/terminal"
	"tangbao/internal/tools"
)

var applyWindowTheme = func(string) {}
var initializeWindowTheme = func(uintptr) {}

func main() {
	mygo.App.SetName("糖包")
	if !mygo.App.RequestSingleInstanceLock() {
		return
	}
	configureUpdater()
	core, err := openCoreServices(mygo.Theme.SetSource)
	if err != nil {
		log.Fatal(err)
	}
	deps, closeCodeDB, err := nativeDeps(core)
	if err != nil {
		log.Fatal(err)
	}
	var closeOnce sync.Once
	var closeErr error
	closeServices := func() error {
		closeOnce.Do(func() {
			closeErr = errors.Join(closeNativeRuntimes(deps.Tangma, deps.ACP), closeCodeDB(), core.Close())
		})
		return closeErr
	}
	lifecycle := newApplicationLifecycle(closeServices, mygo.App.Quit, mygo.App.Relaunch)
	deps.RelaunchApp = func() error {
		lifecycle.requestRelaunch()
		return nil
	}
	app := nativeui.NewApp(deps)
	boot, err := storage.BootstrapDir()
	if err != nil {
		log.Fatal(err)
	}
	storage.Configure(storage.Config{
		SourceDir:    core.dir,
		BootstrapDir: boot,
		Close:        closeServices,
		Relaunch: func() error {
			lifecycle.requestRelaunch()
			return nil
		},
		Quit: lifecycle.start,
	})
	var mainWinMu sync.Mutex
	var mainWin *mygo.Window
	mygo.App.OnSecondInstance(func(_ []string, _ string) {
		mainWinMu.Lock()
		win := mainWin
		mainWinMu.Unlock()
		if win != nil {
			win.Restore()
			win.Show()
			win.Focus()
		}
		mygo.App.Focus()
	})
	mygo.App.OnBeforeQuit(func(e *mygo.QuitEvent) {
		if !lifecycle.ready.Load() {
			e.PreventDefault()
			lifecycle.start()
		}
	})
	mygo.App.WhenReady(func() {
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:           "糖包",
			Width:           960,
			Height:          640,
			MinWidth:        480,
			MinHeight:       360,
			Frameless:       true,
			CornerRadius:    12,
			StateKey:        "main",
			BackgroundColor: "light-dark(#f2f0ec, #0a0a0b)",
			Content:         ui.View(app.View),
		})
		mainWinMu.Lock()
		mainWin = win
		mainWinMu.Unlock()
		initializeWindowTheme(win.NativeHandle())
		app.SetThemeObserver(applyWindowTheme)
		app.AttachWindow(win)
		win.OnClosed(func() {
			mainWinMu.Lock()
			if mainWin == win {
				mainWin = nil
			}
			mainWinMu.Unlock()
			app.Close()
		})
		app.Start()
	})
	err = mygo.App.Run()
	lifecycle.start()
	<-lifecycle.done
	if err != nil {
		log.Fatal(err)
	}
}

func nativeDeps(core *coreServices) (nativeui.Deps, func() error, error) {
	bus := &nativeui.EventBus{}
	emit := func(event events.Event) error { bus.Emit(event); return nil }
	approvals := &approval.Service{Send: func(raw string) error { return emitNativeApproval(bus, raw) }}
	codeDB, err := codedb.Open(context.Background(), core.dir)
	if err != nil {
		return nativeui.Deps{}, nil, fmt.Errorf("open code.db: %w", err)
	}
	approvals.SetStore(codeDB)
	codeHost, err := codehost.NewService(codehost.Config{
		DB:        codeDB,
		Approvals: approvals,
		DataDir:   core.dir,
	})
	if err != nil {
		_ = codeDB.Close()
		return nativeui.Deps{}, nil, fmt.Errorf("init codehost: %w", err)
	}

	fileService := filesService()
	gitService := &git.Service{}
	providers := core.providers.svc
	projects := NewProjectService(core.state)
	if err := codeDB.ImportLegacyOnce(context.Background(), func() (string, []codedb.LegacyProject, error) { return legacyCodeSource(core.state) }); err != nil {
		return nativeui.Deps{}, nil, errors.Join(fmt.Errorf("import legacy code tasks: %w", err), codeDB.Close())
	}

	// Reuse the host's state/project/resource methods without constructing
	// EngineService's WebView runtime, sinks or bindings.
	engineState := &EngineService{state: core.state}
	acp := acphost.NewService(acphost.Deps{
		DataDir:            core.dir,
		ResolveProjectPath: engineState.resolveProjectPath,
		IdleMinutes: func() int {
			state, err := core.state.Load()
			if err == nil {
				switch value := state.Settings["engine.idleMinutes"].(type) {
				case float64:
					if value == float64(int(value)) {
						return acphost.NormalizeIdleMinutes(int(value))
					}
				case int:
					return acphost.NormalizeIdleMinutes(value)
				}
			}
			return 10
		},
		RestoreChoice: engineState.restoreChoice,
		Provider: func(id string) (acphost.EngineProvider, error) {
			cfg, key, accountID, err := providers.EngineCredentials(context.Background(), id)
			if err != nil {
				return acphost.EngineProvider{}, err
			}
			return acphost.EngineProvider{ID: id, Kind: cfg.Kind, BaseURL: cfg.BaseURL, Model: cfg.Model, Models: cfg.Models, APIKey: key, AccountID: accountID}, nil
		},
		HTTPTransport: platform.ProviderTransport,
		ProxyEnv:      platform.ProxyEnv,
		Permission:    func() acphost.PermissionRequester { return approvals },
		NewNormalizer: func() acphost.UpdateNormalizer { return &acphost.ACPUpdateNormalizer{} },
		FallbackSink:  func() func(events.Event) error { return emit },
	})

	findModel := func(state State, providerID, model string) ProviderModel {
		for _, cfg := range providerConfigsFromState(state) {
			if cfg.ID == providerID {
				for _, m := range cfg.Models {
					if m.ID == model {
						return m
					}
				}
				break
			}
		}
		return ProviderModel{}
	}
	adeView := adeview.NewService(adeview.Config{
		Tasks:     codeHost,
		Summaries: codeHost,
		ACP:       acp,
		Diff:      gitService,
	})
	notifyADETask := func(taskID string) {
		if id := strings.TrimSpace(taskID); id != "" {
			go adeView.NotifyTaskChanged(id)
		}
	}
	wrappedCodeHost := &notifyingCodeHost{Service: codeHost, notify: notifyADETask}
	unsubADE := adeView.Subscribe(func(snap adeview.ADECardSnapshot) {
		raw, err := json.Marshal(snap)
		if err != nil {
			return
		}
		ev := events.Runtime(events.ADECardUpdated{
			CardID:       snap.CardID,
			TaskID:       snap.TaskID,
			SessionID:    snap.SessionID,
			Version:      snap.Version,
			State:        string(snap.State),
			SnapshotJSON: string(raw),
		})
		ev.SessionID = events.ADECardSessionNamespace
		bus.Emit(ev)
	})

	ade := adeBridge{code: wrappedCodeHost, acp: acp, emit: bus.Emit}
	skillSvc := engineState.resourceService()
	visionCache := tools.NewVisionCache(128)
	native := tangma.NewService(tangma.Deps{
		Start: tangma.StartDeps{
			StateDir:          core.dir,
			SettingsAvailable: true,
			ResolveModel: func(id, model string) (string, string, error) {
				state, err := core.state.Load()
				if err != nil {
					return "", "", err
				}
				list, err := providers.List()
				if err != nil {
					return "", "", err
				}
				preferred, _ := state.Settings[modelcatalog.DefaultModelSetting].(string)
				return modelcatalog.ResolveModel(list, preferred, id, model)
			},
			Provider: func(id string) (tangma.ProviderConfig, error) {
				cfg, key, accountID, err := providers.EngineCredentials(context.Background(), id)
				return tangma.ProviderConfig{Kind: cfg.Kind, BaseURL: cfg.BaseURL, APIKey: key, AccountID: accountID, Model: cfg.Model}, err
			},
			OutputLimit: func(id, model string) int {
				state, err := core.state.Load()
				if err != nil {
					return 0
				}
				return findModel(state, strings.TrimSpace(id), model).MaxOutput
			},
			ImageSupport: func(id, model string) bool {
				state, err := core.state.Load()
				if err != nil {
					return false
				}
				item := findModel(state, id, model)
				return item.Images != nil && *item.Images
			},
			VisionAvailable:     providers.HasVisionModel,
			ResolveProjectPath:  engineState.resolveProjectPath,
			ProjectInstructions: readProjectInstructions,
			GlobalInstructions:  core.state.globalAgentInstructions,
			Resources:           func(id string) (any, error) { return skillSvc.CodeResources(id) },
			CompanionResources: func(id, companionSlug string, disabledSkills []string) (any, error) {
				set, err := skillSvc.CodeResourcesForCompanion(id, companionSlug)
				if err != nil {
					return nil, err
				}
				return resources.FilterCodeResources(set, disabledSkills), nil
			},
			LoadSkill: func(id, companionSlug, skillName string, disabledSkills []string) (string, string, error) {
				return skillSvc.GetSkillContentForCompanion(id, companionSlug, skillName, disabledSkills)
			},
			WorkspaceTools: func(root string, workspace tools.Workspace) (*agent.Registry, error) {
				tools.SetImageModelSummary(providers.ImageGenSummary)
				workspace.ADE = ade
				workspace.MediaDir = filepath.Join(core.dir, "media")
				workspace.GenerateImage = func(ctx context.Context, req modelcatalog.ImageGenRequest) (modelcatalog.ImageGenResult, error) {
					return providers.GenerateImage(ctx, nil, req)
				}
				workspace.InspectImage = func(ctx context.Context, req modelcatalog.VisionInspectRequest) (modelcatalog.VisionInspectResult, error) {
					return providers.InspectImage(ctx, nil, req)
				}
				workspace.VisionModelKey = providers.VisionModelKey
				workspace.VisionCache = visionCache
				return tools.NewWorkspaceRegistry(root, workspace, fileService, gitService, approvals, &tools.FileSnapshots{},
					terminal.ResolveAgentShell, tools.MarkToolFailure, filepath.Join(core.dir, "skills"))
			},
			ComposePrompt: func(global, project string, names []string, resources any) string {
				return composeCodePromptWithTools(global, project, names, resources.(CodeResourceSet))
			},
			ComposeCompanionPrompt: func(name, slug, global, project string, names []string, resources any) string {
				return composeCompanionPromptWithTools(name, slug, global, project, names, resources.(CodeResourceSet))
			},
			NewProvider: func(cfg tangma.ProviderConfig, prompt string) agent.Provider {
				return &tangma.Provider{
					Kind: cfg.Kind, BaseURL: cfg.BaseURL, ApiKey: cfg.APIKey, AccountID: cfg.AccountID, Model: cfg.Model,
					MaxOutput: cfg.OutputLimit, HttpTransport: platform.ProviderTransport, SystemPrompt: prompt,
				}
			},
		},
		Memory:   core.memories,
		Index:    core.index,
		StateDir: core.dir,
		Emit:     func(_ string, event events.Event) { bus.Emit(event) },
		LoadContextSettings: func(id, model string) (tangma.ContextSettings, error) {
			state, err := core.state.Load()
			if err != nil {
				return tangma.ContextSettings{}, err
			}
			return tangma.ContextSettings{Values: state.Settings, ContextWindow: findModel(state, strings.TrimSpace(id), model).ContextWindow}, nil
		},
		FormatADEStatus: func(ctx context.Context, _ string, referencedTaskIDs []string, recentActions []events.ADEActionRecord) string {
			return buildBotADEStatus(ctx, adeView, referencedTaskIDs, recentActions)
		},
	})
	if st, loadErr := core.state.Load(); loadErr == nil && st.Settings != nil {
		if rawEffort, ok := st.Settings["bot.reasoningEffort"].(string); ok {
			native.SetReasoningEffort(rawEffort)
		}
		if rawShell, ok := st.Settings[terminal.DefaultShellSettingKey].(string); ok {
			terminal.SetDefaultShellPreference(rawShell)
		}
	}

	settingsWriter := newAsyncSettingsWriter(250*time.Millisecond, func(batch map[string]any) error {
		var themeMode string
		hasTheme := false
		var stateErr, themeErr error
		nonTheme := 0
		for k, v := range batch {
			if k == "theme" {
				if mode, ok := v.(string); ok {
					themeMode = mode
					hasTheme = true
				}
				continue
			}
			nonTheme++
		}
		if nonTheme > 0 {
			state, err := core.state.Load()
			if err != nil {
				stateErr = err
			} else {
				if state.Settings == nil {
					state.Settings = make(map[string]any)
				}
				for k, v := range batch {
					if k == "theme" {
						continue
					}
					state.Settings[k] = v
				}
				_, stateErr = core.state.Save(state)
			}
		}
		if hasTheme {
			_, themeErr = core.theme.SetMode(themeMode)
		}
		return errors.Join(stateErr, themeErr)
	})

	version := mygo.App.Version()
	if version == "" {
		// A plain go build does not embed mygo's package metadata.
		version = "0.1.1"
	}
	return nativeui.Deps{
		Dir: core.dir, StateDir: core.dir, LogDir: core.dir, Version: version,
		DB: core.index, Memory: core.memories, Approval: approvals, Tangma: native, ACP: acp, CodeHost: wrappedCodeHost, ADEView: adeView,
		Providers: providers, Git: gitService, Files: fileService, Events: bus,
		ListADECards: adeView.ListCards,
		GetADECard:   adeView.GetCard,
		ResolveADEApproval: func(ctx context.Context, approvalID, decision, actor string) (codehost.ResolveApprovalResult, error) {
			return wrappedCodeHost.ResolveApproval(ctx, approvalID, decision, actor)
		},
		CancelADETurn: func(sessionID string) error {
			return acp.CancelTurn(sessionID)
		},
		SendADEPrompt: func(ctx context.Context, taskID, sessionID, text string) error {
			return sendDirectADEPrompt(ctx, wrappedCodeHost, acp, bus.Emit, taskID, sessionID, text)
		},
		RunADEVerify: func(ctx context.Context, taskID, command string) (codedb.VerificationRun, error) {
			return wrappedCodeHost.RunVerification(ctx, codehost.RunVerificationReq{
				TaskID:  taskID,
				Command: command,
			}, func(string) {})
		},
		AppendADEAction: func(targetID string, _ bool, rec events.ADEActionRecord) error {
			return native.AppendADEAction(targetID, rec)
		},
		TangmaTurnDeps: func(tabID string) tangma.Deps {
			deps := native.Deps
			deps.ConfigureContext = func() error { return native.ConfigureTurn(tabID, native.Deps) }
			deps.SetSystemPrompt = func(prompt string) { native.SetPrompt(tabID, prompt) }
			return deps
		},
		LoadSettings: func() (map[string]any, error) {
			state, err := core.state.Load()
			if err != nil {
				return nil, err
			}
			if state.Settings == nil {
				state.Settings = make(map[string]any)
			}
			state.Settings["theme"] = string(persistedTheme(state))
			settingsWriter.ApplyOverlay(state.Settings)
			return state.Settings, nil
		},
		SaveSetting: func(key string, value any) error {
			if key == "theme" {
				mode, ok := value.(string)
				if !ok {
					return errors.New("theme must be a string")
				}
				if mode == "auto" {
					mode = string(mygo.ThemeSystem)
				}
				return settingsWriter.Set("theme", mode)
			}
			if key == "bot.reasoningEffort" {
				if effort, ok := value.(string); ok {
					native.SetReasoningEffort(effort)
				}
			}
			if key == terminal.DefaultShellSettingKey {
				if pref, ok := value.(string); ok {
					terminal.SetDefaultShellPreference(pref)
				}
			}
			return settingsWriter.Set(key, value)
		},
		Projects: func() ([]nativeui.ProjectInfo, error) {
			list, err := projects.List()
			if err != nil {
				return nil, err
			}
			out := make([]nativeui.ProjectInfo, len(list))
			for i, project := range list {
				out[i] = nativeui.ProjectInfo{Path: project.Path, Name: project.Name}
			}
			return out, nil
		},
		OpenProject: func(path string) (nativeui.ProjectInfo, error) {
			project, err := projects.Open(path)
			return nativeui.ProjectInfo{Path: project.Path, Name: project.Name}, err
		},
		PickProjectDir: projects.PickProjectDir,
		RemoveProject:  func(path string) error { return removeNativeProject(projects, path) },
		SecretsStatus:  core.secrets.Status,
		GetSecret:      core.secrets.Get,
		SetSecret:      core.secrets.Set,
		DeleteSecret:   core.secrets.Delete,
		ShowInFolder:   (DesktopService{}).ShowInFolder,
		OpenPath: func(targetPath string) error {
			if strings.TrimSpace(targetPath) == "" {
				return errors.New("path required")
			}
			clean, err := filepath.Abs(filepath.Clean(targetPath))
			if err != nil {
				return err
			}
			if _, err := os.Stat(clean); err != nil {
				return err
			}
			return openDirectoryPath(clean)
		},
		OpenURL:   (DesktopService{}).OpenURL,
		PickFiles: platform.PickFiles,
		PickSavePath: func(defaultName string) (string, error) {
			return mygo.Dialog.Save(mygo.SaveDialogOptions{Title: "保存文件", DefaultPath: defaultName})
		},
		CompanionDir:     func() string { return filepath.Join(core.dir, "companions") },
		Skills:           skillSvc,
		PickSkillArchive: platform.PickSkillArchive,
		PickSkillDir:     platform.PickSkillDirectory,
		DownloadBytes: func(ctx context.Context, rawURL string) ([]byte, error) {
			data, _, err := platform.DownloadBytes(ctx, rawURL, 20<<20)
			return data, err
		},
		RebuildIndex:  core.rebuildNativeIndex,
		StorageStatus: storage.Status,
		PickStorageDir: func() (string, error) {
			paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Title: "选择数据与文档存储目录", Directory: true})
			if err != nil {
				return "", err
			}
			if len(paths) == 0 {
				return "", nil
			}
			return paths[0], nil
		},
		MigrateDataDir: storage.MigrateDataDir,
		ResetDataDir:   storage.ResetToDefault,
		CheckAppUpdate: func(ctx context.Context) (*nativeui.AppUpdateResult, error) {
			checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			upd, err := mygo.Updater.Check(checkCtx)
			if errors.Is(err, mygo.ErrUpdatesDisabled) {
				return &nativeui.AppUpdateResult{Disabled: true}, nil
			}
			if err != nil {
				if isUnconfiguredUpdateErr(err) {
					return &nativeui.AppUpdateResult{Unconfigured: true}, nil
				}
				return nil, err
			}
			if upd == nil {
				return &nativeui.AppUpdateResult{}, nil
			}
			return &nativeui.AppUpdateResult{
				Available: true,
				Version:   upd.Version,
				Notes:     upd.Notes,
				Install: func(installCtx context.Context) error {
					return upd.Install(installCtx, nil)
				},
				InstallWithProgress: func(installCtx context.Context, onProgress func(downloaded, total int64)) error {
					return upd.Install(installCtx, onProgress)
				},
			}, nil
		},
	}, func() error {
		flushErr := settingsWriter.Close()
		unsubADE()
		adeView.Close()
		return errors.Join(flushErr, codeDB.Close())
	}, nil
}

type asyncSettingsWriter struct {
	debounce time.Duration
	write    func(map[string]any) error

	writeMu  sync.Mutex
	mu       sync.Mutex
	pending  map[string]any
	inFlight map[string]any
	timer    *time.Timer
	closed   bool
}

func newAsyncSettingsWriter(debounce time.Duration, write func(map[string]any) error) *asyncSettingsWriter {
	return &asyncSettingsWriter{
		debounce: debounce,
		write:    write,
	}
}

func (w *asyncSettingsWriter) Set(key string, value any) error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		if w.write == nil {
			return nil
		}
		w.writeMu.Lock()
		defer w.writeMu.Unlock()
		return w.write(map[string]any{key: value})
	}
	if w.pending == nil {
		w.pending = make(map[string]any)
	}
	w.pending[key] = value
	if w.timer == nil {
		w.timer = time.AfterFunc(w.debounce, func() {
			if err := w.Flush(); err != nil {
				log.Printf("async settings flush failed: %v", err)
			}
		})
	} else {
		w.timer.Reset(w.debounce)
	}
	w.mu.Unlock()
	return nil
}

func (w *asyncSettingsWriter) ApplyOverlay(dst map[string]any) {
	if dst == nil {
		return
	}
	w.mu.Lock()
	for k, v := range w.inFlight {
		dst[k] = v
	}
	for k, v := range w.pending {
		dst[k] = v
	}
	w.mu.Unlock()
}

func (w *asyncSettingsWriter) Flush() error {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()

	w.mu.Lock()
	if w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
	if len(w.pending) == 0 {
		w.mu.Unlock()
		return nil
	}
	batch := w.pending
	w.pending = nil
	w.inFlight = batch
	w.mu.Unlock()

	var err error
	if w.write != nil {
		err = w.write(batch)
	}

	w.mu.Lock()
	w.inFlight = nil
	w.mu.Unlock()
	return err
}

func (w *asyncSettingsWriter) Close() error {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
	return w.Flush()
}

type notifyingCodeHost struct {
	*codehost.Service
	notify func(taskID string)
}

var (
	_ codehost.Client              = (*notifyingCodeHost)(nil)
	_ codehost.TaskLifecycleClient = (*notifyingCodeHost)(nil)
	_ codehost.TaskSummaryClient   = (*notifyingCodeHost)(nil)
)

func (n *notifyingCodeHost) fire(taskID string) {
	if n != nil && n.notify != nil && strings.TrimSpace(taskID) != "" {
		n.notify(taskID)
	}
}

func (n *notifyingCodeHost) CreateTask(ctx context.Context, req codehost.CreateTaskReq) (codehost.TaskDetail, error) {
	detail, err := n.Service.CreateTask(ctx, req)
	if err == nil {
		n.fire(detail.Task.ID)
	}
	return detail, err
}

func (n *notifyingCodeHost) UpdateTask(ctx context.Context, req codehost.UpdateTaskReq) (codedb.Task, error) {
	task, err := n.Service.UpdateTask(ctx, req)
	if err == nil {
		n.fire(task.ID)
	}
	return task, err
}

func (n *notifyingCodeHost) ArchiveTask(ctx context.Context, taskID string, archived bool) (codedb.Task, error) {
	task, err := n.Service.ArchiveTask(ctx, taskID, archived)
	if err == nil {
		n.fire(taskID)
	}
	return task, err
}

func (n *notifyingCodeHost) CreateSession(ctx context.Context, req codehost.CreateSessionReq) (codedb.TaskSession, error) {
	sess, err := n.Service.CreateSession(ctx, req)
	if err == nil {
		n.fire(req.TaskID)
	}
	return sess, err
}

func (n *notifyingCodeHost) UpdateSessionStatus(ctx context.Context, req codehost.UpdateSessionStatusReq) (codedb.TaskSession, error) {
	sess, err := n.Service.UpdateSessionStatus(ctx, req)
	if err == nil {
		n.fire(sess.TaskID)
	}
	return sess, err
}

func (n *notifyingCodeHost) MarkSessionRead(ctx context.Context, sessionID string) error {
	unread := false
	sess, err := n.Service.UpdateSessionStatus(ctx, codehost.UpdateSessionStatusReq{
		SessionID: sessionID,
		Unread:    &unread,
	})
	if err == nil {
		n.fire(sess.TaskID)
	}
	return err
}

func isUnconfiguredUpdateErr(err error) bool {
	if err == nil || updateOverrideConfigured {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "404") ||
		strings.Contains(msg, "no such host")
}

func (n *notifyingCodeHost) RunVerification(ctx context.Context, req codehost.RunVerificationReq, onChunk func(chunk string)) (codedb.VerificationRun, error) {
	var startOnce sync.Once
	wrappedChunk := func(chunk string) {
		startOnce.Do(func() { n.fire(req.TaskID) })
		if onChunk != nil {
			onChunk(chunk)
		}
	}
	// Fire promptly after verification row is created as well as on completion.
	timer := time.AfterFunc(40*time.Millisecond, func() {
		startOnce.Do(func() { n.fire(req.TaskID) })
	})
	run, err := n.Service.RunVerification(ctx, req, wrappedChunk)
	timer.Stop()
	n.fire(req.TaskID)
	return run, err
}

func (n *notifyingCodeHost) ResolveApproval(ctx context.Context, approvalID, decision, actor string) (codehost.ResolveApprovalResult, error) {
	res, err := n.Service.ResolveApproval(ctx, approvalID, decision, actor)
	if res.Record.TaskID != "" {
		n.fire(res.Record.TaskID)
	}
	return res, err
}

func (n *notifyingCodeHost) DeleteTask(ctx context.Context, taskID string) error {
	err := n.Service.DeleteTask(ctx, taskID)
	if err == nil {
		n.fire(taskID)
	}
	return err
}

func (n *notifyingCodeHost) DeleteSession(ctx context.Context, sessionID string) error {
	var taskID string
	if tasks, err := n.Service.ListTasks(ctx, "", true); err == nil {
		for _, td := range tasks {
			for _, s := range td.Sessions {
				if s.ID == sessionID {
					taskID = td.Task.ID
					break
				}
			}
			if taskID != "" {
				break
			}
		}
	}
	err := n.Service.DeleteSession(ctx, sessionID)
	if err == nil && taskID != "" {
		n.fire(taskID)
	}
	return err
}

func buildBotADEStatus(ctx context.Context, adeView *adeview.Service, referencedTaskIDs []string, recentActions []events.ADEActionRecord) string {
	if adeView == nil {
		return ""
	}
	refSet := make(map[string]struct{}, len(referencedTaskIDs))
	for _, id := range referencedTaskIDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			refSet[trimmed] = struct{}{}
		}
	}
	for _, act := range recentActions {
		if trimmed := strings.TrimSpace(act.TaskID); trimmed != "" {
			refSet[trimmed] = struct{}{}
		}
	}

	var cards []adeview.ADECardSnapshot
	seen := make(map[string]struct{})
	addCard := func(c adeview.ADECardSnapshot) {
		if c.TaskID == "" {
			return
		}
		if _, dup := seen[c.TaskID]; dup {
			return
		}
		seen[c.TaskID] = struct{}{}
		cards = append(cards, c)
	}

	if all, err := adeView.ListCards(ctx, false); err == nil {
		for _, c := range all {
			_, isRef := refSet[c.TaskID]
			isActive := (!c.State.IsTerminal() && c.State != adeview.StateIdle) || len(c.PendingApprovals) > 0 || c.State == adeview.StateWaitingApproval
			if isRef || isActive {
				addCard(c)
			}
		}
	}
	for _, id := range referencedTaskIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		if c, err := adeView.GetCard(ctx, id, ""); err == nil {
			addCard(c)
		}
	}

	actions := make([]adeview.ActionBrief, 0, len(recentActions))
	for _, act := range recentActions {
		actions = append(actions, adeview.ActionBrief{
			Actor:     act.Actor,
			Kind:      act.Kind,
			TaskID:    act.TaskID,
			SessionID: act.SessionID,
			Brief:     act.Brief,
			At:        act.At,
		})
	}
	return adeview.FormatStatusForBot(cards, actions, adeview.DefaultBotStatusMaxRunes)
}

func sendDirectADEPrompt(ctx context.Context, code codehost.Client, acp *acphost.Service, emit func(events.Event), taskID, sessionID, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return errors.New("prompt text is required")
	}
	if code == nil || acp == nil {
		return errors.New("ADE runtime unavailable")
	}
	detail, err := code.GetTask(ctx, taskID)
	if err != nil {
		return err
	}
	var target codedb.TaskSession
	found := false
	for _, s := range detail.Sessions {
		if sessionID != "" && s.ID == sessionID {
			target = s
			found = true
			break
		}
	}
	if !found && detail.Task.ActiveSessionID != "" {
		for _, s := range detail.Sessions {
			if s.ID == detail.Task.ActiveSessionID {
				target = s
				found = true
				break
			}
		}
	}
	if !found && len(detail.Sessions) > 0 {
		target = detail.Sessions[0]
		found = true
	}
	if !found {
		return errors.New("任务没有可用的对话会话")
	}
	if target.Kind != "" && target.Kind != codedb.ChatTab {
		return errors.New("终端任务不支持直接追问，请在桌面 ADE 中打开")
	}
	if pending, _ := code.ListPendingApprovals(ctx, detail.Task.ID); len(pending) > 0 {
		return fmt.Errorf("任务存在 %d 项待审批，请先完成审批", len(pending))
	}
	if !acp.HasSession(target.ID) {
		opts := acphost.SessionStartOptions{
			TaskID:          detail.Task.ID,
			Role:            string(target.Role),
			ReadOnly:        target.Role == codedb.SessionRoleReviewer,
			ResumeSessionID: target.ExternalSessionRef,
			HistoryPrefix:   target.HistoryPrefix,
		}
		if _, err := acp.StartSessionWithOptions(target.ID, detail.Workspace.Cwd, target.EngineID, target.ProviderID, target.Model, opts); err != nil {
			return err
		}
	}
	go func() {
		_ = acp.SendWithImages(target.ID, text, nil, func(ev events.Event) error {
			if emit != nil {
				emit(ev)
			}
			return nil
		})
	}()
	return nil
}

func legacyCodeSource(s *StateService) (string, []codedb.LegacyProject, error) {
	state, err := s.Load()
	if err != nil {
		return "", nil, err
	}
	var raw string
	switch v := state.Settings["native.code.tasks"].(type) {
	case nil:
	case string:
		raw = v
	default:
		data, err := json.Marshal(v)
		if err != nil {
			return "", nil, err
		}
		raw = string(data)
	}
	projects := make([]codedb.LegacyProject, 0, len(state.Projects))
	for _, p := range state.Projects {
		path, _ := p["path"].(string)
		name, _ := p["name"].(string)
		if path != "" {
			projects = append(projects, codedb.LegacyProject{RootPath: path, Name: name})
		}
	}
	return raw, projects, nil
}

func removeNativeProject(projects *ProjectService, path string) error {
	if path == "" {
		return errors.New("project path required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	projects.mu.Lock()
	defer projects.mu.Unlock()
	state, err := projects.state.Load()
	if err != nil {
		return err
	}
	count := len(state.Projects)
	state.Projects = slices.DeleteFunc(state.Projects, func(p map[string]any) bool { return p["path"] == abs })
	if len(state.Projects) == count {
		return nil
	}
	if state.Settings["currentProjectPath"] == abs {
		state.Settings["currentProjectPath"] = ""
	}
	if _, err := projects.state.saveProjects(state); err != nil {
		return err
	}
	if projects.current.Path == abs {
		projects.current = Project{}
	}
	return nil
}

// RequestPermission already publishes typed events in both runtimes. Send is
// the fallback for callers of the approval module's raw Request API.
func emitNativeApproval(bus *nativeui.EventBus, raw string) error {
	var frame approval.Frame
	if err := json.Unmarshal([]byte(raw), &frame); err != nil {
		return err
	}
	var payload events.Payload
	switch frame.State {
	case "pending_approval":
		var request tools.ToolApprovalPayload
		if err := json.Unmarshal([]byte(frame.Payload), &request); err != nil {
			return err
		}
		payload = events.ApprovalRequested{ApprovalID: frame.ID, ToolName: request.Tool, Title: request.Tool,
			Path: request.Path, ToolInput: json.RawMessage(frame.Payload), Options: events.LocalApprovalOptions()}
	case "running":
		return nil // The raw API emits success immediately after running.
	case "success":
		payload = events.ApprovalResolved{ApprovalID: frame.ID, Status: events.ApprovalApproved}
	case "error":
		payload = events.ApprovalResolved{ApprovalID: frame.ID, Status: events.ApprovalRejected, Reason: frame.Error}
	default:
		return fmt.Errorf("unknown approval frame state %q", frame.State)
	}
	bus.Emit(events.Runtime(payload))
	return nil
}

func closeNativeRuntimes(native *tangma.Service, acp *acphost.Service) error {
	// Cancel Tangma immediately and bound runtime shutdown so DB/storage close
	// still finishes within applicationLifecycle's 4-second budget.
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	tabs := native.Tabs()
	for _, tabID := range tabs {
		native.Stop(tabID, "app_exit")
	}
	done := make(chan error, len(tabs)+1)
	go func() { done <- acp.Close() }()
	for _, tabID := range tabs {
		go func() { done <- native.Close(tabID) }()
	}
	var closeErr error
	for range len(tabs) + 1 {
		select {
		case err := <-done:
			closeErr = errors.Join(closeErr, err)
		case <-deadline.C:
			return errors.Join(closeErr, errors.New("native runtime shutdown timed out"))
		}
	}
	return closeErr
}

func (c *coreServices) rebuildNativeIndex(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	root, err := filepath.EvalSymlinks(c.dir)
	if err != nil {
		return err
	}
	var sources indexdb.Sources
	err = filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if entry.IsDir() {
			switch len(parts) {
			case 1:
				if rel == "." || rel == "companions" || rel == "agent-sessions" {
					return nil
				}
			case 2:
				if parts[0] == "companions" {
					if _, err := tangma.MainTabID(parts[1]); err == nil {
						return nil
					}
				}
			case 3:
				if parts[0] == "companions" && (parts[2] == "topics" || parts[2] == "sessions") {
					return nil
				}
			}
			return filepath.SkipDir
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		switch len(parts) {
		case 1:
			if rel == "USER.md" {
				sources.Topics = append(sources.Topics, path)
			}
		case 2:
			if journal, ok := strings.CutSuffix(entry.Name(), ".jsonl"); parts[0] == "agent-sessions" && ok && len(journal) == 64 {
				if _, err := hex.DecodeString(journal); err == nil {
					sources.Journals = append(sources.Journals, path)
				}
			}
		case 3:
			if parts[0] == "companions" && (parts[2] == "persona.md" || parts[2] == "MEMORY.md") {
				sources.Topics = append(sources.Topics, path)
			}
		case 4:
			name := entry.Name()
			if stem, ok := strings.CutSuffix(name, ".md"); parts[2] == "topics" && ok {
				if _, err := tangma.MainTabID(stem); err == nil {
					sources.Topics = append(sources.Topics, path)
				}
			} else if stem, ok := strings.CutSuffix(name, ".jsonl"); parts[2] == "sessions" && ok {
				if _, err := tangma.MainTabID(stem); err == nil {
					sources.Journals = append(sources.Journals, path)
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return c.index.Rebuild(ctx, sources)
}
