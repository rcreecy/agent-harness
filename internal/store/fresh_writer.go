package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"agent-harness/internal/core"
)

type freshWriterManifest struct {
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

func requireWriterRequestMode(tx *sql.Tx, reservation string, freshWriter bool) error {
	var fresh bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM fresh_writer_contexts WHERE reservation_id=?)`, reservation).Scan(&fresh); err != nil {
		return err
	}
	if fresh != freshWriter {
		return errors.New("native provisioning request belongs to a different execution mode")
	}
	return nil
}

func reserveFreshWriterContext(tx *sql.Tx, grant CoordinatorGrant, reservation, workspace, task string, version int) error {
	if err := requireCoordinatorDispatch(tx, grant, task); err != nil {
		return err
	}
	if err := requireNativeRepairClearance(tx, task); err != nil {
		return err
	}
	if err := requireAssignmentCapacity(tx, grant.ProjectID, ""); err != nil {
		return err
	}
	manifest := freshWriterManifest{TaskID: task, TaskVersion: version}
	execution := DirectiveExecutionContext{Version: 1}
	var state, missionState, strategy string
	var incomplete bool
	if err := tx.QueryRow(`SELECT t.state,t.generation+1,m.status,m.objective,m.policy_version,
		w.strategy,w.directory,w.base_revision,COALESCE(w.workstream_id,''),i.definition_name,i.definition_version,
		EXISTS(SELECT 1 FROM task_dependencies d JOIN tasks p ON p.id=d.prerequisite_id WHERE d.task_id=t.id AND p.state<>'ACCEPTED')
		FROM tasks t JOIN missions m ON m.id=t.mission_id JOIN workspaces w ON w.mission_id=m.id
		JOIN team_stage_tasks st ON st.task_id=t.id JOIN team_instances i ON i.id=st.team_id
		WHERE t.id=? AND t.version=? AND w.id=?`, task, version, workspace).
		Scan(&state, &manifest.Generation, &missionState, &execution.Mission, &execution.PolicyVersion,
			&strategy, &execution.Workspace, &execution.BaseRevision, &execution.WorkstreamID,
			&execution.Workflow, &execution.WorkflowVersion, &incomplete); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("fresh writer requires an exact task version with a pinned workflow stage")
		}
		return err
	}
	if state != core.Ready || incomplete || (missionState != core.MissionActive && missionState != core.MissionBlocked) || strategy != "GIT_WORKTREE" {
		return errors.New("fresh writer requires a READY task with accepted prerequisites and an eligible Git worktree")
	}
	context, err := readDirectiveTaskContext(tx, task)
	if err != nil {
		return err
	}
	if context.AgentDefinition == nil || context.AgentDefinition.Role != core.RoleImplementation ||
		context.RequiredGate != CommittedArtifactGate || context.Artifact == nil || context.PrereqsTruncated {
		return errors.New("fresh writer requires a pinned implementation profile, committed artifact policy and bounded prerequisites")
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
		reservation, manifest.Generation, string(body), freshWriterDigest(body))
	return err
}

func freshWriterDigest(body []byte) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256(body))
}

func requireFreshWriterClaim(tx *sql.Tx, project, session, task string, version, generation int, reservation string) error {
	var bound string
	var matches bool
	err := tx.QueryRow(`SELECT f.reservation_id, w.task_id=? AND w.requested_version=? AND f.generation=? AND f.outbox_id IS NULL
		FROM fresh_writer_contexts f JOIN native_worker_provisions p ON p.id=f.reservation_id
		JOIN workspace_native_writers w ON w.reservation_id=p.id WHERE p.project_id=? AND p.native_session_id=?`,
		task, version, generation, project, session).Scan(&bound, &matches)
	if errors.Is(err, sql.ErrNoRows) && reservation == "" {
		return nil
	}
	if err != nil || reservation == "" || reservation != bound || !matches {
		return errors.New("fresh writer requires its original reserved execution")
	}
	return nil
}

func (s *Store) ClaimFreshWriter(grant CoordinatorGrant, reservation NativeWorkerReservation, task string, version int) (core.Assignment, string, string, error) {
	return s.claimAndQueueNativeExecution(task, reservation.NativeSessionID, grant.ProjectID, version, reservation.RequestID, &grant, nil, reservation.ID)
}

func (s *Store) FreshWriterReadback(grant CoordinatorGrant, reservation NativeWorkerReservation) (map[string]any, error) {
	var digest string
	var outbox, assignment sql.NullString
	var settledTurn sql.NullString
	var generation int
	err := s.db.QueryRow(`SELECT f.digest,f.outbox_id,w.assignment_id,f.generation,f.settled_turn_id FROM fresh_writer_contexts f
		JOIN native_worker_provisions p ON p.id=f.reservation_id JOIN workspace_native_writers w ON w.reservation_id=p.id
		WHERE p.id=? AND p.project_id=? AND p.mission_id=?`, reservation.ID, grant.ProjectID, grant.MissionID).
		Scan(&digest, &outbox, &assignment, &generation, &settledTurn)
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
	if settledTurn.Valid {
		result["settled_turn_id"] = settledTurn.String
	}
	return result, nil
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
	var manifest freshWriterManifest
	if generation != a.Generation || len(body) > 32*1024 || freshWriterDigest([]byte(body)) != digest ||
		json.Unmarshal([]byte(body), &manifest) != nil || manifest.Context.Execution == nil || manifest.Context.Execution.Version != 1 ||
		manifest.TaskID != a.TaskID || manifest.Generation != a.Generation {
		return DirectiveTaskContext{}, errors.New("fresh writer context failed integrity or scope validation")
	}
	return manifest.Context, nil
}
