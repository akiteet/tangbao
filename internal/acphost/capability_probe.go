package acphost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"tangbao/acp"
)

// CapabilitySource describes the executable and protocol supplying an engine's
// choices. A CLI with no catalog protocol exposes no selectable choices.
type CapabilitySource struct {
	Protocol string
	Command  string
	Args     []string
}

type CapabilitySurface string

const (
	ChatCapabilities     CapabilitySurface = "chat"
	TerminalCapabilities CapabilitySurface = "terminal"
)

func (e EngineInfo) CapabilitySource(surface CapabilitySurface) CapabilitySource {
	if surface == TerminalCapabilities && e.SupportsTUI && e.TUICommand != "" {
		for _, spec := range builtinEngineSpecs {
			if spec.id == e.ID && spec.catalogProtocol != "" {
				args := append([]string(nil), e.TUIArgs...)
				return CapabilitySource{spec.catalogProtocol, e.TUICommand, args}
			}
		}
	}
	if e.Kind == "acp" {
		return CapabilitySource{"acp", e.Command, e.Args}
	}
	return CapabilitySource{}
}

// InvalidateCapabilities bumps choice revisions and removes cached capability snapshots for engineID.
func (s *Service) InvalidateCapabilities(engineID string) {
	id := strings.ToLower(strings.TrimSpace(engineID))
	if id == "" {
		return
	}
	s.choicesMu.Lock()
	defer s.choicesMu.Unlock()
	if s.engineInvalidated == nil {
		s.engineInvalidated = make(map[string]time.Time)
	}
	s.engineInvalidated[id] = time.Now()
	for k := range s.choiceRevisions {
		if k.engineID == id || strings.HasPrefix(k.engineID, id+"\x00") {
			s.choiceRevisions[k]++
			if s.deps.DataDir != "" {
				_ = os.Remove(capabilityFile(s.deps.DataDir, k.engineID, k.cwd))
			}
		}
	}
}

func (s *Service) isCapabilityCacheStale(engineID, namespace, cwd string) bool {
	id := strings.ToLower(strings.TrimSpace(engineID))
	s.choicesMu.Lock()
	invTime, hasInv := s.engineInvalidated[id]
	s.choicesMu.Unlock()
	if !hasInv || s.deps.DataDir == "" {
		return false
	}
	info, err := os.Stat(capabilityFile(s.deps.DataDir, namespace, cwd))
	if err != nil {
		return false
	}
	return info.ModTime().Before(invTime)
}

// BrowseCapabilities publishes the disk snapshot before its refresh. A live
// session report received during discovery takes precedence over a probe.
func (s *Service) BrowseCapabilities(ctx context.Context, entry EngineInfo, cwd string, surface CapabilitySurface, publish func(CapabilityChoices)) error {
	s.mu.Lock()
	if s.closing {
		err := s.closeReasonLocked()
		s.mu.Unlock()
		return err
	}
	s.probeWorkers.Add(1)
	s.mu.Unlock()
	defer s.probeWorkers.Done()
	cwd, err := filepath.Abs(cwd)
	if err != nil {
		return err
	}
	src := entry.CapabilitySource(surface)
	if src.Protocol == "" {
		return nil
	}
	namespace := entry.ID
	if src.Protocol != "acp" {
		namespace += "\x00" + src.Protocol
	}
	key := acpPoolKey{engineID: namespace, cwd: cwd}
	s.choicesMu.Lock()
	revision := s.choiceRevisions[key]
	s.choicesMu.Unlock()
	if !s.isCapabilityCacheStale(entry.ID, namespace, cwd) {
		cached, found, err := s.CachedCapabilities(namespace, cwd)
		if err != nil {
			return err
		}
		if found {
			publish(cached)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, acpStartTimeout)
	defer cancel()
	stop := context.AfterFunc(s.shutdownCtx, cancel)
	defer stop()
	select {
	case s.probeSlots <- struct{}{}:
		defer func() { <-s.probeSlots }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var env []string
	if s.deps.ProxyEnv != nil {
		env = s.deps.ProxyEnv()
	}
	for k, v := range entry.Env {
		env = append(env, k+"="+v)
	}
	choices, err := probeEngineChoices(ctx, src, cwd, env)
	if err != nil {
		return fmt.Errorf("%s: %w", entry.Label, err)
	}
	s.choicesMu.Lock()
	if revision != s.choiceRevisions[key] {
		s.choicesMu.Unlock()
		latest, found, err := s.CachedCapabilities(namespace, cwd)
		if err == nil && found {
			publish(latest)
		}
		return err
	}
	err = s.saveChoices(namespace, cwd, choices)
	s.choicesMu.Unlock()
	if err != nil {
		return err
	}
	publish(choices)
	return nil
}

func probeEngineChoices(ctx context.Context, source CapabilitySource, cwd string, env []string) (choices CapabilityChoices, err error) {
	if source.Protocol == "claude-control" {
		return probeClaudeCatalog(ctx, source, cwd, env)
	}
	if source.Protocol == "app-server" {
		source = codexCatalogExecutable(source)
	}
	var mu sync.Mutex
	var updates []json.RawMessage
	client, err := acp.NewWithOptions(source.Command, source.Args, env, acp.NewOptions{AppServerStdio: source.Protocol == "app-server", Dir: cwd, NotificationHandler: func(n acp.Notification) {
		if n.Method == "session/update" {
			mu.Lock()
			updates = append(updates, n.Params)
			mu.Unlock()
		}
	}})
	if err != nil {
		return choices, err
	}
	defer func() { err = errors.Join(err, client.Close()) }()
	switch source.Protocol {
	case "app-server":
		models, err := client.CodexModels(ctx)
		if err != nil {
			return choices, err
		}
		choices.Reasoning = make(map[string][]string)
		for _, m := range models {
			choices.Models = append(choices.Models, ACPModel{ModelID: m.Model, Name: m.DisplayName, Description: m.Description})
			rawEfforts := make([]string, 0, len(m.SupportedReasoningEfforts))
			for _, e := range m.SupportedReasoningEfforts {
				rawEfforts = append(rawEfforts, e.ReasoningEffort)
			}
			if cleaned := cleanEffortSlice(rawEfforts); len(cleaned) > 0 {
				choices.Reasoning[m.Model] = cleaned
			}
		}
	case "acp":
		init, err := client.InitializeWith(ctx, acp.ClientInfo{Name: "tangbao", Version: "1"}, map[string]any{"clientCapabilities": map[string]any{}})
		if err != nil {
			return choices, err
		}
		raw, err := client.NewSession(ctx, cwd)
		if err != nil {
			return choices, err
		}
		var result struct {
			ID string `json:"sessionId"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			return choices, err
		}
		if result.ID == "" {
			return choices, errors.New("session/new returned no sessionId")
		}
		if err := client.SyncNotifications(); err != nil {
			return choices, err
		}
		session := &acpSession{session: result.ID}
		session.applyConfigOptions(init)
		session.applyConfigOptions(raw)
		session.applyModels(raw)
		session.applyModes(raw)
		mu.Lock()
		for _, u := range updates {
			session.applyConfigUpdate(u)
			session.availableCommands(u)
		}
		mu.Unlock()
		meta, opts := session.capabilities()
		choices = choicesFromMetadata(meta, opts)
	default:
		return choices, fmt.Errorf("unknown capability protocol %q", source.Protocol)
	}
	return choices, nil
}
