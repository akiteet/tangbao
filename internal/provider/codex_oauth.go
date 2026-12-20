package provider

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

	"tangbao/internal/provider/transport"
)

const (
	// AuthModeAPIKey is the default provider authentication mode using a stored API key.
	AuthModeAPIKey = ""
	// AuthModeOAuthCodex authenticates against OpenAI Codex using OAuth 2.0 PKCE
	// tokens (or an imported ~/.codex/auth.json session).
	AuthModeOAuthCodex = "oauth_codex"

	// DefaultCodexProviderID is the default provider ID used by the OpenAI Codex OAuth card.
	DefaultCodexProviderID = "openai-codex"
	// DefaultCodexBaseURL is the default ChatGPT Codex Responses backend endpoint.
	DefaultCodexBaseURL = "https://chatgpt.com/backend-api/codex"
	defaultCodexIssuer  = "https://auth.openai.com"
	// DefaultCodexOAuthTokenURL is the OpenAI OAuth 2.0 token exchange/refresh endpoint.
	DefaultCodexOAuthTokenURL = "https://auth.openai.com/oauth/token"
	// DefaultCodexOAuthClientID is the public Codex CLI OAuth client ID.
	DefaultCodexOAuthClientID = "app_EMoamEEZ73f0CkXaXp7hrann"
	codexOAuthRefreshSkew     = 5 * time.Minute
	codexOAuthLoginTimeout    = 15 * time.Minute
	codexOAuthSecretPrefix    = "oauth:codex:"
	codexSourceOAuth          = "oauth"
	codexSourceDevice         = "device"
	codexSourceLocalCLI       = "codex_cli"

	// DefaultCodexFallbackModel is the curated fallback model ID used when /models
	// discovery is unavailable and TANGBAO_CODEX_MODEL is unset.
	DefaultCodexFallbackModel = "gpt-6.2-sol"
)

// CodexOAuthStatus reports the non-secret connection and login state for a
// Codex OAuth provider. It never contains raw tokens.
type CodexOAuthStatus struct {
	Connected          bool      `json:"connected"`
	Email              string    `json:"email,omitempty"`
	Name               string    `json:"name,omitempty"`
	AccountID          string    `json:"accountId,omitempty"`
	ExpiresAt          time.Time `json:"expiresAt,omitempty"`
	Source             string    `json:"source,omitempty"`
	LocalAuthAvailable bool      `json:"localAuthAvailable"`
	LoggingIn          bool      `json:"loggingIn"`
	UserCode           string    `json:"userCode,omitempty"`
	AuthURL            string    `json:"authUrl,omitempty"`
	Error              string    `json:"error,omitempty"`
}

// FallbackCodexModel returns TANGBAO_CODEX_MODEL if configured, otherwise
// DefaultCodexFallbackModel.
func FallbackCodexModel() string {
	if v := strings.TrimSpace(os.Getenv("TANGBAO_CODEX_MODEL")); v != "" {
		return v
	}
	return DefaultCodexFallbackModel
}

// DefaultCodexModels returns a curated default model list for OpenAI Codex OAuth
// providers, also used as fallback when /models is not exposed on the backend.
func DefaultCodexModels() []ProviderModel {
	yes := true
	return []ProviderModel{
		{ID: FallbackCodexModel(), ContextWindow: 500000, MaxOutput: 128000, Images: &yes},
	}
}

type codexOAuthBundle struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	IDToken      string    `json:"id_token,omitempty"`
	AccountID    string    `json:"account_id,omitempty"`
	Email        string    `json:"email,omitempty"`
	Name         string    `json:"name,omitempty"`
	ExpiresAt    time.Time `json:"expires_at,omitempty"`
	Source       string    `json:"source,omitempty"`
}

type codexOAuthLoginState struct {
	cancel   context.CancelFunc
	authURL  string
	userCode string
	done     chan struct{}
}

type codexOAuthOverrides struct {
	issuer        string
	tokenURL      string
	codexAuthPath string
	now           func() time.Time
}

type localCodexAuthFile struct {
	OpenAIAPIKey *string `json:"OPENAI_API_KEY"`
	AuthMode     string  `json:"auth_mode"`
	Tokens       *struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		IDToken      string `json:"id_token"`
		AccountID    string `json:"account_id"`
	} `json:"tokens"`
}

func codexOAuthSecretKey(providerID string) string {
	return codexOAuthSecretPrefix + strings.TrimSpace(providerID)
}

func (b *codexOAuthBundle) fillClaims() {
	if b == nil {
		return
	}
	accessClaims := transport.ParseCodexJWTClaims(b.AccessToken)
	idClaims := transport.ParseCodexJWTClaims(b.IDToken)
	if strings.TrimSpace(b.AccountID) == "" {
		if accessClaims.AccountID != "" {
			b.AccountID = accessClaims.AccountID
		} else if idClaims.AccountID != "" {
			b.AccountID = idClaims.AccountID
		}
	}
	if strings.TrimSpace(b.Email) == "" {
		if idClaims.Email != "" {
			b.Email = idClaims.Email
		} else if accessClaims.Email != "" {
			b.Email = accessClaims.Email
		}
	}
	if strings.TrimSpace(b.Name) == "" {
		if idClaims.Name != "" {
			b.Name = idClaims.Name
		} else if accessClaims.Name != "" {
			b.Name = accessClaims.Name
		}
	}
	if b.ExpiresAt.IsZero() && !accessClaims.ExpiresAt.IsZero() {
		b.ExpiresAt = accessClaims.ExpiresAt
	}
}

func (b codexOAuthBundle) hasTokens() bool {
	return strings.TrimSpace(b.AccessToken) != "" || strings.TrimSpace(b.RefreshToken) != ""
}

func decodeCodexBundle(raw string) (codexOAuthBundle, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return codexOAuthBundle{}, false
	}
	var bundle codexOAuthBundle
	if err := json.Unmarshal([]byte(raw), &bundle); err != nil {
		return codexOAuthBundle{}, false
	}
	bundle.fillClaims()
	if !bundle.hasTokens() {
		return codexOAuthBundle{}, false
	}
	return bundle, true
}

func defaultCodexAuthPath() string {
	if codexHome := strings.TrimSpace(os.Getenv("CODEX_HOME")); codexHome != "" {
		return filepath.Join(codexHome, "auth.json")
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".codex", "auth.json")
}

func readLocalCodexAuth(path string) (localCodexAuthFile, error) {
	if strings.TrimSpace(path) == "" {
		return localCodexAuthFile{}, errors.New("cannot locate ~/.codex/auth.json")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return localCodexAuthFile{}, err
	}
	var parsed localCodexAuthFile
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return localCodexAuthFile{}, errors.New("invalid ~/.codex/auth.json format")
	}
	return parsed, nil
}

func localCodexAuthHasCredentials(parsed localCodexAuthFile) bool {
	return parsed.Tokens != nil && (strings.TrimSpace(parsed.Tokens.AccessToken) != "" || strings.TrimSpace(parsed.Tokens.RefreshToken) != "")
}

// HasLocalCodexAuth reports whether the local Codex CLI auth file (~/.codex/auth.json)
// exists and contains usable credentials.
func HasLocalCodexAuth() bool {
	parsed, err := readLocalCodexAuth(defaultCodexAuthPath())
	if err != nil {
		return false
	}
	return localCodexAuthHasCredentials(parsed)
}

// HasLocalCodexAuth reports whether local Codex CLI credentials can be imported.
func (s *ProviderService) HasLocalCodexAuth() bool {
	path := s.codexAuthFilePath()
	parsed, err := readLocalCodexAuth(path)
	if err != nil {
		return false
	}
	return localCodexAuthHasCredentials(parsed)
}

func (s *ProviderService) codexAuthFilePath() string {
	if p := strings.TrimSpace(s.codexOAuthCfg.codexAuthPath); p != "" {
		return p
	}
	return defaultCodexAuthPath()
}

func (s *ProviderService) codexTokenURL() string {
	if u := strings.TrimSpace(s.codexOAuthCfg.tokenURL); u != "" {
		return u
	}
	return DefaultCodexOAuthTokenURL
}

func (s *ProviderService) codexNow() time.Time {
	if s.codexOAuthCfg.now != nil {
		return s.codexOAuthCfg.now().UTC()
	}
	return time.Now().UTC()
}

func (s *ProviderService) codexClientID(providerID string) string {
	if s.state != nil {
		if state, err := s.state.Load(); err == nil {
			for _, cfg := range ProviderConfigsFromState(state) {
				if cfg.ID == providerID {
					if cid := strings.TrimSpace(cfg.OAuthClientID); cid != "" {
						return cid
					}
					break
				}
			}
		}
	}
	return DefaultCodexOAuthClientID
}

func (s *ProviderService) codexRefreshLock(providerID string) *sync.Mutex {
	s.codexMu.Lock()
	defer s.codexMu.Unlock()
	if s.codexRefresh == nil {
		s.codexRefresh = make(map[string]*sync.Mutex)
	}
	mu := s.codexRefresh[providerID]
	if mu == nil {
		mu = &sync.Mutex{}
		s.codexRefresh[providerID] = mu
	}
	return mu
}

func (s *ProviderService) setCodexLastError(providerID, msg string) {
	s.codexMu.Lock()
	defer s.codexMu.Unlock()
	if s.codexLastErr == nil {
		s.codexLastErr = make(map[string]string)
	}
	if msg == "" {
		delete(s.codexLastErr, providerID)
	} else {
		s.codexLastErr[providerID] = msg
	}
}

func (s *ProviderService) refreshProjectionIfKnown(providerID, prevAccountLabel, newAccountLabel string) {
	if s.state == nil {
		return
	}
	_ = s.updateState(func(state *State) error {
		configs := ProviderConfigsFromState(*state)
		for i := range configs {
			if configs[i].ID == providerID {
				syncOAuthDisplayName(&configs[i], prevAccountLabel, newAccountLabel)
				return s.applyProviderConfigs(state, configs)
			}
		}
		return nil
	})
}

func (b codexOAuthBundle) accountLabel() string {
	if email := strings.TrimSpace(b.Email); email != "" {
		return email
	}
	if name := strings.TrimSpace(b.Name); name != "" {
		return name
	}
	return strings.TrimSpace(b.AccountID)
}

func (s *ProviderService) saveCodexBundle(providerID string, bundle codexOAuthBundle) error {
	if s.secrets == nil {
		return errors.New("secret store unavailable")
	}
	prevLabel := ""
	if existingRaw, err := s.secrets.Lookup(codexOAuthSecretKey(providerID)); err == nil {
		if existing, ok := decodeCodexBundle(existingRaw); ok {
			prevLabel = existing.accountLabel()
		}
	}
	bundle.fillClaims()
	raw, err := json.Marshal(bundle)
	if err != nil {
		return err
	}
	if err := s.secrets.Set(codexOAuthSecretKey(providerID), string(raw)); err != nil {
		return err
	}

	s.setCodexLastError(providerID, "")
	s.refreshProjectionIfKnown(providerID, prevLabel, bundle.accountLabel())
	return nil
}

// CodexOAuthStatus returns the current non-secret Codex OAuth status for providerID.
func (s *ProviderService) CodexOAuthStatus(providerID string) CodexOAuthStatus {
	id := strings.TrimSpace(providerID)
	status := CodexOAuthStatus{
		LocalAuthAvailable: s.HasLocalCodexAuth(),
	}
	if id == "" {
		return status
	}
	s.codexMu.Lock()
	if active := s.codexLogins[id]; active != nil {
		status.LoggingIn = true
		status.AuthURL = active.authURL
		status.UserCode = active.userCode
	}
	status.Error = s.codexLastErr[id]
	s.codexMu.Unlock()

	if s.secrets == nil {
		return status
	}
	raw, err := s.secrets.Lookup(codexOAuthSecretKey(id))
	if err != nil {
		if status.Error == "" {
			status.Error = "failed to read stored OAuth credentials"
		}
		return status
	}
	if bundle, ok := decodeCodexBundle(raw); ok {
		status.Connected = true
		status.Email = bundle.Email
		status.Name = bundle.Name
		status.AccountID = bundle.AccountID
		status.ExpiresAt = bundle.ExpiresAt
		status.Source = bundle.Source
		if status.Source == "" {
			status.Source = codexSourceOAuth
		}
		return status
	}

	return status
}

// ImportLocalCodexAuth imports credentials from ~/.codex/auth.json into the
// encrypted secrets store under providerID.
func (s *ProviderService) ImportLocalCodexAuth(providerID string) (CodexOAuthStatus, error) {
	id := strings.TrimSpace(providerID)
	if !validProviderID(id) {
		return CodexOAuthStatus{}, errors.New("provider id must be 1-64 characters of [A-Za-z0-9._-]")
	}
	if s.secrets == nil {
		return CodexOAuthStatus{}, errors.New("secret store unavailable")
	}
	s.accountMu.Lock()
	defer s.accountMu.Unlock()
	parsed, err := readLocalCodexAuth(s.codexAuthFilePath())
	if err != nil {
		msg := "无法读取本地 ~/.codex/auth.json"
		if os.IsNotExist(err) {
			msg = "未找到本地 ~/.codex/auth.json，请先使用 Codex CLI 登录或使用 Codex 设备码登录"
		}
		s.setCodexLastError(id, msg)
		st := s.CodexOAuthStatus(id)
		st.Error = msg
		return st, errors.New(msg)
	}
	if parsed.Tokens != nil && (strings.TrimSpace(parsed.Tokens.AccessToken) != "" || strings.TrimSpace(parsed.Tokens.RefreshToken) != "") {
		bundle := codexOAuthBundle{
			AccessToken:  strings.TrimSpace(parsed.Tokens.AccessToken),
			RefreshToken: strings.TrimSpace(parsed.Tokens.RefreshToken),
			IDToken:      strings.TrimSpace(parsed.Tokens.IDToken),
			AccountID:    strings.TrimSpace(parsed.Tokens.AccountID),
			Source:       codexSourceLocalCLI,
		}
		bundle.fillClaims()
		if err := s.saveCodexBundle(id, bundle); err != nil {
			s.setCodexLastError(id, err.Error())
			st := s.CodexOAuthStatus(id)
			st.Error = err.Error()
			return st, err
		}
		s.ensureOAuthProviderInState(id, AuthModeOAuthCodex)
		return s.CodexOAuthStatus(id), nil
	}
	noCredsMsg := "本地 auth.json 缺少 Codex 登录凭据，请使用 Codex 设备码登录"
	if parsed.OpenAIAPIKey != nil && strings.TrimSpace(*parsed.OpenAIAPIKey) != "" {
		noCredsMsg = "此 auth.json 仅含 API Key。请添加 API 供应商，或使用 Codex 设备码登录订阅账号"
	}
	s.setCodexLastError(id, noCredsMsg)
	st := s.CodexOAuthStatus(id)
	st.Error = noCredsMsg
	return st, errors.New(noCredsMsg)
}

// LogoutCodexOAuth clears stored Codex OAuth tokens (and cancels any active
// browser login) for providerID.
func (s *ProviderService) LogoutCodexOAuth(providerID string) error {
	id := strings.TrimSpace(providerID)
	if id == "" {
		return errors.New("provider id required")
	}
	s.CancelCodexOAuthLogin(id)
	s.setCodexLastError(id, "")
	if s.secrets == nil {
		return errors.New("secret store unavailable")
	}
	prevLabel := ""
	if existingRaw, err := s.secrets.Lookup(codexOAuthSecretKey(id)); err == nil {
		if existing, ok := decodeCodexBundle(existingRaw); ok {
			prevLabel = existing.accountLabel()
		}
	}
	if err := s.secrets.Delete(codexOAuthSecretKey(id)); err != nil {
		return err
	}
	if s.isCodexProviderInState(id) {
		if err := s.secrets.Delete(id); err != nil {
			return err
		}
	}
	s.refreshProjectionIfKnown(id, prevLabel, "")
	return nil
}

func (s *ProviderService) isCodexProviderInState(providerID string) bool {
	if s.state == nil {
		return false
	}
	state, err := s.state.Load()
	if err != nil {
		return false
	}
	for _, cfg := range ProviderConfigsFromState(state) {
		if cfg.ID == providerID {
			return cfg.IsCodexOAuth()
		}
	}
	return false
}

// CancelCodexOAuthLogin cancels an in-progress device login for providerID.
func (s *ProviderService) CancelCodexOAuthLogin(providerID string) {
	id := strings.TrimSpace(providerID)
	if id == "" {
		return
	}
	s.codexMu.Lock()
	active := s.codexLogins[id]
	s.codexMu.Unlock()
	if active != nil && active.cancel != nil {
		active.cancel()
	}
}

// StartCodexOAuthLogin waits for device authorization for one provider account.
func (s *ProviderService) StartCodexOAuthLogin(ctx context.Context, providerID string, onCode func(CodexOAuthStatus)) (CodexOAuthStatus, error) {
	id := strings.TrimSpace(providerID)
	if !validProviderID(id) {
		return CodexOAuthStatus{}, errors.New("无效的供应商标识")
	}
	if s.secrets == nil {
		return CodexOAuthStatus{}, errors.New("密钥库不可用")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	version := s.accountVersion(id)
	ctx, cancel := context.WithTimeout(ctx, codexOAuthLoginTimeout)
	defer cancel()
	active := &codexOAuthLoginState{cancel: cancel, done: make(chan struct{})}
	s.codexMu.Lock()
	if s.codexLogins == nil {
		s.codexLogins = make(map[string]*codexOAuthLoginState)
	}
	if s.codexLogins[id] != nil {
		s.codexMu.Unlock()
		return CodexOAuthStatus{}, errors.New("此账号正在等待设备授权")
	}
	s.codexLogins[id] = active
	delete(s.codexLastErr, id)
	s.codexMu.Unlock()
	defer func() {
		s.codexMu.Lock()
		delete(s.codexLogins, id)
		close(active.done)
		s.codexMu.Unlock()
	}()

	issuer := s.codexOAuthCfg.issuer
	if issuer == "" {
		issuer = defaultCodexIssuer
	}
	tokens, err := transport.LoginCodexDevice(ctx, s.client, issuer, s.codexClientID(id), func(uri, code string) {
		s.codexMu.Lock()
		active.authURL, active.userCode = uri, code
		s.codexMu.Unlock()
		if onCode != nil {
			onCode(CodexOAuthStatus{LoggingIn: true, AuthURL: uri, UserCode: code})
		}
	})
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		bundle := codexOAuthBundle{AccessToken: tokens.AccessToken, RefreshToken: tokens.RefreshToken, IDToken: tokens.IDToken, Source: codexSourceDevice}
		if tokens.ExpiresIn > 0 {
			bundle.ExpiresAt = s.codexNow().Add(time.Duration(tokens.ExpiresIn) * time.Second)
		}
		err = s.withAccountVersion(id, version, func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := s.saveCodexBundle(id, bundle); err != nil {
				return err
			}
			s.ensureOAuthProviderInState(id, AuthModeOAuthCodex)
			return nil
		})
	}
	if errors.Is(err, context.DeadlineExceeded) {
		err = errors.New("Codex 设备码已过期，请重新登录")
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		s.setCodexLastError(id, err.Error())
	}
	st := s.CodexOAuthStatus(id)
	st.LoggingIn, st.AuthURL, st.UserCode = false, "", ""
	return st, err
}

func (s *ProviderService) resolveCodexCredentials(ctx context.Context, cfg ProviderConfig) (string, string, error) {
	if s.secrets == nil {
		return "", "", nil
	}
	version := s.accountVersion(cfg.ID)
	mu := s.codexRefreshLock(cfg.ID)
	mu.Lock()
	defer mu.Unlock()

	raw, err := s.secrets.Lookup(codexOAuthSecretKey(cfg.ID))
	if err != nil {
		return "", "", err
	}
	bundle, ok := decodeCodexBundle(raw)
	if !ok {
		return "", "", errors.New("缺少 Codex 订阅账号凭据，请使用 Codex 设备码登录")
	}

	now := s.codexNow()
	needsRefresh := strings.TrimSpace(bundle.AccessToken) == "" ||
		(!bundle.ExpiresAt.IsZero() && !bundle.ExpiresAt.After(now.Add(codexOAuthRefreshSkew)))

	if needsRefresh {
		if strings.TrimSpace(bundle.RefreshToken) == "" {
			if strings.TrimSpace(bundle.AccessToken) != "" && (bundle.ExpiresAt.IsZero() || bundle.ExpiresAt.After(now)) {

				return bundle.AccessToken, bundle.AccountID, nil
			}
			return "", "", errors.New("Codex OAuth token expired; please sign in again")
		}
		clientID := strings.TrimSpace(cfg.OAuthClientID)
		if clientID == "" {
			clientID = DefaultCodexOAuthClientID
		}
		refreshCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		refreshed, err := transport.RefreshCodexOAuthToken(
			refreshCtx, s.client, s.codexTokenURL(), clientID, bundle.RefreshToken,
		)
		if err != nil {
			return "", "", fmt.Errorf("Codex OAuth token refresh failed: %w", err)
		}
		bundle.AccessToken = strings.TrimSpace(refreshed.AccessToken)
		if rt := strings.TrimSpace(refreshed.RefreshToken); rt != "" {
			bundle.RefreshToken = rt
		}
		if idt := strings.TrimSpace(refreshed.IDToken); idt != "" {
			bundle.IDToken = idt
		}
		if refreshed.ExpiresIn > 0 {
			bundle.ExpiresAt = now.Add(time.Duration(refreshed.ExpiresIn) * time.Second)
		} else {
			bundle.ExpiresAt = time.Time{}
		}
		prevAccountID, prevEmail, prevName := bundle.AccountID, bundle.Email, bundle.Name
		bundle.AccountID, bundle.Email, bundle.Name = "", "", ""
		bundle.fillClaims()
		if bundle.AccountID == "" {
			bundle.AccountID = prevAccountID
		}
		if bundle.Email == "" {
			bundle.Email = prevEmail
		}
		if bundle.Name == "" {
			bundle.Name = prevName
		}
		if err := s.withAccountVersion(cfg.ID, version, func() error { return s.saveCodexBundle(cfg.ID, bundle) }); err != nil {
			return "", "", err
		}
	}

	return bundle.AccessToken, bundle.AccountID, nil
}
