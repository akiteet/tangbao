package codedb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// MigrateLegacyNativeTasks idempotently migrates the legacy native.code.tasks
// JSON array and legacy project list into code.db (projects, workspaces with
// kind=main_dir & ownership=user, tasks, and initial implementer task_sessions).
// Running it multiple times produces zero duplicate rows and never overwrites
// existing migrated tasks.
func (d *DB) MigrateLegacyNativeTasks(ctx context.Context, rawTasksJSON string, legacyProjects []LegacyProject) (MigrationReport, error) {
	var report MigrationReport
	err := d.write(ctx, func(tx *sql.Tx) error { return migrateLegacy(ctx, tx, rawTasksJSON, legacyProjects, &report) })
	if err != nil {
		return MigrationReport{}, err
	}
	return report, nil
}

// ImportLegacyOnce commits the import marker and imported records together.
// The source is only opened on first use of this code.db.
func (d *DB) ImportLegacyOnce(ctx context.Context, source func() (string, []LegacyProject, error)) error {
	return d.write(ctx, func(tx *sql.Tx) error {
		var done bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM native_import)").Scan(&done); err != nil {
			return err
		}
		if done {
			return nil
		}
		raw, projects, err := source()
		if err != nil {
			return err
		}
		if err := migrateLegacy(ctx, tx, raw, projects, &MigrationReport{}); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO native_import(id) VALUES(1)")
		return err
	})
}

func migrateLegacy(ctx context.Context, tx *sql.Tx, rawTasksJSON string, legacyProjects []LegacyProject, report *MigrationReport) error {
	var legacyTasks []LegacyTask
	if trimmed := strings.TrimSpace(rawTasksJSON); trimmed != "" && trimmed != "null" {
		if err := json.Unmarshal([]byte(trimmed), &legacyTasks); err != nil {
			return fmt.Errorf("codedb: parse legacy native.code.tasks JSON: %w", err)
		}
	}

	now := nowMillis()
	ensureProjectAndWorkspace := func(rootPath, name, preferredID string, createdAt, lastOpenedAt int64) (projectID string, workspaceID string, err error) {
		cleaned := cleanPath(rootPath)
		if cleaned == "" {
			return "", "", errors.New("codedb: empty project path during migration")
		}
		if strings.TrimSpace(name) == "" {
			name = filepath.Base(cleaned)
		}
		if createdAt == 0 {
			createdAt = now
		}
		if lastOpenedAt == 0 {
			lastOpenedAt = createdAt
		}

		// Look up existing project by root_path.
		err = tx.QueryRowContext(ctx, "SELECT id FROM projects WHERE root_path = ?", cleaned).Scan(&projectID)
		if errors.Is(err, sql.ErrNoRows) {
			projectID = strings.TrimSpace(preferredID)
			if projectID == "" {
				projectID = GenerateID()
			}
			if _, err := tx.ExecContext(ctx, `
INSERT INTO projects (id, root_path, name, verify_commands_json, last_opened_at, created_at)
VALUES (?, ?, ?, '[]', ?, ?)`,
				projectID, cleaned, name, lastOpenedAt, createdAt,
			); err != nil {
				return "", "", err
			}
			report.ProjectsCreated++
		} else if err != nil {
			return "", "", err
		}

		// Look up existing main workspace for (projectID, cleaned).
		err = tx.QueryRowContext(ctx,
			"SELECT id FROM workspaces WHERE project_id = ? AND cwd = ? ORDER BY created_at ASC LIMIT 1",
			projectID, cleaned,
		).Scan(&workspaceID)
		if errors.Is(err, sql.ErrNoRows) {
			workspaceID = GenerateID()
			if _, err := tx.ExecContext(ctx, `
INSERT INTO workspaces (id, project_id, cwd, kind, ownership, git_branch, base_commit, created_at, archived_at)
VALUES (?, ?, ?, ?, ?, '', '', ?, 0)`,
				workspaceID, projectID, cleaned,
				string(WorkspaceKindMainDir), string(WorkspaceOwnershipUser),
				createdAt,
			); err != nil {
				return "", "", err
			}
			report.WorkspacesCreated++
		} else if err != nil {
			return "", "", err
		}

		return projectID, workspaceID, nil
	}

	// 1. Migrate legacy projects first so their names and timestamps are preserved.
	for _, lp := range legacyProjects {
		if strings.TrimSpace(lp.RootPath) == "" {
			continue
		}
		if _, _, err := ensureProjectAndWorkspace(lp.RootPath, lp.Name, lp.ID, lp.CreatedAt, lp.LastOpenedAt); err != nil {
			return err
		}
	}

	// 2. Migrate legacy tasks (deduplicated by task ID).
	seen := make(map[string]bool, len(legacyTasks))
	for _, lt := range legacyTasks {
		taskID := strings.TrimSpace(lt.ID)
		if taskID == "" || seen[taskID] {
			continue
		}
		seen[taskID] = true

		projectPath := cleanPath(lt.ProjectPath)
		if projectPath == "" {
			// Skip malformed legacy tasks without a project path.
			continue
		}

		createdAt := lt.CreatedAt
		if createdAt == 0 {
			createdAt = now
		}

		projectID, workspaceID, err := ensureProjectAndWorkspace(projectPath, "", "", createdAt, createdAt)
		if err != nil {
			return err
		}

		// Skip legacy tasks that were previously deleted (tombstoned).
		var tombstoned int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM deleted_tasks WHERE id = ?", taskID).Scan(&tombstoned); err != nil {
			return err
		}
		if tombstoned > 0 {
			report.TasksSkipped++
			continue
		}

		// Check if task already exists in code.db.
		var existing int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM tasks WHERE id = ?", taskID).Scan(&existing); err != nil {
			return err
		}
		if existing > 0 {
			report.TasksSkipped++
			continue
		}

		title := strings.TrimSpace(lt.Title)
		if title == "" {
			title = "未命名任务"
		}
		tabID := strings.TrimSpace(lt.TabID)
		if tabID == "" {
			tabID = "code:" + taskID
		}

		if _, err := tx.ExecContext(ctx, `
INSERT INTO tasks (id, project_id, workspace_id, parent_task_id, title, goal, status, archived, active_session_id, created_at, updated_at)
VALUES (?, ?, ?, NULL, ?, '', 'idle', ?, ?, ?, ?)`,
			taskID, projectID, workspaceID, title, boolToInt(lt.Archived), tabID, createdAt, createdAt,
		); err != nil {
			return err
		}
		report.TasksMigrated++

		// Create initial implementer task_session preserving tabId, engineId, providerId, model.
		var sessionExists int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM task_sessions WHERE id = ?", tabID).Scan(&sessionExists); err != nil {
			return err
		}
		if sessionExists == 0 {
			if _, err := tx.ExecContext(ctx, `
INSERT INTO task_sessions (id, task_id, role, engine_id, provider_id, model, external_session_ref, can_resume, status, stop_reason, unread, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, 1, 'idle', '', 0, ?, ?)`,
				tabID, taskID, string(SessionRoleImplementer),
				strings.TrimSpace(lt.EngineID), strings.TrimSpace(lt.ProviderID), strings.TrimSpace(lt.Model),
				tabID, createdAt, createdAt,
			); err != nil {
				return err
			}
			report.SessionsCreated++
		}
	}

	return nil
}
