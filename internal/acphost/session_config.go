package acphost

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"tangbao/acp"
	"tangbao/agent"
	"tangbao/agent/dialect"
	"tangbao/internal/events"
	"tangbao/internal/provider/transport"
)

type acpConfigTransport interface {
	Notifications() <-chan acp.Notification
	SetModel(context.Context, string, string) (json.RawMessage, error)
	SetMode(context.Context, string, string) (json.RawMessage, error)
	SetConfigOption(context.Context, string, string, any) (json.RawMessage, error)
}

func (session *acpSession) applyModes(raw json.RawMessage) {
	var response struct {
		Modes *ACPModes `json:"modes"`
	}
	if json.Unmarshal(raw, &response) != nil || response.Modes == nil || response.Modes.AvailableModes == nil {
		return
	}
	response.Modes.CanSetMode = session.configTransport() != nil
	session.configMu.Lock()
	session.configModeCatalog = false
	session.modes = response.Modes
	session.configMu.Unlock()
}

func (session *acpSession) getModes() *ACPModes {
	session.configMu.RLock()
	defer session.configMu.RUnlock()
	if session.modes == nil {
		return nil
	}
	modes := *session.modes
	modes.AvailableModes = append([]ACPMode{}, modes.AvailableModes...)
	return &modes
}

func (session *acpSession) applyModeUpdate(raw json.RawMessage) bool {
	var notification struct {
		SessionID string `json:"sessionId"`
		Update    struct {
			SessionUpdate string `json:"sessionUpdate"`
			CurrentModeID string `json:"currentModeId"`
		} `json:"update"`
	}
	if json.Unmarshal(raw, &notification) != nil || notification.SessionID != session.session || notification.Update.SessionUpdate != "current_mode_update" || notification.Update.CurrentModeID == "" {
		return false
	}
	session.configMu.Lock()
	defer session.configMu.Unlock()
	if session.modes == nil {
		return false
	}
	session.modes.CurrentModeID = notification.Update.CurrentModeID
	return true
}

func (session *acpSession) applyModels(raw json.RawMessage) bool {
	var response struct {
		Models *ACPModels `json:"models"`
	}
	if json.Unmarshal(raw, &response) != nil || response.Models == nil || response.Models.AvailableModels == nil {
		return false
	}
	session.configMu.Lock()
	response.Models.CanSetModel = session.canSetModel
	session.configModelCatalog = false
	session.models = response.Models
	session.configMu.Unlock()
	return true
}

func (session *acpSession) getModels() *ACPModels {
	session.configMu.RLock()
	defer session.configMu.RUnlock()
	if session.models == nil {
		return nil
	}
	models := *session.models
	models.AvailableModels = append([]ACPModel{}, models.AvailableModels...)
	return &models
}

func (session *acpSession) availableCommands(raw json.RawMessage) (json.RawMessage, bool) {
	var notification struct {
		SessionID string `json:"sessionId"`
		Update    struct {
			SessionUpdate     string          `json:"sessionUpdate"`
			AvailableCommands json.RawMessage `json:"availableCommands"`
		} `json:"update"`
	}
	if json.Unmarshal(raw, &notification) != nil || notification.SessionID != session.session || notification.Update.SessionUpdate != "available_commands_update" {
		return nil, false
	}
	var commands []json.RawMessage
	if json.Unmarshal(notification.Update.AvailableCommands, &commands) != nil || commands == nil {
		return nil, false
	}
	session.configMu.Lock()
	session.commands = append(session.commands[:0], notification.Update.AvailableCommands...)
	session.configMu.Unlock()
	return notification.Update.AvailableCommands, true
}

func (session *acpSession) getCommands() json.RawMessage {
	session.configMu.RLock()
	defer session.configMu.RUnlock()
	if len(session.commands) == 0 {
		return nil
	}
	return append(json.RawMessage(nil), session.commands...)
}

func (session *acpSession) applyConfigOptions(raw json.RawMessage) bool {
	var response struct {
		ConfigOptions json.RawMessage `json:"configOptions"`
	}
	if json.Unmarshal(raw, &response) != nil || len(response.ConfigOptions) == 0 || string(response.ConfigOptions) == "null" {
		return false
	}
	var options []ACPConfigOption
	if json.Unmarshal(response.ConfigOptions, &options) != nil {
		return false
	}
	session.configMu.Lock()
	session.configOptions = options
	syncModelsFromConfigOptionsLocked(session)
	syncModesFromConfigOptionsLocked(session)
	session.configMu.Unlock()
	return true
}

func parseConfigSelectChoices(raw json.RawMessage) []ACPModel {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	type choice struct {
		Value       string `json:"value"`
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	var flat []struct {
		Value       string   `json:"value"`
		Name        string   `json:"name"`
		Description string   `json:"description"`
		Group       string   `json:"group"`
		Options     []choice `json:"options"`
	}
	if json.Unmarshal(raw, &flat) != nil {
		return nil
	}
	var out []ACPModel
	for _, entry := range flat {
		if len(entry.Options) > 0 {
			for _, sub := range entry.Options {
				if strings.TrimSpace(sub.Value) == "" {
					continue
				}
				name := strings.TrimSpace(sub.Name)
				if name == "" {
					name = sub.Value
				}
				out = append(out, ACPModel{ModelID: sub.Value, Name: name, Description: sub.Description})
			}
			continue
		}
		if strings.TrimSpace(entry.Value) == "" {
			continue
		}
		name := strings.TrimSpace(entry.Name)
		if name == "" {
			name = entry.Value
		}
		out = append(out, ACPModel{ModelID: entry.Value, Name: name, Description: entry.Description})
	}
	return out
}

func syncModelsFromConfigOptionsLocked(session *acpSession) {
	for _, option := range session.configOptions {
		if option.Type != "select" || (option.Category != "model" && option.ID != "model") {
			continue
		}
		choices := parseConfigSelectChoices(option.Options)
		if session.models == nil || session.configModelCatalog || len(session.models.AvailableModels) == 0 {
			session.models = &ACPModels{AvailableModels: choices, CurrentModelID: option.CurrentValue, CanSetModel: session.canSetModel}
			session.configModelCatalog = true
		}
		return
	}
	if session.configModelCatalog {
		session.models = nil
		session.configModelCatalog = false
	}
}

func syncModesFromConfigOptionsLocked(session *acpSession) {
	for _, option := range session.configOptions {
		if option.Type != "select" || (option.Category != "mode" && option.ID != "mode") {
			continue
		}
		choices := parseConfigSelectChoices(option.Options)
		modes := make([]ACPMode, 0, len(choices))
		for _, ch := range choices {
			name := ch.Name
			if name == "" {
				name = ch.ModelID
			}
			modes = append(modes, ACPMode{
				ID:          ch.ModelID,
				Name:        name,
				Description: ch.Description,
			})
		}
		canSet := session.configTransport() != nil
		if session.modes == nil || session.configModeCatalog || len(session.modes.AvailableModes) == 0 {
			session.modes = &ACPModes{
				AvailableModes: modes,
				CurrentModeID:  option.CurrentValue,
				CanSetMode:     canSet,
			}
			session.configModeCatalog = true
		} else if option.CurrentValue != "" {
			session.modes.CurrentModeID = option.CurrentValue
		}
		return
	}
	if session.configModeCatalog {
		session.modes = nil
		session.configModeCatalog = false
	}
}

func (session *acpSession) applyConfigUpdate(raw json.RawMessage) bool {
	var notification struct {
		SessionID string          `json:"sessionId"`
		Update    json.RawMessage `json:"update"`
	}
	if json.Unmarshal(raw, &notification) != nil || notification.SessionID != session.session {
		return false
	}
	var update struct {
		SessionUpdate string `json:"sessionUpdate"`
	}
	if json.Unmarshal(notification.Update, &update) != nil || (update.SessionUpdate != "config_option_update" && update.SessionUpdate != "config_options_update") {
		return false
	}
	var payload struct {
		ConfigOptions json.RawMessage `json:"configOptions"`
	}
	if json.Unmarshal(notification.Update, &payload) != nil || len(payload.ConfigOptions) == 0 || string(payload.ConfigOptions) == "null" {
		return false
	}
	var options []ACPConfigOption
	if json.Unmarshal(payload.ConfigOptions, &options) != nil {
		return false
	}
	session.configMu.Lock()
	defer session.configMu.Unlock()
	for _, option := range options {
		if option.Type != "select" || (option.Category != "model" && option.ID != "model") || option.CurrentValue == "" {
			continue
		}
		previous := ""
		for _, old := range session.configOptions {
			if old.ID == option.ID && old.Type == "select" {
				previous = old.CurrentValue
				break
			}
		}
		if session.models != nil && option.CurrentValue != previous {
			session.models.CurrentModelID = option.CurrentValue
		}
		break
	}
	session.configOptions = options
	syncModelsFromConfigOptionsLocked(session)
	syncModesFromConfigOptionsLocked(session)
	return true
}

func (session *acpSession) getConfigOptions() []ACPConfigOption {
	session.configMu.RLock()
	defer session.configMu.RUnlock()
	return session.configOptionsLocked()
}

func isThinkingEffortToken(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "off", "none", "disabled", "minimal", "low", "med", "medium", "high", "xhigh", "extra_high", "extra-high", "max", "ultra":
		return true
	default:
		return false
	}
}

// isThinkingLevelModes detects adapters (such as pi-acp) that expose thinking
// levels through legacy ACP session modes instead of real permission modes.
func isThinkingLevelModes(modes *ACPModes, options []ACPConfigOption) bool {
	if modes == nil || len(modes.AvailableModes) == 0 {
		return false
	}
	thoughtVals := make(map[string]bool)
	for _, opt := range options {
		if opt.Type != "select" {
			continue
		}
		cat := strings.ToLower(strings.TrimSpace(opt.Category))
		id := strings.ToLower(strings.TrimSpace(opt.ID))
		if cat == "thought_level" || id == "thought_level" || id == "reasoning_effort" {
			for _, ch := range parseConfigSelectChoices(opt.Options) {
				if v := strings.ToLower(strings.TrimSpace(ch.ModelID)); v != "" {
					thoughtVals[v] = true
				}
			}
		}
	}
	allThinkingNamed := true
	allThoughtVals := len(thoughtVals) > 0
	allEffortTokens := true
	for _, m := range modes.AvailableModes {
		id := strings.ToLower(strings.TrimSpace(m.ID))
		name := strings.ToLower(strings.TrimSpace(m.Name))
		if !strings.HasPrefix(name, "thinking:") && !strings.HasPrefix(name, "thought:") {
			allThinkingNamed = false
		}
		if !thoughtVals[id] {
			allThoughtVals = false
		}
		if !isThinkingEffortToken(id) {
			allEffortTokens = false
		}
	}
	return allThinkingNamed || allThoughtVals || allEffortTokens
}

func (session *acpSession) configOptionsLocked() []ACPConfigOption {
	options := make([]ACPConfigOption, len(session.configOptions))
	copy(options, session.configOptions)
	hasModeOption := false
	for i := range options {
		options[i].Options = append(json.RawMessage(nil), options[i].Options...)
		if options[i].Type == "select" && (options[i].Category == "mode" || options[i].ID == "mode") {
			hasModeOption = true
		}
	}
	if session.modes != nil && !session.configModeCatalog && !hasModeOption && !isThinkingLevelModes(session.modes, options) {
		choices := make([]map[string]string, 0, len(session.modes.AvailableModes))
		for _, mode := range session.modes.AvailableModes {
			choices = append(choices, map[string]string{"value": mode.ID, "name": mode.Name, "description": mode.Description})
		}
		raw, _ := json.Marshal(choices)
		options = append(options, ACPConfigOption{ID: "__acp_mode", Name: "Permission mode", Category: "mode", Type: "select", CurrentValue: session.modes.CurrentModeID, Options: raw})
	}
	return options
}

func (s *Service) configSession(tabID string) (*acpSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := tabID
	if tab := s.tabs[tabID]; tab != nil {
		if tab.stopping {
			return nil, errors.New("unknown engine session")
		}
		key = tab.key
	}
	session := s.sessions[key]
	if session == nil || session.stopped {
		return nil, errors.New("unknown engine session")
	}
	return session, nil
}

func (session *acpSession) metadataLocked() ACPMetadata {
	metadata := ACPMetadata{AvailableCommands: append(json.RawMessage(nil), session.commands...)}
	if len(metadata.AvailableCommands) == 0 {
		metadata.AvailableCommands = json.RawMessage(`[]`)
	}
	if session.models != nil {
		models := *session.models
		models.AvailableModels = append([]ACPModel{}, models.AvailableModels...)
		metadata.Models = &models
	}
	if session.modes != nil {
		modes := *session.modes
		modes.AvailableModes = append([]ACPMode{}, modes.AvailableModes...)
		metadata.Modes = &modes
	}
	return metadata
}

// SessionCapabilities reads a consistent revision of live session metadata.
func (s *Service) SessionCapabilities(tabID string) (ACPMetadata, []ACPConfigOption, error) {
	session, err := s.configSession(tabID)
	if err != nil {
		return ACPMetadata{}, nil, err
	}
	if session.configTransport() != nil && session.sendMu.TryLock() {
		s.drainConfigNotifications(session)
		session.sendMu.Unlock()
	}
	meta, options := session.capabilities()
	return meta, options, nil
}
func (session *acpSession) capabilities() (ACPMetadata, []ACPConfigOption) {
	session.configMu.RLock()
	defer session.configMu.RUnlock()
	return session.metadataLocked(), session.configOptionsLocked()
}

func (s *Service) drainConfigNotifications(session *acpSession) {
	client := session.configTransport()
	if client == nil {
		return
	}
	for {
		select {
		case notification, ok := <-client.Notifications():
			if !ok {
				return
			}
			s.emitUpdate(session, notification, nil)
		default:
			return
		}
	}
}

func configOptionHasValue(option ACPConfigOption, value string) bool {
	choices := parseConfigSelectChoices(option.Options)
	for _, choice := range choices {
		if choice.ModelID == value {
			return true
		}
	}
	return false
}

func sessionHasAvailableModel(session *acpSession, value string) bool {
	models := session.getModels()
	if models == nil {
		return false
	}
	for _, m := range models.AvailableModels {
		if m.ModelID == value {
			return true
		}
	}
	return false
}

func (s *Service) SetConfigOption(tabID, configID, value string) ([]ACPConfigOption, error) {
	session, err := s.configSession(tabID)
	if err != nil {
		return nil, err
	}
	if configID == "__compact_context" {
		return s.compactACPContext(session, value)
	}
	client := session.configTransport()
	if client == nil {
		return nil, errors.New("engine does not support configuration")
	}
	session.sendMu.Lock()
	defer session.sendMu.Unlock()
	s.mu.Lock()
	if session.stopped {
		s.mu.Unlock()
		return nil, errors.New("unknown engine session")
	}
	var reclaimDone <-chan struct{}
	if session.pool != nil {
		session.pool.mu.Lock()
		reclaimDone = session.pool.reclaimDone
		session.pool.mu.Unlock()
	}
	session.activeRequests++
	session.lastActive = time.Now()
	s.mu.Unlock()
	defer func() { s.mu.Lock(); session.activeRequests--; session.lastActive = time.Now(); s.mu.Unlock() }()
	if reclaimDone != nil {
		<-reclaimDone
	}
	s.drainConfigNotifications(session)
	previousModes := session.getModes()
	previousModels := session.getModels()
	previousOptions := session.getConfigOptions()
	var matchedOption *ACPConfigOption
	for i := range previousOptions {
		if previousOptions[i].ID == configID && previousOptions[i].Type == "select" {
			opt := previousOptions[i]
			matchedOption = &opt
			break
		}
	}
	found := matchedOption != nil
	isModelOption := matchedOption != nil && (matchedOption.Category == "model" || matchedOption.ID == "model")
	isModeOption := matchedOption != nil && (matchedOption.Category == "mode" || matchedOption.ID == "mode")
	legacyModel := configID == "__acp_model" || (!found && configID == "model")
	legacyMode := configID == "__acp_mode" && found
	if isModelOption && !configOptionHasValue(*matchedOption, value) {
		legacyModel = true
	}
	if legacyModel {
		if !session.canSetModel || !sessionHasAvailableModel(session, value) {
			return nil, errors.New("model is not available for selection in this engine session")
		}
	} else if legacyMode {
		valid := false
		session.configMu.RLock()
		if session.modes != nil && session.modes.CanSetMode {
			for _, mode := range session.modes.AvailableModes {
				if mode.ID == value {
					valid = true
					break
				}
			}
		}
		session.configMu.RUnlock()
		if !valid {
			return nil, errors.New("unknown ACP mode")
		}
	} else if !found || !configOptionHasValue(*matchedOption, value) {
		return nil, errors.New("unknown ACP select option or value")
	}
	type result struct {
		raw          json.RawMessage
		err          error
		modeFallback bool
	}
	resultCh := make(chan result, 1)
	go func() {
		ctx := session.requestContext()
		var raw json.RawMessage
		var err error
		modeFallback := false
		switch {
		case legacyModel:
			raw, err = client.SetModel(ctx, session.session, value)
		case legacyMode:
			raw, err = client.SetMode(ctx, session.session, value)
		default:
			raw, err = client.SetConfigOption(ctx, session.session, configID, value)
			var rpcErr *acp.RPCError
			if err != nil && isModeOption && errors.As(err, &rpcErr) && rpcErr.Code == -32601 {
				raw, err = client.SetMode(ctx, session.session, value)
				if err == nil {
					modeFallback = true
				}
			}
		}
		resultCh <- result{raw: raw, err: err, modeFallback: modeFallback}

	}()
	notifications := client.Notifications()
	for {
		select {
		case notification, ok := <-notifications:
			if !ok {
				notifications = nil
			} else {
				s.emitUpdate(session, notification, nil)
			}
		case res := <-resultCh:
			s.drainConfigNotifications(session)
			if res.modeFallback {
				legacyMode = true
			}
			if res.err != nil {
				if legacyModel && previousModels != nil {
					session.configMu.Lock()
					if session.models != nil {
						session.models.CurrentModelID = previousModels.CurrentModelID
					}
					for i := range session.configOptions {
						for _, previous := range previousOptions {
							if session.configOptions[i].ID == previous.ID && (previous.Category == "model" || previous.ID == "model") {
								session.configOptions[i].CurrentValue = previous.CurrentValue
							}
						}
					}
					session.configMu.Unlock()
					s.emitSessionFrame(session, events.Runtime(events.ConfigUpdated{Options: session.getConfigOptions()}))
				}
				if legacyMode && previousModes != nil && session.modes != nil {
					session.configMu.Lock()
					session.modes.CurrentModeID = previousModes.CurrentModeID
					session.configMu.Unlock()
				}
				var rpcErr *acp.RPCError
				if errors.As(res.err, &rpcErr) && rpcErr.Code == -32601 {
					session.configMu.Lock()
					if legacyMode && session.modes != nil {
						session.modes.CanSetMode = false
					}
					if legacyModel {
						session.canSetModel = false
						if session.models != nil {
							session.models.CanSetModel = false
						}
					}
					session.configMu.Unlock()
				}
				if legacyModel {
					s.emitSessionFrame(session, events.Runtime(events.ModelsUpdated{Models: session.getModels()}))
				}
				if legacyMode {
					s.emitSessionFrame(session, events.Runtime(events.ModesUpdated{Modes: session.getModes()}))
				}
				return nil, errors.New(redactEngineText(res.err.Error(), session.secret))
			}
			if legacyMode {
				session.configMu.Lock()
				if session.modes == nil {
					session.modes = &ACPModes{AvailableModes: []ACPMode{}, CanSetMode: true}
				}
				session.modes.CurrentModeID = value
				for i := range session.configOptions {
					if session.configOptions[i].Category == "mode" || session.configOptions[i].ID == "mode" {
						session.configOptions[i].CurrentValue = value
					}
				}
				session.configMu.Unlock()
				s.emitSessionFrame(session, events.Runtime(events.ModesUpdated{Modes: session.getModes()}))
				return session.getConfigOptions(), nil
			}
			if legacyModel {
				session.configMu.Lock()
				if session.models == nil {
					session.models = &ACPModels{AvailableModels: []ACPModel{}, CanSetModel: true}
				}
				session.models.CurrentModelID = value
				session.configMu.Unlock()
				models := session.getModels()
				s.emitSessionFrame(session, events.Runtime(events.ModelsUpdated{Models: models}))
				return session.getConfigOptions(), nil
			}
			if !session.applyConfigOptions(res.raw) {
				return nil, errors.New("agent returned no valid configOptions")
			}
			modeUpdated := false
			for _, option := range session.getConfigOptions() {
				if option.ID == configID && (option.Category == "model" || option.ID == "model") {
					session.configMu.Lock()
					if session.models != nil {
						session.models.CurrentModelID = option.CurrentValue
					}
					session.configMu.Unlock()
					break
				}
				if option.ID == configID && (option.Category == "mode" || option.ID == "mode") {
					session.configMu.Lock()
					syncModesFromConfigOptionsLocked(session)
					if session.modes != nil && option.CurrentValue != "" {
						session.modes.CurrentModeID = option.CurrentValue
					}
					session.configMu.Unlock()
					modeUpdated = true
					break
				}
			}
			opts := session.getConfigOptions()
			if modeUpdated {
				s.emitSessionFrame(session, events.Runtime(events.ModesUpdated{Modes: session.getModes()}))
			}
			s.emitSessionFrame(session, events.Runtime(events.ConfigUpdated{Options: opts}))
			return opts, nil
		}
	}
}

func (s *Service) compactACPContext(session *acpSession, value string) ([]ACPConfigOption, error) {
	if session.client == nil {
		return nil, errors.New("ACP session required")
	}
	if !session.sendMu.TryLock() {
		return nil, errors.New("engine session busy")
	}
	defer session.sendMu.Unlock()
	var input struct {
		Messages   []agent.Message `json:"messages"`
		ProviderID string          `json:"providerId"`
		Model      string          `json:"model"`
	}
	if err := json.Unmarshal([]byte(value), &input); err != nil {
		return nil, err
	}
	history := &agent.Session{Messages: input.Messages}
	if input.ProviderID == "" && s.deps.RestoreChoice != nil {
		_, input.ProviderID, input.Model, _ = s.deps.RestoreChoice()
	}
	if s.deps.Provider != nil && input.ProviderID != "" {
		if cfg, err := s.deps.Provider(input.ProviderID); err == nil && cfg.APIKey != "" {
			if strings.TrimSpace(input.Model) == "" {
				input.Model = cfg.Model
			}
			history.Provider = &compactProvider{
				kind:          cfg.Kind,
				baseURL:       cfg.BaseURL,
				apiKey:        cfg.APIKey,
				accountID:     cfg.AccountID,
				model:         input.Model,
				httpTransport: s.deps.HTTPTransport,
			}
		}
	}
	ctx, cancel := context.WithCancel(session.requestContext())
	defer cancel()
	count, err := history.Compact(ctx, nil)
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(struct {
		Messages  []agent.Message       `json:"messages"`
		Estimate  agent.ContextEstimate `json:"estimate"`
		Compacted int                   `json:"compacted"`
	}{history.ContextSnapshot(), history.EstimateContext(), count})
	if err != nil {
		return nil, err
	}
	return []ACPConfigOption{{ID: "__compact_context", Name: "Context", Type: "context", CurrentValue: string(payload)}}, nil
}

type compactProvider struct {
	kind          string
	baseURL       string
	apiKey        string
	accountID     string
	model         string
	httpTransport func() http.RoundTripper
}

func (p *compactProvider) Complete(ctx context.Context, messages []agent.Message, _ []agent.Spec, emit func(agent.Frame) error) ([]agent.ToolCall, error) {
	req := dialect.Request{Model: p.model}
	for _, m := range messages {
		req.Messages = append(req.Messages, dialect.Message{Role: m.Role, Content: m.Content, Images: m.Images, ToolCallID: m.ToolCallID})
	}
	var rt http.RoundTripper
	if p.httpTransport != nil {
		rt = p.httpTransport()
	}
	cfg := transport.Config{Kind: p.kind, BaseURL: p.baseURL, Key: p.apiKey, AccountID: p.accountID, Client: &http.Client{Transport: rt}}
	err := cfg.Stream(ctx, req, "", 0, func(ev dialect.Event) error {
		switch ev.Kind {
		case dialect.KindText:
			if ev.Text != "" {
				return emit(agent.Frame{Type: agent.FrameDelta, Text: ev.Text})
			}
		case dialect.KindDone:
			return emit(agent.Frame{Type: agent.FrameDone, StopReason: ev.StopReason, RawStopReason: ev.RawStopReason})
		}
		return nil
	})
	return nil, err
}
