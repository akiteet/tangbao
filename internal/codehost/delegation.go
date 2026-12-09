package codehost

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"

	"tangbao/internal/codedb"
	"tangbao/internal/git"
	"tangbao/internal/winproc"
)

var (
	ErrDelegationDisabled        = errors.New("codehost: delegation is disabled for this task")
	ErrNestedDelegationForbidden = errors.New("codehost: nested delegation beyond single level is forbidden")
	ErrEngineNotAllowed          = errors.New("codehost: engine is not allowed by delegation policy")
	ErrConcurrencyLimitReached   = errors.New("codehost: active sub-task concurrency limit reached")
	ErrParentWorkspaceDirty      = errors.New("codehost: parent workspace has uncommitted changes")
	ErrIntegrationConflict       = errors.New("codehost: patch conflicts with parent workspace")
)

const DefaultDelegationMaxConcurrency = 2

// DelegationPolicy controls opt-in single-level sub-task delegation for a parent task.
type DelegationPolicy struct {
	Enabled           bool     `json:"enabled"`
	AllowedEngines    []string `json:"allowedEngines,omitempty"`
	MaxConcurrency    int      `json:"maxConcurrency"`
	PermissionCeiling string   `json:"permissionCeiling,omitempty"`
}

// CreateSubTaskReq creates an isolated managed-worktree child task under parentTaskID.
type CreateSubTaskReq struct {
	HostID         string `json:"hostId,omitempty"`
	IdempotencyKey string `json:"idempotencyKey,omitempty"`
	Title          string `json:"title"`
	Goal           string `json:"goal,omitempty"`
	EngineID       string `json:"engineId"`
	ProviderID     string `json:"providerId,omitempty"`
	Model          string `json:"model,omitempty"`
	BranchName     string `json:"branchName,omitempty"`
	BaseCommit     string `json:"baseCommit,omitempty"`
}

// IntegrationPreview summarizes the parent state and sub-task changes prior to integration.
type IntegrationPreview struct {
	ParentTaskID string   `json:"parentTaskId"`
	SubTaskID    string   `json:"subTaskId"`
	ParentHead   string   `json:"parentHead"`
	ParentDirty  bool     `json:"parentDirty"`
	SubBase      string   `json:"subBase"`
	ChangedFiles []string `json:"changedFiles"`
	DiffPatch    string   `json:"diffPatch"`
	CanFastApply bool     `json:"canFastApply"`
}

// IntegrateReq applies all or a selected subset of files from a sub-task back
// into its parent task's workspace.
type IntegrateReq struct {
	ParentTaskID     string   `json:"parentTaskId"`
	SubTaskID        string   `json:"subTaskId"`
	SelectedFiles    []string `json:"selectedFiles,omitempty"`
	AllowDirtyParent bool     `json:"allowDirtyParent,omitempty"`
}

// IntegrationResult reports whether integration succeeded or conflicted.
// On conflict, BOTH parent and sub-task workspaces remain completely untouched.
type IntegrationResult struct {
	Applied       bool     `json:"applied"`
	AppliedFiles  []string `json:"appliedFiles,omitempty"`
	ConflictFiles []string `json:"conflictFiles,omitempty"`
	Message       string   `json:"message,omitempty"`
}

// SetDelegationPolicy configures the opt-in delegation policy for parentTaskID.
func (s *Service) SetDelegationPolicy(parentTaskID string, policy DelegationPolicy) {
	if policy.MaxConcurrency <= 0 {
		policy.MaxConcurrency = DefaultDelegationMaxConcurrency
	}
	s.mu.Lock()
	if s.delegationPolicies == nil {
		s.delegationPolicies = make(map[string]DelegationPolicy)
	}
	s.delegationPolicies[strings.TrimSpace(parentTaskID)] = policy
	s.mu.Unlock()
}

// GetDelegationPolicy returns the delegation policy for parentTaskID (default disabled).
func (s *Service) GetDelegationPolicy(parentTaskID string) DelegationPolicy {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.delegationPolicies == nil {
		return DelegationPolicy{Enabled: false, MaxConcurrency: DefaultDelegationMaxConcurrency}
	}
	p, ok := s.delegationPolicies[strings.TrimSpace(parentTaskID)]
	if !ok {
		return DelegationPolicy{Enabled: false, MaxConcurrency: DefaultDelegationMaxConcurrency}
	}
	if p.MaxConcurrency <= 0 {
		p.MaxConcurrency = DefaultDelegationMaxConcurrency
	}
	return p
}

// CreateSubTask creates a single-level delegated child task in an isolated
// managed_worktree branched from the confirmed parent commit.
func (s *Service) CreateSubTask(ctx context.Context, parentTaskID string, req CreateSubTaskReq) (TaskDetail, error) {
	parent, err := s.GetTask(ctx, parentTaskID)
	if err != nil {
		return TaskDetail{}, err
	}

	// Enforce single-level nesting only: a child task may never spawn grandchildren.
	if strings.TrimSpace(parent.Task.ParentTaskID) != "" {
		return TaskDetail{}, ErrNestedDelegationForbidden
	}

	policy := s.GetDelegationPolicy(parent.Task.ID)
	if !policy.Enabled {
		return TaskDetail{}, ErrDelegationDisabled
	}

	engine := strings.TrimSpace(req.EngineID)
	if len(policy.AllowedEngines) > 0 && !slices.Contains(policy.AllowedEngines, engine) {
		return TaskDetail{}, fmt.Errorf("%w: %q not in %v", ErrEngineNotAllowed, engine, policy.AllowedEngines)
	}

	// Enforce active sub-task concurrency cap.
	existingSubs, err := s.db.ListSubTasksByParent(ctx, parent.Task.ID, false)
	if err != nil {
		return TaskDetail{}, err
	}
	activeCount := 0
	for _, st := range existingSubs {
		if st.Status != "stopped" && st.Status != "completed" && st.Status != "failed" {
			activeCount++
		}
	}
	if activeCount >= policy.MaxConcurrency {
		return TaskDetail{}, fmt.Errorf("%w: %d/%d active", ErrConcurrencyLimitReached, activeCount, policy.MaxConcurrency)
	}

	baseCommit := strings.TrimSpace(req.BaseCommit)
	if baseCommit == "" {
		if head, headErr := gitRevParseHead(ctx, parent.Workspace.Cwd); headErr == nil && head != "" {
			baseCommit = head
		} else {
			baseCommit = "HEAD"
		}
	}

	// Always force an isolated managed_worktree for delegated code-writing sub-tasks.
	return s.CreateTask(ctx, CreateTaskReq{
		HostID:         req.HostID,
		IdempotencyKey: req.IdempotencyKey,
		ProjectID:      parent.Task.ProjectID,
		ParentTaskID:   parent.Task.ID,
		Title:          req.Title,
		Goal:           req.Goal,
		WorkspaceMode:  codedb.WorkspaceKindManagedWorktree,
		BranchName:     req.BranchName,
		BaseCommit:     baseCommit,
		EngineID:       engine,
		ProviderID:     req.ProviderID,
		Model:          req.Model,
	})
}

// ListSubTasks returns all direct child tasks of parentTaskID.
func (s *Service) ListSubTasks(ctx context.Context, parentTaskID string) ([]TaskDetail, error) {
	subs, err := s.db.ListSubTasksByParent(ctx, parentTaskID, true)
	if err != nil {
		return nil, err
	}
	out := make([]TaskDetail, 0, len(subs))
	for _, t := range subs {
		detail, err := s.GetTask(ctx, t.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, detail)
	}
	return out, nil
}

// StopSubTask marks a sub-task as stopped and cancels any active verification runs.
func (s *Service) StopSubTask(ctx context.Context, subTaskID string) (codedb.Task, error) {
	runs, _ := s.db.ListVerificationRunsByTask(ctx, subTaskID)
	for _, r := range runs {
		if r.Status == codedb.VerificationRunning {
			_ = s.CancelVerification(ctx, r.ID)
		}
	}
	stopped := "stopped"
	return s.UpdateTask(ctx, UpdateTaskReq{
		TaskID: subTaskID,
		Status: &stopped,
	})
}

// PreviewIntegration inspects parent HEAD/dirty status and computes the diff
// from the sub-task's workspace relative to its base commit.
func (s *Service) PreviewIntegration(ctx context.Context, parentTaskID, subTaskID string) (IntegrationPreview, error) {
	parent, err := s.GetTask(ctx, parentTaskID)
	if err != nil {
		return IntegrationPreview{}, err
	}
	sub, err := s.GetTask(ctx, subTaskID)
	if err != nil {
		return IntegrationPreview{}, err
	}
	if sub.Task.ParentTaskID != parent.Task.ID {
		return IntegrationPreview{}, fmt.Errorf("codehost: task %q is not a sub-task of %q", subTaskID, parentTaskID)
	}

	parentHead, _ := gitRevParseHead(ctx, parent.Workspace.Cwd)
	parentSafety, _ := git.WorktreeSafetyCheck(ctx, parent.Workspace.Cwd)

	base := strings.TrimSpace(sub.Workspace.BaseCommit)
	if base == "" {
		base = "HEAD"
	}

	files, patch, err := subTaskDiff(ctx, sub.Workspace.Cwd, base, nil)
	if err != nil {
		return IntegrationPreview{}, err
	}

	canFastApply := !parentSafety.Dirty && len(patch) > 0 && checkPatchApplies(ctx, parent.Workspace.Cwd, patch) == nil

	return IntegrationPreview{
		ParentTaskID: parent.Task.ID,
		SubTaskID:    sub.Task.ID,
		ParentHead:   parentHead,
		ParentDirty:  parentSafety.Dirty,
		SubBase:      base,
		ChangedFiles: files,
		DiffPatch:    string(patch),
		CanFastApply: canFastApply,
	}, nil
}

// IntegrateSubTask applies all or selected files from a sub-task into the parent
// workspace. It verifies parent cleanliness and runs `git apply --check` before
// mutating anything; on conflict, BOTH workspaces remain completely untouched.
func (s *Service) IntegrateSubTask(ctx context.Context, req IntegrateReq) (IntegrationResult, error) {
	parent, err := s.GetTask(ctx, req.ParentTaskID)
	if err != nil {
		return IntegrationResult{}, err
	}
	sub, err := s.GetTask(ctx, req.SubTaskID)
	if err != nil {
		return IntegrationResult{}, err
	}
	if sub.Task.ParentTaskID != parent.Task.ID {
		return IntegrationResult{}, fmt.Errorf("codehost: task %q is not a sub-task of %q", req.SubTaskID, req.ParentTaskID)
	}

	parentSafety, err := git.WorktreeSafetyCheck(ctx, parent.Workspace.Cwd)
	if err == nil && parentSafety.Dirty && !req.AllowDirtyParent {
		return IntegrationResult{
			Applied: false,
			Message: "parent workspace has uncommitted changes",
		}, ErrParentWorkspaceDirty
	}

	base := strings.TrimSpace(sub.Workspace.BaseCommit)
	if base == "" {
		base = "HEAD"
	}

	files, patch, err := subTaskDiff(ctx, sub.Workspace.Cwd, base, req.SelectedFiles)
	if err != nil {
		return IntegrationResult{}, err
	}
	if len(patch) == 0 {
		return IntegrationResult{
			Applied:      true,
			AppliedFiles: nil,
			Message:      "no changes to apply",
		}, nil
	}

	// Pre-flight check: if patch does not apply cleanly, abort WITHOUT modifying either workspace!
	if checkErr := checkPatchApplies(ctx, parent.Workspace.Cwd, patch); checkErr != nil {
		conflicts := extractConflictFiles(checkErr.Error(), files)
		return IntegrationResult{
			Applied:       false,
			ConflictFiles: conflicts,
			Message:       checkErr.Error(),
		}, ErrIntegrationConflict
	}

	// Apply cleanly now that pre-flight passed.
	if _, err := runGitCmd(ctx, parent.Workspace.Cwd, patch, "apply", "--whitespace=nowarn", "-"); err != nil {
		return IntegrationResult{
			Applied:       false,
			ConflictFiles: files,
			Message:       err.Error(),
		}, ErrIntegrationConflict
	}

	return IntegrationResult{
		Applied:      true,
		AppliedFiles: files,
	}, nil
}

func subTaskDiff(ctx context.Context, cwd, base string, selectedFiles []string) ([]string, []byte, error) {
	// Include untracked files in diff via git add -N? Better: check tracked diff +
	// if any untracked files exist, generate diff with --no-index or temp index.
	// Using `git diff <base> -- <files...>` covers all committed and working-tree tracked changes.
	argsName := []string{"diff", "--name-only", base}
	argsPatch := []string{"diff", "--binary", base}
	if len(selectedFiles) > 0 {
		argsName = append(argsName, "--")
		argsName = append(argsName, selectedFiles...)
		argsPatch = append(argsPatch, "--")
		argsPatch = append(argsPatch, selectedFiles...)
	}

	nameOut, err := runGitCmd(ctx, cwd, nil, argsName...)
	if err != nil {
		return nil, nil, err
	}
	patchOut, err := runGitCmd(ctx, cwd, nil, argsPatch...)
	if err != nil {
		return nil, nil, err
	}

	var files []string
	for _, line := range strings.Split(strings.ReplaceAll(string(nameOut), "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			files = append(files, line)
		}
	}
	return files, patchOut, nil
}

func checkPatchApplies(ctx context.Context, cwd string, patch []byte) error {
	_, err := runGitCmd(ctx, cwd, patch, "apply", "--check", "--whitespace=nowarn", "-")
	return err
}

func extractConflictFiles(errMsg string, fallback []string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, line := range strings.Split(strings.ReplaceAll(errMsg, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if idx := strings.Index(line, "error: patch failed: "); idx >= 0 {
			rest := line[idx+len("error: patch failed: "):]
			if colon := strings.Index(rest, ":"); colon > 0 {
				rest = rest[:colon]
			}
			rest = strings.TrimSpace(rest)
			if rest != "" && !seen[rest] {
				seen[rest] = true
				out = append(out, rest)
			}
		} else if idx := strings.Index(line, "does not apply"); idx >= 0 {
			for _, f := range fallback {
				if strings.Contains(line, f) && !seen[f] {
					seen[f] = true
					out = append(out, f)
				}
			}
		}
	}
	if len(out) == 0 {
		return fallback
	}
	return out
}

func gitRevParseHead(ctx context.Context, cwd string) (string, error) {
	out, err := runGitCmd(ctx, cwd, nil, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func runGitCmd(ctx context.Context, cwd string, stdin []byte, args ...string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", cwd}, args...)...)
	winproc.Hide(cmd)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, msg)
		}
		return nil, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}
