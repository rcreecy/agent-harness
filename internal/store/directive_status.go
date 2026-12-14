package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"agent-harness/internal/core"
)

// DirectiveStatus reads the delivery record for a current assignment. A queued
// message ID is a receipt input, not proof that execution or acceptance passed.
func (s *Store) DirectiveStatus(projectID string, a core.Assignment, outboxID string) (map[string]string, error) {
	return s.directiveStatus(projectID, a, outboxID, true, nil)
}

// HistoricalDirectiveStatus supplies exact readback after an assignment has
// been released. It is used by the operator-scoped canary lifecycle.
func (s *Store) HistoricalDirectiveStatus(projectID string, a core.Assignment, outboxID string) (map[string]string, error) {
	return s.directiveStatus(projectID, a, outboxID, false, nil)
}

// DirectiveStatusForWorker reads delivery and task context under the same
// exact binding so a replacement or stale outbox cannot disclose the context.
func (s *Store) DirectiveStatusForWorker(projectID string, a core.Assignment, outboxID string) (map[string]any, error) {
	var task DirectiveTaskContext
	delivery, err := s.directiveStatus(projectID, a, outboxID, true, &task)
	if err != nil {
		return nil, err
	}
	if queue := delivery["queued_message_id"]; queue != "" {
		// This binds the cooperative receipt to the observed queue record.
		// It is distinct from the digest of the produced artifact.
		delivery["receipt_digest"] = directiveReceiptDigest(projectID, a, outboxID, queue)
	}
	result := make(map[string]any, len(delivery)+1)
	for field, value := range delivery {
		result[field] = value
	}
	if task.RequiredGate != "" {
		result["task_context"] = task
	}
	return result, nil
}

func directiveReceiptDigest(projectID string, a core.Assignment, outboxID, queue string) string {
	return "sha256:" + hashDeliveryReceipt(projectID, a.TaskID, a.ID, a.Generation, a.SessionID, outboxID, queue, "")
}

func (s *Store) directiveStatus(projectID string, a core.Assignment, outboxID string, requireLive bool, task *DirectiveTaskContext) (map[string]string, error) {
	if err := validateBoundedIdentifier("outbox", outboxID); err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if requireLive {
		if _, err := assignmentTaskState(tx, projectID, a); err != nil {
			return nil, err
		}
	} else {
		var exists bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM assignments a JOIN tasks t ON t.id=a.task_id
			JOIN missions m ON m.id=t.mission_id WHERE a.id=? AND a.task_id=? AND a.session_id=?
			AND a.generation=? AND m.project_id=?)`, a.ID, a.TaskID, a.SessionID, a.Generation, projectID).Scan(&exists); err != nil {
			return nil, err
		}
		if !exists {
			return nil, errors.New("historical directive scope could not be verified")
		}
	}
	directive, state, err := readDirectiveBinding(tx, outboxID)
	if err != nil {
		return nil, err
	}
	if !directive.matches(projectID, a) {
		return nil, errors.New("directive is not bound to this assignment")
	}
	result := map[string]string{
		"project_id": projectID, "task_id": a.TaskID, "assignment_id": a.ID, "session_id": a.SessionID,
		"generation": fmt.Sprint(a.Generation), "outbox_id": outboxID, "state": state,
	}
	if (state == "SUBMITTED_UNKNOWN" || state == "DELIVERED_UNKNOWN" || state == "DELIVERED") &&
		validateBoundedIdentifier("queued message", directive.QueuedMessageID) == nil {
		result["queued_message_id"] = directive.QueuedMessageID
		if directive.ReceiptKind == "native_turn" {
			result["receipt_kind"] = directive.ReceiptKind
			result["native_turn_id"] = directive.QueuedMessageID
		}
	}
	if task != nil {
		context, contextErr := readWorkerDirectiveContext(tx, a, outboxID)
		if contextErr != nil || context.RequiredGate == "" || (context.RequiredGate == CommittedArtifactGate && context.Artifact == nil) {
			// Keep a valid receipt reachable even when old task metadata is
			// unusable. No malformed or partial context is sent to the model.
			result["task_context_status"] = "UNAVAILABLE"
		} else {
			*task = context
		}
	}
	return result, nil
}

type directiveBinding struct {
	ProjectID       string `json:"project_id"`
	TaskID          string `json:"task_id"`
	AssignmentID    string `json:"assignment_id"`
	SessionID       string `json:"session_id"`
	Generation      int    `json:"generation"`
	QueuedMessageID string `json:"queued_message_id"`
	ReceiptKind     string `json:"receipt_kind,omitempty"`
}

func (d directiveBinding) matches(projectID string, a core.Assignment) bool {
	return d.ProjectID == projectID && d.TaskID == a.TaskID && d.AssignmentID == a.ID && d.SessionID == a.SessionID && d.Generation == a.Generation
}

func readDirectiveBinding(tx *sql.Tx, outboxID string) (directiveBinding, string, error) {
	var payload, state string
	var uniqueKeys bool
	err := tx.QueryRow(`WITH candidate AS (
			SELECT CASE WHEN length(CAST(payload AS BLOB))<=? AND json_valid(payload) THEN payload ELSE '{}' END AS bounded,
				state FROM outbox WHERE id=? AND kind='TASK_DIRECTIVE'
		)
		SELECT bounded,state,(SELECT count(*)=count(DISTINCT key) FROM json_each(bounded)) FROM candidate`,
		maxCompletionDirectiveBytes, outboxID).Scan(&payload, &state, &uniqueKeys)
	if errors.Is(err, sql.ErrNoRows) {
		return directiveBinding{}, "", errors.New("task directive outbox item not found")
	}
	if err != nil {
		return directiveBinding{}, "", err
	}
	var directive directiveBinding
	if !uniqueKeys || json.Unmarshal([]byte(payload), &directive) != nil {
		return directiveBinding{}, "", errors.New("task directive binding is malformed")
	}
	return directive, state, nil
}
