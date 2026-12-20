package nativeui

import (
	"context"
	"sync"

	"tangbao/internal/acphost"
	"tangbao/internal/adeview"
	"tangbao/internal/approval"
	"tangbao/internal/codedb"
	"tangbao/internal/codehost"
	"tangbao/internal/events"
	"tangbao/internal/files"
	"tangbao/internal/git"
	"tangbao/internal/indexdb"
	"tangbao/internal/memory"
	"tangbao/internal/platform"
	"tangbao/internal/provider"
	"tangbao/internal/resources"
	"tangbao/internal/storage"
	"tangbao/internal/tangma"
)

type ProjectInfo struct {
	Path       string
	Name       string
	BadgeText  string
	BadgeColor string
}

type AppUpdateResult struct {
	Available           bool
	Version             string
	Notes               string
	Disabled            bool
	Unconfigured        bool
	Install             func(ctx context.Context) error
	InstallWithProgress func(ctx context.Context, onProgress func(downloaded, total int64)) error
}

// Deps is the in-process interface between the native views and the host.
// The host owns runtime and storage shutdown; views own their subscriptions.
type Deps struct {
	Dir       string
	StateDir  string
	LogDir    string
	Version   string
	DB        *indexdb.DB
	Memory    *memory.Engine
	Approval  *approval.Service
	Tangma    *tangma.Service
	ACP       *acphost.Service
	CodeHost  codehost.Client
	ADEView   *adeview.Service
	Providers *provider.ProviderService
	Git       *git.Service
	Files     files.Service
	Events    *EventBus

	// ADE live card & direct human-control callbacks (never proxied through Bot LLM).
	ListADECards       func(ctx context.Context, includeArchived bool) ([]adeview.ADECardSnapshot, error)
	GetADECard         func(ctx context.Context, taskID, sessionID string) (adeview.ADECardSnapshot, error)
	ResolveADEApproval func(ctx context.Context, approvalID, decision, actor string) (codehost.ResolveApprovalResult, error)
	CancelADETurn      func(sessionID string) error
	SendADEPrompt      func(ctx context.Context, taskID, sessionID, text string) error
	RunADEVerify       func(ctx context.Context, taskID, command string) (codedb.VerificationRun, error)
	AppendADEAction    func(targetID string, isGroup bool, rec events.ADEActionRecord) error

	// TangmaTurnDeps binds context configuration and prompt updates to the
	// tab. Use it for Send/SendMessage after Start and Register.
	TangmaTurnDeps func(tabID string) tangma.Deps
	LoadSettings   func() (map[string]any, error)
	SaveSetting    func(key string, value any) error
	Projects       func() ([]ProjectInfo, error)
	OpenProject    func(path string) (ProjectInfo, error)
	PickProjectDir func() (string, error)
	RemoveProject  func(path string) error
	SecretsStatus  func() (platform.SecretStatus, error)
	GetSecret      func(id string) (string, error)
	SetSecret      func(id, key string) error
	DeleteSecret   func(id string) error
	ShowInFolder   func(string) error
	OpenPath       func(string) error
	OpenURL        func(string) error
	PickFiles      func() ([]string, error)
	PickSavePath   func(defaultName string) (string, error)
	// Persona files are at CompanionDir()/slug/persona.md; global instructions
	// for Companion are at Dir/USER.md.
	CompanionDir         func() string
	Skills           *resources.Service
	PickSkillArchive func() (string, error)
	PickSkillDir     func() (string, error)
	DownloadBytes    func(ctx context.Context, rawURL string) ([]byte, error)
	RebuildIndex     func(ctx context.Context) error
	StorageStatus    func() (storage.StorageInfo, error)
	PickStorageDir   func() (string, error)
	MigrateDataDir   func(context.Context, string) error
	ResetDataDir     func(context.Context) error
	CheckAppUpdate   func(context.Context) (*AppUpdateResult, error)
	RelaunchApp      func() error
}

// EventBus fans runtime events into the shell's dispatcher. It does not order
// different publishers or move callbacks onto the UI thread.
type EventBus struct {
	mu   sync.RWMutex
	sink func(events.Event)
}

// SetSink replaces the dispatcher; nil detaches it. A callback already
// captured by Emit may still finish after SetSink returns.
func (b *EventBus) SetSink(sink func(events.Event)) {
	b.mu.Lock()
	b.sink = sink
	b.mu.Unlock()
}

func (b *EventBus) Emit(event events.Event) {
	b.mu.RLock()
	sink := b.sink
	b.mu.RUnlock()
	if sink != nil {
		sink(event)
	}
}
