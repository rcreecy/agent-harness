package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"agent-harness/internal/core"
)

const nativeDirectiveRetryScope = "native-directive-retry/v1/"

var errNativeDirectiveRetryPending = errors.New("checkpoint must wait for the reserved native directive retry outcome")

// NativeDirectiveRetry is the current disposition of one reserved outbox retry.
// A native send is permitted only on a fresh ReserveDefiniteDirectiveRetry result.
type NativeDirectiveRetry struct {
	Assignment      core.Assignment `json:"assignment"`
	OutboxID        string          `json:"outbox_id"`
	Objective       string          `json:"objective"`
	State           string          `json:"state"`
	QueuedMessageID string          `json:"queued_message_id,omitempty"`
	Fresh           bool            `json:"fresh"`
	Replayed        bool            `json:"replayed"`
}

// ReadDefiniteDirectiveRetryTarget verifies the target for preflight without
// spending the retry. Fresh is always false. Replayed means it was already spent.
func (s *Store) ReadDefiniteDirectiveRetryTarget(grant CoordinatorGrant, outboxID, requestID string) (NativeDirectiveRetry, error) {
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return NativeDirectiveRetry{}, err
	}
	defer tx.Rollback()
	return readDefiniteDirectiveRetry(tx, grant, outboxID, requestID)
}

// ReserveDefiniteDirectiveRetry spends the single retry on the same assignment
// and directive before a native call. The caller holds the dispatch lock across
// reservation, the native call, and recording its outcome.
func (s *Store) ReserveDefiniteDirectiveRetry(grant CoordinatorGrant, outboxID, requestID string) (NativeDirectiveRetry, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return NativeDirectiveRetry{}, err
	}
	defer tx.Rollback()
	retry, err := readDefiniteDirectiveRetry(tx, grant, outboxID, requestID)
	if err != nil || retry.Replayed {
		return retry, err
	}
	updated, err := tx.Exec(`UPDATE outbox SET state='PENDING'
		WHERE id=? AND kind='TASK_DIRECTIVE' AND state='FAILED_DEFINITE'`, outboxID)
	if err != nil {
		return NativeDirectiveRetry{}, err
	}
	if changed, err := updated.RowsAffected(); err != nil || changed != 1 {
		return NativeDirectiveRetry{}, errors.New("native directive changed before retry reservation")
	}
	a := retry.Assignment
	now := time.Now().UTC().Format(time.RFC3339Nano)
	payload := Marshal(map[string]any{"project_id": grant.ProjectID, "mission_id": grant.MissionID,
		"coordinator_session_id": grant.SessionID, "grant_version": grant.Version, "request_id": requestID,
		"outbox_id": outboxID, "task_id": a.TaskID, "assignment_id": a.ID, "session_id": a.SessionID,
		"generation": a.Generation, "state": "PENDING", "proof": "QUEUE_PROCESS_NOT_STARTED"})
	// Use a constant key within the unique assignment scope so a different
	// request or coordinator generation cannot spend this retry again.
	if _, err := tx.Exec(`INSERT INTO idempotency(scope,request_id,payload_hash,response,created_at) VALUES(?,'once',?,?,?)`,
		nativeDirectiveRetryScope+a.ID, nativeDirectiveRetryHash(outboxID, requestID), payload, now); err != nil {
		return NativeDirectiveRetry{}, err
	}
	if _, err := tx.Exec(`INSERT INTO events(id,kind,task_id,assignment_id,generation,payload,created_at)
		VALUES(?,'DIRECTIVE_RETRY_RESERVED',?,?,?,?,?)`, core.NewID(), a.TaskID, a.ID, a.Generation, payload, now); err != nil {
		return NativeDirectiveRetry{}, err
	}
	if err := tx.Commit(); err != nil {
		return NativeDirectiveRetry{}, err
	}
	retry.State, retry.Fresh = "PENDING", true
	return retry, nil
}

func readDefiniteDirectiveRetry(tx *sql.Tx, grant CoordinatorGrant, outboxID, requestID string) (NativeDirectiveRetry, error) {
	if err := validateBoundedIdentifier("outbox", outboxID); err != nil {
		return NativeDirectiveRetry{}, err
	}
	if err := validateBoundedIdentifier("request", requestID); err != nil {
		return NativeDirectiveRetry{}, err
	}
	if err := requireCoordinatorDispatch(tx, grant, ""); err != nil {
		return NativeDirectiveRetry{}, err
	}
	if err := ensureDispatchEnabled(tx); err != nil {
		return NativeDirectiveRetry{}, err
	}
	directive, state, err := readDirectiveBinding(tx, outboxID)
	if err != nil || directive.ProjectID != grant.ProjectID {
		return NativeDirectiveRetry{}, errors.New("native directive is not available in the granted mission")
	}
	var result NativeDirectiveRetry
	var taskState, missionState string
	var taskGeneration int
	var unresolvedEffect bool
	a := &result.Assignment
	err = tx.QueryRow(`SELECT a.id,a.task_id,a.session_id,a.generation,a.state,t.state,t.generation,t.objective,m.status,
		NOT (`+noUnresolvedNativeGoalForRoute+` AND `+noUnresolvedNativeInterruptForRoute+`)
		FROM assignments a JOIN tasks t ON t.id=a.task_id JOIN missions m ON m.id=t.mission_id
		JOIN sessions s ON s.id=a.session_id AND s.project_id=m.project_id AND s.role=t.required_role AND s.status='ENROLLED'
		WHERE a.id=?1 AND a.task_id=?2 AND a.generation=?3 AND a.session_id=?4
		AND m.project_id=?5 AND m.id=?6 AND (t.required_role<>'coordinator' OR s.id=?7)
		AND (t.native_required=0 OR ?8>0)
		AND ((?8=0 AND `+noSocketNativeWorker+`) OR (?8>0 AND EXISTS (
			SELECT 1 FROM native_worker_provisions p WHERE `+observedNativeWorkerBinding+`
			AND p.mission_id=m.id AND p.grant_version=?8 AND p.coordinator_session_id=?7)))`,
		directive.AssignmentID, directive.TaskID, directive.Generation, directive.SessionID,
		grant.ProjectID, grant.MissionID, grant.SessionID, nativeGrantVersion(&grant)).
		Scan(&a.ID, &a.TaskID, &a.SessionID, &a.Generation, &a.State, &taskState, &taskGeneration, &result.Objective, &missionState, &unresolvedEffect)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !directive.matches(grant.ProjectID, *a)) {
		return NativeDirectiveRetry{}, errors.New("native directive is not bound to an enrolled target in the granted mission")
	}
	if err != nil {
		return NativeDirectiveRetry{}, err
	}
	if err := requireWritableWorkerRoute(tx, grant.ProjectID, a.SessionID, &grant); err != nil {
		return NativeDirectiveRetry{}, err
	}
	if err := requireScratchWriterPool(tx, grant, a.SessionID); err != nil {
		return NativeDirectiveRetry{}, err
	}
	result.OutboxID, result.State = outboxID, state
	if (state == "SUBMITTED_UNKNOWN" || state == "DELIVERED_UNKNOWN" || state == "DELIVERED") &&
		validateBoundedIdentifier("queued message", directive.QueuedMessageID) == nil {
		result.QueuedMessageID = directive.QueuedMessageID
	}
	var usedHash string
	err = tx.QueryRow(`SELECT payload_hash FROM idempotency WHERE scope=? AND request_id='once'`, nativeDirectiveRetryScope+a.ID).Scan(&usedHash)
	if err == nil {
		if usedHash != nativeDirectiveRetryHash(outboxID, requestID) {
			return NativeDirectiveRetry{}, errors.New("the native directive retry budget is exhausted")
		}
		result.Replayed = true
		return result, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return NativeDirectiveRetry{}, err
	}
	if missionState == core.MissionPaused {
		return NativeDirectiveRetry{}, errMissionPaused
	}
	if state != "FAILED_DEFINITE" || directive.QueuedMessageID != "" {
		return NativeDirectiveRetry{}, errors.New("native directive has no current definite prelaunch failure")
	}
	if taskState != core.Assigned || a.State != "CLAIMED" || taskGeneration != a.Generation || unresolvedEffect {
		return NativeDirectiveRetry{}, errors.New("native directive retry requires the original claim and an available target")
	}
	if err := requireTaskDispatchAvailable(tx, a.TaskID); err != nil {
		return NativeDirectiveRetry{}, err
	}
	if err := requireWorkerDispatchAvailable(tx, grant.ProjectID, a.SessionID); err != nil {
		return NativeDirectiveRetry{}, err
	}
	if err := requireNativeRepairClearance(tx, a.TaskID); err != nil {
		return NativeDirectiveRetry{}, err
	}
	var sibling bool
	if err := tx.QueryRow(nativeDirectiveBindings+`
		SELECT EXISTS(SELECT 1 FROM directive_bindings WHERE project_id=? AND assignment_id=? AND id<>?)`,
		grant.ProjectID, a.ID, outboxID).Scan(&sibling); err != nil {
		return NativeDirectiveRetry{}, err
	}
	if sibling {
		return NativeDirectiveRetry{}, errors.New("native directive retry requires one unambiguous original directive")
	}
	if err := requireDefinitePrelaunchProof(tx, grant.ProjectID, outboxID, *a); err != nil {
		return NativeDirectiveRetry{}, err
	}
	return result, nil
}

func nativeDirectiveRetryHash(outboxID, requestID string) string {
	sum := sha256.Sum256([]byte(Marshal([2]string{outboxID, requestID})))
	return hex.EncodeToString(sum[:])
}

func requireNoPendingDirectiveRetry(tx *sql.Tx, a core.Assignment) error {
	var pending bool
	if err := tx.QueryRow(nativeDirectiveBindings+`
		SELECT EXISTS(SELECT 1 FROM idempotency r JOIN directive_bindings d
			ON d.id=CASE WHEN json_valid(r.response) THEN json_extract(r.response,'$.outbox_id') END
			WHERE r.scope=? AND r.request_id='once' AND d.project_id IS NOT NULL
			AND d.assignment_id=? AND d.task_id=? AND d.generation=? AND d.state='PENDING')`,
		nativeDirectiveRetryScope+a.ID, a.ID, a.TaskID, a.Generation).Scan(&pending); err != nil {
		return err
	}
	if pending {
		return errNativeDirectiveRetryPending
	}
	return nil
}

func requireDefinitePrelaunchProof(tx *sql.Tx, projectID, outboxID string, a core.Assignment) error {
	// Match the exact audit payload written by RecordDefiniteDirectiveFailure.
	// A status label or a free-form reason cannot establish launch non-effect.
	proof := Marshal(map[string]any{"project_id": projectID, "task_id": a.TaskID, "assignment_id": a.ID,
		"generation": a.Generation, "session_id": a.SessionID, "outbox_id": outboxID,
		"state": "FAILED_DEFINITE", "reason": "QUEUE_PROCESS_NOT_STARTED"})
	var observed bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind='DIRECTIVE_FAILED_DEFINITE'
		AND task_id=? AND assignment_id=? AND generation=? AND payload=?)`, a.TaskID, a.ID, a.Generation, proof).Scan(&observed); err != nil {
		return err
	}
	if !observed {
		return errors.New("native directive has no matching adapter proof that the queue process did not start")
	}
	return nil
}
