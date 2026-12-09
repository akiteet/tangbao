package codedb

import (
	"context"
	"database/sql"
	"strings"
)

type TaskListing struct {
	Task            Task
	Workspace       Workspace
	Sessions        []TaskSession
	PendingApproval bool
}

// ListTaskDetails reads both the task index and its ordered tabs from the same
// SQLite snapshot. Tasks with no sessions are valid (including shell-only tasks).
func (d *DB) ListTaskDetails(ctx context.Context, projectID string, includeArchived bool) ([]TaskListing, error) {
	var filters []string
	var args []any
	if projectID != "" {
		filters = append(filters, "t.project_id = ?")
		args = append(args, projectID)
	}
	if !includeArchived {
		filters = append(filters, "t.archived = 0")
	}
	var where string
	if len(filters) > 0 {
		where = " WHERE " + strings.Join(filters, " AND ")
	}

	return d.taskDetails(ctx, where, args)
}

func (d *DB) TaskDetail(ctx context.Context, id string) (TaskListing, error) {
	list, err := d.taskDetails(ctx, " WHERE t.id = ?", []any{id})
	if err != nil {
		return TaskListing{}, err
	}
	if len(list) == 0 {
		return TaskListing{}, ErrNotFound
	}
	return list[0], nil
}

func (d *DB) taskDetails(ctx context.Context, where string, args []any) ([]TaskListing, error) {
	tx, err := d.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `
SELECT t.id,t.project_id,t.workspace_id,COALESCE(t.parent_task_id,''),t.title,t.goal,
       t.status,t.archived,t.active_session_id,t.final_summary_json,t.created_at,t.updated_at,
       w.id,w.project_id,w.cwd,w.kind,w.ownership,w.git_branch,w.base_commit,w.created_at,w.archived_at,
       EXISTS(SELECT 1 FROM approvals a WHERE a.task_id=t.id AND a.state='pending')
FROM tasks t JOIN workspaces w ON w.id=t.workspace_id`+where+`
ORDER BY t.updated_at DESC,t.created_at DESC,t.id ASC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []TaskListing
	index := make(map[string]int)
	for rows.Next() {
		var item TaskListing
		t, w := &item.Task, &item.Workspace
		if err := rows.Scan(&t.ID, &t.ProjectID, &t.WorkspaceID, &t.ParentTaskID, &t.Title, &t.Goal,
			&t.Status, &t.Archived, &t.ActiveSessionID, &t.FinalSummaryJSON, &t.CreatedAt, &t.UpdatedAt,
			&w.ID, &w.ProjectID, &w.Cwd, &w.Kind, &w.Ownership, &w.GitBranch, &w.BaseCommit, &w.CreatedAt, &w.ArchivedAt, &item.PendingApproval); err != nil {
			return nil, err
		}
		index[t.ID] = len(list)
		list = append(list, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sessions, err := tx.QueryContext(ctx, `
SELECT s.id,s.task_id,s.title,s.role,s.engine_id,s.provider_id,s.model,s.tab_kind,s.history_prefix,
       s.external_session_ref,s.can_resume,s.status,s.stop_reason,s.unread,s.created_at,s.updated_at
FROM task_sessions s JOIN tasks t ON t.id=s.task_id`+where+`
ORDER BY s.task_id,s.created_at,s.id`, args...)
	if err != nil {
		return nil, err
	}
	defer sessions.Close()
	for sessions.Next() {
		var tab TaskSession
		if err := scanSession(sessions, &tab); err != nil {
			return nil, err
		}
		item := &list[index[tab.TaskID]]
		item.Sessions = append(item.Sessions, tab)
	}
	if err := sessions.Err(); err != nil {
		return nil, err
	}
	return list, tx.Commit()
}
