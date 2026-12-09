package acphost

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"tangbao/internal/approval"
	"tangbao/internal/events"
	"tangbao/internal/provider"
	"tangbao/internal/tools"
)

type ProviderModel = provider.ProviderModel
type Usage = provider.Usage

type EngineInfo struct {
	ID          string            `json:"id"`
	Label       string            `json:"label"`
	Command     string            `json:"command,omitempty"`
	Args        []string          `json:"args,omitempty"`
	LaunchArgs  []string          `json:"launchArgs,omitempty"`
	DefaultPath string            `json:"defaultPath,omitempty"`
	DefaultArgs []string          `json:"defaultArgs,omitempty"`
	HasOverride bool              `json:"hasOverride,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	Icon        string            `json:"icon,omitempty"`
	Custom      bool              `json:"custom,omitempty"`
	Enabled     bool              `json:"enabled"`
	Available   bool              `json:"available"`
	Kind        string            `json:"kind,omitempty"`
	Path        string            `json:"path,omitempty"`
	Running     bool              `json:"running"`
	Version     string            `json:"version,omitempty"`
	InstallHint string            `json:"installHint,omitempty"`
	CanInstall  bool              `json:"canInstall,omitempty"`

	SupportsACP             bool     `json:"supportsAcp,omitempty"`
	ACPCommand              string   `json:"acpCommand,omitempty"`
	ACPArgs                 []string `json:"acpArgs,omitempty"`
	SupportsTUI             bool     `json:"supportsTui,omitempty"`
	TUICommand              string   `json:"tuiCommand,omitempty"`
	TUIArgs                 []string `json:"tuiArgs,omitempty"`
	DefaultTUICommand       string   `json:"defaultTuiCommand,omitempty"`
	DefaultTUIArgs          []string `json:"defaultTuiArgs,omitempty"`
	ChatUIUnsupportedReason string   `json:"chatUiUnsupportedReason,omitempty"`
}

// SupportsChatUI reports whether the engine can host an interactive ACP Chat UI tab.
func (e EngineInfo) SupportsChatUI() bool {
	return e.Available && e.Kind == "acp" && strings.TrimSpace(e.ChatUIUnsupportedReason) == ""
}

// SupportsTerminalCLI reports whether the engine can be launched in an embedded CLI terminal tab.
func (e EngineInfo) SupportsTerminalCLI() bool {
	return e.Available && (e.SupportsTUI || e.Kind == "interactive")
}

// ChatUIBlockedReason explains why Chat UI is unavailable for this engine, or returns "".
func (e EngineInfo) ChatUIBlockedReason() string {
	if reason := strings.TrimSpace(e.ChatUIUnsupportedReason); reason != "" {
		return reason
	}
	if !e.Available {
		return "该引擎未安装或不可用"
	}
	if e.Kind != "acp" {
		label := strings.TrimSpace(e.Label)
		if label == "" {
			label = e.ID
		}
		return fmt.Sprintf("%s 仅支持终端 CLI，暂不支持 Chat UI", label)
	}
	return ""
}

// EngineProvider contains host-only provider configuration, including its key.
type EngineProvider struct {
	ID        string
	Kind      string
	BaseURL   string
	Model     string
	Models    []ProviderModel
	APIKey    string
	AccountID string
}

// EngineProviderFunc resolves provider configuration without exposing keys to the UI.
type EngineProviderFunc func(id string) (EngineProvider, error)

type DetectedAgent struct {
	ID, Label, Kind, Path, Command string
	Version, InstallHint           string
	Available                      bool

	Args                    []string
	LaunchArgs              []string
	SupportsACP             bool
	ACPCommand              string
	ACPArgs                 []string
	SupportsTUI             bool
	TUIPath                 string
	TUICommand              string
	TUIArgs                 []string
	TUILaunchArgs           []string
	ChatUIUnsupportedReason string
}

type ACPConfigOption = events.ACPConfigOption
type ACPModel = events.ACPModel
type ACPModels = events.ACPModels
type ACPMode = events.ACPMode
type ACPModes = events.ACPModes

// ACPMetadata is the latest agent-supplied model and command state.
type ACPMetadata struct {
	Models            *ACPModels      `json:"models"`
	Modes             *ACPModes       `json:"modes"`
	AvailableCommands json.RawMessage `json:"availableCommands"`
}

// ShutdownResource describes cleanup that remained incomplete or in progress at Close.
type ShutdownResource struct {
	Kind   string
	ID     string
	Owner  string
	Reason string
}

type PermissionRequester interface {
	PermissionTimeout() time.Duration
	RequestPermission(context.Context, map[string]string, func(string)) (string, error)
}

// DynamicPermissionRequester is an optional extension of PermissionRequester
// that preserves ordered, multi-option ACP permission choices and supports
// resolution by exact option ID. *approval.Service implements this interface.
type DynamicPermissionRequester interface {
	PermissionRequester
	RequestPermissionOptions(context.Context, []approval.PermissionOption, func(string)) (string, error)
}

// MetadataPermissionRequester is an optional extension of PermissionRequester
// that persists full task/session/tool metadata alongside the pending approval
// record in codedb. *approval.Service implements this interface.
type MetadataPermissionRequester interface {
	PermissionRequester
	WaitWithTimeout(context.Context, approval.RequestOptions, time.Duration) (string, string, error)
}

type UpdateNormalizer interface {
	Normalize(string, json.RawMessage) (events.Event, bool)
}

// Deps supplies the minimal host adapters required by the ACP runtime.
type Deps struct {
	ResolveProjectPath func(string) (string, error)
	IdleMinutes        func() int
	RestoreChoice      func() (string, string, string, error)
	PersistChoice      func(engineID, providerID, model string) error
	Provider           EngineProviderFunc
	HTTPTransport      func() http.RoundTripper
	ProxyEnv           func() []string
	Permission         func() PermissionRequester
	Discover           func(map[string]DetectedAgent) []DetectedAgent
	NewNormalizer      func() UpdateNormalizer
	FallbackSink       func() func(events.Event) error
	DataDir            string
}

type FileSnapshot = tools.FileSnapshot

// SessionStartOptions configures optional task/role metadata, read-only enforcement,
// an optional external session ID to resume via session/load, and whether to replay
// historical session/load notifications into the event stream / TaskSnapshot.
type SessionStartOptions struct {
	HistoryPrefix   string `json:"historyPrefix,omitempty"`
	TaskID          string `json:"taskID,omitempty"`
	Role            string `json:"role,omitempty"`
	ReadOnly        bool   `json:"readOnly,omitempty"`
	ResumeSessionID string `json:"resumeSessionId,omitempty"`
	ReplayHistory   bool   `json:"replayHistory,omitempty"`
}
