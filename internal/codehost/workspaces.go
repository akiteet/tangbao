package codehost

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"tangbao/internal/codedb"
	"tangbao/internal/git"
)

func (s *Service) ListWorktrees(ctx context.Context, projectID string) ([]git.WorktreeInfo, error) {
	proj, err := s.db.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return git.ProjectWorktrees(ctx, proj.RootPath)
}

func (s *Service) CreateTask(ctx context.Context, req CreateTaskReq) (TaskDetail, error) {
	if strings.TrimSpace(req.ProjectID) == "" {
		return TaskDetail{}, errors.New("codehost: projectId is required")
	}
	if key := strings.TrimSpace(req.IdempotencyKey); key != "" {
		s.mu.Lock()
		existingID, ok := s.idempTasks[key]
		s.mu.Unlock()
		if ok {
			return s.GetTask(ctx, existingID)
		}
	}

	proj, err := s.db.GetProject(ctx, req.ProjectID)
	if err != nil {
		return TaskDetail{}, err
	}

	ws, err := s.resolveWorkspaceForTask(ctx, proj, req)
	if err != nil {
		return TaskDetail{}, err
	}

	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = "未命名任务"
	}

	task, err := s.db.CreateTask(ctx, codedb.Task{
		ProjectID:    proj.ID,
		WorkspaceID:  ws.ID,
		ParentTaskID: strings.TrimSpace(req.ParentTaskID),
		Title:        title,
		Goal:         req.Goal,
		Status:       "idle",
	})
	if err != nil {
		return TaskDetail{}, err
	}

	var sessions []codedb.TaskSession
	if !req.SkipInitialSession {
		sess, err := s.db.CreateSession(ctx, codedb.TaskSession{
			TaskID:     task.ID,
			Role:       codedb.SessionRoleImplementer,
			EngineID:   strings.TrimSpace(req.EngineID),
			ProviderID: strings.TrimSpace(req.ProviderID),
			Model:      strings.TrimSpace(req.Model),
			Kind:       req.Kind,
			CanResume:  true,
			Status:     "idle",
		})
		if err != nil {
			return TaskDetail{}, err
		}

		task.ActiveSessionID = sess.ID
		if err := s.db.UpdateTask(ctx, task); err != nil {
			return TaskDetail{}, err
		}
		sessions = []codedb.TaskSession{sess}
	}

	if key := strings.TrimSpace(req.IdempotencyKey); key != "" {
		s.mu.Lock()
		s.idempTasks[key] = task.ID
		s.mu.Unlock()
	}

	return TaskDetail{
		HostID:    s.hostID,
		Task:      task,
		Workspace: ws,
		Sessions:  sessions,
	}, nil
}

func (s *Service) resolveWorkspaceForTask(ctx context.Context, proj codedb.Project, req CreateTaskReq) (codedb.Workspace, error) {
	if req.WorkspaceMode == codedb.WorkspaceKindPlainDir {
		cwd, err := resolveAllowedPlainDir(proj.RootPath, req.WorktreePath)
		if err != nil {
			return codedb.Workspace{}, err
		}
		return s.ensureWorkspace(ctx, proj.ID, cwd, codedb.WorkspaceKindPlainDir, codedb.WorkspaceOwnershipUser, "", "")
	}
	worktrees, err := git.ProjectWorktrees(ctx, proj.RootPath)
	if err != nil {
		return codedb.Workspace{}, err
	}
	isGit := len(worktrees) > 0

	mode := req.WorkspaceMode
	if mode == "" {
		if isGit {
			mode = codedb.WorkspaceKindMainDir
		} else {
			mode = codedb.WorkspaceKindPlainDir
		}
	}

	if !isGit {
		switch mode {
		case codedb.WorkspaceKindManagedWorktree, codedb.WorkspaceKindAdoptedWorktree:
			return codedb.Workspace{}, fmt.Errorf("codehost: project %q is not a git repository; cannot use %s", proj.RootPath, mode)
		default:
			cwd, err := resolveAllowedPlainDir(proj.RootPath, req.WorktreePath)
			if err != nil {
				return codedb.Workspace{}, err
			}
			return s.ensureWorkspace(ctx, proj.ID, cwd, codedb.WorkspaceKindPlainDir, codedb.WorkspaceOwnershipUser, "", "")
		}
	}

	switch mode {
	case codedb.WorkspaceKindMainDir:
		var branch, head string
		for _, wt := range worktrees {
			if wt.IsMain || sameCleanPath(wt.Path, proj.RootPath) {
				branch = wt.Branch
				head = wt.Head
				break
			}
		}
		return s.ensureWorkspace(ctx, proj.ID, proj.RootPath, codedb.WorkspaceKindMainDir, codedb.WorkspaceOwnershipUser, branch, head)

	case codedb.WorkspaceKindManagedWorktree:
		baseDir, err := s.effectiveWorktreeBaseDir()
		if err != nil {
			return codedb.Workspace{}, err
		}
		targetDir := strings.TrimSpace(req.WorktreePath)
		if targetDir == "" {
			shortID := codedb.GenerateID()
			if len(shortID) > 8 {
				shortID = shortID[:8]
			}
			if err := os.MkdirAll(baseDir, 0o700); err != nil {
				return codedb.Workspace{}, fmt.Errorf("codehost: create worktree base dir: %w", err)
			}
			projWorktreeDir := filepath.Join(baseDir, proj.ID)
			if err := os.MkdirAll(projWorktreeDir, 0o700); err != nil {
				return codedb.Workspace{}, fmt.Errorf("codehost: create project worktree dir: %w", err)
			}
			targetDir = filepath.Join(projWorktreeDir, "wt-"+shortID)
		} else {
			validated, err := validateWorktreeContainment(targetDir, proj.RootPath, false, baseDir, proj.RootPath)
			if err != nil {
				return codedb.Workspace{}, err
			}
			targetDir = validated
		}
		wt, err := git.CreateWorktree(ctx, proj.RootPath, targetDir, req.BranchName, req.BaseCommit)
		if err != nil {
			return codedb.Workspace{}, fmt.Errorf("codehost: create managed worktree: %w", err)
		}
		return s.db.CreateWorkspace(ctx, codedb.Workspace{
			ProjectID:  proj.ID,
			Cwd:        wt.Path,
			Kind:       codedb.WorkspaceKindManagedWorktree,
			Ownership:  codedb.WorkspaceOwnershipManaged,
			GitBranch:  wt.Branch,
			BaseCommit: wt.Head,
		})

	case codedb.WorkspaceKindAdoptedWorktree:
		targetDir := strings.TrimSpace(req.WorktreePath)
		if targetDir == "" {
			return codedb.Workspace{}, errors.New("codehost: worktreePath is required for adopted_worktree")
		}
		var matched *git.WorktreeInfo
		for i := range worktrees {
			if sameCleanPath(worktrees[i].Path, targetDir) {
				matched = &worktrees[i]
				break
			}
		}
		if matched == nil {
			return codedb.Workspace{}, fmt.Errorf("codehost: %q is not a registered worktree of %q", targetDir, proj.RootPath)
		}
		return s.ensureWorkspace(ctx, proj.ID, matched.Path, codedb.WorkspaceKindAdoptedWorktree, codedb.WorkspaceOwnershipUser, matched.Branch, matched.Head)

	default:
		return codedb.Workspace{}, fmt.Errorf("codehost: unsupported workspace mode %q", mode)
	}
}

func (s *Service) ensureWorkspace(ctx context.Context, projectID, cwd string, kind codedb.WorkspaceKind, ownership codedb.WorkspaceOwnership, branch, baseCommit string) (codedb.Workspace, error) {
	if existing, err := s.db.GetWorkspaceByProjectAndCwd(ctx, projectID, cwd); err == nil {
		return existing, nil
	} else if !errors.Is(err, codedb.ErrNotFound) {
		return codedb.Workspace{}, err
	}
	return s.db.CreateWorkspace(ctx, codedb.Workspace{
		ProjectID:  projectID,
		Cwd:        cwd,
		Kind:       kind,
		Ownership:  ownership,
		GitBranch:  branch,
		BaseCommit: baseCommit,
	})
}

func (s *Service) GetTask(ctx context.Context, taskID string) (TaskDetail, error) {
	item, err := s.db.TaskDetail(ctx, taskID)
	if err != nil {
		return TaskDetail{}, err
	}
	return s.taskDetail(item), nil
}

func (s *Service) taskDetail(item codedb.TaskListing) TaskDetail {
	return TaskDetail{HostID: s.hostID, Task: item.Task, Workspace: item.Workspace, Sessions: item.Sessions, PendingApproval: item.PendingApproval}
}

func (s *Service) ListTasks(ctx context.Context, projectID string, includeArchived bool) ([]TaskDetail, error) {
	list, err := s.db.ListTaskDetails(ctx, strings.TrimSpace(projectID), includeArchived)
	if err != nil {
		return nil, err
	}
	out := make([]TaskDetail, 0, len(list))
	for _, item := range list {
		out = append(out, s.taskDetail(item))
	}
	return out, nil
}

func (s *Service) UpdateTask(ctx context.Context, req UpdateTaskReq) (codedb.Task, error) {
	task, err := s.db.GetTask(ctx, req.TaskID)
	if err != nil {
		return codedb.Task{}, err
	}
	if req.Title != nil {
		task.Title = strings.TrimSpace(*req.Title)
	}
	if req.Goal != nil {
		task.Goal = *req.Goal
	}
	if req.Status != nil {
		task.Status = strings.TrimSpace(*req.Status)
	}
	if req.ActiveSessionID != nil {
		task.ActiveSessionID = strings.TrimSpace(*req.ActiveSessionID)
	}
	if req.Archived != nil {
		task.Archived = *req.Archived
	}
	task.UpdatedAt = 0 // let codedb stamp current time
	if err := s.db.UpdateTask(ctx, task); err != nil {
		return codedb.Task{}, err
	}
	return s.db.GetTask(ctx, task.ID)
}

func (s *Service) ArchiveTask(ctx context.Context, taskID string, archived bool) (codedb.Task, error) {
	return s.UpdateTask(ctx, UpdateTaskReq{
		TaskID:   taskID,
		Archived: &archived,
	})
}

func (s *Service) SetTaskFinalSummary(ctx context.Context, taskID, summaryJSON string) error {
	return s.db.SetTaskFinalSummary(ctx, taskID, summaryJSON)
}

func (s *Service) GetTaskFinalSummary(ctx context.Context, taskID string) (string, error) {
	return s.db.GetTaskFinalSummary(ctx, taskID)
}

func (s *Service) DeleteTask(ctx context.Context, taskID string) error {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return errors.New("codehost: taskId is required")
	}
	if err := s.db.DeleteTask(ctx, taskID); err != nil {
		return err
	}
	s.mu.Lock()
	for k, v := range s.idempTasks {
		if v == taskID {
			delete(s.idempTasks, k)
		}
	}
	s.mu.Unlock()
	return nil
}

func (s *Service) CleanupManagedWorkspace(ctx context.Context, workspaceID string, force bool) (CleanupWorkspaceResult, error) {
	ws, err := s.db.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return CleanupWorkspaceResult{}, err
	}
	res := CleanupWorkspaceResult{WorkspaceID: ws.ID}

	if ws.Ownership != codedb.WorkspaceOwnershipManaged {
		return res, fmt.Errorf("%w: workspace %q has ownership=%s", ErrWorkspaceUserOwned, ws.ID, ws.Ownership)
	}

	activeCount, err := s.db.CountActiveTasksUsingWorkspace(ctx, ws.ID)
	if err != nil {
		return res, err
	}
	if activeCount > 0 {
		return res, fmt.Errorf("%w: %d active task(s) still reference workspace %q", ErrWorkspaceInUse, activeCount, ws.ID)
	}

	proj, err := s.db.GetProject(ctx, ws.ProjectID)
	if err != nil {
		return res, err
	}

	if _, statErr := os.Stat(ws.Cwd); statErr == nil {
		safety, safetyErr := git.WorktreeSafetyCheck(ctx, ws.Cwd)
		if safetyErr == nil {
			res.Safety = safety
			if safety.Dirty {
				res.Warnings = append(res.Warnings, "worktree has uncommitted changes")
			}
			if safety.UntrackedCount > 0 {
				res.Warnings = append(res.Warnings, fmt.Sprintf("worktree has %d untracked file(s)", safety.UntrackedCount))
			}
			if safety.UnmergedCommits > 0 {
				res.Warnings = append(res.Warnings, fmt.Sprintf("worktree has %d unmerged commit(s)", safety.UnmergedCommits))
			}
			if (safety.Dirty || safety.UnmergedCommits > 0) && !force {
				return res, ErrWorkspaceUnsafe
			}
		}

		if err := git.RemoveWorktree(ctx, proj.RootPath, ws.Cwd, force); err != nil {
			return res, fmt.Errorf("codehost: remove worktree: %w", err)
		}
	}

	if err := s.db.ArchiveWorkspace(ctx, ws.ID, 0); err != nil {
		return res, err
	}
	res.Removed = true
	return res, nil
}

// --- 1:N Sessions ---

func (s *Service) CreateSession(ctx context.Context, req CreateSessionReq) (codedb.TaskSession, error) {
	if strings.TrimSpace(req.TaskID) == "" {
		return codedb.TaskSession{}, errors.New("codehost: taskId is required")
	}
	if key := strings.TrimSpace(req.IdempotencyKey); key != "" {
		s.mu.Lock()
		existingID, ok := s.idempSessions[key]
		s.mu.Unlock()
		if ok {
			return s.db.GetSession(ctx, existingID)
		}
	}

	role := req.Role
	if role == "" {
		role = codedb.SessionRoleImplementer
	}
	sess, err := s.db.CreateTaskTab(ctx, codedb.TaskSession{
		TaskID:             req.TaskID,
		Title:              strings.TrimSpace(req.Title),
		Role:               role,
		HistoryPrefix:      req.HistoryPrefix,
		EngineID:           strings.TrimSpace(req.EngineID),
		ProviderID:         strings.TrimSpace(req.ProviderID),
		Model:              strings.TrimSpace(req.Model),
		Kind:               req.Kind,
		ExternalSessionRef: strings.TrimSpace(req.ExternalSessionRef),
		CanResume:          req.CanResume,
		Status:             "idle",
	}, req.Activate)
	if err != nil {
		return codedb.TaskSession{}, err
	}

	if key := strings.TrimSpace(req.IdempotencyKey); key != "" {
		s.mu.Lock()
		s.idempSessions[key] = sess.ID
		s.mu.Unlock()
	}
	return sess, nil
}

func (s *Service) ListSessions(ctx context.Context, taskID string) ([]codedb.TaskSession, error) {
	return s.db.ListSessionsByTask(ctx, taskID)
}

func (s *Service) UpdateSessionStatus(ctx context.Context, req UpdateSessionStatusReq) (codedb.TaskSession, error) {
	sess, err := s.db.GetSession(ctx, req.SessionID)
	if err != nil {
		return codedb.TaskSession{}, err
	}
	if req.Title != nil {
		sess.Title = strings.TrimSpace(*req.Title)
	}
	if req.Status != nil {
		sess.Status = strings.TrimSpace(*req.Status)
	}
	if req.StopReason != nil {
		sess.StopReason = strings.TrimSpace(*req.StopReason)
	}
	if req.HistoryPrefix != nil {
		sess.HistoryPrefix = *req.HistoryPrefix
	}
	if req.ExternalSessionRef != nil {
		sess.ExternalSessionRef = strings.TrimSpace(*req.ExternalSessionRef)
	}
	if req.CanResume != nil {
		sess.CanResume = *req.CanResume
	}
	if req.Unread != nil {
		sess.Unread = *req.Unread
	}
	sess.UpdatedAt = 0
	if err := s.db.UpdateSession(ctx, sess); err != nil {
		return codedb.TaskSession{}, err
	}
	return s.db.GetSession(ctx, sess.ID)
}

func (s *Service) DeleteSession(ctx context.Context, sessionID string) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return errors.New("codehost: sessionId is required")
	}
	if err := s.db.DeleteSession(ctx, sessionID); err != nil {
		return err
	}
	s.mu.Lock()
	for k, v := range s.idempSessions {
		if v == sessionID {
			delete(s.idempSessions, k)
		}
	}
	s.mu.Unlock()
	return nil
}

// MarkSessionRead clears the unread flag on sessionID ONLY.
// By design (Section 3.3(2)), viewing a session NEVER resolves pending approvals
// or dismisses failed verifications.
func (s *Service) MarkSessionRead(ctx context.Context, sessionID string) error {
	unread := false
	_, err := s.UpdateSessionStatus(ctx, UpdateSessionStatusReq{
		SessionID: sessionID,
		Unread:    &unread,
	})
	return err
}

func (s *Service) effectiveWorktreeBaseDir() (string, error) {
	if base := strings.TrimSpace(s.worktreeBaseDir); base != "" {
		return filepath.Abs(filepath.Clean(base))
	}
	if cacheDir, err := os.UserCacheDir(); err == nil && strings.TrimSpace(cacheDir) != "" {
		return filepath.Abs(filepath.Join(cacheDir, "tangbao", "worktrees"))
	}
	if homeDir, err := os.UserHomeDir(); err == nil && strings.TrimSpace(homeDir) != "" {
		return filepath.Abs(filepath.Join(homeDir, ".tangbao", "worktrees"))
	}
	return "", errors.New("codehost: unable to resolve private worktree base directory")
}

func resolveAllowedPlainDir(projectRoot, requested string) (string, error) {
	trimmed := strings.TrimSpace(requested)
	if trimmed == "" {
		return projectRoot, nil
	}
	return validateWorktreeContainment(trimmed, projectRoot, true, projectRoot)
}

func validateWorktreeContainment(rawPath, relativeBase string, allowEqual bool, allowedRoots ...string) (string, error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" || strings.ContainsRune(trimmed, 0) {
		return "", fmt.Errorf("codehost: invalid worktree path %q", rawPath)
	}
	candidate := trimmed
	if !filepath.IsAbs(candidate) {
		if strings.TrimSpace(relativeBase) == "" {
			return "", fmt.Errorf("codehost: worktree path %q must be absolute", rawPath)
		}
		candidate = filepath.Join(relativeBase, candidate)
	}
	absTarget, err := filepath.Abs(filepath.Clean(candidate))
	if err != nil {
		return "", fmt.Errorf("codehost: resolve worktree path %q: %w", rawPath, err)
	}
	realTarget, err := resolvePathWithMissingTail(absTarget)
	if err != nil {
		return "", fmt.Errorf("codehost: resolve worktree path %q: %w", rawPath, err)
	}

	for _, root := range allowedRoots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		absRoot, err := filepath.Abs(filepath.Clean(root))
		if err != nil {
			continue
		}
		realRoot, err := resolvePathWithMissingTail(absRoot)
		if err != nil {
			continue
		}
		if isPathWithinRoot(realRoot, realTarget, allowEqual) {
			return absTarget, nil
		}
	}
	return "", fmt.Errorf("codehost: worktree path %q is outside allowed workspace roots", rawPath)
}

func resolvePathWithMissingTail(absPath string) (string, error) {
	cur := filepath.Clean(absPath)
	var tail []string
	for {
		if _, err := os.Lstat(cur); err == nil {
			resolved, err := filepath.EvalSymlinks(cur)
			if err != nil {
				return "", err
			}
			out := filepath.Clean(resolved)
			for i := len(tail) - 1; i >= 0; i-- {
				out = filepath.Join(out, tail[i])
			}
			return out, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return cur, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func isPathWithinRoot(root, target string, allowEqual bool) bool {
	r := filepath.Clean(root)
	t := filepath.Clean(target)
	if runtime.GOOS == "windows" {
		if strings.EqualFold(r, t) {
			return allowEqual
		}
		rel, err := filepath.Rel(strings.ToLower(r), strings.ToLower(t))
		if err != nil || filepath.IsAbs(rel) || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return false
		}
		return true
	}
	if r == t {
		return allowEqual
	}
	rel, err := filepath.Rel(r, t)
	if err != nil || filepath.IsAbs(rel) || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

func sameCleanPath(a, b string) bool {
	ca, err := filepath.Abs(a)
	if err != nil {
		ca = filepath.Clean(a)
	}
	if resolved, err := filepath.EvalSymlinks(ca); err == nil {
		ca = filepath.Clean(resolved)
	}
	cb, err := filepath.Abs(b)
	if err != nil {
		cb = filepath.Clean(b)
	}
	if resolved, err := filepath.EvalSymlinks(cb); err == nil {
		cb = filepath.Clean(resolved)
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}
