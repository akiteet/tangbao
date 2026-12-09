package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"tangbao/internal/provider/transport"
)

type State struct {
	Settings  map[string]any
	Providers []map[string]any
}
type StateStore interface {
	Load() (State, error)
	Update(func(*State) error) error
}
type SecretStore interface {
	Lookup(string) (string, error)
	LookupAll() (map[string]string, error)
	Set(string, string) error
	Delete(string) error
}

// Provider kinds name the wire protocol, never a vendor: chat-completions,
// responses, messages, codex-oauth (Codex OAuth over Responses), or custom
// (chat-completions wire). The endpoint and model come from the config, not
// vendor defaults (except codex-oauth which defaults its endpoint when omitted).
const (
	ProviderKindChatCompletions = "chat-completions"
	ProviderKindResponses       = "responses"
	ProviderKindMessages        = "messages"
	ProviderKindCodexOAuth      = "codex-oauth"
	ProviderKindCustom          = "custom"
)

// providerKindAliases maps legacy input onto the protocol names. It is the
// only place a vendor-shaped string is mentioned, it is applied on read and
// on write, and every mapped value is protocol-shaped: an existing
// state.json keeps working and no vendor-shaped kind survives the next save.
var providerKindAliases = map[string]string{
	"openai":               ProviderKindChatCompletions,
	"openai-compatible":    ProviderKindChatCompletions,
	"chat":                 ProviderKindChatCompletions,
	"chat_completions":     ProviderKindChatCompletions,
	"deepseek":             ProviderKindChatCompletions,
	"anthropic":            ProviderKindMessages,
	"anthropic-compatible": ProviderKindMessages,
	"anthropic_messages":   ProviderKindMessages,
	"claude":               ProviderKindMessages,
	"messages-api":         ProviderKindMessages,
	"openai-codex":         ProviderKindCodexOAuth,
	"codex":                ProviderKindCodexOAuth,
	"codex_oauth":          ProviderKindCodexOAuth,
	"oauth-codex":          ProviderKindCodexOAuth,
	"oauth_codex":          ProviderKindCodexOAuth,
}

// ProviderModel is one model a provider offers: an opaque model id plus
// the window limits the user declared for it. Zero means "not declared" —
// the host never fills in a vendor constant.
type ProviderModel struct {
	ID               string   `json:"id"`
	ContextWindow    int      `json:"contextWindow,omitempty"`
	MaxOutput        int      `json:"maxOutput,omitempty"`
	Images           *bool    `json:"images,omitempty"`
	ReasoningEfforts []string `json:"reasoningEfforts,omitempty"`
}

// ProviderConfig is what the renderer writes for one provider. It is
// metadata only; SetKey takes the secret separately, and List never
// returns one.
//
// Models is the ordered list the panel edits. Model is the legacy single
// value: Upsert accepts either shape, Models always wins, and Model is
// kept equal to Models[0].ID so the engine and the single-model chat path
// keep working without a second lookup.
//
// Order is the user's drag rank, 1-based; 0 means "unset" and leaves an
// existing rank alone (or appends on create). List sorts by it so a drag
// survives a restart.
type ProviderConfig struct {
	ID            string          `json:"id"`
	Name          string          `json:"name"`
	Kind          string          `json:"kind"`
	AuthMode      string          `json:"authMode,omitempty"`
	OAuthClientID string          `json:"oauthClientId,omitempty"`
	BaseURL       string          `json:"baseUrl"`
	Model         string          `json:"model"`
	Models        []ProviderModel `json:"models,omitempty"`
	ImageModels   []string        `json:"imageModels,omitempty"`
	Order         int             `json:"order,omitempty"`
	Enabled       bool            `json:"enabled"`
}

// IsCodexOAuth reports whether this provider uses OpenAI Codex OAuth authentication.
func (c ProviderConfig) IsCodexOAuth() bool {
	return strings.EqualFold(strings.TrimSpace(c.AuthMode), AuthModeOAuthCodex) ||
		canonicalProviderKind(c.Kind) == ProviderKindCodexOAuth
}

// IsOAuth reports whether this provider authenticates via an OAuth flow rather than an API key.
func (c ProviderConfig) IsOAuth() bool {
	return c.IsCodexOAuth()
}

// IsAPIKey reports whether this provider authenticates with a manually configured API key.
func (c ProviderConfig) IsAPIKey() bool {
	return !c.IsOAuth()
}

// SupportsImageGeneration reports whether this provider platform exposes an
// image-generation API (OpenAI Images / Gemini image endpoints). Subscription
// OAuth backends (OpenAI Codex ChatGPT backend) do not.
func (c ProviderConfig) SupportsImageGeneration() bool {
	return !c.IsCodexOAuth()
}

// ProviderInfo is a provider as the renderer sees it: the config plus
// whether credentials are stored. There is deliberately no key/token field.
type ProviderInfo struct {
	ID            string          `json:"id"`
	Name          string          `json:"name"`
	Kind          string          `json:"kind"`
	AuthMode      string          `json:"authMode,omitempty"`
	OAuthClientID string          `json:"oauthClientId,omitempty"`
	BaseURL       string          `json:"baseUrl"`
	Model         string          `json:"model"`
	Models        []ProviderModel `json:"models"`
	ImageModels   []string        `json:"imageModels,omitempty"`
	Order         int             `json:"order"`
	Enabled       bool            `json:"enabled"`
	Configured    bool            `json:"configured"`
	AccountLabel  string          `json:"accountLabel,omitempty"`
}

// IsCodexOAuth reports whether this provider uses OpenAI Codex OAuth authentication.
func (i ProviderInfo) IsCodexOAuth() bool {
	return strings.EqualFold(strings.TrimSpace(i.AuthMode), AuthModeOAuthCodex) ||
		canonicalProviderKind(i.Kind) == ProviderKindCodexOAuth
}

// IsOAuth reports whether this provider authenticates via an OAuth flow rather than an API key.
func (i ProviderInfo) IsOAuth() bool {
	return i.IsCodexOAuth()
}

// IsAPIKey reports whether this provider authenticates with a manually configured API key.
func (i ProviderInfo) IsAPIKey() bool {
	return !i.IsOAuth()
}

// SupportsImageGeneration reports whether this provider platform exposes an
// image-generation API. Subscription OAuth backends (codex-oauth) return
// false so settings UI and image-model discovery reflect this platform boundary.
func (i ProviderInfo) SupportsImageGeneration() bool {
	return !i.IsCodexOAuth()
}

// DefaultOAuthBaseName returns the canonical display prefix for an OAuth provider kind.
func DefaultOAuthBaseName(kind string) string {
	switch canonicalProviderKind(kind) {
	case ProviderKindCodexOAuth:
		return "OpenAI Codex"
	default:
		return ""
	}
}

// FormatOAuthDisplayName formats a clear display name for an OAuth provider
// using its real account identity (email/username) when available, falling back
// to baseName or fallbackID only when not yet signed in.
func FormatOAuthDisplayName(kind, baseName, accountLabel, fallbackID string) string {
	base := strings.TrimSpace(baseName)
	if base == "" {
		base = DefaultOAuthBaseName(kind)
	}
	label := strings.TrimSpace(accountLabel)
	id := strings.TrimSpace(fallbackID)
	if label != "" {
		if base != "" {
			return base + " (" + label + ")"
		}
		return label
	}
	if id != "" && id != DefaultCodexProviderID {
		if base != "" {
			return base + " (" + id + ")"
		}
		return id
	}
	if base != "" {
		return base
	}
	return id
}

func isAutoOAuthDisplayName(cfg ProviderConfig, prevAccountLabel string) bool {
	base := DefaultOAuthBaseName(cfg.Kind)
	if base == "" {
		return false
	}
	name := strings.TrimSpace(cfg.Name)
	id := strings.TrimSpace(cfg.ID)
	if name == "" || name == id || name == base {
		return true
	}
	if id != "" && name == base+" ("+id+")" {
		return true
	}
	if prev := strings.TrimSpace(prevAccountLabel); prev != "" && name == base+" ("+prev+")" {
		return true
	}
	return false
}

func syncOAuthDisplayName(cfg *ProviderConfig, prevAccountLabel, newAccountLabel string) bool {
	if cfg == nil || !cfg.IsOAuth() {
		return false
	}
	if !isAutoOAuthDisplayName(*cfg, prevAccountLabel) {
		return false
	}
	formatted := FormatOAuthDisplayName(cfg.Kind, "", newAccountLabel, cfg.ID)
	if formatted == "" || formatted == cfg.Name {
		return false
	}
	cfg.Name = formatted
	return true
}

// ProviderTestResult reports one connectivity probe. Error is a
// sanitized sentence: the provider's own message is summarized, never the
// request, the key or the response body verbatim.
type ProviderTestResult struct {
	OK        bool   `json:"ok"`
	LatencyMs int64  `json:"latencyMs"`
	Error     string `json:"error"`
}

// ProviderService persists provider metadata in state.json
// (settings.providers) and provider keys in secrets.bin, and probes an
// endpoint when the user asks.
//
// Only its five exported methods cross the bridge. Resolving a provider
// for the engine — which yields the decrypted key — stays unexported:
// The host binding exports every exported method, so an exported resolver would
// hand API keys to the renderer.
type ProviderService struct {
	state   StateStore
	secrets SecretStore
	client  *http.Client
	// probe performs the Test request. Tests set it to point at an
	// httptest server instead of the network.
	probe func(context.Context, ProviderConfig, string) ProviderTestResult
	// writeMu serializes this service's read-modify-save cycles so its own
	// goroutines queue instead of racing on the state revision. Writers in
	// other services still race; updateState retries those.
	writeMu sync.Mutex

	// Serialize credential commits and deletion. A network operation begun
	// before deletion cannot recreate the account, even if its ID is reused.
	accountMu       sync.Mutex
	accountVersions map[string]uint64

	codexMu       sync.Mutex
	codexLogins   map[string]*codexOAuthLoginState
	codexRefresh  map[string]*sync.Mutex
	codexLastErr  map[string]string
	codexOAuthCfg codexOAuthOverrides
}

// NewProviderService returns a provider service over state.json metadata
// and secrets.bin keys.
func NewProviderService(state StateStore, secrets SecretStore, client *http.Client) *ProviderService {
	return &ProviderService{state: state, secrets: secrets, client: client}
}

// List returns the configured providers, keys excluded, in the user's
// drag order. Records without a rank (legacy files, fresh adds before the
// panel assigns one) follow the ranked ones, sorted by name then id so the
// fallback is still stable across saves.
func (s *ProviderService) List() ([]ProviderInfo, error) {
	state, err := s.state.Load()
	if err != nil {
		return nil, err
	}
	configs := ProviderConfigsFromState(state)
	sort.SliceStable(configs, func(i, j int) bool {
		left, right := configs[i].Order, configs[j].Order
		if (left > 0) != (right > 0) {
			return left > 0
		}
		if left > 0 && left != right {
			return left < right
		}
		if configs[i].Name != configs[j].Name {
			return configs[i].Name < configs[j].Name
		}
		return configs[i].ID < configs[j].ID
	})
	// One vault decryption serves the whole list.
	var stored map[string]string
	if s.secrets != nil {
		if stored, err = s.secrets.LookupAll(); err != nil {
			return nil, err
		}
	}
	out := make([]ProviderInfo, 0, len(configs))
	for _, cfg := range configs {
		info := infoFromConfig(cfg)
		info.Configured, info.AccountLabel = credentialSummary(cfg, stored)
		if info.IsOAuth() && info.AccountLabel != "" && isAutoOAuthDisplayName(cfg, "") {
			info.Name = FormatOAuthDisplayName(cfg.Kind, "", info.AccountLabel, cfg.ID)
		}
		out = append(out, info)
	}
	return out, nil
}

// Upsert adds or replaces one provider's metadata and returns the stored
// record. The key and OAuth tokens are untouched: use SetKey or Codex OAuth methods.
func (s *ProviderService) Upsert(cfg ProviderConfig) (ProviderInfo, error) {
	cfg, err := normalizeProviderConfig(cfg)
	if err != nil {
		return ProviderInfo{}, err
	}
	err = s.updateState(func(state *State) error {
		configs := ProviderConfigsFromState(*state)
		replaced := false
		for i := range configs {
			if configs[i].ID != cfg.ID {
				continue
			}
			// An unranked write must not drop the provider to the end: the
			// rank belongs to the drag gesture, not to every save.
			if cfg.Order <= 0 {
				cfg.Order = configs[i].Order
			}
			configs[i] = cfg
			replaced = true
		}
		if !replaced {
			// Rank 0 means "never dragged". List files those after the
			// ranked cards, so a fresh add lands at the end without the
			// host inventing a rank that a legacy file cannot honour.
			configs = append(configs, cfg)
		}
		return s.applyProviderConfigs(state, configs)
	})
	if err != nil {
		return ProviderInfo{}, err
	}
	info := infoFromConfig(cfg)
	if s.secrets != nil {
		var stored map[string]string
		if stored, err = s.secrets.LookupAll(); err != nil {
			return ProviderInfo{}, err
		}
		info.Configured, info.AccountLabel = credentialSummary(cfg, stored)
	}
	return info, nil
}

// Reorder updates each provider's 1-based drag rank to match ids and persists
// the new order in a single state update. Providers omitted from ids are
// unranked (Order = 0) so they follow the ranked providers in List().
func (s *ProviderService) Reorder(ids []string) error {
	rank := make(map[string]int, len(ids))
	next := 1
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, seen := rank[id]; seen {
			continue
		}
		rank[id] = next
		next++
	}
	return s.updateState(func(state *State) error {
		configs := ProviderConfigsFromState(*state)
		for i := range configs {
			configs[i].Order = rank[configs[i].ID]
		}
		return s.applyProviderConfigs(state, configs)
	})
}

func (s *ProviderService) accountVersion(id string) uint64 {
	s.accountMu.Lock()
	defer s.accountMu.Unlock()
	return s.accountVersions[id]
}

func (s *ProviderService) withAccountVersion(id string, version uint64, fn func() error) error {
	s.accountMu.Lock()
	defer s.accountMu.Unlock()
	if s.accountVersions[id] != version {
		return fmt.Errorf("账号 %s 已移除，请重新选择账号", id)
	}
	return fn()
}

// Remove invalidates any outstanding credential requests before deleting
// the vault entries. Keep the account visible for retry if vault access fails.
func (s *ProviderService) Remove(id string) (bool, error) {
	id = strings.TrimSpace(id)
	if !validProviderID(id) {
		return false, errors.New("invalid provider id")
	}
	s.accountMu.Lock()
	defer s.accountMu.Unlock()
	if s.accountVersions == nil {
		s.accountVersions = make(map[string]uint64)
	}
	s.accountVersions[id]++
	s.CancelCodexOAuthLogin(id)
	s.setCodexLastError(id, "")
	if s.secrets != nil {
		for _, key := range []string{id, codexOAuthSecretKey(id)} {
			if err := s.secrets.Delete(key); err != nil {
				return false, err
			}
		}
	}
	removed := false
	err := s.updateState(func(state *State) error {
		configs := ProviderConfigsFromState(*state)
		kept := configs[:0]
		removed = false
		for _, cfg := range configs {
			if cfg.ID == id {
				removed = true
				continue
			}
			kept = append(kept, cfg)
		}
		if value, _ := state.Settings[DefaultModelSetting].(string); DefaultModelProvider(value) == id {
			state.Settings[DefaultModelSetting] = ""
		}
		if value, _ := state.Settings[DefaultImageModelSetting].(string); DefaultModelProvider(value) == id {
			state.Settings[DefaultImageModelSetting] = ""
		}
		if value, _ := state.Settings[DefaultVisionModelSetting].(string); DefaultModelProvider(value) == id {
			state.Settings[DefaultVisionModelSetting] = ""
		}
		return s.applyProviderConfigs(state, kept)
	})
	return removed && err == nil, err
}

// SetKey stores the API key for a configured provider in secrets.bin. The
// provider must exist: a key for an unknown id would be unreachable and
// would outlive any Remove the user can see. Passing a masked placeholder
// when a key is already stored leaves the stored key untouched.
func (s *ProviderService) SetKey(id, key string) error {
	id = strings.TrimSpace(id)
	key = strings.TrimSpace(key)
	if id == "" || key == "" {
		return errors.New("provider id and key required")
	}
	if s.secrets == nil {
		return errors.New("secret store unavailable")
	}
	s.accountMu.Lock()
	defer s.accountMu.Unlock()
	state, err := s.state.Load()
	if err != nil {
		return err
	}
	known := false
	for _, cfg := range ProviderConfigsFromState(state) {
		if cfg.ID == id {
			known = true
			break
		}
	}
	if !known {
		return errors.New("unknown provider")
	}
	if isMaskedKeyPlaceholder(key) {
		existing, err := s.secrets.Lookup(id)
		if err != nil {
			return err
		}
		if strings.TrimSpace(existing) != "" {
			return nil
		}
		return errors.New("invalid API key placeholder")
	}
	if err = s.secrets.Set(id, key); err != nil {
		return err
	}
	// Refresh the renderer's copy so its configured flags match the vault
	// without a second round trip; the metadata itself is unchanged.
	return s.updateState(func(state *State) error {
		return s.applyProviderConfigs(state, ProviderConfigsFromState(*state))
	})
}

func isMaskedKeyPlaceholder(key string) bool {
	if len(key) < 4 {
		return false
	}
	candidate := key
	if strings.HasPrefix(strings.ToLower(candidate), "sk-") {
		rest := candidate[3:]
		if len(rest) >= 3 {
			candidate = rest
		}
	}
	count := 0
	for _, r := range candidate {
		switch r {
		case '*', '•', '●', '·', '▪', '■':
			count++
		default:
			return false
		}
	}
	return count >= 3
}

// Test sends one minimal request to the provider and reports whether it
// answered. A provider that is unknown, disabled or keyless fails here
// rather than at the first chat turn.
func (s *ProviderService) discoverConfig(ctx context.Context, id string) (ProviderConfig, transport.Config, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return ProviderConfig{}, transport.Config{}, errors.New("provider id required")
	}
	cfg, key, accountID, err := s.EngineCredentials(ctx, id)
	if err != nil {
		return ProviderConfig{}, transport.Config{}, err
	}
	if key == "" {
		return ProviderConfig{}, transport.Config{}, errors.New("provider key not configured")
	}
	return cfg, transport.Config{Kind: cfg.Kind, BaseURL: cfg.BaseURL, Key: key, AccountID: accountID, Client: s.client}, nil
}

// DiscoverModels asks the provider for its model list (GET {baseUrl}/models)
// using the stored key or OAuth token. It never returns secrets and never writes state.
func (s *ProviderService) DiscoverModels(id string) ([]string, error) {
	specs, err := s.DiscoverModelSpecs(id)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(specs))
	for _, spec := range specs {
		ids = append(ids, spec.ID)
	}
	return ids, nil
}

// DiscoverModelSpecs asks the provider for its model list along with any
// advertised context window, output token limits, or image capability.
// For Codex OAuth providers, non-auth failures gracefully fall back to the
// curated default model list.
func (s *ProviderService) DiscoverModelSpecs(id string) ([]ProviderModel, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cfg, tcfg, err := s.discoverConfig(ctx, id)
	if err != nil {
		return nil, err
	}
	specs, err := tcfg.DiscoverModelSpecs(ctx)
	if err != nil {
		if !isUnauthorizedProviderErr(err) {
			if cfg.IsCodexOAuth() {
				return DefaultCodexModels(), nil
			}
		}
		return nil, err
	}
	if len(specs) == 0 {
		if cfg.IsCodexOAuth() {
			return DefaultCodexModels(), nil
		}
	}
	out := make([]ProviderModel, 0, len(specs))
	for _, spec := range specs {
		out = append(out, ProviderModel{
			ID:               spec.ID,
			ContextWindow:    spec.ContextWindow,
			MaxOutput:        spec.MaxOutput,
			Images:           spec.Images,
			ReasoningEfforts: NormalizeReasoningEfforts(spec.ReasoningEfforts),
		})
	}
	return out, nil
}

// RefreshOAuthModels fetches the latest model list for an OAuth provider (Codex),
// persists the refreshed models onto the provider record (keeping the previously
// selected primary model when still present), and returns the updated ProviderInfo.
func (s *ProviderService) RefreshOAuthModels(providerID string) (ProviderInfo, error) {
	id := strings.TrimSpace(providerID)
	if id == "" {
		return ProviderInfo{}, errors.New("provider id required")
	}
	version := s.accountVersion(id)
	state, err := s.state.Load()
	if err != nil {
		return ProviderInfo{}, err
	}
	var existing *ProviderConfig
	for _, cfg := range ProviderConfigsFromState(state) {
		if cfg.ID == id {
			c := cfg
			existing = &c
			break
		}
	}
	if existing == nil {
		return ProviderInfo{}, fmt.Errorf("unknown provider %q", id)
	}
	models, err := s.DiscoverModelSpecs(id)
	if err != nil {
		return ProviderInfo{}, err
	}
	if len(models) == 0 {
		return ProviderInfo{}, errors.New("no models returned by provider")
	}
	if len(models) > maxProviderModels {
		models = models[:maxProviderModels]
	}
	// Preserve previously active primary model at index 0 if still offered.
	if prev := strings.TrimSpace(existing.Model); prev != "" {
		for i, m := range models {
			if m.ID == prev && i > 0 {
				reordered := make([]ProviderModel, 0, len(models))
				reordered = append(reordered, m)
				reordered = append(reordered, models[:i]...)
				reordered = append(reordered, models[i+1:]...)
				models = reordered
				break
			}
		}
	}
	var updated ProviderInfo
	err = s.withAccountVersion(id, version, func() error {
		return s.updateState(func(state *State) error {
			configs := ProviderConfigsFromState(*state)
			for i := range configs {
				cfg := &configs[i]
				if cfg.ID != id {
					continue
				}
				cfg.Models, cfg.Model = models, models[0].ID
				updated = infoFromConfig(*cfg)
				if s.secrets != nil {
					stored, err := s.secrets.LookupAll()
					if err != nil {
						return err
					}
					updated.Configured, updated.AccountLabel = credentialSummary(*cfg, stored)
				}
				return s.applyProviderConfigs(state, configs)
			}
			return fmt.Errorf("unknown provider %q", id)
		})
	})
	return updated, err
}

func (s *ProviderService) ensureOAuthProviderInState(providerID, authMode string) {
	if s.state == nil {
		return
	}
	id := strings.TrimSpace(providerID)
	if !validProviderID(id) {
		return
	}
	_ = s.updateState(func(state *State) error {
		configs := ProviderConfigsFromState(*state)
		var stored map[string]string
		if s.secrets != nil {
			stored, _ = s.secrets.LookupAll()
		}
		for i := range configs {
			if configs[i].ID == id {
				_, label := credentialSummary(configs[i], stored)
				syncOAuthDisplayName(&configs[i], "", label)
				return s.applyProviderConfigs(state, configs)
			}
		}
		var created ProviderConfig
		switch authMode {
		case AuthModeOAuthCodex:
			models := DefaultCodexModels()
			created = ProviderConfig{
				ID:       id,
				Name:     "OpenAI Codex",
				Kind:     ProviderKindCodexOAuth,
				AuthMode: AuthModeOAuthCodex,
				BaseURL:  DefaultCodexBaseURL,
				Models:   models,
				Model:    models[0].ID,
				Enabled:  true,
			}
		default:
			return nil
		}
		_, label := credentialSummary(created, stored)
		created.Name = FormatOAuthDisplayName(created.Kind, "", label, created.ID)
		configs = append(configs, created)
		return s.applyProviderConfigs(state, configs)
	})
}

func isUnauthorizedProviderErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "HTTP 401")
}

func (s *ProviderService) Test(id string) (ProviderTestResult, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return ProviderTestResult{}, errors.New("provider id required")
	}
	cfg, key, accountID, err := s.EngineCredentials(context.Background(), id)
	if errors.Is(err, errProviderDisabled) {
		return ProviderTestResult{Error: errProviderDisabled.Error()}, nil
	}
	if err != nil {
		return ProviderTestResult{}, err
	}
	if key == "" {
		return ProviderTestResult{Error: "provider key not configured"}, nil
	}
	if s.probe != nil {
		return s.probe(context.Background(), cfg, key), nil
	}
	return probeProvider(context.Background(), cfg, key, accountID, s.client), nil
}

var errProviderDisabled = errors.New("provider disabled")

// EngineConfig resolves a provider for the engine: its metadata and its
// decrypted key (or fresh OAuth access token), "" when none is stored.
func (s *ProviderService) EngineConfig(id string) (ProviderConfig, string, error) {
	cfg, key, _, err := s.EngineCredentials(context.Background(), id)
	return cfg, key, err
}

// EngineCredentials resolves a selected account and its wire authentication together.
func (s *ProviderService) EngineCredentials(ctx context.Context, id string) (ProviderConfig, string, string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return ProviderConfig{}, "", "", errors.New("provider id required")
	}
	state, err := s.state.Load()
	if err != nil {
		return ProviderConfig{}, "", "", err
	}
	for _, cfg := range ProviderConfigsFromState(state) {
		if cfg.ID != id {
			continue
		}
		if !cfg.Enabled {
			return ProviderConfig{}, "", "", errProviderDisabled
		}
		if cfg.IsCodexOAuth() {
			if cfg.BaseURL == "" {
				cfg.BaseURL = DefaultCodexBaseURL
			}
			key, accountID, err := s.resolveCodexCredentials(ctx, cfg)
			if err != nil {
				return ProviderConfig{}, "", "", err
			}
			return cfg, key, accountID, nil
		}
		var key string
		if s.secrets != nil {
			if key, err = s.secrets.Lookup(id); err != nil {
				return ProviderConfig{}, "", "", err
			}
		}
		return cfg, key, "", nil
	}
	return ProviderConfig{}, "", "", fmt.Errorf("unknown provider %q", id)
}

// Resolve returns the wire kind, base URL, model and decrypted API key for
// one provider, reusing engineConfig's decryption. The key never leaves the
// host process.
//
// Resolve is exported on ProviderService as the integration brief requires,
// but ProviderService is not bound to the renderer directly: main.go binds
// providerBridge (below) under the ProviderService name instead, so Resolve
// never crosses the bridge. Its five-result signature is not a valid bridge
// method in any case (the host binder panics on methods returning more than a value
// and an error).
func (s *ProviderService) Resolve(id string) (kind, baseURL, model, key string, err error) {
	cfg, key, err := s.EngineConfig(id)
	if err != nil {
		return "", "", "", "", err
	}
	return cfg.Kind, cfg.BaseURL, cfg.Model, key, nil
}

// providerKeyEnv is the child-process variable carrying a provider key to
// the 糖码 sidecar. The key never goes through stdin or argv: only the
// variable name is passed as metadata. Non-alphanumerics become "_" so
// the name is a valid identifier on every platform.
func ProviderKeyEnv(id string) string {
	var b strings.Builder
	b.WriteString("TANGMA_KEY_")
	for _, r := range strings.ToUpper(strings.TrimSpace(id)) {
		switch {
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

// updateState applies fn to the current state under the revision guard,
// reloading and retrying when another writer got there first. Without the
// retry, a concurrent engine choice or session write would surface as a
// spurious "revision conflict" in the provider panel.
func (s *ProviderService) updateState(fn func(*State) error) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.state.Update(fn)
}

func normalizeAuthMode(mode string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "api_key", "api-key", "apikey":
		return AuthModeAPIKey, nil
	case "oauth_codex", "oauth-codex", "codex_oauth", "codex-oauth", "codex":
		return AuthModeOAuthCodex, nil
	default:
		return "", fmt.Errorf("unsupported authMode %q", mode)
	}
}

func credentialSummary(cfg ProviderConfig, stored map[string]string) (bool, string) {
	if cfg.IsCodexOAuth() {
		if bundle, ok := decodeCodexBundle(stored[codexOAuthSecretKey(cfg.ID)]); ok {
			return true, bundle.accountLabel()
		}
		return false, ""
	}
	return strings.TrimSpace(stored[cfg.ID]) != "", ""
}

// InferProviderKind determines the wire protocol for cfg when Kind is omitted.
// Explicit saved kinds are preserved via canonicalProviderKind; otherwise the
// protocol is inferred from AuthMode, BaseURL path/host, or falls back to
// ProviderKindCustom (OpenAI chat-completions wire).
func InferProviderKind(cfg ProviderConfig) string {
	if cfg.IsCodexOAuth() {
		return ProviderKindCodexOAuth
	}
	if kind := canonicalProviderKind(cfg.Kind); kind != "" {
		return kind
	}
	rawURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if rawURL != "" {
		if u, err := url.Parse(rawURL); err == nil {
			path := strings.TrimRight(strings.ToLower(u.Path), "/")
			switch {
			case strings.HasSuffix(path, "/messages"):
				return ProviderKindMessages
			case strings.HasSuffix(path, "/responses"):
				return ProviderKindResponses
			case strings.HasSuffix(path, "/chat/completions"):
				return ProviderKindChatCompletions
			}
			host := strings.ToLower(strings.TrimSpace(u.Hostname()))
			switch {
			case host == "api.anthropic.com" || strings.HasSuffix(host, ".anthropic.com"):
				return ProviderKindMessages
			case host == "api.openai.com" ||
				strings.HasSuffix(host, ".openai.azure.com") ||
				host == "api.deepseek.com" ||
				host == "openrouter.ai" ||
				host == "api.groq.com" ||
				host == "api.x.ai" ||
				host == "api.moonshot.cn" ||
				host == "dashscope.aliyuncs.com" ||
				host == "generativelanguage.googleapis.com":
				return ProviderKindChatCompletions
			}
		}
	}
	return ProviderKindCustom
}

// normalizeProviderConfig validates and completes a config before it is
// stored: ids are opaque and must survive a restart unchanged, kinds are
// canonicalized or inferred to protocol names, blank names default to ID,
// and a baseUrl is required for API-key providers.
func normalizeProviderConfig(cfg ProviderConfig) (ProviderConfig, error) {
	cfg.ID = strings.TrimSpace(cfg.ID)
	cfg.Name = strings.TrimSpace(cfg.Name)
	cfg.Kind = canonicalProviderKind(cfg.Kind)
	cfg.OAuthClientID = strings.TrimSpace(cfg.OAuthClientID)
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	cfg.Model = strings.TrimSpace(cfg.Model)
	authMode, err := normalizeAuthMode(cfg.AuthMode)
	if err != nil {
		return ProviderConfig{}, err
	}
	cfg.AuthMode = authMode
	if !validProviderID(cfg.ID) {
		return ProviderConfig{}, errors.New("provider id must be 1-64 characters of [A-Za-z0-9._-]")
	}
	if cfg.AuthMode == AuthModeOAuthCodex || cfg.Kind == ProviderKindCodexOAuth {
		cfg.AuthMode = AuthModeOAuthCodex
		cfg.Kind = ProviderKindCodexOAuth
		if cfg.BaseURL == "" {
			cfg.BaseURL = DefaultCodexBaseURL
		}
	}
	if cfg.Kind == "" {
		cfg.Kind = InferProviderKind(cfg)
	}
	switch cfg.Kind {
	case ProviderKindChatCompletions, ProviderKindResponses, ProviderKindMessages, ProviderKindCodexOAuth, ProviderKindCustom:
	default:
		return ProviderConfig{}, fmt.Errorf("unsupported provider kind %q", cfg.Kind)
	}
	if cfg.BaseURL == "" {
		return ProviderConfig{}, errors.New("baseUrl required: provider endpoints are configured, not assumed")
	}
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return ProviderConfig{}, errors.New("baseUrl must be an http(s) URL with a host")
	}
	if cfg.Name == "" {
		cfg.Name = cfg.ID
	}
	cfg.Models, err = normalizeProviderModels(cfg.Models, cfg.Model)
	if err != nil {
		return ProviderConfig{}, err
	}
	cfg.ImageModels, err = normalizeImageModels(cfg.ImageModels)
	if err != nil {
		return ProviderConfig{}, err
	}
	// Model is the legacy projection of the first row: the single-model
	// chat path and the engine resolver read it, so it must never drift
	// from the ordered list.
	cfg.Model = ""
	if len(cfg.Models) > 0 {
		cfg.Model = cfg.Models[0].ID
	}
	return cfg, nil
}

// normalizeProviderModels validates the ordered model list and folds the
// legacy single "model" field into it. It returns the list in the caller's
// order with blank ids dropped, duplicates removed (first occurrence wins)
// and negative limits treated as "not declared".
func normalizeProviderModels(models []ProviderModel, legacy string) ([]ProviderModel, error) {
	raw := models
	if len(raw) == 0 {
		if legacy = strings.TrimSpace(legacy); legacy != "" {
			raw = []ProviderModel{{ID: legacy}}
		}
	}
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > maxProviderModels {
		return nil, fmt.Errorf("provider accepts at most %d models", maxProviderModels)
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]ProviderModel, 0, len(raw))
	for _, model := range raw {
		model.ID = strings.TrimSpace(model.ID)
		if model.ID == "" {
			continue
		}
		if len(model.ID) > maxProviderModelIDLength {
			return nil, fmt.Errorf("model id %q is too long", model.ID)
		}
		if _, dup := seen[model.ID]; dup {
			continue
		}
		seen[model.ID] = struct{}{}
		if model.ContextWindow < 0 {
			model.ContextWindow = 0
		}
		if model.MaxOutput < 0 {
			model.MaxOutput = 0
		}
		model.ReasoningEfforts = NormalizeReasoningEfforts(model.ReasoningEfforts)
		out = append(out, model)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func normalizeImageModels(models []string) ([]string, error) {
	if len(models) == 0 {
		return nil, nil
	}
	if len(models) > maxProviderModels {
		return nil, fmt.Errorf("provider accepts at most %d image models", maxProviderModels)
	}
	seen := make(map[string]struct{}, len(models))
	out := make([]string, 0, len(models))
	for _, raw := range models {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if len(id) > maxProviderModelIDLength {
			return nil, fmt.Errorf("image model id %q is too long", id)
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// maxProviderModels bounds one provider's list so a malformed renderer
// payload cannot grow state.json without limit.
const maxProviderModels = 64
const MaxProviderModels = maxProviderModels

// maxProviderModelIDLength bounds a model id, which is also the value sent
// verbatim as the wire "model" field.
const maxProviderModelIDLength = 200

// canonicalProviderKind lowercases and resolves a kind through the alias
// table, so legacy or vendor-shaped values never reach state.json.
func canonicalProviderKind(kind string) string {
	kind = strings.ToLower(strings.TrimSpace(kind))
	if canonical, ok := providerKindAliases[kind]; ok {
		return canonical
	}
	return kind
}

// validProviderID keeps ids safe as a secrets.bin map key and as the
// suffix of an environment variable name.
func validProviderID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

func infoFromConfig(cfg ProviderConfig) ProviderInfo {
	models := make([]ProviderModel, len(cfg.Models))
	for i, m := range cfg.Models {
		if len(m.ReasoningEfforts) > 0 {
			m.ReasoningEfforts = append([]string(nil), m.ReasoningEfforts...)
		}
		models[i] = m
	}
	var imageModels []string
	if len(cfg.ImageModels) > 0 {
		imageModels = append([]string(nil), cfg.ImageModels...)
	}
	return ProviderInfo{
		ID:            cfg.ID,
		Name:          cfg.Name,
		Kind:          cfg.Kind,
		AuthMode:      cfg.AuthMode,
		OAuthClientID: cfg.OAuthClientID,
		BaseURL:       cfg.BaseURL,
		Model:         cfg.Model,
		Models:        models,
		ImageModels:   imageModels,
		Order:         cfg.Order,
		Enabled:       cfg.Enabled,
	}
}

// providerConfigsFromState reads settings.providers. The shape is the
// bridge's: a JSON array of objects, because State.Settings is map[string]any
// and a typed slice would not survive a renderer round trip.
func ProviderConfigsFromState(state State) []ProviderConfig {
	raw, ok := state.Settings["providers"]
	if !ok || raw == nil {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var configs []ProviderConfig
	if err = json.Unmarshal(b, &configs); err != nil {
		return nil
	}
	kept := configs[:0]
	for _, cfg := range configs {
		if cfg.ID == "" {
			continue
		}
		if strings.Contains(strings.ToLower(cfg.Kind), "copilot") || strings.Contains(strings.ToLower(cfg.AuthMode), "copilot") {
			continue
		}
		// Legacy or vendor-shaped kinds in an existing state.json are
		// canonicalized on read, so a stored file never keeps a vendor
		// name in the value the renderer and the engine see.
		cfg.Kind = canonicalProviderKind(cfg.Kind)
		if mode, err := normalizeAuthMode(cfg.AuthMode); err == nil {
			cfg.AuthMode = mode
		}
		if cfg.Kind == ProviderKindCodexOAuth || cfg.AuthMode == AuthModeOAuthCodex {
			cfg.Kind = ProviderKindCodexOAuth
			cfg.AuthMode = AuthModeOAuthCodex
			if strings.TrimSpace(cfg.BaseURL) == "" {
				cfg.BaseURL = DefaultCodexBaseURL
			}
		}
		if cfg.Kind == "" {
			cfg.Kind = InferProviderKind(cfg)
		}
		cfg.Name = strings.TrimSpace(cfg.Name)
		if cfg.Name == "" {
			cfg.Name = cfg.ID
		}
		// A file written before multi-model support has only "model";
		// folding it here keeps the ordered list the single read shape.
		if models, err := normalizeProviderModels(cfg.Models, cfg.Model); err == nil {
			cfg.Models = models
			cfg.Model = ""
			if len(models) > 0 {
				cfg.Model = models[0].ID
			}
		}
		if imgModels, err := normalizeImageModels(cfg.ImageModels); err == nil {
			cfg.ImageModels = imgModels
		} else {
			cfg.ImageModels = nil
		}
		kept = append(kept, cfg)
	}
	return kept
}

// applyProviderConfigs stores the metadata and refreshes the renderer's
// view of it in one save: settings.providers holds the records, while
// State.Providers carries the same records with their key status for the
// UI. The projection is derived on every write and never read back, so
// settings.providers stays the single source of truth.
func (s *ProviderService) applyProviderConfigs(state *State, configs []ProviderConfig) error {
	if err := setProviderConfigs(state, configs); err != nil {
		return err
	}
	var stored map[string]string
	if s.secrets != nil {
		var err error
		if stored, err = s.secrets.LookupAll(); err != nil {
			return err
		}
	}
	projection := make([]map[string]any, 0, len(configs))
	for _, cfg := range configs {
		models := make([]any, 0, len(cfg.Models))
		for _, model := range cfg.Models {
			entry := map[string]any{"id": model.ID}
			if model.ContextWindow > 0 {
				entry["contextWindow"] = model.ContextWindow
			}
			if model.MaxOutput > 0 {
				entry["maxOutput"] = model.MaxOutput
			}
			if len(model.ReasoningEfforts) > 0 {
				entry["reasoningEfforts"] = append([]string(nil), model.ReasoningEfforts...)
			}
			models = append(models, entry)
		}
		configured, _ := credentialSummary(cfg, stored)
		entry := map[string]any{
			"id":         cfg.ID,
			"name":       cfg.Name,
			"kind":       cfg.Kind,
			"baseUrl":    cfg.BaseURL,
			"model":      cfg.Model,
			"models":     models,
			"order":      cfg.Order,
			"enabled":    cfg.Enabled,
			"configured": configured,
		}
		if cfg.AuthMode != "" {
			entry["authMode"] = cfg.AuthMode
		}
		if cfg.OAuthClientID != "" {
			entry["oauthClientId"] = cfg.OAuthClientID
		}
		if len(cfg.ImageModels) > 0 {
			entry["imageModels"] = append([]string(nil), cfg.ImageModels...)
		}
		projection = append(projection, entry)
	}
	state.Providers = projection
	return nil
}

// setProviderConfigs writes settings.providers back as plain JSON values
// so State round trips through the renderer unchanged.
func setProviderConfigs(state *State, configs []ProviderConfig) error {
	if state.Settings == nil {
		state.Settings = make(map[string]any)
	}
	if len(configs) == 0 {
		// Keep the key present and empty: a missing key would make the
		// renderer's defaults win over a deliberate "no providers".
		state.Settings["providers"] = []any{}
		return nil
	}
	b, err := json.Marshal(configs)
	if err != nil {
		return err
	}
	var values []any
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.UseNumber()
	if err = decoder.Decode(&values); err != nil {
		return err
	}
	state.Settings["providers"] = values
	return nil
}

func probeProvider(ctx context.Context, cfg ProviderConfig, key, accountID string, client *http.Client) ProviderTestResult {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	start := time.Now()
	fail := func(msg string) ProviderTestResult {
		return ProviderTestResult{LatencyMs: time.Since(start).Milliseconds(), Error: msg}
	}
	tcfg := transport.Config{Kind: cfg.Kind, BaseURL: cfg.BaseURL, Key: key, AccountID: accountID, Client: client}
	if strings.TrimSpace(cfg.Model) == "" && len(cfg.ImageModels) > 0 {
		if _, err := tcfg.DiscoverModelSpecs(ctx); err != nil {
			return fail(err.Error())
		}
		return ProviderTestResult{OK: true, LatencyMs: time.Since(start).Milliseconds()}
	}
	err := tcfg.Probe(ctx, cfg.Model)
	if err != nil {
		return fail(err.Error())
	}
	return ProviderTestResult{OK: true, LatencyMs: time.Since(start).Milliseconds()}
}
