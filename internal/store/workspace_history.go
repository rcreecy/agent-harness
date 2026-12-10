package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

type WorkspaceHistoryEvent struct {
	ID              string `json:"event_id"`
	Kind            string `json:"kind"`
	CreatedAt       string `json:"created_at"`
	From            string `json:"from,omitempty"`
	To              string `json:"to,omitempty"`
	Reason          string `json:"reason,omitempty"`
	Version         *int   `json:"version,omitempty"`
	CleanupAttempts *int   `json:"cleanup_attempts,omitempty"`
	RetryAt         string `json:"retry_at,omitempty"`
	Pinned          *bool  `json:"retention_pinned,omitempty"`
}

func (event *WorkspaceHistoryEvent) readWorkspaceHistoryPayload(raw sql.NullString, w Workspace) error {
	type details struct {
		ProjectID   string `json:"project_id"`
		WorkspaceID string `json:"workspace_id"`
		WorkspaceHistoryEvent
	}
	var payload struct {
		details
		MissionID string  `json:"mission_id"`
		Result    details `json:"result"`
	}
	if !raw.Valid || json.Unmarshal([]byte(raw.String), &payload) != nil {
		return errors.New("workspace history event is unreadable")
	}
	observed := payload.details
	if event.Kind != "WORKSPACE_TRANSITION" {
		if payload.MissionID != w.MissionID {
			return errors.New("workspace history event has an inconsistent mission binding")
		}
		observed = payload.Result
	}
	legacyReservation := event.Kind == "WORKSPACE_RESERVED" && observed.ProjectID == ""
	if observed.WorkspaceID != w.ID || (!legacyReservation && observed.ProjectID != w.ProjectID) {
		return errors.New("workspace history event has an inconsistent workspace binding")
	}
	event.From, event.To, event.Reason = observed.From, observed.To, observed.Reason
	event.Version, event.CleanupAttempts, event.RetryAt = observed.Version, observed.CleanupAttempts, observed.RetryAt
	event.Pinned = observed.Pinned
	return nil
}

type WorkspaceHistory struct {
	WorkspaceID string                  `json:"workspace_id"`
	State       string                  `json:"state"`
	Version     int                     `json:"version"`
	Attempts    int                     `json:"cleanup_attempts"`
	RetryAt     string                  `json:"retry_at,omitempty"`
	Pinned      bool                    `json:"retention_pinned"`
	Events      []WorkspaceHistoryEvent `json:"events"`
	Truncated   bool                    `json:"truncated"`
}

// CoordinatorWorkspaceHistory reports durable events for the exact workspace,
// including removed workspaces. It does not reobserve Git or the filesystem.
func (s *Store) CoordinatorWorkspaceHistory(grant CoordinatorGrant, id string) (WorkspaceHistory, error) {
	if err := validateCoordinatorIdentifier("workspace", id); err != nil {
		return WorkspaceHistory{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return WorkspaceHistory{}, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return WorkspaceHistory{}, err
	}
	w, err := readScopedWorkspace(tx, s.workspaceReadColumns(), grant, id)
	if err != nil {
		return WorkspaceHistory{}, err
	}
	const limit = 16
	rows, err := tx.QueryContext(ctx, `SELECT id,kind,created_at,
		CASE WHEN json_valid(payload) AND length(CAST(payload AS BLOB))<=8192 THEN payload END
		FROM events WHERE kind IN ('WORKSPACE_TRANSITION','WORKSPACE_RESERVED','WORKSPACE_RETENTION_CHANGED')
		AND CASE WHEN json_valid(payload) THEN coalesce(json_extract(payload,'$.workspace_id'),json_extract(payload,'$.result.workspace_id')) END=?
		ORDER BY rtrim(created_at,'Z') DESC,rowid DESC LIMIT ?`, id, limit+1)
	if err != nil {
		return WorkspaceHistory{}, err
	}
	defer rows.Close()
	result := WorkspaceHistory{WorkspaceID: w.ID, State: w.State, Version: w.Version, Attempts: w.Attempts,
		RetryAt: w.RetryAt, Pinned: w.Pinned, Events: make([]WorkspaceHistoryEvent, 0, limit)}
	for rows.Next() {
		if len(result.Events) == limit {
			result.Truncated = true
			break
		}
		var event WorkspaceHistoryEvent
		var payload sql.NullString
		if err := rows.Scan(&event.ID, &event.Kind, &event.CreatedAt, &payload); err != nil {
			return WorkspaceHistory{}, err
		}
		if err := event.readWorkspaceHistoryPayload(payload, w); err != nil {
			return WorkspaceHistory{}, err
		}
		result.Events = append(result.Events, event)
	}
	return result, rows.Err()
}
