package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/nativequeue"
)

// MaxFreshReceiptWait bounds the complete read, including final revalidation.
const MaxFreshReceiptWait = 30 * time.Second

// DirectiveStatus reads the delivery record for a current assignment. A queued
// message ID is a receipt input, not proof that execution or acceptance passed.
func (s *Store) DirectiveStatus(projectID string, a core.Assignment, outboxID string) (map[string]string, error) {
	return s.directiveStatus(context.Background(), projectID, a, outboxID, true, false, nil)
}

// HistoricalDirectiveStatus supplies exact readback after an assignment has
// been released. It is used by the operator-scoped canary lifecycle.
func (s *Store) HistoricalDirectiveStatus(projectID string, a core.Assignment, outboxID string) (map[string]string, error) {
	return s.directiveStatus(context.Background(), projectID, a, outboxID, false, false, nil)
}

// DirectiveStatusForWorker reads delivery and task context under the same
// exact binding so a replacement or stale outbox cannot disclose the context.
func (s *Store) DirectiveStatusForWorker(projectID string, a core.Assignment, outboxID string) (map[string]any, error) {
	return s.workerDirectiveStatus(context.Background(), projectID, a, outboxID, false)
}

// AwaitFreshDirectiveReceipt observes only the original fresh execution's durable
// receipt. Each read is a new snapshot; no SQLite transaction is held while waiting.
func (s *Store) AwaitFreshDirectiveReceipt(projectID string, a core.Assignment, outboxID string, wait time.Duration) (map[string]any, error) {
	if wait < time.Millisecond || wait > MaxFreshReceiptWait {
		return nil, errors.New("fresh receipt wait must be positive and bounded")
	}
	ctx, cancelWait := context.WithTimeout(context.Background(), wait)
	defer cancelWait()
	deadline, _ := ctx.Deadline()
	interval := min(500*time.Millisecond, wait/3)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		result, err := s.workerDirectiveStatus(readCtx, projectID, a, outboxID, true)
		cancel()
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if result["queued_message_id"] != nil {
			result["receipt_wait"] = "OBSERVED"
			return result, nil
		}
		if (result["state"] != "PENDING" && result["state"] != "UNKNOWN") || result["task_context_status"] == "UNAVAILABLE" {
			result["receipt_wait"] = "NOT_PENDING"
			return result, nil
		}
		// Return the final fresh observation instead of starting another
		// read that cannot finish within the advertised deadline.
		if time.Until(deadline) <= interval {
			result["receipt_wait"] = "EXPIRED"
			return result, nil
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (s *Store) workerDirectiveStatus(ctx context.Context, projectID string, a core.Assignment, outboxID string, freshOnly bool) (map[string]any, error) {
	var task DirectiveTaskContext
	delivery, err := s.directiveStatus(ctx, projectID, a, outboxID, true, freshOnly, &task)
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

func (s *Store) directiveStatus(ctx context.Context, projectID string, a core.Assignment, outboxID string, requireLive, freshOnly bool, task *DirectiveTaskContext) (map[string]string, error) {
	if err := validateBoundedIdentifier("outbox", outboxID); err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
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
	if freshOnly {
		pending, _, err := readRestoreCustody(tx)
		if err != nil || pending {
			return nil, errors.New("fresh receipt wait requires reconciled restore custody")
		}
		var started, digest sql.NullString
		err = tx.QueryRow(`SELECT f.started_turn_id,f.start_directive_digest FROM fresh_writer_contexts f
			JOIN native_worker_provisions p ON p.id=f.reservation_id
			JOIN tasks t ON t.id=? AND t.mission_id=p.mission_id
			JOIN sessions s ON s.id=p.native_session_id AND s.project_id=p.project_id AND s.role=p.role
			WHERE f.outbox_id=? AND f.generation=? AND p.project_id=? AND p.native_session_id=?
			AND p.state='OBSERVED' AND s.status='ENROLLED' AND p.role=t.required_role`,
			a.TaskID, outboxID, a.Generation, projectID, a.SessionID).Scan(&started, &digest)
		if err != nil || !digest.Valid || !strings.HasPrefix(digest.String, "sha256:") || !validObservationDigest(strings.TrimPrefix(digest.String, "sha256:")) {
			return nil, errors.New("receipt wait requires the exact fresh execution intent")
		}
		if started.Valid {
			if !nativequeue.ValidThreadID(started.String) || started.String == "00000000-0000-0000-0000-000000000000" ||
				directive.ReceiptKind != "native_turn" || directive.QueuedMessageID != started.String {
				return nil, errors.New("fresh receipt does not match the original native turn")
			}
		} else if directive.QueuedMessageID != "" || directive.ReceiptKind != "" {
			return nil, errors.New("fresh receipt is not durably bound to the original native turn")
		}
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
