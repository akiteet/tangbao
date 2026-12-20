package transport

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// CodexJWTClaims holds non-secret identity metadata extracted from an OpenAI
// Codex OAuth access_token or id_token JWT payload.
type CodexJWTClaims struct {
	AccountID string
	Email     string
	Name      string
	PlanType  string
	ExpiresAt time.Time
}

// CodexOAuthTokenResponse is the OAuth 2.0 token endpoint JSON response.
type CodexOAuthTokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	Scope        string `json:"scope"`
}

type codexTurnStateEntry struct {
	key   [32]byte
	value string
}

// codexTurnStateStore keeps the latest opaque x-codex-turn-state routing token
// returned by the Codex Responses backend per (accountScope, sessionID) in a
// bounded LRU cache so hot sessions stay pinned to the warm KV-cache worker.
var codexTurnStateStore = struct {
	mu      sync.Mutex
	entries map[[32]byte]*list.Element
	lru     *list.List // front = MRU, back = LRU
}{
	entries: make(map[[32]byte]*list.Element),
	lru:     list.New(),
}

const maxCodexTurnStateEntries = 256

func codexTurnStateKey(scope, sessionID string) ([32]byte, bool) {
	scope = strings.TrimSpace(scope)
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return [32]byte{}, false
	}
	return sha256.Sum256([]byte(scope + "\x00" + sessionID)), true
}

// RememberCodexTurnState caches the opaque x-codex-turn-state token returned by
// the Codex backend for the given account scope and session ID, promoting it to MRU.
func RememberCodexTurnState(scope, sessionID, turnState string) {
	turnState = strings.TrimSpace(turnState)
	if turnState == "" {
		return
	}
	key, ok := codexTurnStateKey(scope, sessionID)
	if !ok {
		return
	}
	codexTurnStateStore.mu.Lock()
	defer codexTurnStateStore.mu.Unlock()
	if codexTurnStateStore.lru == nil {
		codexTurnStateStore.lru = list.New()
	}
	if el, exists := codexTurnStateStore.entries[key]; exists {
		el.Value.(*codexTurnStateEntry).value = turnState
		codexTurnStateStore.lru.MoveToFront(el)
		return
	}
	for codexTurnStateStore.lru.Len() >= maxCodexTurnStateEntries {
		back := codexTurnStateStore.lru.Back()
		if back == nil {
			break
		}
		evict := back.Value.(*codexTurnStateEntry)
		delete(codexTurnStateStore.entries, evict.key)
		codexTurnStateStore.lru.Remove(back)
	}
	el := codexTurnStateStore.lru.PushFront(&codexTurnStateEntry{key: key, value: turnState})
	codexTurnStateStore.entries[key] = el
}

// LookupCodexTurnState returns the last remembered x-codex-turn-state token for
// the given account scope and session ID (promoting it to MRU), or "" if none is cached.
func LookupCodexTurnState(scope, sessionID string) string {
	key, ok := codexTurnStateKey(scope, sessionID)
	if !ok {
		return ""
	}
	codexTurnStateStore.mu.Lock()
	defer codexTurnStateStore.mu.Unlock()
	el, exists := codexTurnStateStore.entries[key]
	if !exists {
		return ""
	}
	if codexTurnStateStore.lru != nil {
		codexTurnStateStore.lru.MoveToFront(el)
	}
	return el.Value.(*codexTurnStateEntry).value
}

// ClearCodexTurnState forgets any cached x-codex-turn-state token for the given
// account scope and session ID.
func ClearCodexTurnState(scope, sessionID string) {
	key, ok := codexTurnStateKey(scope, sessionID)
	if !ok {
		return
	}
	codexTurnStateStore.mu.Lock()
	defer codexTurnStateStore.mu.Unlock()
	el, exists := codexTurnStateStore.entries[key]
	if !exists {
		return
	}
	delete(codexTurnStateStore.entries, key)
	if codexTurnStateStore.lru != nil {
		codexTurnStateStore.lru.Remove(el)
	}
}

// ParseCodexJWTClaims decodes the payload segment of a JWT without verifying
// its signature (used only for display metadata, expiry checks, and
// ChatGPT-Account-ID header extraction).
func ParseCodexJWTClaims(token string) CodexJWTClaims {
	token = strings.TrimSpace(token)
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return CodexJWTClaims{}
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		// Fall back to standard padded URL encoding if present.
		payloadBytes, err = base64.URLEncoding.DecodeString(parts[1])
		if err != nil {
			return CodexJWTClaims{}
		}
	}
	var raw map[string]any
	if err := json.Unmarshal(payloadBytes, &raw); err != nil {
		return CodexJWTClaims{}
	}
	var claims CodexJWTClaims
	authObj, _ := raw["https://api.openai.com/auth"].(map[string]any)
	profileObj, _ := raw["https://api.openai.com/profile"].(map[string]any)
	firstString := func(candidates ...any) string {
		for _, c := range candidates {
			if s, ok := c.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					return trimmed
				}
			}
		}
		return ""
	}
	mapField := func(m map[string]any, key string) any {
		if m == nil {
			return nil
		}
		return m[key]
	}
	claims.AccountID = firstString(
		mapField(authObj, "chatgpt_account_id"),
		raw["chatgpt_account_id"],
	)
	claims.PlanType = firstString(
		mapField(authObj, "chatgpt_plan_type"),
		raw["chatgpt_plan_type"],
	)
	claims.Email = firstString(
		raw["email"],
		mapField(profileObj, "email"),
		mapField(authObj, "email"),
	)
	claims.Name = firstString(
		raw["name"],
		mapField(profileObj, "name"),
		raw["preferred_username"],
		mapField(profileObj, "preferred_username"),
		raw["nickname"],
		mapField(profileObj, "nickname"),
	)
	if exp, ok := raw["exp"].(float64); ok && exp > 0 {
		claims.ExpiresAt = time.Unix(int64(exp), 0).UTC()
	}
	return claims
}

// ExtractCodexAccountID returns the chatgpt_account_id claim from a JWT if present.
func ExtractCodexAccountID(token string) string {
	return ParseCodexJWTClaims(token).AccountID
}

func resolveCodexAccountID(explicit, accessToken string) string {
	if id := strings.TrimSpace(explicit); id != "" {
		return id
	}
	return ExtractCodexAccountID(accessToken)
}

// LoginCodexDevice implements the device authorization used by Codex CLI.
// Only the verification page and one-time user code are sent to the UI.
func LoginCodexDevice(ctx context.Context, client *http.Client, issuer, clientID string, challenge func(string, string)) (CodexOAuthTokenResponse, error) {
	var empty CodexOAuthTokenResponse
	httpClient, err := (Config{Client: client}).client()
	if err != nil {
		return empty, err
	}
	post := func(path string, payload map[string]string, result any) (int, error) {
		body, err := json.Marshal(payload)
		if err != nil {
			return 0, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, issuer+"/api/accounts/deviceauth/"+path, bytes.NewReader(body))
		if err != nil {
			return 0, errors.New("Codex 设备认证地址无效")
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "codex_cli_rs/"+DefaultCodexClientVersion)
		resp, err := httpClient.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			return 0, errors.New("无法连接 Codex 设备认证服务")
		}
		defer resp.Body.Close()
		if resp.StatusCode/100 == 2 {
			if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(result); err != nil {
				return resp.StatusCode, errors.New("Codex 设备认证返回无效数据")
			}
		}
		return resp.StatusCode, nil
	}

	var device struct {
		ID         string      `json:"device_auth_id"`
		Code       string      `json:"user_code"`
		LegacyCode string      `json:"usercode"`
		Interval   json.Number `json:"interval"`
	}
	status, err := post("usercode", map[string]string{"client_id": clientID}, &device)
	if err != nil {
		return empty, err
	}
	if status/100 != 2 {
		return empty, fmt.Errorf("Codex 设备码申请失败（HTTP %d）", status)
	}
	if device.Code == "" {
		device.Code = device.LegacyCode
	}
	if device.ID == "" || device.Code == "" {
		return empty, errors.New("Codex 设备认证缺少设备码")
	}
	interval, err := device.Interval.Int64()
	if err != nil || interval < 1 {
		interval = 5
	}
	if interval > 900 {
		interval = 900
	}
	if challenge != nil {
		challenge(issuer+"/codex/device", device.Code)
	}
	for {
		var grant struct {
			Code     string `json:"authorization_code"`
			Verifier string `json:"code_verifier"`
		}
		status, err = post("token", map[string]string{"device_auth_id": device.ID, "user_code": device.Code}, &grant)
		if err != nil {
			return empty, err
		}
		if status/100 == 2 {
			if grant.Code == "" || grant.Verifier == "" {
				return empty, errors.New("Codex 认证服务未返回完整授权")
			}
			return ExchangeCodexOAuthCode(ctx, client, issuer+"/oauth/token", clientID, grant.Code, grant.Verifier, issuer+"/deviceauth/callback")
		}
		if status != http.StatusForbidden && status != http.StatusNotFound {
			return empty, fmt.Errorf("Codex 设备认证失败（HTTP %d）", status)
		}
		timer := time.NewTimer(time.Duration(interval) * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return empty, ctx.Err()
		case <-timer.C:
		}
	}
}

// ExchangeCodexOAuthCode exchanges an OAuth authorization code + PKCE verifier
// for Codex OAuth tokens at tokenURL.
func ExchangeCodexOAuthCode(ctx context.Context, client *http.Client, tokenURL, clientID, code, codeVerifier, redirectURI string) (CodexOAuthTokenResponse, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {strings.TrimSpace(clientID)},
		"code":          {strings.TrimSpace(code)},
		"code_verifier": {strings.TrimSpace(codeVerifier)},
		"redirect_uri":  {strings.TrimSpace(redirectURI)},
	}
	return postCodexOAuthToken(ctx, client, tokenURL, form, code, codeVerifier)
}

// RefreshCodexOAuthToken exchanges a refresh_token for a fresh access_token.
func RefreshCodexOAuthToken(ctx context.Context, client *http.Client, tokenURL, clientID, refreshToken string) (CodexOAuthTokenResponse, error) {
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {strings.TrimSpace(clientID)},
		"refresh_token": {strings.TrimSpace(refreshToken)},
	}
	return postCodexOAuthToken(ctx, client, tokenURL, form, refreshToken)
}

func postCodexOAuthToken(ctx context.Context, client *http.Client, tokenURL string, form url.Values, secrets ...string) (CodexOAuthTokenResponse, error) {
	if client == nil || client.Transport == nil {
		return CodexOAuthTokenResponse{}, errors.New("oauth transport required")
	}
	tokenURL = strings.TrimSpace(tokenURL)
	if tokenURL == "" {
		return CodexOAuthTokenResponse{}, errors.New("oauth token URL required")
	}
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return CodexOAuthTokenResponse{}, errors.New("invalid oauth token request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := c.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return CodexOAuthTokenResponse{}, ctx.Err()
		}
		return CodexOAuthTokenResponse{}, errors.New("oauth token endpoint connection failed")
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return CodexOAuthTokenResponse{}, errors.New("oauth token response unreadable")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := sanitizeOAuthError(body, secrets...)
		if msg != "" {
			return CodexOAuthTokenResponse{}, fmt.Errorf("oauth token HTTP %d: %s", resp.StatusCode, msg)
		}
		return CodexOAuthTokenResponse{}, fmt.Errorf("oauth token HTTP %d", resp.StatusCode)
	}
	var out CodexOAuthTokenResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return CodexOAuthTokenResponse{}, errors.New("oauth token response invalid JSON")
	}
	if strings.TrimSpace(out.AccessToken) == "" {
		return CodexOAuthTokenResponse{}, errors.New("oauth token response missing access_token")
	}
	return out, nil
}

func sanitizeOAuthError(body []byte, secrets ...string) string {
	var parsed struct {
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	summary := ""
	if json.Unmarshal(body, &parsed) == nil && (parsed.Error != "" || parsed.ErrorDescription != "") {
		if parsed.ErrorDescription != "" && parsed.Error != "" {
			summary = parsed.Error + ": " + parsed.ErrorDescription
		} else if parsed.ErrorDescription != "" {
			summary = parsed.ErrorDescription
		} else {
			summary = parsed.Error
		}
	} else {
		summary = strings.TrimSpace(string(body))
	}
	if len(summary) > 256 {
		summary = summary[:256]
	}
	for _, s := range secrets {
		if s = strings.TrimSpace(s); s != "" {
			summary = strings.ReplaceAll(summary, s, "[redacted]")
		}
	}
	summary = sensitiveProviderField.ReplaceAllString(summary, `${1}[redacted]${2}`)
	summary = sensitiveBearer.ReplaceAllString(summary, "Bearer [redacted]")
	return summary
}
