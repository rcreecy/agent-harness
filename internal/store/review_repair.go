package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"agent-harness/internal/core"
)

const reviewRepairRequestPrefix = "review-repair/"
const reviewRepairAuthorizedEvent = "REVIEW_REPAIR_AUTHORIZED"

const isReviewRepair = `EXISTS(SELECT 1 FROM events e WHERE e.kind='` + reviewRepairAuthorizedEvent + `' AND e.task_id=r.task_id
	AND e.assignment_id=r.assignment_id AND e.generation=r.generation AND e.payload=r.response)`

const noPriorRejectedReviewer = `NOT EXISTS(SELECT 1 FROM native_task_repairs r
	JOIN assignments rejected ON rejected.id=r.assignment_id
	WHERE rejected.session_id=s.id AND r.task_id=%s AND ` + isReviewRepair + `)`

type ReviewRepairInput struct {
	TaskID          string `json:"task_id"`
	ExpectedVersion int    `json:"expected_version"`
	EvidenceID      string `json:"evidence_id"`
	SHA256          string `json:"sha256"`
	Revision        string `json:"revision"`
	Reviewer        string `json:"reviewer_session_id"`
	Reason          string `json:"reason"`
	ReservationID   string `json:"reservation_id"`
}

type ReviewRepair struct {
	ReviewRepairInput
	AssignmentID string `json:"assignment_id"`
	OutboxID     string `json:"outbox_id"`
	Generation   int    `json:"generation"`
	Version      int    `json:"version"`
	State        string `json:"state"`
	TurnID       string `json:"observed_terminal_turn_id"`
	Assurance    string `json:"assurance"`
}

type ReviewRepairContext struct {
	Reason   string `json:"reason"`
	Revision string `json:"reviewed_revision"`
	SHA256   string `json:"rejected_sha256"`
}

func readReviewRepairContext(tx *sql.Tx, taskID string, generation int) (*ReviewRepairContext, error) {
	var context ReviewRepairContext
	err := tx.QueryRow(`SELECT r.reason,json_extract(r.response,'$.revision'),json_extract(r.response,'$.sha256')
		FROM native_task_repairs r WHERE r.task_id=? AND r.generation=? AND `+isReviewRepair,
		taskID, generation-1).Scan(&context.Reason, &context.Revision, &context.SHA256)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !reviewRevisionPattern.MatchString(context.Revision) || !reviewDigestPattern.MatchString(context.SHA256) ||
		validateBlockerText("review repair reason", context.Reason, reviewExplanationMaxBytes) != nil {
		return nil, errors.New("stored review repair context is invalid")
	}
	return &context, nil
}

// AuthorizeReviewRepairWithLockHeld is an operator-only disposition. The
// caller holds the dispatch lock and verifies the exact read-only worker and
// pinned review revision before any ownership is released.
func (s *Store) AuthorizeReviewRepairWithLockHeld(grant CoordinatorGrant, input ReviewRepairInput,
	observe func(NativeWorkerReservation) (string, error), confirmRevision func() error,
) (ReviewRepair, error) {
	if err := validateTaskBlockerTarget(grant.ProjectID, input.TaskID, input.ExpectedVersion); err != nil {
		return ReviewRepair{}, err
	}
	if err := validateBlockerText("review repair reason", input.Reason, reviewExplanationMaxBytes); err != nil {
		return ReviewRepair{}, err
	}
	if !reviewDigestPattern.MatchString(input.SHA256) || !reviewRevisionPattern.MatchString(input.Revision) ||
		validateBoundedIdentifier("evidence", input.EvidenceID) != nil || validateBoundedIdentifier("reviewer", input.Reviewer) != nil ||
		validateBoundedIdentifier("reservation", input.ReservationID) != nil || observe == nil || confirmRevision == nil {
		return ReviewRepair{}, errors.New("review repair requires exact artifact, revision, reviewer and native reservation")
	}
	read, err := s.db.Begin()
	if err != nil {
		return ReviewRepair{}, err
	}
	result, worker, replay, err := readReviewRepair(read, grant, input)
	read.Rollback()
	if err != nil || replay {
		return result, err
	}
	turn, err := observe(worker)
	if err != nil {
		return ReviewRepair{}, err
	}
	if validateBoundedIdentifier("terminal turn", turn) != nil {
		return ReviewRepair{}, errors.New("native reviewer quiescence was not confirmed")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return ReviewRepair{}, err
	}
	defer tx.Rollback()
	current, currentWorker, replay, err := readReviewRepair(tx, grant, input)
	if err != nil || replay {
		return current, err
	}
	if current != result || currentWorker != worker {
		return ReviewRepair{}, errors.New("review target changed during native observation")
	}
	if err := confirmRevision(); err != nil {
		return ReviewRepair{}, err
	}
	result.TurnID = turn
	now := time.Now().UTC().Format(time.RFC3339Nano)
	quarantined, err := tx.Exec(`UPDATE assignments SET state='QUARANTINED' WHERE id=? AND generation=? AND state='HANDOFF'`,
		result.AssignmentID, result.Generation)
	if err != nil {
		return ReviewRepair{}, err
	}
	if rows, err := quarantined.RowsAffected(); err != nil || rows != 1 {
		return ReviewRepair{}, core.ErrStaleGeneration
	}
	retired, err := tx.Exec(`UPDATE sessions SET status='RETIRED' WHERE id=? AND project_id=? AND role='reviewer' AND status='ENROLLED'`,
		worker.NativeSessionID, grant.ProjectID)
	if err != nil {
		return ReviewRepair{}, err
	}
	if rows, err := retired.RowsAffected(); err != nil || rows != 1 {
		return ReviewRepair{}, errors.New("review repair could not retire the prior reviewer enrollment")
	}
	if _, err := tx.Exec(`UPDATE assignment_writers SET state='RELEASED',last_seen_at=? WHERE assignment_id=?`, now, result.AssignmentID); err != nil {
		return ReviewRepair{}, err
	}
	updated, err := tx.Exec(`UPDATE tasks SET state=?,version=version+1 WHERE id=? AND version=? AND generation=? AND state='VERIFYING'`,
		result.State, input.TaskID, input.ExpectedVersion, result.Generation)
	if err != nil {
		return ReviewRepair{}, err
	}
	if rows, err := updated.RowsAffected(); err != nil || rows != 1 {
		return ReviewRepair{}, core.ErrStaleVersion
	}
	body := Marshal(result)
	if _, err := tx.Exec(`INSERT INTO native_task_repairs(outbox_id,assignment_id,task_id,project_id,generation,expected_version,request_id,reason,response)
		VALUES(?,?,?,?,?,?,?,?,?)`, result.OutboxID, result.AssignmentID, input.TaskID, grant.ProjectID, result.Generation,
		input.ExpectedVersion, reviewRepairRequestPrefix+core.NewID(), input.Reason, body); err != nil {
		return ReviewRepair{}, err
	}
	if err := requireNativeRepairClearance(tx, input.TaskID); err != nil {
		return ReviewRepair{}, err
	}
	if err := recordEffect(tx, reviewRepairAuthorizedEvent, input.TaskID, result.AssignmentID, result.Generation, body, now); err != nil {
		return ReviewRepair{}, err
	}
	if err := tx.Commit(); err != nil {
		return ReviewRepair{}, err
	}
	return result, nil
}

func readReviewRepair(tx *sql.Tx, grant CoordinatorGrant, input ReviewRepairInput) (ReviewRepair, NativeWorkerReservation, bool, error) {
	var result ReviewRepair
	var worker NativeWorkerReservation
	if grant.WorkspaceCleanupOnly() || grant.WriterArchiveRecoveryOnly() {
		return result, worker, false, errors.New("maintenance grant does not authorize review repair")
	}
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return result, worker, false, err
	}
	var replay string
	err := tx.QueryRow(`SELECT r.response FROM native_task_repairs r JOIN tasks t ON t.id=r.task_id
		JOIN evidence e ON e.assignment_id=r.assignment_id AND e.task_id=r.task_id AND e.generation=r.generation
		WHERE r.project_id=? AND t.mission_id=? AND e.id=? AND `+isReviewRepair,
		grant.ProjectID, grant.MissionID, input.EvidenceID).Scan(&replay)
	if err == nil {
		if json.Unmarshal([]byte(replay), &result) != nil || result.ReviewRepairInput != input {
			return ReviewRepair{}, worker, false, errors.New("review repair does not match the recorded disposition")
		}
		return result, worker, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return result, worker, false, err
	}
	if err := requireCoordinatorDispatch(tx, grant, input.TaskID); err != nil {
		return result, worker, false, err
	}
	if grant.NativeSocket == "" {
		return result, worker, false, errors.New("review repair requires a delegated native runtime")
	}
	if err := ensureDispatchEnabled(tx); err != nil {
		return result, worker, false, err
	}
	stage, _, err := readTaskTeamStage(tx, input.TaskID)
	if err != nil {
		return result, worker, false, err
	}
	if stage == nil || stage.Role != core.RoleReviewer || stage.Gate != IndependentReviewGate || stage.MaxReviewRepairs != 1 {
		return result, worker, false, errors.New("the pinned reviewer stage does not authorize a repair")
	}
	artifact, err := readNativeReviewArtifact(tx, grant.ProjectID, grant.MissionID, input.TaskID, input.EvidenceID)
	if err != nil {
		return result, worker, false, err
	}
	if artifact.Version != input.ExpectedVersion {
		return result, worker, false, core.ErrStaleVersion
	}
	if artifact.SHA256 != input.SHA256 {
		return result, worker, false, errors.New("review repair artifact differs from the confirmed SHA-256")
	}
	worker, err = readNativeWorker(tx.QueryRow(`SELECT `+nativeWorkerColumns+` FROM native_worker_provisions
		WHERE id=? AND project_id=? AND mission_id=? AND grant_version=? AND coordinator_session_id=?
		AND role='reviewer' AND state='OBSERVED'`,
		input.ReservationID, grant.ProjectID, grant.MissionID, grant.Version, grant.SessionID))
	if err != nil {
		return result, worker, false, err
	}
	if strings.EqualFold(input.Reviewer, worker.NativeSessionID) {
		return result, worker, false, errors.New("review repair requires a reviewer distinct from the assigned worker")
	}
	if err := requireEnrolledRole(tx, grant.ProjectID, input.Reviewer, core.RoleReviewer); err != nil {
		return result, worker, false, err
	}
	var routeClear, spent bool
	err = tx.QueryRow(nativeDirectiveBindings+`
		SELECT a.id,d.id,a.generation,
			NOT EXISTS(SELECT 1 FROM assignments other WHERE other.session_id=s.id AND other.id<>a.id
				AND other.state IN ('CLAIMED','ACTIVE','HANDOFF'))
			AND NOT EXISTS(SELECT 1 FROM directive_bindings other JOIN assignments oa ON oa.id=other.assignment_id
				WHERE oa.session_id=s.id AND other.state IN ('PENDING','SUBMITTED_UNKNOWN','DELIVERED_UNKNOWN','UNKNOWN'))
			AND NOT EXISTS(SELECT 1 FROM workspace_native_writers w WHERE w.reservation_id=?6 OR w.assignment_id=a.id)
			AND NOT EXISTS(SELECT 1 FROM workspace_native_reviewers r WHERE r.reservation_id=?6)
			AND (`+noUnresolvedNativeGoalForRoute+` AND `+noUnresolvedNativeInterruptForRoute+`),
			EXISTS(SELECT 1 FROM native_task_repairs prior WHERE prior.task_id=a.task_id)
		FROM native_review_artifacts ar JOIN evidence e ON e.id=ar.evidence_id
		JOIN directive_bindings d ON d.id=ar.outbox_id AND d.assignment_id=e.assignment_id AND d.generation=e.generation
		JOIN native_handoffs h ON h.outbox_id=d.id
		JOIN assignments a ON a.id=d.assignment_id
		JOIN tasks t ON t.id=a.task_id AND t.generation=a.generation
		JOIN sessions s ON s.id=a.session_id AND s.project_id=d.project_id AND s.role='reviewer' AND s.status='ENROLLED'
		WHERE e.id=?1 AND d.task_id=?2 AND d.project_id=?3 AND d.mission_id=?4 AND s.id=?5
		AND d.state='DELIVERED' AND a.state='HANDOFF' AND t.state='VERIFYING' AND t.native_required=1`,
		input.EvidenceID, input.TaskID, grant.ProjectID, grant.MissionID, worker.NativeSessionID, worker.ID).
		Scan(&result.AssignmentID, &result.OutboxID, &result.Generation, &routeClear, &spent)
	if err != nil {
		return ReviewRepair{}, worker, false, err
	}
	if !routeClear || spent {
		return ReviewRepair{}, worker, false, errors.New("review repair requires a settled read-only route and unused repair budget")
	}
	unresolved, err := countUnresolvedDirectives(tx, grant.ProjectID, grant.MissionID, input.TaskID)
	if err != nil || unresolved != 0 {
		return ReviewRepair{}, worker, false, errors.New("review repair requires a settled directive")
	}
	result.State, err = blockerPrerequisiteState(tx, input.TaskID, grant.MissionID)
	if err != nil {
		return ReviewRepair{}, worker, false, err
	}
	result.ReviewRepairInput, result.Version, result.Assurance = input, input.ExpectedVersion+1, OperatorAttestedAssurance
	return result, worker, false, nil
}
