package codedb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"tangbao/internal/approval"
)

func nowMillis() int64 {
	return time.Now().UnixMilli()
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullableString(s string) sql.NullString {
	if strings.TrimSpace(s) == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

func cleanPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

func encodeVerifyCommands(cmds []string, rawJSON string) (string, error) {
	if len(cmds) > 0 {
		raw, err := json.Marshal(cmds)
		if err != nil {
			return "", err
		}
		return string(raw), nil
	}
	if strings.TrimSpace(rawJSON) != "" {
		if !json.Valid([]byte(rawJSON)) {
			return "", errors.New("codedb: invalid verify_commands_json")
		}
		return rawJSON, nil
	}
	return "[]", nil
}

func decodeVerifyCommands(rawJSON string) []string {
	if strings.TrimSpace(rawJSON) == "" {
		return nil
	}
	var cmds []string
	if err := json.Unmarshal([]byte(rawJSON), &cmds); err != nil {
		return nil
	}
	return cmds
}

// --- Projects ---

// UpsertProject inserts a project or updates its metadata when root_path already exists.
func (d *DB) UpsertProject(ctx context.Context, p Project) (Project, error) {
	p.RootPath = cleanPath(p.RootPath)
	if p.RootPath == "" {
		return Project{}, errors.New("codedb: project root_path is required")
	}
	if p.ID == "" {
		p.ID = GenerateID()
	}
	if strings.TrimSpace(p.Name) == "" {
		p.Name = filepath.Base(p.RootPath)
	}
	now := nowMillis()
	if p.CreatedAt == 0 {
		p.CreatedAt = now
	}
	if p.LastOpenedAt == 0 {
		p.LastOpenedAt = now
	}
	cmdsJSON, err := encodeVerifyCommands(p.VerifyCommands, p.VerifyCommandsJSON)
	if err != nil {
		return Project{}, err
	}
	p.VerifyCommandsJSON = cmdsJSON
	p.VerifyCommands = decodeVerifyCommands(cmdsJSON)

	var out Project
	err = d.write(ctx, func(tx *sql.Tx) error {
		_, execErr := tx.ExecContext(ctx, `
INSERT INTO projects (id, root_path, name, verify_commands_json, last_opened_at, created_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT(root_path) DO UPDATE SET
    name = CASE WHEN excluded.name <> '' THEN excluded.name ELSE projects.name END,
    verify_commands_json = CASE WHEN excluded.verify_commands_json <> '[]' THEN excluded.verify_commands_json ELSE projects.verify_commands_json END,
    last_opened_at = MAX(projects.last_opened_at, excluded.last_opened_at)
`, p.ID, p.RootPath, p.Name, p.VerifyCommandsJSON, p.LastOpenedAt, p.CreatedAt)
		if execErr != nil {
			return execErr
		}
		row := tx.QueryRowContext(ctx, `
SELECT id, root_path, name, verify_commands_json, last_opened_at, created_at, badge_text, badge_color
FROM projects WHERE root_path = ?`, p.RootPath)
		return scanProject(row, &out)
	})
	return out, err
}

func scanProject(scanner interface{ Scan(...any) error }, p *Project) error {
	if err := scanner.Scan(&p.ID, &p.RootPath, &p.Name, &p.VerifyCommandsJSON, &p.LastOpenedAt, &p.CreatedAt, &p.BadgeText, &p.BadgeColor); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	p.VerifyCommands = decodeVerifyCommands(p.VerifyCommandsJSON)
	return nil
}

func (d *DB) GetProject(ctx context.Context, id string) (Project, error) {
	var p Project
	row := d.db.QueryRowContext(ctx, `
SELECT id, root_path, name, verify_commands_json, last_opened_at, created_at, badge_text, badge_color
FROM projects WHERE id = ?`, id)
	err := scanProject(row, &p)
	return p, err
}

func (d *DB) GetProjectByRootPath(ctx context.Context, rootPath string) (Project, error) {
	var p Project
	row := d.db.QueryRowContext(ctx, `
SELECT id, root_path, name, verify_commands_json, last_opened_at, created_at, badge_text, badge_color
FROM projects WHERE root_path = ?`, cleanPath(rootPath))
	err := scanProject(row, &p)
	return p, err
}

func (d *DB) ListProjects(ctx context.Context) ([]Project, error) {
	rows, err := d.db.QueryContext(ctx, `
SELECT id, root_path, name, verify_commands_json, last_opened_at, created_at, badge_text, badge_color
FROM projects ORDER BY last_opened_at DESC, created_at DESC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Project
	for rows.Next() {
		var p Project
		if err := scanProject(rows, &p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (d *DB) SaveProjectVerifyCommands(ctx context.Context, projectID string, commands []string) error {
	raw, err := json.Marshal(commands)
	if err != nil {
		return err
	}
	if commands == nil {
		raw = []byte("[]")
	}
	res, err := d.db.ExecContext(ctx,
		"UPDATE projects SET verify_commands_json = ? WHERE id = ?",
		string(raw), projectID,
	)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateProjectDisplay persists the project's sidebar monogram text and color.
// Empty values restore the automatic defaults derived by the UI.
func (d *DB) UpdateProjectDisplay(ctx context.Context, projectID, badgeText, badgeColor string) error {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return errors.New("codedb: project id is required")
	}
	res, err := d.db.ExecContext(ctx,
		"UPDATE projects SET badge_text = ?, badge_color = ? WHERE id = ?",
		strings.TrimSpace(badgeText), strings.TrimSpace(badgeColor), projectID,
	)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- Workspaces ---

func (d *DB) CreateWorkspace(ctx context.Context, w Workspace) (Workspace, error) {
	w.Cwd = cleanPath(w.Cwd)
	if w.ProjectID == "" {
		return Workspace{}, errors.New("codedb: workspace project_id is required")
	}
	if w.Cwd == "" {
		return Workspace{}, errors.New("codedb: workspace cwd is required")
	}
	if w.ID == "" {
		w.ID = GenerateID()
	}
	if w.Kind == "" {
		w.Kind = WorkspaceKindMainDir
	}
	if w.Ownership == "" {
		w.Ownership = WorkspaceOwnershipUser
	}
	if w.CreatedAt == 0 {
		w.CreatedAt = nowMillis()
	}

	_, err := d.db.ExecContext(ctx, `
INSERT INTO workspaces (id, project_id, cwd, kind, ownership, git_branch, base_commit, created_at, archived_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		w.ID, w.ProjectID, w.Cwd, string(w.Kind), string(w.Ownership),
		w.GitBranch, w.BaseCommit, w.CreatedAt, w.ArchivedAt,
	)
	if err != nil {
		return Workspace{}, err
	}
	return w, nil
}

func scanWorkspace(scanner interface{ Scan(...any) error }, w *Workspace) error {
	var kind, ownership string
	if err := scanner.Scan(&w.ID, &w.ProjectID, &w.Cwd, &kind, &ownership, &w.GitBranch, &w.BaseCommit, &w.CreatedAt, &w.ArchivedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	w.Kind = WorkspaceKind(kind)
	w.Ownership = WorkspaceOwnership(ownership)
	return nil
}

func (d *DB) GetWorkspace(ctx context.Context, id string) (Workspace, error) {
	var w Workspace
	row := d.db.QueryRowContext(ctx, `
SELECT id, project_id, cwd, kind, ownership, git_branch, base_commit, created_at, archived_at
FROM workspaces WHERE id = ?`, id)
	err := scanWorkspace(row, &w)
	return w, err
}

func (d *DB) GetWorkspaceByProjectAndCwd(ctx context.Context, projectID, cwd string) (Workspace, error) {
	var w Workspace
	row := d.db.QueryRowContext(ctx, `
SELECT id, project_id, cwd, kind, ownership, git_branch, base_commit, created_at, archived_at
FROM workspaces WHERE project_id = ? AND cwd = ? ORDER BY created_at ASC LIMIT 1`,
		projectID, cleanPath(cwd))
	err := scanWorkspace(row, &w)
	return w, err
}

func (d *DB) ListWorkspacesByProject(ctx context.Context, projectID string) ([]Workspace, error) {
	rows, err := d.db.QueryContext(ctx, `
SELECT id, project_id, cwd, kind, ownership, git_branch, base_commit, created_at, archived_at
FROM workspaces WHERE project_id = ? ORDER BY created_at ASC, id ASC`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Workspace
	for rows.Next() {
		var w Workspace
		if err := scanWorkspace(rows, &w); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (d *DB) ArchiveWorkspace(ctx context.Context, workspaceID string, archivedAt int64) error {
	if archivedAt == 0 {
		archivedAt = nowMillis()
	}
	res, err := d.db.ExecContext(ctx, "UPDATE workspaces SET archived_at = ? WHERE id = ?", archivedAt, workspaceID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// CountActiveTasksUsingWorkspace counts non-archived tasks referencing workspaceID.
// Used before cleaning up a managed worktree.
func (d *DB) CountActiveTasksUsingWorkspace(ctx context.Context, workspaceID string) (int, error) {
	var count int
	err := d.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM tasks WHERE workspace_id = ? AND archived = 0",
		workspaceID,
	).Scan(&count)
	return count, err
}

// --- Tasks ---

func (d *DB) CreateTask(ctx context.Context, t Task) (Task, error) {
	if t.ProjectID == "" {
		return Task{}, errors.New("codedb: task project_id is required")
	}
	if t.WorkspaceID == "" {
		return Task{}, errors.New("codedb: task workspace_id is required")
	}
	if t.ID == "" {
		t.ID = GenerateID()
	}
	if t.Status == "" {
		t.Status = "idle"
	}
	now := nowMillis()
	if t.CreatedAt == 0 {
		t.CreatedAt = now
	}
	if t.UpdatedAt == 0 {
		t.UpdatedAt = t.CreatedAt
	}

	_, err := d.db.ExecContext(ctx, `
INSERT INTO tasks (id, project_id, workspace_id, parent_task_id, title, goal, status, archived, active_session_id, final_summary_json, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.ProjectID, t.WorkspaceID, nullableString(t.ParentTaskID),
		t.Title, t.Goal, t.Status, boolToInt(t.Archived), t.ActiveSessionID,
		t.FinalSummaryJSON, t.CreatedAt, t.UpdatedAt,
	)
	if err != nil {
		return Task{}, err
	}
	return t, nil
}

func (d *DB) UpdateTask(ctx context.Context, t Task) error {
	if t.ID == "" {
		return errors.New("codedb: task id is required")
	}
	if t.UpdatedAt == 0 {
		t.UpdatedAt = nowMillis()
	}
	res, err := d.db.ExecContext(ctx, `
UPDATE tasks SET
    project_id = ?,
    workspace_id = ?,
    parent_task_id = ?,
    title = ?,
    goal = ?,
    status = ?,
    archived = ?,
    active_session_id = ?,
    final_summary_json = ?,
    updated_at = ?
WHERE id = ?`,
		t.ProjectID, t.WorkspaceID, nullableString(t.ParentTaskID),
		t.Title, t.Goal, t.Status, boolToInt(t.Archived), t.ActiveSessionID,
		t.FinalSummaryJSON, t.UpdatedAt, t.ID,
	)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func scanTask(scanner interface{ Scan(...any) error }, t *Task) error {
	var parentID sql.NullString
	var archived int
	if err := scanner.Scan(
		&t.ID, &t.ProjectID, &t.WorkspaceID, &parentID,
		&t.Title, &t.Goal, &t.Status, &archived, &t.ActiveSessionID,
		&t.FinalSummaryJSON, &t.CreatedAt, &t.UpdatedAt,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	t.ParentTaskID = parentID.String
	t.Archived = archived != 0
	return nil
}

func (d *DB) GetTask(ctx context.Context, id string) (Task, error) {
	var t Task
	row := d.db.QueryRowContext(ctx, `
SELECT id, project_id, workspace_id, parent_task_id, title, goal, status, archived, active_session_id, final_summary_json, created_at, updated_at
FROM tasks WHERE id = ?`, id)
	err := scanTask(row, &t)
	return t, err
}

func (d *DB) ListTasksByProject(ctx context.Context, projectID string, includeArchived bool) ([]Task, error) {
	query := `
SELECT id, project_id, workspace_id, parent_task_id, title, goal, status, archived, active_session_id, final_summary_json, created_at, updated_at
FROM tasks WHERE project_id = ?`
	if !includeArchived {
		query += " AND archived = 0"
	}
	query += " ORDER BY updated_at DESC, created_at DESC, id ASC"

	rows, err := d.db.QueryContext(ctx, query, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Task
	for rows.Next() {
		var t Task
		if err := scanTask(rows, &t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (d *DB) ListAllTasks(ctx context.Context, includeArchived bool) ([]Task, error) {
	query := `
SELECT id, project_id, workspace_id, parent_task_id, title, goal, status, archived, active_session_id, final_summary_json, created_at, updated_at
FROM tasks`
	if !includeArchived {
		query += " WHERE archived = 0"
	}
	query += " ORDER BY updated_at DESC, created_at DESC, id ASC"

	rows, err := d.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Task
	for rows.Next() {
		var t Task
		if err := scanTask(rows, &t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// SetTaskFinalSummary persists the compact terminal card summary JSON for taskID.
func (d *DB) SetTaskFinalSummary(ctx context.Context, taskID, summaryJSON string) error {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return errors.New("codedb: task id is required")
	}
	res, err := d.db.ExecContext(ctx, `
UPDATE tasks SET final_summary_json = ?, updated_at = ?
WHERE id = ?`, summaryJSON, nowMillis(), taskID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// GetTaskFinalSummary returns the persisted terminal summary JSON for taskID.
func (d *DB) GetTaskFinalSummary(ctx context.Context, taskID string) (string, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return "", errors.New("codedb: task id is required")
	}
	var raw string
	err := d.db.QueryRowContext(ctx, "SELECT final_summary_json FROM tasks WHERE id = ?", taskID).Scan(&raw)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrNotFound
		}
		return "", err
	}
	return raw, nil
}

// DeleteTask permanently deletes a task (cascading its sessions, runs, and
// review comments), cleans up its approvals, and records a tombstone so legacy
// migration will never resurrect it.
func (d *DB) DeleteTask(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("codedb: task id is required")
	}
	now := nowMillis()
	return d.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM approvals WHERE task_id = ?", id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT OR REPLACE INTO deleted_tasks (id, deleted_at) VALUES (?, ?)",
			id, now,
		); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM tasks WHERE id = ?", id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// --- Task Sessions (1:N with tasks) ---

func (d *DB) CreateSession(ctx context.Context, s TaskSession) (TaskSession, error) {
	return d.CreateTaskTab(ctx, s, false)
}

// CreateTaskTab commits the new tab and its optional foreground selection together.
func (d *DB) CreateTaskTab(ctx context.Context, s TaskSession, activate bool) (TaskSession, error) {
	if s.TaskID == "" {
		return TaskSession{}, errors.New("codedb: session task_id is required")
	}
	if s.ID == "" {
		s.ID = GenerateID()
	}
	if s.Role == "" {
		s.Role = SessionRoleImplementer
	}
	if s.Status == "" {
		s.Status = "idle"
	}
	if s.Kind == "" {
		s.Kind = ChatTab
	}
	now := nowMillis()
	if s.CreatedAt == 0 {
		s.CreatedAt = now
	}
	if s.UpdatedAt == 0 {
		s.UpdatedAt = s.CreatedAt
	}

	err := d.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
INSERT INTO task_sessions (id, task_id, title, role, engine_id, provider_id, model, tab_kind, history_prefix, external_session_ref, can_resume, status, stop_reason, unread, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			s.ID, s.TaskID, s.Title, string(s.Role), s.EngineID, s.ProviderID, s.Model, s.Kind, s.HistoryPrefix,
			s.ExternalSessionRef, boolToInt(s.CanResume), s.Status, s.StopReason,
			boolToInt(s.Unread), s.CreatedAt, s.UpdatedAt,
		)
		if err != nil || !activate {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE tasks SET active_session_id=?,updated_at=? WHERE id=?", s.ID, now, s.TaskID)
		return err
	})

	if err != nil {
		return TaskSession{}, err
	}
	return s, nil
}

func (d *DB) UpdateSession(ctx context.Context, s TaskSession) error {
	if s.ID == "" {
		return errors.New("codedb: session id is required")
	}

	if s.UpdatedAt == 0 {
		s.UpdatedAt = nowMillis()
	}
	res, err := d.db.ExecContext(ctx, `
UPDATE task_sessions SET
    title = ?,
    role = ?,
    engine_id = ?,
    provider_id = ?,
    model = ?,
    history_prefix = ?,
    external_session_ref = ?,
    can_resume = ?,
    status = ?,
    stop_reason = ?,
    unread = ?,
    updated_at = ?
WHERE id = ?`,
		s.Title, string(s.Role), s.EngineID, s.ProviderID, s.Model, s.HistoryPrefix,
		s.ExternalSessionRef, boolToInt(s.CanResume), s.Status, s.StopReason,
		boolToInt(s.Unread), s.UpdatedAt, s.ID,
	)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func scanSession(scanner interface{ Scan(...any) error }, s *TaskSession) error {
	var role string
	var canResume, unread int
	if err := scanner.Scan(
		&s.ID, &s.TaskID, &s.Title, &role, &s.EngineID, &s.ProviderID, &s.Model, &s.Kind, &s.HistoryPrefix,
		&s.ExternalSessionRef, &canResume, &s.Status, &s.StopReason,
		&unread, &s.CreatedAt, &s.UpdatedAt,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}

	s.Role = SessionRole(role)
	s.CanResume = canResume != 0
	s.Unread = unread != 0
	return nil
}

func (d *DB) GetSession(ctx context.Context, id string) (TaskSession, error) {
	var s TaskSession
	row := d.db.QueryRowContext(ctx, `
SELECT id, task_id, title, role, engine_id, provider_id, model, tab_kind, history_prefix, external_session_ref, can_resume, status, stop_reason, unread, created_at, updated_at
FROM task_sessions WHERE id = ?`, id)
	err := scanSession(row, &s)
	return s, err
}

func (d *DB) ListSessionsByTask(ctx context.Context, taskID string) ([]TaskSession, error) {
	rows, err := d.db.QueryContext(ctx, `
SELECT id, task_id, title, role, engine_id, provider_id, model, tab_kind, history_prefix, external_session_ref, can_resume, status, stop_reason, unread, created_at, updated_at
FROM task_sessions WHERE task_id = ? ORDER BY created_at ASC, id ASC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TaskSession
	for rows.Next() {
		var s TaskSession
		if err := scanSession(rows, &s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// DeleteSession permanently deletes a task session and clears active_session_id
// on its parent task if it pointed to this session.
func (d *DB) DeleteSession(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("codedb: session id is required")
	}
	now := nowMillis()
	return d.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM approvals WHERE session_id = ?", id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE tasks SET active_session_id = '', updated_at = ? WHERE active_session_id = ?",
			now, id,
		); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM task_sessions WHERE id = ?", id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// --- Verification Runs ---

func (d *DB) CreateVerificationRun(ctx context.Context, r VerificationRun) (VerificationRun, error) {
	if r.TaskID == "" {
		return VerificationRun{}, errors.New("codedb: verification run task_id is required")
	}
	if r.WorkspaceID == "" {
		return VerificationRun{}, errors.New("codedb: verification run workspace_id is required")
	}
	if r.ID == "" {
		r.ID = GenerateID()
	}
	if r.Status == "" {
		r.Status = VerificationRunning
	}
	if r.StartedAt == 0 {
		r.StartedAt = nowMillis()
	}
	r.Cwd = cleanPath(r.Cwd)

	_, err := d.db.ExecContext(ctx, `
INSERT INTO verification_runs (id, task_id, workspace_id, command, cwd, started_at, finished_at, status, exit_code, log_path, start_fingerprint_json, end_fingerprint_json, code_changed_during_run)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.TaskID, r.WorkspaceID, r.Command, r.Cwd,
		r.StartedAt, r.FinishedAt, string(r.Status), r.ExitCode, r.LogPath,
		r.StartFingerprintJSON, r.EndFingerprintJSON, boolToInt(r.CodeChangedDuringRun),
	)
	if err != nil {
		return VerificationRun{}, err
	}
	return r, nil
}

func (d *DB) FinishVerificationRun(ctx context.Context, id string, status VerificationStatus, exitCode int, finishedAt int64, endFingerprintJSON string, codeChangedDuringRun bool) error {
	if finishedAt == 0 {
		finishedAt = nowMillis()
	}
	res, err := d.db.ExecContext(ctx, `
UPDATE verification_runs SET
    status = ?,
    exit_code = ?,
    finished_at = ?,
    end_fingerprint_json = ?,
    code_changed_during_run = ?
WHERE id = ?`,
		string(status), exitCode, finishedAt, endFingerprintJSON, boolToInt(codeChangedDuringRun), id,
	)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func scanVerificationRun(scanner interface{ Scan(...any) error }, r *VerificationRun) error {
	var status string
	var changed int
	if err := scanner.Scan(
		&r.ID, &r.TaskID, &r.WorkspaceID, &r.Command, &r.Cwd,
		&r.StartedAt, &r.FinishedAt, &status, &r.ExitCode, &r.LogPath,
		&r.StartFingerprintJSON, &r.EndFingerprintJSON, &changed,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	r.Status = VerificationStatus(status)
	r.CodeChangedDuringRun = changed != 0
	return nil
}

func (d *DB) GetVerificationRun(ctx context.Context, id string) (VerificationRun, error) {
	var r VerificationRun
	row := d.db.QueryRowContext(ctx, `
SELECT id, task_id, workspace_id, command, cwd, started_at, finished_at, status, exit_code, log_path, start_fingerprint_json, end_fingerprint_json, code_changed_during_run
FROM verification_runs WHERE id = ?`, id)
	err := scanVerificationRun(row, &r)
	return r, err
}

func (d *DB) ListVerificationRunsByTask(ctx context.Context, taskID string) ([]VerificationRun, error) {
	rows, err := d.db.QueryContext(ctx, `
SELECT id, task_id, workspace_id, command, cwd, started_at, finished_at, status, exit_code, log_path, start_fingerprint_json, end_fingerprint_json, code_changed_during_run
FROM verification_runs WHERE task_id = ? ORDER BY started_at DESC, id DESC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []VerificationRun
	for rows.Next() {
		var r VerificationRun
		if err := scanVerificationRun(rows, &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListRunningVerificationRuns returns all verification_runs currently in status='running'.
// Used by tangbaod on startup to mark orphaned in-flight runs as interrupted.
func (d *DB) ListRunningVerificationRuns(ctx context.Context) ([]VerificationRun, error) {
	rows, err := d.db.QueryContext(ctx, `
SELECT id, task_id, workspace_id, command, cwd, started_at, finished_at, status, exit_code, log_path, start_fingerprint_json, end_fingerprint_json, code_changed_during_run
FROM verification_runs WHERE status = 'running' ORDER BY started_at ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []VerificationRun
	for rows.Next() {
		var r VerificationRun
		if err := scanVerificationRun(rows, &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListSubTasksByParent returns all child tasks whose parent_task_id equals parentTaskID.
func (d *DB) ListSubTasksByParent(ctx context.Context, parentTaskID string, includeArchived bool) ([]Task, error) {
	query := `
SELECT id, project_id, workspace_id, parent_task_id, title, goal, status, archived, active_session_id, final_summary_json, created_at, updated_at
FROM tasks WHERE parent_task_id = ?`
	if !includeArchived {
		query += " AND archived = 0"
	}
	query += " ORDER BY created_at ASC, id ASC"

	rows, err := d.db.QueryContext(ctx, query, parentTaskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Task
	for rows.Next() {
		var t Task
		if err := scanTask(rows, &t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// --- Approvals ---

func (d *DB) InsertApproval(ctx context.Context, a Approval) (Approval, error) {
	if a.ID == "" {
		a.ID = GenerateID()
	}
	if a.State == "" {
		a.State = ApprovalPending
	}
	if a.RequestedAt == 0 {
		a.RequestedAt = nowMillis()
	}
	_, err := d.db.ExecContext(ctx, `
INSERT INTO approvals (id, task_id, session_id, run_id, tool_call_id, tool_name, title, payload_json, options_json, state, decision, resolved_by, requested_at, resolved_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.TaskID, a.SessionID, a.RunID, a.ToolCallID, a.ToolName, a.Title,
		a.PayloadJSON, a.OptionsJSON, string(a.State), a.Decision, a.ResolvedBy,
		a.RequestedAt, a.ResolvedAt,
	)
	if err != nil {
		return Approval{}, err
	}
	return a, nil
}

func scanApproval(scanner interface{ Scan(...any) error }, a *Approval) error {
	var state string
	if err := scanner.Scan(
		&a.ID, &a.TaskID, &a.SessionID, &a.RunID, &a.ToolCallID, &a.ToolName, &a.Title,
		&a.PayloadJSON, &a.OptionsJSON, &state, &a.Decision, &a.ResolvedBy,
		&a.RequestedAt, &a.ResolvedAt,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	a.State = ApprovalState(state)
	return nil
}

func (d *DB) GetApproval(ctx context.Context, id string) (Approval, error) {
	var a Approval
	row := d.db.QueryRowContext(ctx, `
SELECT id, task_id, session_id, run_id, tool_call_id, tool_name, title, payload_json, options_json, state, decision, resolved_by, requested_at, resolved_at
FROM approvals WHERE id = ?`, id)
	err := scanApproval(row, &a)
	return a, err
}

// ResolveApprovalAtomic performs a single-winner compare-and-swap transition
// from state='pending' to newState. It returns the resulting Approval row and
// won=true if and only if this call performed the transition.
func (d *DB) ResolveApprovalAtomic(ctx context.Context, id string, newState ApprovalState, decision, resolvedBy string, resolvedAt int64) (Approval, bool, error) {
	if newState == "" || newState == ApprovalPending {
		return Approval{}, false, fmt.Errorf("codedb: invalid terminal approval state %q", newState)
	}
	if resolvedAt == 0 {
		resolvedAt = nowMillis()
	}

	var out Approval
	var won bool
	err := d.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
UPDATE approvals SET
    state = ?,
    decision = ?,
    resolved_by = ?,
    resolved_at = ?
WHERE id = ? AND state = 'pending'`,
			string(newState), decision, resolvedBy, resolvedAt, id,
		)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		won = n == 1
		row := tx.QueryRowContext(ctx, `
SELECT id, task_id, session_id, run_id, tool_call_id, tool_name, title, payload_json, options_json, state, decision, resolved_by, requested_at, resolved_at
FROM approvals WHERE id = ?`, id)
		return scanApproval(row, &out)
	})
	return out, won, err
}

func (d *DB) ListPendingApprovals(ctx context.Context) ([]Approval, error) {
	rows, err := d.db.QueryContext(ctx, `
SELECT id, task_id, session_id, run_id, tool_call_id, tool_name, title, payload_json, options_json, state, decision, resolved_by, requested_at, resolved_at
FROM approvals WHERE state = 'pending' ORDER BY requested_at ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Approval
	for rows.Next() {
		var a Approval
		if err := scanApproval(rows, &a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (d *DB) ListApprovalsByTask(ctx context.Context, taskID string) ([]Approval, error) {
	rows, err := d.db.QueryContext(ctx, `
SELECT id, task_id, session_id, run_id, tool_call_id, tool_name, title, payload_json, options_json, state, decision, resolved_by, requested_at, resolved_at
FROM approvals WHERE task_id = ? ORDER BY requested_at DESC, id DESC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Approval
	for rows.Next() {
		var a Approval
		if err := scanApproval(rows, &a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// MarkExpiredApprovals transitions all pending approvals requested before or at
// cutoffMillis into state='expired'. If cutoffMillis <= 0, all currently pending
// approvals are marked expired (useful on daemon/app restart for orphaned approvals).
func (d *DB) MarkExpiredApprovals(ctx context.Context, cutoffMillis int64, resolvedBy string) (int64, error) {
	now := nowMillis()
	var res sql.Result
	var err error
	if cutoffMillis <= 0 {
		res, err = d.db.ExecContext(ctx, `
UPDATE approvals SET state = 'expired', resolved_by = ?, resolved_at = ?
WHERE state = 'pending'`, resolvedBy, now)
	} else {
		res, err = d.db.ExecContext(ctx, `
UPDATE approvals SET state = 'expired', resolved_by = ?, resolved_at = ?
WHERE state = 'pending' AND requested_at <= ?`, resolvedBy, now, cutoffMillis)
	}
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// --- approval.PersistenceStore adapter on *DB ---

var _ approval.PersistenceStore = (*DB)(nil)

func (d *DB) InsertApprovalRecord(ctx context.Context, rec approval.Record) error {
	_, err := d.InsertApproval(ctx, Approval{
		ID:          rec.ID,
		TaskID:      rec.TaskID,
		SessionID:   rec.SessionID,
		RunID:       rec.RunID,
		ToolCallID:  rec.ToolCallID,
		ToolName:    rec.ToolName,
		Title:       rec.Title,
		PayloadJSON: rec.Payload,
		OptionsJSON: rec.OptionsJSON,
		State:       ApprovalState(rec.State),
		Decision:    rec.Decision,
		ResolvedBy:  rec.ResolvedBy,
		RequestedAt: rec.RequestedAt,
		ResolvedAt:  rec.ResolvedAt,
	})
	return err
}

func (d *DB) ResolveApprovalRecord(ctx context.Context, id string, state approval.State, decision, resolvedBy string, resolvedAt int64) (approval.Record, bool, error) {
	a, won, err := d.ResolveApprovalAtomic(ctx, id, ApprovalState(state), decision, resolvedBy, resolvedAt)
	if err != nil {
		return approval.Record{}, false, err
	}
	return approvalToRecord(a), won, nil
}

func (d *DB) GetApprovalRecord(ctx context.Context, id string) (approval.Record, bool, error) {
	a, err := d.GetApproval(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return approval.Record{}, false, nil
	}
	if err != nil {
		return approval.Record{}, false, err
	}
	return approvalToRecord(a), true, nil
}

func approvalToRecord(a Approval) approval.Record {
	return approval.Record{
		ID:          a.ID,
		TaskID:      a.TaskID,
		SessionID:   a.SessionID,
		RunID:       a.RunID,
		ToolCallID:  a.ToolCallID,
		ToolName:    a.ToolName,
		Title:       a.Title,
		Payload:     a.PayloadJSON,
		OptionsJSON: a.OptionsJSON,
		State:       approval.State(a.State),
		Decision:    a.Decision,
		ResolvedBy:  a.ResolvedBy,
		RequestedAt: a.RequestedAt,
		ResolvedAt:  a.ResolvedAt,
	}
}

// --- Review Comments ---

func (d *DB) CreateReviewComment(ctx context.Context, c ReviewComment) (ReviewComment, error) {
	if c.TaskID == "" {
		return ReviewComment{}, errors.New("codedb: review comment task_id is required")
	}
	if c.FilePath == "" {
		return ReviewComment{}, errors.New("codedb: review comment file_path is required")
	}
	if c.ID == "" {
		c.ID = GenerateID()
	}
	if c.Source == "" {
		c.Source = ReviewCommentSourceUser
	}
	if c.Status == "" {
		c.Status = ReviewCommentStatusDraft
	}
	now := nowMillis()
	if c.CreatedAt == 0 {
		c.CreatedAt = now
	}
	if c.UpdatedAt == 0 {
		c.UpdatedAt = c.CreatedAt
	}

	_, err := d.db.ExecContext(ctx, `
INSERT INTO review_comments (id, task_id, session_id, file_path, side, start_line, end_line, snippet, snippet_hash, body, source, status, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.TaskID, nullableString(c.SessionID), c.FilePath, c.Side,
		c.StartLine, c.EndLine, c.Snippet, c.SnippetHash, c.Body,
		string(c.Source), string(c.Status), c.CreatedAt, c.UpdatedAt,
	)
	if err != nil {
		return ReviewComment{}, err
	}
	return c, nil
}

func (d *DB) UpdateReviewComment(ctx context.Context, c ReviewComment) error {
	if c.ID == "" {
		return errors.New("codedb: review comment id is required")
	}
	if c.UpdatedAt == 0 {
		c.UpdatedAt = nowMillis()
	}
	res, err := d.db.ExecContext(ctx, `
UPDATE review_comments SET
    session_id = ?,
    file_path = ?,
    side = ?,
    start_line = ?,
    end_line = ?,
    snippet = ?,
    snippet_hash = ?,
    body = ?,
    source = ?,
    status = ?,
    updated_at = ?
WHERE id = ?`,
		nullableString(c.SessionID), c.FilePath, c.Side,
		c.StartLine, c.EndLine, c.Snippet, c.SnippetHash, c.Body,
		string(c.Source), string(c.Status), c.UpdatedAt, c.ID,
	)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func scanReviewComment(scanner interface{ Scan(...any) error }, c *ReviewComment) error {
	var sessionID sql.NullString
	var source, status string
	if err := scanner.Scan(
		&c.ID, &c.TaskID, &sessionID, &c.FilePath, &c.Side,
		&c.StartLine, &c.EndLine, &c.Snippet, &c.SnippetHash, &c.Body,
		&source, &status, &c.CreatedAt, &c.UpdatedAt,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	c.SessionID = sessionID.String
	c.Source = ReviewCommentSource(source)
	c.Status = ReviewCommentStatus(status)
	return nil
}

func (d *DB) GetReviewComment(ctx context.Context, id string) (ReviewComment, error) {
	var c ReviewComment
	row := d.db.QueryRowContext(ctx, `
SELECT id, task_id, session_id, file_path, side, start_line, end_line, snippet, snippet_hash, body, source, status, created_at, updated_at
FROM review_comments WHERE id = ?`, id)
	err := scanReviewComment(row, &c)
	return c, err
}

func (d *DB) ListReviewCommentsByTask(ctx context.Context, taskID string) ([]ReviewComment, error) {
	rows, err := d.db.QueryContext(ctx, `
SELECT id, task_id, session_id, file_path, side, start_line, end_line, snippet, snippet_hash, body, source, status, created_at, updated_at
FROM review_comments WHERE task_id = ? ORDER BY created_at ASC, id ASC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReviewComment
	for rows.Next() {
		var c ReviewComment
		if err := scanReviewComment(rows, &c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
