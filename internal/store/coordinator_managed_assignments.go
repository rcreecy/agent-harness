package store

import (
	"context"
	"database/sql"
	"time"
)

// ManagedAssignmentReadback describes persisted ownership and delivery.
// It conveys no current runtime observation or authority to change the worker.
type ManagedAssignmentReadback struct {
	TaskID          string                    `json:"task_id"`
	AssignmentID    string                    `json:"assignment_id"`
	SessionID       string                    `json:"session_id"`
	WorkspaceID     string                    `json:"workspace_id"`
	Generation      int                       `json:"generation"`
	AssignmentState string                    `json:"assignment_state"`
	TaskState       string                    `json:"task_state"`
	DeliveryState   string                    `json:"delivery_state"`
	OriginalGrant   int                       `json:"original_grant_version"`
	Capture         *ManagedAssignmentCapture `json:"capture,omitempty"`
}

// ManagedAssignmentCapture identifies the version for planning a fresh Git
// handoff. State and revision describe the database, without observing Git.
type ManagedAssignmentCapture struct {
	State           string `json:"state"`
	ExpectedVersion int    `json:"expected_version"`
	Revision        string `json:"revision,omitempty"`
}

func (s *Store) CoordinatorManagedAssignments(grant CoordinatorGrant) ([]ManagedAssignmentReadback, bool, error) {
	const limit = 8
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return nil, false, err
	}
	rows, err := tx.QueryContext(ctx, nativeDirectiveBindings+`
		SELECT t.id,a.id,a.session_id,w.id,a.generation,a.state,t.state,
		CASE WHEN count(d.id)=1 THEN min(d.state) ELSE 'UNKNOWN' END,p.grant_version,
		CASE WHEN ?4 AND w.strategy='GIT_WORKTREE' AND a.state='HANDOFF' AND t.state='VERIFYING'
			AND count(d.id)=1 AND min(d.state)='DELIVERED'
			AND EXISTS(SELECT 1 FROM fresh_writer_contexts f WHERE f.reservation_id=p.id AND f.generation=a.generation)
			THEN t.version ELSE 0 END
		FROM workspace_native_writers ww JOIN native_worker_provisions p ON p.id=ww.reservation_id
		JOIN workspaces w ON w.id=ww.workspace_id AND w.project_id=p.project_id AND w.mission_id=p.mission_id
		JOIN assignments a ON a.id=ww.assignment_id AND a.task_id=ww.task_id AND a.session_id=p.native_session_id
		JOIN tasks t ON t.id=a.task_id AND t.mission_id=p.mission_id AND t.generation=a.generation
		LEFT JOIN directive_bindings d ON d.assignment_id=a.id AND d.project_id=p.project_id AND d.mission_id=p.mission_id
		WHERE p.project_id=?1 AND p.mission_id=?2 AND p.state='OBSERVED' AND p.role='implementation'
		AND a.state IN ('CLAIMED','ACTIVE','HANDOFF')
		GROUP BY t.id,a.id,a.session_id,w.id,a.generation,a.state,t.state,p.grant_version
		ORDER BY a.id LIMIT ?3`, grant.ProjectID, grant.MissionID, limit+1, grant.AllowWorkspaceCapture)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var items []ManagedAssignmentReadback
	var truncated bool
	for rows.Next() {
		if len(items) == limit {
			truncated = true
			break
		}
		var item ManagedAssignmentReadback
		var captureVersion int
		if err := rows.Scan(&item.TaskID, &item.AssignmentID, &item.SessionID, &item.WorkspaceID, &item.Generation,
			&item.AssignmentState, &item.TaskState, &item.DeliveryState, &item.OriginalGrant, &captureVersion); err != nil {
			return nil, false, err
		}
		if captureVersion > 0 {
			item.Capture = &ManagedAssignmentCapture{State: "UNCONFIRMED", ExpectedVersion: captureVersion}
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if err := rows.Close(); err != nil {
		return nil, false, err
	}
	for _, item := range items {
		if item.Capture == nil {
			continue
		}
		version := item.Capture.ExpectedVersion
		_, capture, found, err := coordinatorWorkspaceCaptureReplay(tx, grant, item.WorkspaceID, item.TaskID, version)
		if err != nil {
			continue
		}
		if found {
			if reviewRevisionPattern.MatchString(capture.Revision) && (capture.State == "PENDING" || capture.State == "PRESERVED") {
				item.Capture.State, item.Capture.Revision = capture.State, capture.Revision
			}
		} else if _, err := coordinatorWorkspaceCaptureSource(tx, grant, item.WorkspaceID, item.TaskID, version); err == nil {
			item.Capture.State = "NOT_RESERVED"
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	return items, truncated, nil
}
