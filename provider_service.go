package main
import ("context"; "errors"; "net/http"; "tangbao/internal/platform"; "tangbao/internal/provider")
const (
 ProviderKindChatCompletions = provider.ProviderKindChatCompletions
 ProviderKindResponses = provider.ProviderKindResponses
 ProviderKindMessages = provider.ProviderKindMessages
 ProviderKindCodexOAuth = provider.ProviderKindCodexOAuth
 ProviderKindCustom = provider.ProviderKindCustom
 AuthModeAPIKey = provider.AuthModeAPIKey
 AuthModeOAuthCodex = provider.AuthModeOAuthCodex
 DefaultCodexProviderID = provider.DefaultCodexProviderID
 DefaultCodexBaseURL = provider.DefaultCodexBaseURL
 maxProviderModels = provider.MaxProviderModels
)
type ProviderModel = provider.ProviderModel
type ProviderConfig = provider.ProviderConfig
type ProviderInfo = provider.ProviderInfo
type ProviderTestResult = provider.ProviderTestResult
type CodexOAuthStatus = provider.CodexOAuthStatus
type providerStateStore struct { state *StateService }
func (s providerStateStore) Load() (provider.State, error) {
 state, err := s.state.Load()
 return provider.State{Settings: state.Settings, Providers: state.Providers}, err
}
func (s providerStateStore) Update(fn func(*provider.State) error) error {
 const attempts = 8
 var err error
 for range attempts {
  var state State
  state, err = s.state.Load()
  if err != nil { return err }
  view := provider.State{Settings: state.Settings, Providers: state.Providers}
  if err = fn(&view); err != nil { return err }
  state.Settings, state.Providers = view.Settings, view.Providers
  _, err = s.state.Save(state)
  if err == nil || !errors.Is(err, ErrRevisionConflict) { return err }
 }
 return err
}
type providerSecretStore struct { secrets *SecretsService }
func (s providerSecretStore) Lookup(id string) (string, error) { return s.secrets.lookup(id) }
func (s providerSecretStore) LookupAll() (map[string]string, error) { return s.secrets.lookupAll() }
func (s providerSecretStore) Set(id, key string) error { return s.secrets.Set(id, key) }
func (s providerSecretStore) Delete(id string) error { return s.secrets.Delete(id) }
type ProviderService struct { svc *provider.ProviderService }
func NewProviderService(state *StateService, secrets *SecretsService) *ProviderService {
 var store provider.SecretStore
 if secrets != nil { store = providerSecretStore{secrets} }
 return &ProviderService{svc: provider.NewProviderService(providerStateStore{state}, store, &http.Client{Transport: platform.ProviderTransport()})}
}
func (s *ProviderService) List() ([]ProviderInfo, error) { return s.svc.List() }
func (s *ProviderService) Upsert(cfg ProviderConfig) (ProviderInfo, error) { return s.svc.Upsert(cfg) }
func (s *ProviderService) Remove(id string) (bool, error) { return s.svc.Remove(id) }
func (s *ProviderService) SetKey(id, key string) error { return s.svc.SetKey(id, key) }
func (s *ProviderService) DiscoverModels(id string) ([]string, error) { return s.svc.DiscoverModels(id) }
func (s *ProviderService) DiscoverModelSpecs(id string) ([]ProviderModel, error) { return s.svc.DiscoverModelSpecs(id) }
func (s *ProviderService) RefreshOAuthModels(id string) (ProviderInfo, error) { return s.svc.RefreshOAuthModels(id) }
func (s *ProviderService) Test(id string) (ProviderTestResult, error) { return s.svc.Test(id) }
func (s *ProviderService) HasLocalCodexAuth() bool { return s.svc.HasLocalCodexAuth() }
func (s *ProviderService) StartCodexOAuthLogin(ctx context.Context, providerID string) (CodexOAuthStatus, error) { return s.svc.StartCodexOAuthLogin(ctx, providerID, nil) }
func (s *ProviderService) CancelCodexOAuthLogin(providerID string) { s.svc.CancelCodexOAuthLogin(providerID) }
func (s *ProviderService) ImportLocalCodexAuth(providerID string) (CodexOAuthStatus, error) { return s.svc.ImportLocalCodexAuth(providerID) }
func (s *ProviderService) CodexOAuthStatus(providerID string) CodexOAuthStatus { return s.svc.CodexOAuthStatus(providerID) }
func (s *ProviderService) LogoutCodexOAuth(providerID string) error { return s.svc.LogoutCodexOAuth(providerID) }
func (s *ProviderService) engineConfig(id string) (ProviderConfig, string, error) { return s.svc.EngineConfig(id) }
func (s *ProviderService) Resolve(id string) (string, string, string, string, error) { return s.svc.Resolve(id) }
type providerBridge struct { svc *ProviderService }
func (b *providerBridge) List() ([]ProviderInfo, error) { return b.svc.List() }
func (b *providerBridge) Upsert(cfg ProviderConfig) (ProviderInfo, error) { return b.svc.Upsert(cfg) }
func (b *providerBridge) Remove(id string) (bool, error) { return b.svc.Remove(id) }
func (b *providerBridge) SetKey(id, key string) error { return b.svc.SetKey(id, key) }
func (b *providerBridge) DiscoverModels(id string) ([]string, error) { return b.svc.DiscoverModels(id) }
func (b *providerBridge) Test(id string) (ProviderTestResult, error) { return b.svc.Test(id) }
func providerConfigsFromState(state State) []ProviderConfig { return provider.ProviderConfigsFromState(provider.State{Settings: state.Settings, Providers: state.Providers}) }
func providerKeyEnv(id string) string { return provider.ProviderKeyEnv(id) }
