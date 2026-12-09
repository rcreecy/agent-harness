package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/nativequeue"
)

// CoordinatorDefiniteDirectiveFailures lets a replacement coordinator recover
// pending retry choices from its exact native grant without transcript history.
func (s *Store) CoordinatorDefiniteDirectiveFailures(grant CoordinatorGrant) ([]map[string]any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := requireCoordinatorDispatch(tx, grant, ""); err != nil {
		return nil, err
	}
	if grant.NativeSocket == "" {
		return nil, errors.New("prelaunch retry readback requires a bound runtime grant")
	}
	rows, err := tx.QueryContext(ctx, nativeDirectiveBindings+`
		SELECT d.id,d.task_id,d.generation,
		  EXISTS(SELECT 1 FROM idempotency WHERE scope=?1||d.assignment_id AND request_id='once'),
		  NOT (`+noWorkerDispatchHold+`)
		FROM directive_bindings d JOIN assignments a ON a.id=d.assignment_id
		JOIN tasks t ON t.id=d.task_id AND t.generation=d.generation AND t.state='ASSIGNED'
		JOIN sessions s ON s.id=a.session_id AND s.project_id=d.project_id AND s.status='ENROLLED' AND s.role=t.required_role
		WHERE d.state='FAILED_DEFINITE' AND d.assignment_state='CLAIMED' AND d.project_id=?2 AND d.mission_id=?3
		  AND EXISTS(SELECT 1 FROM native_worker_provisions p WHERE `+observedNativeWorkerBinding+`
		    AND p.mission_id=d.mission_id AND p.grant_version=?4 AND p.coordinator_session_id=?5)
		ORDER BY d.created_at DESC,d.id LIMIT 10`, nativeDirectiveRetryScope, grant.ProjectID, grant.MissionID, grant.Version, grant.SessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var outbox, task string
		var generation int
		var reserved, held bool
		if err := rows.Scan(&outbox, &task, &generation, &reserved, &held); err != nil {
			return nil, err
		}
		items = append(items, map[string]any{"outbox_id": outbox, "task_id": task, "generation": generation, "retry_reserved": reserved, "worker_held": held})
	}
	return items, rows.Err()
}

// RecordDefiniteDirectiveFailure preserves adapter evidence that the queue
// process never started. Callers hold the dispatch lock across the attempt.
func (s *Store) RecordDefiniteDirectiveFailure(projectID string, assignment core.Assignment, outboxID string, failure error) error {
	if !nativequeue.NotStarted(failure) {
		return errors.New("definite delivery failure requires adapter evidence that the queue process did not start")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := assignmentTaskState(tx, projectID, assignment); err != nil {
		return err
	}
	directive, state, err := readDirectiveBinding(tx, outboxID)
	if err != nil {
		return err
	}
	if !directive.matches(projectID, assignment) || directive.QueuedMessageID != "" || state != "PENDING" {
		return errors.New("definite delivery failure requires the exact pending directive")
	}
	result, err := tx.Exec(`UPDATE outbox SET state='FAILED_DEFINITE' WHERE id=? AND state='PENDING'`, outboxID)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		return errors.New("directive changed during failure disposition")
	}
	payload := Marshal(map[string]any{"project_id": projectID, "task_id": assignment.TaskID, "assignment_id": assignment.ID,
		"generation": assignment.Generation, "session_id": assignment.SessionID, "outbox_id": outboxID,
		"state": "FAILED_DEFINITE", "reason": "QUEUE_PROCESS_NOT_STARTED"})
	if _, err := tx.Exec(`INSERT INTO events(id,kind,task_id,assignment_id,generation,payload,created_at)
		VALUES(?,'DIRECTIVE_FAILED_DEFINITE',?,?,?,?,?)`, core.NewID(), assignment.TaskID, assignment.ID,
		assignment.Generation, payload, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) definiteNativeDirectiveFailures() (int, []map[string]string, error) {
	rows, err := s.db.Query(`SELECT id,created_at,count(*) OVER() FROM outbox
		WHERE kind='TASK_DIRECTIVE' AND state='FAILED_DEFINITE' ORDER BY created_at,id LIMIT 50`)
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	var count int
	items := []map[string]string{}
	for rows.Next() {
		var id, createdAt string
		if err := rows.Scan(&id, &createdAt, &count); err != nil {
			return 0, nil, err
		}
		items = append(items, map[string]string{"outbox_id": id, "state": "FAILED_DEFINITE", "created_at": createdAt})
	}
	return count, items, rows.Err()
}
