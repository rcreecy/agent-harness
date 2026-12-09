package store

import (
	"errors"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/nativequeue"
)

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
