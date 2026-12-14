package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"agent-harness/internal/core"
	"agent-harness/internal/nativequeue"
)

type freshExecutionManifest struct {
	TaskID      string               `json:"task_id"`
	TaskVersion int                  `json:"task_version"`
	Generation  int                  `json:"generation"`
	Context     DirectiveTaskContext `json:"task_context"`
}

func (s *Store) ReplayFreshWriter(grant CoordinatorGrant, request, workspace, task string, version int) (NativeWorkerReservation, bool, error) {
	return s.replayWorkspaceWriter(grant, request, workspace, task, version, true)
}

func (s *Store) ReserveFreshWriter(grant CoordinatorGrant, request, workspace, task string, version int) (NativeWorkerReservation, error) {
	if !validWorkspaceWriterGrant(grant) || !grant.AllowWorkspaceCapture || version < 1 ||
		validateCoordinatorIdentifier("workspace", workspace) != nil || validateCoordinatorIdentifier("task", task) != nil {
		return NativeWorkerReservation{}, errors.New("fresh writer requires managed workspace and capture delegation, task and version")
	}
	return s.reserveNativeWorker(grant, request, core.RoleImplementation, workspace, task, version, true)
}

func requireExecutionRequestMode(tx *sql.Tx, reservation string, freshWriter bool) error {
	var fresh bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM fresh_writer_contexts WHERE reservation_id=?)`, reservation).Scan(&fresh); err != nil {
		return err
	}
	if fresh != freshWriter {
		return errors.New("native provisioning request belongs to a different execution mode")
	}
	return nil
}

func reserveFreshExecutionContext(tx *sql.Tx, grant CoordinatorGrant, reservation, workspace, task, role string, version int) error {
	if err := requireCoordinatorDispatch(tx, grant, task); err != nil {
		return err
	}
	if err := requireNativeRepairClearance(tx, task); err != nil {
		return err
	}
	if err := requireAssignmentCapacity(tx, grant.ProjectID, ""); err != nil {
		return err
	}
	manifest := freshExecutionManifest{TaskID: task, TaskVersion: version}
	execution := DirectiveExecutionContext{Version: 1}
	var state, missionState, strategy string
	var incomplete bool
	if err := tx.QueryRow(`SELECT t.state,t.generation+1,m.status,m.objective,m.policy_version,
		w.strategy,w.directory,w.base_revision,COALESCE(w.workstream_id,''),COALESCE(i.definition_name,''),COALESCE(i.definition_version,0),
		EXISTS(SELECT 1 FROM task_dependencies d JOIN tasks p ON p.id=d.prerequisite_id WHERE d.task_id=t.id AND p.state<>'ACCEPTED')
		FROM tasks t JOIN missions m ON m.id=t.mission_id JOIN workspaces w ON w.mission_id=m.id
		LEFT JOIN team_stage_tasks st ON st.task_id=t.id LEFT JOIN team_instances i ON i.id=st.team_id
		WHERE t.id=? AND t.version=? AND w.id=?`, task, version, workspace).
		Scan(&state, &manifest.Generation, &missionState, &execution.Mission, &execution.PolicyVersion,
			&strategy, &execution.Workspace, &execution.BaseRevision, &execution.WorkstreamID,
			&execution.Workflow, &execution.WorkflowVersion, &incomplete); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("fresh execution requires an exact task version and workspace")
		}
		return err
	}
	if state != core.Ready || incomplete || (missionState != core.MissionActive && missionState != core.MissionBlocked) {
		return errors.New("fresh execution requires a READY task with accepted prerequisites")
	}
	context, err := readDirectiveTaskContext(tx, task)
	if err != nil {
		return err
	}
	if context.AgentDefinition == nil || context.AgentDefinition.Role != role || context.PrereqsTruncated {
		return errors.New("fresh execution requires a compatible pinned profile and bounded prerequisites")
	}
	switch role {
	case core.RoleImplementation:
		if strategy != "GIT_WORKTREE" || context.RequiredGate != CommittedArtifactGate || context.Artifact == nil {
			return errors.New("fresh writer requires an eligible Git worktree and committed artifact policy")
		}
	case core.RoleReviewer:
		if strategy != "READ_ONLY_SNAPSHOT" || context.RequiredGate != IndependentReviewGate || !reviewRevisionPattern.MatchString(execution.BaseRevision) {
			return errors.New("fresh reviewer requires an eligible revision snapshot and independent review gate")
		}
		context.SnapshotRevision = execution.BaseRevision
		context.SnapshotCapture, err = readDirectiveSnapshotCapture(tx, workspace, task)
		if err != nil {
			return err
		}
	default:
		return errors.New("unsupported fresh execution role")
	}
	context.WorkspaceStrategy = strategy
	context.Execution = &execution
	manifest.Context = context
	body, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	if len(body) > 32*1024 {
		return errors.New("fresh writer context exceeds 32 KiB")
	}
	_, err = tx.Exec(`INSERT INTO fresh_writer_contexts(reservation_id,generation,manifest,digest) VALUES(?,?,?,?)`,
		reservation, manifest.Generation, string(body), freshExecutionDigest(body))
	return err
}

func freshExecutionDigest(body []byte) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256(body))
}

func requireFreshExecutionClaim(tx *sql.Tx, project, session, task string, version, generation int, reservation string) error {
	var bound string
	var matches bool
	err := tx.QueryRow(`SELECT f.reservation_id, COALESCE(w.task_id,r.task_id)=? AND COALESCE(w.requested_version,r.requested_version)=?
		AND f.generation=? AND f.outbox_id IS NULL
		FROM fresh_writer_contexts f JOIN native_worker_provisions p ON p.id=f.reservation_id
		LEFT JOIN workspace_native_writers w ON w.reservation_id=p.id
		LEFT JOIN workspace_native_reviewers r ON r.reservation_id=p.id
		WHERE p.project_id=? AND p.native_session_id=?`,
		task, version, generation, project, session).Scan(&bound, &matches)
	if errors.Is(err, sql.ErrNoRows) && reservation == "" {
		return nil
	}
	if err != nil || reservation == "" || reservation != bound || !matches {
		return errors.New("fresh worker requires its original reserved execution")
	}
	return nil
}

func (s *Store) ClaimFreshExecution(grant CoordinatorGrant, reservation NativeWorkerReservation, task string, version int) (core.Assignment, string, string, error) {
	return s.claimAndQueueNativeExecution(task, reservation.NativeSessionID, grant.ProjectID, version, reservation.RequestID, &grant, nil, reservation.ID)
}

func (s *Store) FreshExecutionReadback(grant CoordinatorGrant, reservation NativeWorkerReservation) (map[string]any, error) {
	var digest string
	var outbox, assignment sql.NullString
	var startedTurn, settledTurn sql.NullString
	var generation int
	err := s.db.QueryRow(`SELECT f.digest,f.outbox_id,COALESCE(w.assignment_id,r.assignment_id),f.generation,f.started_turn_id,f.settled_turn_id FROM fresh_writer_contexts f
		JOIN native_worker_provisions p ON p.id=f.reservation_id
		LEFT JOIN workspace_native_writers w ON w.reservation_id=p.id
		LEFT JOIN workspace_native_reviewers r ON r.reservation_id=p.id
		WHERE p.id=? AND p.project_id=? AND p.mission_id=?`, reservation.ID, grant.ProjectID, grant.MissionID).
		Scan(&digest, &outbox, &assignment, &generation, &startedTurn, &settledTurn)
	if err != nil {
		return nil, err
	}
	result := map[string]any{"reservation": reservation, "context_digest": digest, "generation": generation}
	if !outbox.Valid {
		if reservation.State != NativeWorkerFailedDefinite {
			result["next"] = "Reconcile the original native allocation before any replacement"
		}
		return result, nil
	}
	var task string
	if err := s.db.QueryRow(`SELECT task_id FROM assignments WHERE id=?`, assignment.String).Scan(&task); err != nil {
		return nil, err
	}
	delivery, err := s.HistoricalDirectiveStatus(grant.ProjectID, core.Assignment{
		ID: assignment.String, TaskID: task, Generation: generation, SessionID: reservation.NativeSessionID,
	}, outbox.String)
	if err != nil {
		return nil, err
	}
	result["delivery"] = delivery
	if startedTurn.Valid {
		result["started_turn_id"] = startedTurn.String
	} else if delivery["state"] == "UNKNOWN" || delivery["state"] == "PENDING" {
		result["next"] = "Reconcile the original native launch before any replacement"
	}
	if settledTurn.Valid {
		result["settled_turn_id"] = settledTurn.String
	}
	return result, nil
}

// RecordFreshExecutionStart atomically records the observed first turn and its
// receipt. Existing worker tools use queued_message_id as the receipt argument
// for both transports. The fresh native turn is identified separately.
func (s *Store) RecordFreshExecutionStart(reservationID, outboxID, turnID string) error {
	if !nativequeue.ValidThreadID(turnID) || turnID == "00000000-0000-0000-0000-000000000000" {
		return errors.New("fresh submission requires an exact native turn identity")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.Exec(`UPDATE fresh_writer_contexts SET started_turn_id=?
		WHERE reservation_id=? AND outbox_id=? AND started_turn_id IS NULL`, turnID, reservationID, outboxID)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errors.New("fresh native turn does not match the durable submission")
	}
	if err := recordOutboxSubmission(tx, outboxID, turnID, true, "PENDING"); err != nil {
		return err
	}
	return tx.Commit()
}

// FreshWriterSettlementPending identifies replayable settlement on the
// original grant. Capture replay still verifies the ref and native custody.
func (s *Store) FreshWriterSettlementPending(grant CoordinatorGrant, capture WorkspaceArtifactCapture) (bool, error) {
	var pending bool
	err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM fresh_writer_contexts f
		JOIN native_worker_provisions p ON p.id=f.reservation_id
		JOIN workspace_native_writers w ON w.reservation_id=p.id
		JOIN assignments a ON a.id=w.assignment_id
		WHERE w.workspace_id=? AND a.id=? AND a.generation=? AND a.state='HANDOFF'
		AND p.project_id=? AND p.mission_id=? AND p.grant_version=? AND p.coordinator_session_id=?
		AND f.settled_turn_id IS NULL)`, capture.WorkspaceID, capture.AssignmentID, capture.Generation,
		grant.ProjectID, grant.MissionID, grant.Version, grant.SessionID).Scan(&pending)
	return pending, err
}

func readWorkerDirectiveContext(tx *sql.Tx, a core.Assignment, outbox string) (DirectiveTaskContext, error) {
	var body, digest string
	var generation int
	err := tx.QueryRow(`SELECT manifest,digest,generation FROM fresh_writer_contexts WHERE outbox_id=?`,
		outbox).Scan(&body, &digest, &generation)
	if errors.Is(err, sql.ErrNoRows) {
		return readDirectiveTaskContext(tx, a.TaskID)
	}
	if err != nil {
		return DirectiveTaskContext{}, err
	}
	var manifest freshExecutionManifest
	if generation != a.Generation || len(body) > 32*1024 || freshExecutionDigest([]byte(body)) != digest ||
		json.Unmarshal([]byte(body), &manifest) != nil || manifest.Context.Execution == nil || manifest.Context.Execution.Version != 1 ||
		manifest.TaskID != a.TaskID || manifest.Generation != a.Generation {
		return DirectiveTaskContext{}, errors.New("fresh execution context failed integrity or scope validation")
	}
	return manifest.Context, nil
}
