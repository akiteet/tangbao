package tangma

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"tangbao/agent"
	"tangbao/internal/indexdb"
	"tangbao/internal/memory"
	"tangbao/internal/provider"
	"tangbao/internal/tools"
)

type ProviderConfig struct {
	Kind, BaseURL, APIKey, AccountID, Model string
	OutputLimit                             int
}
type StartDeps struct {
	StateDir            string
	SettingsAvailable   bool
	RestoreProvider     func() string
	ResolveModel        func(providerID, model string) (string, string, error)
	Provider            func(string) (ProviderConfig, error)
	OutputLimit         func(string, string) int
	ImageSupport        func(string, string) bool
	VisionAvailable     func() bool
	ResolveProjectPath  func(string) (string, error)
	ProjectInstructions func(string) (string, error)
	GlobalInstructions  func() (string, error)
	Resources           func(string) (any, error)
	CompanionResources      func(projectID, companionSlug string, disabledSkills []string) (any, error)
	LoadSkill           func(projectID, companionSlug, skillName string, disabledSkills []string) (string, string, error)
	Tools               func(string) (*agent.Registry, error)
	WorkspaceTools      func(string, tools.Workspace) (*agent.Registry, error)
	ComposePrompt       func(string, string, []string, any) string
	ComposeCompanionPrompt  func(name, slug, global, project string, toolNames []string, resources any) string
	NewProvider         func(ProviderConfig, string) agent.Provider
}

type StartedSession struct {
	ID, ProviderID, Model, Prompt, CacheKey string
	Agent                                   *agent.Session
	path, root, companion, chat                 string
	workspace                               tools.Workspace
	memory                                  *memory.Session
	permission                              indexdb.PermissionMode
	reasoningEffort                         string
	reasoningEffortSet                      bool
	startDeps                               StartDeps
	resourceProject                         string
	companionName                               string
	toolNames                               []string
	disabledSkills                          []string
}

func sessionCacheKey(tabID, path string) string {
	seed := path
	if seed == "" {
		seed = tabID
	}
	if seed == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(seed))
	return hex.EncodeToString(sum[:16])
}

func (s *Service) Start(tabID, projectID, providerID, model string) (StartedSession, error) {
	return s.StartWithDeps(tabID, projectID, providerID, model, s.Deps.Start)
}

func (s *Service) StartWithDeps(tabID, projectID, providerID, model string, deps StartDeps) (StartedSession, error) {
	return s.startWithDeps(tabID, projectID, providerID, model, deps, false)
}

func (s *Service) startWithDeps(tabID, projectID, providerID, model string, deps StartDeps, isolated bool) (StartedSession, error) {
	var result StartedSession
	companion, chat, err := companionChat(tabID)
	if err != nil {
		return result, err
	}
	path, err := SessionPath(deps.StateDir, tabID)
	if err != nil {
		return result, err
	}
	spec := CompanionSpec{PermissionMode: indexdb.Ask}
	var owner *memory.Session
	if companion != "" {
		if s.Deps.Memory == nil {
			return result, errors.New("memory engine unavailable")
		}
		owner, err = s.Deps.Memory.StartSession(companion, memory.SessionKindCompanion, chat+".jsonl")
		if err != nil {
			return result, err
		}
		path = owner.LogPath()
		spec, err = LoadCompanionSpec(companion, owner.FrozenSnapshot().Persona)
		if err != nil {
			return result, fmt.Errorf("load Companion persona: %w", err)
		}
		if chat != "main" {
			if _, err := os.Stat(path); err != nil {
				return result, fmt.Errorf("open side chat: %w", err)
			}
		}
	}
	if deps.Provider == nil {
		return result, errors.New("provider resolver unavailable")
	}
	if providerID == "" {
		providerID = spec.ProviderID
	}
	if strings.TrimSpace(model) == "" && (spec.ProviderID == "" || spec.ProviderID == providerID) {
		model = spec.Model
	}
	if deps.ResolveModel != nil {
		providerID, model, err = deps.ResolveModel(providerID, model)
		if err != nil {
			return result, err
		}
	} else if providerID == "" && deps.RestoreProvider != nil {
		providerID = deps.RestoreProvider()
	}
	if providerID == "" {
		return result, errors.New("no provider selected: add a provider and choose it before starting the engine")
	}
	cfg, err := deps.Provider(providerID)
	if err != nil {
		return result, err
	}
	if cfg.APIKey == "" {
		return result, fmt.Errorf("provider %q has no API key configured", providerID)
	}
	if strings.TrimSpace(model) != "" {
		cfg.Model = model
	}
	if strings.TrimSpace(cfg.Model) == "" {
		return result, fmt.Errorf("provider %q has no model configured", providerID)
	}
	if deps.OutputLimit != nil {
		cfg.OutputLimit = deps.OutputLimit(providerID, cfg.Model)
	}

	var root string
	if projectID != "" || companion == "" {
		root, err = deps.ResolveProjectPath(projectID)
		if err != nil {
			return result, err
		}
	}
	resourceProject := projectID
	var workspace tools.Workspace
	if owner != nil {
		root, workspace.Roots, err = companionWorkspace(spec, root, filepath.Dir(filepath.Dir(path)))
		if err != nil {
			return result, err
		}
		resourceProject = root
	}
	workspace.Writes = &s.writes
	caps := spec.Capabilities
	workspace.Computer, workspace.NoWeb, workspace.NoShell, workspace.NoOpen = caps.ComputerControl, !caps.AllowWebAccess(), !caps.AllowShellExec(), !caps.AllowLocalOpen()
	if deps.LoadSkill != nil {
		fallbackDisabled := append([]string(nil), spec.DisabledSkills...)
		personaPath := ""
		if owner != nil {
			personaPath = filepath.Join(filepath.Dir(filepath.Dir(path)), "persona.md")
		}
		workspace.LoadSkill = func(name string) (string, string, error) {
			currentDisabled := fallbackDisabled
			if companion != "" && personaPath != "" {
				if liveSpec, ok := readCompanionSpecFromDisk(companion, personaPath); ok {
					currentDisabled = liveSpec.DisabledSkills
				}
			}
			return deps.LoadSkill(resourceProject, companion, name, currentDisabled)
		}
	}
	projectInstructions, err := deps.ProjectInstructions(root)
	if err != nil {
		return result, err
	}
	if !deps.SettingsAvailable {
		return result, errors.New("state service unavailable")
	}
	globalInstructions, err := deps.GlobalInstructions()
	if err != nil {
		return result, fmt.Errorf("load global code instructions: %w", err)
	}
	var resources any
	if companion != "" && deps.CompanionResources != nil {
		resources, err = deps.CompanionResources(resourceProject, companion, spec.DisabledSkills)
	} else {
		resources, err = deps.Resources(resourceProject)
	}
	if err != nil {
		return result, err
	}
	var registry *agent.Registry
	if deps.WorkspaceTools != nil {
		registry, err = deps.WorkspaceTools(root, workspace)
	} else {
		registry, err = deps.Tools(projectID)
	}
	if err != nil {
		return result, err
	}
	if owner != nil {
		if err := addMemoryTools(registry, owner); err != nil {
			return result, err
		}
	}
	acceptsImages := deps.ImageSupport == nil || deps.ImageSupport(providerID, cfg.Model)
	allowsInspect := !acceptsImages && (deps.VisionAvailable == nil || deps.VisionAvailable())
	specs := registry.Specs()
	names := make([]string, 0, len(specs))
	for _, spec := range specs {
		if spec.Name == tools.VisionToolName && !allowsInspect {
			continue
		}
		names = append(names, spec.Name)
	}
	var prompt string
	if companion != "" && deps.ComposeCompanionPrompt != nil {
		prompt = deps.ComposeCompanionPrompt(spec.Name, companion, globalInstructions, projectInstructions, names, resources)
	} else {
		prompt = deps.ComposePrompt(globalInstructions, projectInstructions, names, resources)
	}
	var messages []agent.Message
	if !isolated {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return result, err
		}
		messages, err = LoadSession(path)
		if err != nil {
			return result, fmt.Errorf("load native session: %w", err)
		}
	}
	cacheKey := sessionCacheKey(tabID, path)
	prov := deps.NewProvider(cfg, prompt)
	initialEffort := spec.ReasoningEffort
	if companion != "" {
		s.mu.Lock()
		if ov, ok := s.companionEfforts[companion]; ok {
			initialEffort = ov
		} else if !spec.ReasoningEffortSet && spec.ReasoningEffort == "" && s.reasoningEffortSet {
			initialEffort = s.reasoningEffort
		}
		s.mu.Unlock()
	} else if s.reasoningEffortSet {
		initialEffort = s.reasoningEffort
	}
	if tp, ok := prov.(*Provider); ok {
		if tp.CacheKey == "" {
			tp.CacheKey = cacheKey
		}
		if deps.ImageSupport != nil {
			tp.ImageSupport = func() bool { return deps.ImageSupport(providerID, cfg.Model) }
		}
		if deps.VisionAvailable != nil {
			tp.VisionInspectAvailable = deps.VisionAvailable
		}
		if initialEffort != "" {
			tp.ReasoningEffort = provider.ResolveModelReasoningEffort(cfg.Kind, cfg.Model, initialEffort)
		}
	}
	a := &agent.Session{
		Provider: prov, Tools: registry, Messages: messages, MaxOutput: cfg.OutputLimit,
		ContextWindow: agent.DefaultContextWindow,
	}
	a.ToolAllowed = func(name string) bool {
		if name != tools.VisionToolName {
			return true
		}
		return sessionAllowsInspectImage(a, deps.VisionAvailable)
	}
	if isolated {
		a.FrozenMemory = buildFrozenMemory(owner)
		owner = nil
	} else {
		a.Append = func(m agent.Message) error { return AppendMessage(path, m) }
		if owner != nil {
			s.attachMemory(a, owner, nil, nil)
			s.searchError(owner.RefreshJournalIndex(context.Background()))
		}
	}
	return StartedSession{
		ID: "tangma:" + tabID, ProviderID: providerID, Model: cfg.Model, Prompt: prompt, CacheKey: cacheKey,
		Agent: a, path: path, root: root, companion: companion, chat: chat, workspace: workspace, memory: owner, permission: spec.PermissionMode,
		reasoningEffort: spec.ReasoningEffort, reasoningEffortSet: spec.ReasoningEffortSet,
		startDeps: deps, resourceProject: resourceProject, companionName: spec.Name,
		toolNames: append([]string(nil), names...), disabledSkills: append([]string(nil), spec.DisabledSkills...),
	}, nil
}

func sessionAllowsInspectImage(a *agent.Session, visionAvailable func() bool) bool {
	if a == nil {
		return false
	}
	if p, ok := a.Provider.(interface{ CanInspectImages() bool }); ok {
		return p.CanInspectImages()
	}
	if p, ok := a.Provider.(interface{ AcceptsImages() bool }); ok && p.AcceptsImages() {
		return false
	}
	return visionAvailable == nil || visionAvailable()
}

func readCompanionSpecFromDisk(companion, personaPath string) (CompanionSpec, bool) {
	if companion == "" || personaPath == "" {
		return CompanionSpec{}, false
	}
	data, err := os.ReadFile(personaPath)
	if err != nil {
		return CompanionSpec{}, false
	}
	spec, err := LoadCompanionSpec(companion, string(data))
	if err != nil {
		return CompanionSpec{}, false
	}
	return spec, true
}
