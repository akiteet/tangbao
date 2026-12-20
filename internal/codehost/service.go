package codehost

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"

	"tangbao/internal/approval"
	"tangbao/internal/codedb"
)

// Config configures a local codehost.Service instance.
type Config struct {
	DB              *codedb.DB
	Approvals       *approval.Service
	DataDir         string
	WorktreeBaseDir string
	LogDir          string
	HostID          string
}

// Service is the in-process implementation of Client backed by code.db,
// internal/approval, internal/git, and internal/codeverify.
type Service struct {
	db              *codedb.DB
	approvals       *approval.Service
	dataDir         string
	worktreeBaseDir string
	logDir          string
	hostID          string

	mu                 sync.Mutex
	activeRuns         map[string]context.CancelFunc
	idempTasks         map[string]string
	idempSessions      map[string]string
	idempRuns          map[string]string
	delegationPolicies map[string]DelegationPolicy
}

var (
	_ Client              = (*Service)(nil)
	_ TaskLifecycleClient = (*Service)(nil)
	_ TaskSummaryClient   = (*Service)(nil)
)

// NewService creates a new Service from cfg. When cfg.Approvals is non-nil, its
// durable PersistenceStore is automatically wired to cfg.DB.
func NewService(cfg Config) (*Service, error) {
	if cfg.DB == nil {
		return nil, errors.New("codehost: DB is required")
	}
	hostID := strings.TrimSpace(cfg.HostID)
	if hostID == "" {
		hostID = DefaultHostID
	}
	dataDir := strings.TrimSpace(cfg.DataDir)
	if dataDir == "" && cfg.DB.Path() != "" {
		dataDir = filepath.Dir(cfg.DB.Path())
	}
	worktreeDir := strings.TrimSpace(cfg.WorktreeBaseDir)
	if worktreeDir == "" && dataDir != "" {
		worktreeDir = filepath.Join(dataDir, "worktrees")
	}
	logDir := strings.TrimSpace(cfg.LogDir)
	if logDir == "" && dataDir != "" {
		logDir = filepath.Join(dataDir, "verify-logs")
	}

	if cfg.Approvals != nil {
		cfg.Approvals.SetStore(cfg.DB)
	}

	return &Service{
		db:              cfg.DB,
		approvals:       cfg.Approvals,
		dataDir:         dataDir,
		worktreeBaseDir: worktreeDir,
		logDir:          logDir,
		hostID:          hostID,
		activeRuns:      make(map[string]context.CancelFunc),
		idempTasks:      make(map[string]string),
		idempSessions:   make(map[string]string),
		idempRuns:       make(map[string]string),
	}, nil
}

// HostID returns this host's identifier (defaults to "local").
func (s *Service) HostID() string {
	return s.hostID
}

// --- Projects ---

func (s *Service) OpenProject(ctx context.Context, rootPath string) (codedb.Project, error) {
	cleaned := filepath.Clean(strings.TrimSpace(rootPath))
	if cleaned == "" || cleaned == "." {
		return codedb.Project{}, errors.New("codehost: project rootPath is required")
	}
	abs, err := filepath.Abs(cleaned)
	if err != nil {
		abs = cleaned
	}
	return s.db.UpsertProject(ctx, codedb.Project{
		RootPath: abs,
		Name:     filepath.Base(abs),
	})
}

func (s *Service) ListProjects(ctx context.Context) ([]codedb.Project, error) {
	return s.db.ListProjects(ctx)
}

func (s *Service) SaveVerifyCommands(ctx context.Context, projectID string, commands []string) error {
	return s.db.SaveProjectVerifyCommands(ctx, projectID, commands)
}

// UpdateProjectDisplay stores the sidebar monogram text and color for a project.
func (s *Service) UpdateProjectDisplay(ctx context.Context, projectID, badgeText, badgeColor string) error {
	return s.db.UpdateProjectDisplay(ctx, projectID, badgeText, badgeColor)
}

// --- Migration ---

func (s *Service) MigrateLegacyTasks(ctx context.Context, rawTasksJSON string, legacyProjects []codedb.LegacyProject) (codedb.MigrationReport, error) {
	return s.db.MigrateLegacyNativeTasks(ctx, rawTasksJSON, legacyProjects)
}
