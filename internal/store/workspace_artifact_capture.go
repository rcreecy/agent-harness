package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"time"
)

var errPreservedCleanupRequiresEvidence = errors.New("used worktree cleanup requires exact preservation, acceptance or repair closeout, and managed writer archive")

// WorkspaceArtifactCapture is a custody-attested capture of the pinned bytes
// for an exact handoff. It establishes neither native ownership nor acceptance.
type WorkspaceArtifactCapture struct {
	WorkspaceCandidate
	TaskID          string `json:"task_id"`
	AssignmentID    string `json:"assignment_id"`
	Generation      int    `json:"generation"`
	TaskVersion     int    `json:"expected_version"`
	Path            string `json:"path"`
	SHA256          string `json:"sha256"`
	ScopeJSON       string `json:"-"`
	MeasurementJSON string `json:"open_ended_measurement,omitempty"`
}

func (s *Store) CheckNewWorkspaceArtifactCapture(w Workspace, target CommittedArtifactVerificationTarget) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := validateWorkspaceCapture(tx, w, target); err != nil {
		return err
	}
	var occupied bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM workspace_candidates WHERE workspace_id=?)
		OR EXISTS(SELECT 1 FROM workspace_artifact_captures WHERE assignment_id=? AND generation=?)`,
		w.ID, target.Assignment.ID, target.Assignment.Generation).Scan(&occupied); err != nil {
		return err
	}
	if occupied {
		return errors.New("workspace or artifact handoff already has a candidate")
	}
	return nil
}

// AcceptedWorkspaceArtifact confirms the original handoff after its assignment
// has been released. It is a read-only replay path for a preserved capture.
func (s *Store) AcceptedWorkspaceArtifact(w Workspace, c WorkspaceArtifactCapture) (bool, error) {
	return acceptedWorkspaceArtifact(s.db, w, c)
}

func acceptedWorkspaceArtifact(db interface {
	QueryRow(string, ...any) *sql.Row
}, w Workspace, c WorkspaceArtifactCapture) (bool, error) {
	var accepted bool
	err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM tasks t
		JOIN missions m ON m.id=t.mission_id
		JOIN assignments a ON a.task_id=t.id AND a.generation=t.generation
		JOIN committed_artifact_verifications v ON v.task_id=t.id
		WHERE t.id=? AND m.id=? AND m.project_id=? AND t.state='ACCEPTED' AND t.version=?
		AND a.id=? AND a.generation=? AND a.state='RELEASED' AND v.blob_sha256=?)`,
		c.TaskID, w.MissionID, w.ProjectID, c.TaskVersion+1, c.AssignmentID, c.Generation, c.SHA256).Scan(&accepted)
	return accepted, err
}

func (s *Store) WorkspaceArtifactCapture(w Workspace) (WorkspaceArtifactCapture, bool, error) {
	return readWorkspaceArtifactCapture(s.db, w)
}

func readWorkspaceArtifactCapture(db interface{ QueryRow(string, ...any) *sql.Row }, w Workspace) (WorkspaceArtifactCapture, bool, error) {
	var c WorkspaceArtifactCapture
	err := db.QueryRow(`SELECT c.workspace_id,c.revision,c.git_ref,c.state,a.task_id,a.assignment_id,a.generation,a.task_version,a.path,a.sha256,
		COALESCE(substr(p.open_ended_scope,1,4097),''),COALESCE(substr(a.open_ended_measurement,1,8193),'')
		FROM workspace_artifact_captures a JOIN workspace_candidates c ON c.workspace_id=a.workspace_id
		LEFT JOIN committed_artifact_policies p ON p.task_id=a.task_id
		JOIN workspaces w ON w.id=c.workspace_id WHERE w.id=? AND w.project_id=?`, w.ID, w.ProjectID).
		Scan(&c.WorkspaceID, &c.Revision, &c.Ref, &c.State, &c.TaskID, &c.AssignmentID, &c.Generation, &c.TaskVersion, &c.Path, &c.SHA256, &c.ScopeJSON, &c.MeasurementJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkspaceArtifactCapture{}, false, nil
	}
	return c, err == nil, err
}

// PreservedWorkspaceCleanup requires acceptance of the captured artifact and
// an archived worker bound to the same assignment. It does not attest Git or
// filesystem state, which must be checked by the cleanup actuator.
func (s *Store) PreservedWorkspaceCleanup(w Workspace) (WorkspaceArtifactCapture, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return WorkspaceArtifactCapture{}, err
	}
	defer tx.Rollback()
	return preservedWorkspaceCleanup(tx, w)
}

func preservedWorkspaceCleanup(tx *sql.Tx, w Workspace) (WorkspaceArtifactCapture, error) {
	c, found, err := readWorkspaceArtifactCapture(tx, w)
	if err != nil {
		return WorkspaceArtifactCapture{}, err
	}
	if !found || c.State != "PRESERVED" {
		return WorkspaceArtifactCapture{}, errPreservedCleanupRequiresEvidence
	}
	accepted, err := acceptedWorkspaceArtifact(tx, w, c)
	if err != nil {
		return WorkspaceArtifactCapture{}, err
	}
	var retired, superseded bool
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM workspace_native_writers ww
		JOIN native_worker_provisions p ON p.id=ww.reservation_id
		JOIN writable_worker_retirements r ON r.reservation_id=p.id
		JOIN sessions s ON s.id=p.native_session_id AND s.project_id=p.project_id
		JOIN assignments a ON a.id=ww.assignment_id AND a.session_id=s.id
		WHERE ww.workspace_id=?1 AND ww.task_id=?2 AND ww.assignment_id=?3 AND a.task_id=?2 AND a.generation=?4
		AND p.project_id=?5 AND p.mission_id=?6 AND p.role='implementation' AND p.state='OBSERVED'
		AND r.finished_at IS NOT NULL AND s.status='RETIRED' AND s.role=p.role
		AND NOT EXISTS(SELECT 1 FROM assignments active WHERE active.session_id=s.id AND active.state IN ('CLAIMED','ACTIVE','HANDOFF'))
		AND `+noUnresolvedNativeGoalForRoute+` AND `+noUnresolvedNativeInterruptForRoute+`),
		EXISTS(SELECT 1 FROM workspaces w JOIN workspace_native_writers ww ON ww.workspace_id=w.id
			JOIN assignments a ON a.id=ww.assignment_id JOIN tasks t ON t.id=a.task_id
			WHERE w.id=?1 AND w.project_id=?5 AND w.mission_id=?6 AND a.state='RELEASED' AND `+supersededCaptureWriterProof+`)`,
		w.ID, c.TaskID, c.AssignmentID, c.Generation, w.ProjectID, w.MissionID).Scan(&retired, &superseded)
	if err != nil {
		return WorkspaceArtifactCapture{}, err
	}
	if (!accepted && !superseded) || !retired {
		return WorkspaceArtifactCapture{}, errPreservedCleanupRequiresEvidence
	}
	if accepted && c.ScopeJSON != "" {
		scope, err := ParseOpenEndedGitScope(c.ScopeJSON)
		if err != nil {
			return WorkspaceArtifactCapture{}, err
		}
		var requiredTarget string
		if err := tx.QueryRow(`SELECT COALESCE((SELECT json_extract(response,'$.review_integration_target') FROM capture_repair_closeouts WHERE task_id=?),'')`, c.TaskID).Scan(&requiredTarget); err != nil {
			return WorkspaceArtifactCapture{}, err
		}
		if len(scope.IntegrationChecks) != 0 || requiredTarget != "" {
			integrated, err := acceptedRequiredOpenEndedIntegration(tx, w.ProjectID, w.MissionID, c, requiredTarget)
			if err != nil {
				return WorkspaceArtifactCapture{}, err
			}
			if !integrated {
				return WorkspaceArtifactCapture{}, errors.New("preserve accepted repair workspace until its required integration is accepted")
			}
		}
	}
	return c, nil
}

func validateWorkspaceCapture(tx *sql.Tx, w Workspace, target CommittedArtifactVerificationTarget) error {
	if w.ProjectID != target.ProjectID || w.MissionID != target.MissionID {
		return errors.New("workspace and handoff belong to different missions")
	}
	current, err := readCommittedArtifactTarget(tx, target.ProjectID, target.MissionID, target.TaskID)
	if err != nil || current != target {
		return errors.New("artifact capture requires the same current handoff")
	}
	var workspaceState, workspaceStream, taskStream string
	err = tx.QueryRow(`SELECT w.state,COALESCE(w.workstream_id,''),COALESCE(tw.workstream_id,'')
		FROM workspaces w LEFT JOIN task_workstreams tw ON tw.task_id=?
		WHERE w.id=? AND w.project_id=? AND w.mission_id=? AND w.version=?`, target.TaskID, w.ID, w.ProjectID, w.MissionID, w.Version).
		Scan(&workspaceState, &workspaceStream, &taskStream)
	if err != nil || (workspaceState != "READY" && workspaceState != "QUARANTINED") || taskStream != workspaceStream {
		return errors.New("artifact capture requires a retained workspace in the task's workstream")
	}
	var mismatch bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM workspace_native_writers
		WHERE (workspace_id=? AND COALESCE(assignment_id,'')<>?) OR (assignment_id=? AND workspace_id<>?))`,
		w.ID, target.Assignment.ID, target.Assignment.ID, w.ID).Scan(&mismatch); err != nil {
		return err
	}
	if mismatch {
		return errors.New("artifact capture source differs from the native assignment workspace")
	}
	return nil
}

type WorkspaceCaptureSource struct {
	Workspace   Workspace
	Worker      NativeWorkerReservation
	Target      CommittedArtifactVerificationTarget
	FreshTurnID string
}

func (s *Store) CoordinatorWorkspaceCaptureSource(grant CoordinatorGrant, workspace, task string, version int) (WorkspaceCaptureSource, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return WorkspaceCaptureSource{}, err
	}
	defer tx.Rollback()
	return coordinatorWorkspaceCaptureSource(tx, grant, workspace, task, version)
}

// CoordinatorWorkspaceCaptureReplay reads only an exact recorded capture and
// handoff. A current grant can recover an existing ref without controlling the
// original writer. The caller must independently observe the preserved ref.
func (s *Store) CoordinatorWorkspaceCaptureReplay(grant CoordinatorGrant, workspace, task string, version int) (Workspace, WorkspaceArtifactCapture, bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return Workspace{}, WorkspaceArtifactCapture{}, false, err
	}
	defer tx.Rollback()
	return coordinatorWorkspaceCaptureReplay(tx, grant, workspace, task, version)
}

// CoordinatorWorkspaceCaptureRecord reads the exact current or accepted
// capture for a scoped assignment when its older capture version is not known
// to the caller. It uses the same binding checks as the read-only replay path.
func (s *Store) CoordinatorWorkspaceCaptureRecord(grant CoordinatorGrant, workspace, task, assignment string, generation int) (WorkspaceArtifactCapture, bool, error) {
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return WorkspaceArtifactCapture{}, false, err
	}
	defer tx.Rollback()
	if err := requireCoordinatorArtifactVerification(tx, grant); err != nil {
		return WorkspaceArtifactCapture{}, false, err
	}
	if !grant.AllowWorkspaceCapture {
		return WorkspaceArtifactCapture{}, false, errors.New("workspace capture requires explicit managed writer delegation")
	}
	w, err := readScopedWorkspace(tx, workspaceColumns, grant, workspace)
	if err != nil {
		return WorkspaceArtifactCapture{}, false, err
	}
	c, found, err := readWorkspaceArtifactCapture(tx, w)
	if err != nil || !found {
		return WorkspaceArtifactCapture{}, false, err
	}
	if c.TaskID != task || c.AssignmentID != assignment || c.Generation != generation {
		return WorkspaceArtifactCapture{}, false, errors.New("recorded capture belongs to another assignment or generation")
	}
	_, verified, found, err := coordinatorWorkspaceCaptureReplay(tx, grant, workspace, task, c.TaskVersion)
	if err != nil || !found {
		return WorkspaceArtifactCapture{}, false, err
	}
	return verified, true, nil
}
func coordinatorWorkspaceCaptureReplay(tx *sql.Tx, grant CoordinatorGrant, workspace, task string, version int) (Workspace, WorkspaceArtifactCapture, bool, error) {
	if err := requireCoordinatorArtifactVerification(tx, grant); err != nil {
		return Workspace{}, WorkspaceArtifactCapture{}, false, err
	}
	if !grant.AllowWorkspaceCapture {
		return Workspace{}, WorkspaceArtifactCapture{}, false, errors.New("workspace capture requires explicit managed writer delegation")
	}
	w, err := scanWorkspace(tx.QueryRow(`SELECT `+workspaceColumns+` FROM workspaces WHERE id=? AND project_id=? AND mission_id=?`,
		workspace, grant.ProjectID, grant.MissionID))
	if err != nil {
		return Workspace{}, WorkspaceArtifactCapture{}, false, errors.New("workspace capture is outside the delegated mission")
	}
	c, found, err := readWorkspaceArtifactCapture(tx, w)
	if err != nil || !found {
		return w, c, found, err
	}
	if c.TaskID != task || c.TaskVersion != version {
		return Workspace{}, WorkspaceArtifactCapture{}, false, errors.New("recorded capture belongs to another handoff or version")
	}
	target, err := readCommittedArtifactTarget(tx, w.ProjectID, w.MissionID, task)
	if err == nil && c.MatchesTarget(target) {
		return w, c, true, nil
	}
	if accepted, err := acceptedWorkspaceArtifact(tx, w, c); err == nil && accepted {
		return w, c, true, nil
	}
	return Workspace{}, WorkspaceArtifactCapture{}, false, errors.New("recorded capture no longer matches its exact handoff or accepted assignment")
}

func coordinatorWorkspaceCaptureSource(tx *sql.Tx, grant CoordinatorGrant, workspace, task string, version int) (WorkspaceCaptureSource, error) {
	if err := requireCoordinatorArtifactVerification(tx, grant); err != nil {
		return WorkspaceCaptureSource{}, err
	}
	if !grant.AllowWorkspaceCapture || !validWorkspaceWriterGrant(grant) {
		return WorkspaceCaptureSource{}, errors.New("workspace capture requires explicit managed writer delegation")
	}
	target, err := readCommittedArtifactTarget(tx, grant.ProjectID, grant.MissionID, task)
	if err != nil || target.Version != version {
		return WorkspaceCaptureSource{}, errors.New("workspace capture requires the exact current artifact handoff version")
	}
	w, err := scanWorkspace(tx.QueryRow(`SELECT `+workspaceColumns+` FROM workspaces WHERE id=? AND project_id=? AND mission_id=? AND state='READY'`,
		workspace, grant.ProjectID, grant.MissionID))
	if err != nil || w.Strategy != "GIT_WORKTREE" {
		return WorkspaceCaptureSource{}, errors.New("workspace capture requires a ready managed worktree in this mission")
	}
	if err := validateWorkspaceCapture(tx, w, target); err != nil {
		return WorkspaceCaptureSource{}, err
	}
	var reservation, start, outbox string
	var fresh bool
	priorScope := grant.WorkspacePrepareRoot != "" && validWorkspacePreparationGrant(grant) &&
		filepath.Dir(w.Directory) == grant.WorkspacePrepareRoot && w.BaseRevision == grant.WorkspacePrepareBase
	err = tx.QueryRow(`SELECT p.id,COALESCE(f.started_turn_id,''),COALESCE(f.outbox_id,''),f.reservation_id IS NOT NULL
		FROM workspace_native_writers ww JOIN native_worker_provisions p ON p.id=ww.reservation_id
		JOIN sessions s ON s.id=p.native_session_id AND s.project_id=p.project_id AND s.role=p.role
		JOIN workspace_writer_runtime_routes r ON r.reservation_id=p.id
		LEFT JOIN fresh_writer_contexts f ON f.reservation_id=p.id
		WHERE ww.workspace_id=? AND ww.task_id=? AND ww.assignment_id=? AND s.id=? AND s.status='ENROLLED'
		AND p.project_id=? AND p.mission_id=? AND p.state='OBSERVED' AND p.role='implementation'
		AND r.socket_path=? AND r.profile_path=?
		AND (f.reservation_id IS NULL OR f.generation=?)
		AND ((p.grant_version=? AND p.coordinator_session_id=?) OR
			(? AND p.grant_version<? AND f.started_turn_id IS NOT NULL AND r.provision_grant_version=p.grant_version
				AND r.provision_coordinator_session_id=p.coordinator_session_id))
	AND NOT EXISTS(SELECT 1 FROM assignments a WHERE a.session_id=s.id AND a.id<>ww.assignment_id AND a.state IN ('CLAIMED','ACTIVE','HANDOFF'))
		AND NOT EXISTS(SELECT 1 FROM writable_worker_retirements r WHERE r.reservation_id=p.id)
		AND `+noUnresolvedNativeGoalForRoute+` AND `+noUnresolvedNativeInterruptForRoute,
		w.ID, task, target.Assignment.ID, target.Assignment.SessionID, grant.ProjectID, grant.MissionID,
		grant.NativeSocket, grant.WritableCodexProfile, target.Assignment.Generation, grant.Version, grant.SessionID,
		priorScope, grant.Version).Scan(&reservation, &start, &outbox, &fresh)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkspaceCaptureSource{}, errors.New("workspace capture requires the exact delegated writer without unresolved native effects")
	}
	if err != nil {
		return WorkspaceCaptureSource{}, err
	}
	var deliveries, delivered int
	err = tx.QueryRow(nativeDirectiveBindings+` SELECT count(*),count(CASE WHEN d.state='DELIVERED' AND h.outbox_id IS NOT NULL THEN 1 END)
		FROM directive_bindings d LEFT JOIN native_handoffs h ON h.outbox_id=d.id
		WHERE d.project_id=? AND d.mission_id=? AND d.task_id=? AND d.assignment_id=?`,
		grant.ProjectID, grant.MissionID, task, target.Assignment.ID).Scan(&deliveries, &delivered)
	if err != nil || deliveries != 1 || delivered != 1 {
		return WorkspaceCaptureSource{}, errors.New("workspace capture requires the exact combined native handoff and settled delivery")
	}
	if target.OpenEndedScope != "" && (!fresh || !grant.AllowOpenEndedGit) {
		return WorkspaceCaptureSource{}, errors.New("open-ended Git capture requires explicit delegation and an exact fresh writer")
	}
	if fresh {
		directive, state, err := readDirectiveBinding(tx, outbox)
		if err != nil || !directive.matches(grant.ProjectID, target.Assignment) || state != "DELIVERED" ||
			start == "" || directive.ReceiptKind != "native_turn" || directive.QueuedMessageID != start {
			return WorkspaceCaptureSource{}, errors.New("workspace capture requires the exact delivered fresh turn receipt")
		}
	}
	worker, err := readNativeWorker(tx.QueryRow(`SELECT `+nativeWorkerColumns+` FROM native_worker_provisions WHERE id=?`, reservation))
	if err != nil {
		return WorkspaceCaptureSource{}, err
	}
	worker.WorkspaceID = w.ID
	return WorkspaceCaptureSource{Workspace: w, Worker: worker, Target: target, FreshTurnID: start}, nil
}

func (s *Store) ReserveWorkspaceArtifactCapture(w Workspace, target CommittedArtifactVerificationTarget, revision string) (WorkspaceArtifactCapture, error) {
	return s.reserveWorkspaceArtifactCapture(w, target, revision, nil, nil)
}

func (s *Store) ReserveCoordinatorWorkspaceArtifactCapture(grant CoordinatorGrant, source WorkspaceCaptureSource, revision string) (WorkspaceArtifactCapture, error) {
	return s.reserveWorkspaceArtifactCapture(source.Workspace, source.Target, revision, &grant, nil)
}

func (s *Store) ReserveOpenEndedWorkspaceCapture(grant CoordinatorGrant, source WorkspaceCaptureSource, measurement OpenEndedGitMeasurement) (WorkspaceArtifactCapture, error) {
	return s.reserveWorkspaceArtifactCapture(source.Workspace, source.Target, measurement.Revision, &grant, &measurement)
}

func (s *Store) reserveWorkspaceArtifactCapture(w Workspace, target CommittedArtifactVerificationTarget, revision string, grant *CoordinatorGrant, measurement *OpenEndedGitMeasurement) (WorkspaceArtifactCapture, error) {
	if !reviewRevisionPattern.MatchString(revision) || revision != strings.ToLower(revision) {
		return WorkspaceArtifactCapture{}, errors.New("artifact capture requires a full Git revision")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return WorkspaceArtifactCapture{}, err
	}
	defer tx.Rollback()
	if grant != nil {
		current, err := coordinatorWorkspaceCaptureSource(tx, *grant, w.ID, target.TaskID, target.Version)
		if err != nil || current.Workspace != w || current.Target != target {
			return WorkspaceArtifactCapture{}, errors.New("delegated workspace capture source changed before reservation")
		}
	}
	if err := validateWorkspaceCapture(tx, w, target); err != nil {
		return WorkspaceArtifactCapture{}, err
	}
	if grant == nil {
		pending, err := freshCaptureNeedsSettlement(tx, w.ProjectID, w.MissionID, w.ID, target.Assignment.ID, target.Assignment.Generation, false)
		if err != nil {
			return WorkspaceArtifactCapture{}, err
		}
		if pending {
			return WorkspaceArtifactCapture{}, errors.New("unsettled fresh capture requires the delegated coordinator and native turn readback")
		}
	}
	c := WorkspaceArtifactCapture{
		WorkspaceCandidate: WorkspaceCandidate{WorkspaceID: w.ID, Revision: revision, Ref: "refs/agent-harness/candidates/" + w.ID, State: "PENDING"},
		TaskID:             target.TaskID, AssignmentID: target.Assignment.ID, Generation: target.Assignment.Generation,
		TaskVersion: target.Version, Path: target.Path, SHA256: target.ExpectedSHA256,
	}
	if target.OpenEndedScope != "" {
		if grant == nil || measurement == nil {
			return WorkspaceArtifactCapture{}, errors.New("open-ended Git capture requires the delegated measured candidate")
		}
		c.ScopeJSON, c.MeasurementJSON, c.SHA256 = target.OpenEndedScope, Marshal(measurement), openEndedDigest(measurement)
		if !c.MatchesTarget(target) || measurement.BaseRevision != w.BaseRevision {
			return WorkspaceArtifactCapture{}, errors.New("candidate measurement does not match the approved capture")
		}
		if err := requireOpenEndedHandoffDigest(tx, target, *measurement); err != nil {
			return WorkspaceArtifactCapture{}, err
		}
	} else if measurement != nil {
		return WorkspaceArtifactCapture{}, errors.New("known-answer capture cannot use open-ended measurement")
	}
	if _, err := tx.Exec(`INSERT INTO workspace_candidates(workspace_id,revision,git_ref,state,created_at) VALUES(?,?,?,'PENDING',?)`,
		c.WorkspaceID, c.Revision, c.Ref, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return WorkspaceArtifactCapture{}, err
	}
	if _, err := tx.Exec(`INSERT INTO workspace_artifact_captures(workspace_id,task_id,assignment_id,generation,task_version,path,sha256,open_ended_measurement)
		VALUES(?,?,?,?,?,?,?,nullif(?,''))`, c.WorkspaceID, c.TaskID, c.AssignmentID, c.Generation, c.TaskVersion, c.Path, c.SHA256, c.MeasurementJSON); err != nil {
		return WorkspaceArtifactCapture{}, err
	}
	return c, tx.Commit()
}

func (s *Store) ConfirmWorkspaceArtifactCapture(w Workspace, c WorkspaceArtifactCapture) error {
	return s.confirmWorkspaceArtifactCapture(w, c, nil, nil)
}

type WorkspaceCaptureObservation struct {
	Worker NativeWorkerReservation
	TurnID string
}

func (s *Store) ConfirmCoordinatorWorkspaceArtifactCapture(grant CoordinatorGrant, w Workspace, c WorkspaceArtifactCapture, observed *WorkspaceCaptureObservation) error {
	return s.confirmWorkspaceArtifactCapture(w, c, &grant, observed)
}

func (s *Store) confirmWorkspaceArtifactCapture(w Workspace, c WorkspaceArtifactCapture, grant *CoordinatorGrant, observed *WorkspaceCaptureObservation) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if grant != nil {
		current, recorded, found, err := coordinatorWorkspaceCaptureReplay(tx, *grant, w.ID, c.TaskID, c.TaskVersion)
		if err != nil || !found || current != w || recorded != c {
			return errors.New("delegated workspace capture source changed before confirmation")
		}
		if observed != nil {
			source, err := coordinatorWorkspaceCaptureSource(tx, *grant, w.ID, c.TaskID, c.TaskVersion)
			if err != nil || source.Worker != observed.Worker || validateCoordinatorIdentifier("terminal turn", observed.TurnID) != nil ||
				(source.FreshTurnID != "" && source.FreshTurnID != observed.TurnID) {
				return errors.New("workspace capture lost its exact managed writer observation")
			}
		}
	}
	if c.ScopeJSON != "" && grant == nil {
		return errors.New("open-ended Git preservation requires the delegated native capture route")
	}
	current, targetErr := readCommittedArtifactTarget(tx, w.ProjectID, w.MissionID, c.TaskID)
	if targetErr == nil {
		if !c.MatchesTarget(current) {
			return errors.New("workspace artifact handoff changed before confirmation")
		}
	} else if historical, err := acceptedWorkspaceArtifact(tx, w, c); err != nil || !historical {
		return errors.New("workspace artifact confirmation requires the matching handoff")
	}
	pending, err := freshCaptureNeedsSettlement(tx, w.ProjectID, w.MissionID, w.ID, c.AssignmentID, c.Generation, false)
	if err != nil {
		return err
	}
	// Older binaries could accept the exact artifact before capture finalized.
	// Reconcile that existing ref without creating a native settlement marker.
	if pending && observed == nil && targetErr == nil {
		return errors.New("fresh capture must confirm its original terminal turn before preservation")
	}
	result, err := tx.Exec(`UPDATE workspace_candidates SET state='PRESERVED',verified_at=COALESCE(verified_at,?)
		WHERE workspace_id=? AND revision=? AND git_ref=?
		AND EXISTS(SELECT 1 FROM workspaces WHERE id=? AND project_id=? AND version=? AND state IN ('READY','QUARANTINED'))
		AND EXISTS(SELECT 1 FROM workspace_artifact_captures a WHERE a.workspace_id=workspace_candidates.workspace_id
			AND a.task_id=? AND a.assignment_id=? AND a.generation=? AND a.task_version=? AND a.path=? AND a.sha256=?
			AND COALESCE(a.open_ended_measurement,'')=?)`,
		time.Now().UTC().Format(time.RFC3339Nano), w.ID, c.Revision, c.Ref, w.ID, w.ProjectID, w.Version,
		c.TaskID, c.AssignmentID, c.Generation, c.TaskVersion, c.Path, c.SHA256, c.MeasurementJSON)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errors.New("artifact capture reservation changed before confirmation")
	}
	if grant != nil {
		payload := map[string]any{
			"project_id": w.ProjectID, "workspace_id": w.ID, "task_id": c.TaskID, "assignment_id": c.AssignmentID,
			"generation": c.Generation, "revision": c.Revision, "grant_version": grant.Version, "coordinator_session_id": grant.SessionID,
			"disposition": "observed_existing_ref",
		}
		if observed != nil {
			payload["disposition"] = "observed_native_quiescence"
			payload["native_session_id"] = observed.Worker.NativeSessionID
			payload["worker_reservation_id"] = observed.Worker.ID
			payload["native_terminal_turn_id"] = observed.TurnID
			// The snapshot and exact quiescence commit together. Settlement
			// releases only the execution slot and retains writer custody.
			if pending {
				update, err := tx.Exec(`UPDATE fresh_writer_contexts SET settled_turn_id=?
					WHERE reservation_id=? AND generation=? AND started_turn_id=? AND settled_turn_id IS NULL`,
					observed.TurnID, observed.Worker.ID, c.Generation, observed.TurnID)
				if err != nil {
					return err
				}
				if n, err := update.RowsAffected(); err != nil || n != 1 {
					return errors.New("fresh writer settlement changed before capture confirmation")
				}
			}
		}
		if err := insertMissionEvent(tx, w.MissionID, "COORDINATOR_WORKSPACE_ARTIFACT_PRESERVED", payload); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (c WorkspaceArtifactCapture) MatchesTarget(target CommittedArtifactVerificationTarget) bool {
	if c.TaskID != target.TaskID || c.TaskVersion != target.Version || c.AssignmentID != target.Assignment.ID || c.Generation != target.Assignment.Generation ||
		c.ScopeJSON != target.OpenEndedScope || c.Path != target.Path {
		return false
	}
	if c.ScopeJSON == "" {
		return c.MeasurementJSON == "" && c.SHA256 == target.ExpectedSHA256
	}
	_, err := c.OpenEndedMeasurement()
	return err == nil
}

func (c WorkspaceArtifactCapture) OpenEndedMeasurement() (OpenEndedGitMeasurement, error) {
	scope, err := ParseOpenEndedGitScope(c.ScopeJSON)
	var measured OpenEndedGitMeasurement
	if err != nil || len(c.MeasurementJSON) > 8192 ||
		json.Unmarshal([]byte(c.MeasurementJSON), &measured) != nil || Marshal(measured) != c.MeasurementJSON ||
		measured.validate(scope, c.Revision) != nil || c.SHA256 != openEndedDigest(measured) {
		return OpenEndedGitMeasurement{}, errors.New("capture has an invalid or unbound open-ended Git measurement")
	}
	return measured, nil
}

func requireOpenEndedHandoffDigest(tx *sql.Tx, target CommittedArtifactVerificationTarget, measurement OpenEndedGitMeasurement) error {
	var digest string
	err := tx.QueryRow(`SELECT e.digest FROM fresh_writer_contexts f JOIN native_handoffs h ON h.outbox_id=f.outbox_id
		JOIN evidence e ON e.id=json_extract(h.response,'$.evidence_id') AND e.task_id=? AND e.assignment_id=?
		AND e.generation=f.generation AND e.kind='COMMITTED_ARTIFACT' AND e.assurance='CLAIM' AND e.source='WORKER'
		JOIN workspace_native_writers w ON w.reservation_id=f.reservation_id AND w.assignment_id=e.assignment_id
		WHERE w.task_id=e.task_id AND f.generation=?`, target.TaskID, target.Assignment.ID, target.Assignment.Generation).Scan(&digest)
	if err != nil || (!strings.HasPrefix(digest, openEndedReportDigestPrefix) && digest != "sha256:"+openEndedDigest(measurement.Files)) {
		return errors.New("worker-supplied output digest differs from the independently measured files")
	}
	return nil
}
