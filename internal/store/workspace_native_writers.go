package store

import (
	"database/sql"
	"errors"
	"path/filepath"

	"agent-harness/internal/core"
)

type WorkspaceWriter struct {
	Workspace        Workspace
	TaskID           string
	TaskVersion      int
	RequestedVersion int
}

func (s *Store) WorkspaceWriterObligation(w Workspace) (bool, error) {
	var exists bool
	err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM workspace_native_writers ww JOIN native_worker_provisions p ON p.id=ww.reservation_id
		JOIN workspaces w ON w.id=ww.workspace_id WHERE w.id=? AND w.project_id=? AND p.state<>'FAILED_DEFINITE')`,
		w.ID, w.ProjectID).Scan(&exists)
	return exists, err
}

func carryUnassignedWorkspaceTaskVersion(tx *sql.Tx, task string, previous int) error {
	if _, err := tx.Exec(`UPDATE workspace_native_reviewers SET task_version=?
		WHERE task_id=? AND task_version=? AND assignment_id IS NULL`, previous+1, task, previous); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE workspace_native_writers SET task_version=?
		WHERE task_id=? AND task_version=? AND assignment_id IS NULL`, previous+1, task, previous)
	return err
}

func readWorkspaceWriter(db interface {
	QueryRow(string, ...any) *sql.Row
}, reservation string) (WorkspaceWriter, bool, error) {
	var writer WorkspaceWriter
	var id string
	err := db.QueryRow(`SELECT workspace_id,task_id,task_version,requested_version FROM workspace_native_writers WHERE reservation_id=?`,
		reservation).Scan(&id, &writer.TaskID, &writer.TaskVersion, &writer.RequestedVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkspaceWriter{}, false, nil
	}
	if err != nil {
		return WorkspaceWriter{}, false, err
	}
	writer.Workspace, err = scanWorkspace(db.QueryRow("SELECT "+workspaceColumns+" FROM workspaces WHERE id=?", id))
	return writer, err == nil, err
}

func reserveWorkspaceWriter(tx *sql.Tx, grant CoordinatorGrant, reservation, workspace, task string, version int) error {
	if err := requireTeamNativeDispatch(tx, task); err != nil {
		return err
	}
	if err := requireTaskDispatchAvailable(tx, task); err != nil {
		return err
	}
	if !grant.AllowWorkspaceCapture {
		var teamArtifact bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM team_stage_tasks st JOIN tasks t ON t.id=st.task_id
			WHERE t.id=? AND t.required_gate=?)`, task, CommittedArtifactGate).Scan(&teamArtifact); err != nil {
			return err
		}
		if teamArtifact {
			return errors.New("managed team artifact stage requires delegated workspace capture")
		}
	}
	var eligible bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM workspaces w JOIN tasks t ON t.mission_id=w.mission_id
		LEFT JOIN task_workstreams tw ON tw.task_id=t.id
		WHERE w.id=? AND w.project_id=? AND w.mission_id=? AND w.state='READY'
		AND ((w.strategy='GIT_WORKTREE' AND w.admin_id=w.id) OR
			(((? AND w.strategy='SCRATCH_DIRECTORY') OR (? AND w.strategy='ARTIFACT_DIRECTORY')) AND w.admin_id<>'' AND w.base_revision=''
			AND t.required_gate='INDEPENDENT_REVIEW' AND EXISTS(
				SELECT 1 FROM coordinator_worktree_requests cr WHERE cr.workspace_id=w.id AND cr.project_id=w.project_id AND cr.mission_id=w.mission_id)))
		AND t.id=? AND t.version=? AND t.required_role='implementation'
		AND (t.state='READY' OR (t.state='PENDING' AND EXISTS(SELECT 1 FROM task_dependencies d
			JOIN tasks p ON p.id=d.prerequisite_id AND p.mission_id=t.mission_id
			WHERE d.task_id=t.id AND p.state<>'ACCEPTED')))
		AND COALESCE(w.workstream_id,'')=COALESCE(tw.workstream_id,'')
		AND NOT EXISTS(SELECT 1 FROM workspace_candidates c WHERE c.workspace_id=w.id)
		AND NOT EXISTS(SELECT 1 FROM writable_worker_fences f WHERE f.project_id=w.project_id)
		AND NOT EXISTS(SELECT 1 FROM workspace_native_writers other JOIN native_worker_provisions p ON p.id=other.reservation_id
			WHERE other.task_id=t.id AND p.state IN ('PENDING','OBSERVED','UNKNOWN','RECONCILED_UNKNOWN')
			AND `+unreleasedWorkspaceTaskRoute+`))`,
		workspace, grant.ProjectID, grant.MissionID, grant.AllowScratchWorkspace, grant.AllowArtifactWorkspace, task, version).Scan(&eligible); err != nil {
		return err
	}
	if !eligible {
		return errors.New("workspace and task must be independently eligible in the granted workstream")
	}
	var scratchDirectory string
	err := tx.QueryRow(`SELECT directory FROM workspaces WHERE id=? AND strategy IN ('SCRATCH_DIRECTORY','ARTIFACT_DIRECTORY')`, workspace).Scan(&scratchDirectory)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if scratchDirectory != "" && filepath.Dir(scratchDirectory) != grant.WorkspacePrepareRoot {
		return errors.New("scratch worker reservation requires the current approved pool")
	}
	if scratchDirectory == "" {
		if err := requireCrossMissionGitScope(tx, grant, task); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT INTO workspace_native_writers(workspace_id,reservation_id,task_id,requested_version,task_version) VALUES(?,?,?,?,?)`,
		workspace, reservation, task, version, version); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO workspace_writer_runtime_routes(reservation_id,socket_path,profile_path,provision_grant_version,provision_coordinator_session_id)
		VALUES(?,?,?,?,?)`, reservation, grant.NativeSocket, grant.WritableCodexProfile, grant.Version, grant.SessionID); err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE tasks SET native_required=1 WHERE id=? AND version=?`, task, version)
	return err
}

func (s *Store) NativeWriterWorkspace(grant CoordinatorGrant, session string) (WorkspaceWriter, bool, error) {
	var id string
	err := s.db.QueryRow(`SELECT id FROM native_worker_provisions WHERE native_session_id=? AND project_id=? AND mission_id=?
		AND grant_version=? AND coordinator_session_id=? AND state='OBSERVED'`,
		session, grant.ProjectID, grant.MissionID, grant.Version, grant.SessionID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkspaceWriter{}, false, nil
	}
	if err != nil {
		return WorkspaceWriter{}, false, err
	}
	return readWorkspaceWriter(s.db, id)
}

func (s *Store) ReplayWorkspaceWriter(grant CoordinatorGrant, request, workspace, task string, version int) (NativeWorkerReservation, bool, error) {
	return s.replayWorkspaceWriter(grant, request, workspace, task, version, false)
}

func (s *Store) replayWorkspaceWriter(grant CoordinatorGrant, request, workspace, task string, version int, freshWriter bool) (NativeWorkerReservation, bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return NativeWorkerReservation{}, false, err
	}
	defer tx.Rollback()
	if err := requireNativeWorkerGrant(tx, grant); err != nil || !grant.WorkspaceWriters {
		return NativeWorkerReservation{}, false, errors.New("workspace writer replay requires current delegation")
	}
	item, err := readNativeWorker(tx.QueryRow("SELECT "+nativeWorkerColumns+` FROM native_worker_provisions
		WHERE project_id=? AND mission_id=? AND request_id=?`, grant.ProjectID, grant.MissionID, request))
	if errors.Is(err, sql.ErrNoRows) {
		return NativeWorkerReservation{}, false, nil
	}
	if err != nil {
		return NativeWorkerReservation{}, false, err
	}
	writer, found, err := readWorkspaceWriter(tx, item.ID)
	if err != nil || !found || writer.Workspace.ID != workspace || writer.TaskID != task || writer.RequestedVersion != version {
		return NativeWorkerReservation{}, false, errors.New("workspace writer request is already bound to different inputs")
	}
	if err := requireExecutionRequestMode(tx, item.ID, freshWriter); err != nil {
		return NativeWorkerReservation{}, false, err
	}
	item.WorkspaceID = workspace
	return item, true, loadWorkerProvisionAuthority(tx, &item)
}

func attachWorkspaceAssignment(tx *sql.Tx, grant *CoordinatorGrant, assignment core.Assignment, version int) error {
	var pinned bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM workspace_native_writers ww JOIN native_worker_provisions p ON p.id=ww.reservation_id
		WHERE ww.task_id=? AND p.state<>'FAILED_DEFINITE')`, assignment.TaskID).Scan(&pinned); err != nil {
		return err
	}
	if grant == nil || !grant.WorkspaceWriters {
		if pinned {
			return errors.New("task version is reserved to a managed worktree writer")
		}
		return nil
	}
	var role string
	if err := tx.QueryRow(`SELECT role FROM sessions WHERE id=?`, assignment.SessionID).Scan(&role); err != nil {
		return err
	}
	if role != core.RoleImplementation {
		return nil
	}
	if err := requireScratchWriterPool(tx, *grant, assignment.SessionID); err != nil {
		return err
	}
	var gitWriter bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM workspace_native_writers ww
		JOIN native_worker_provisions p ON p.id=ww.reservation_id JOIN workspaces w ON w.id=ww.workspace_id
		WHERE p.native_session_id=? AND p.project_id=? AND p.mission_id=? AND p.grant_version=? AND p.coordinator_session_id=?
		AND w.strategy='GIT_WORKTREE')`, assignment.SessionID, grant.ProjectID, grant.MissionID, grant.Version, grant.SessionID).Scan(&gitWriter); err != nil {
		return err
	}
	if gitWriter {
		if err := requireCrossMissionGitScope(tx, *grant, assignment.TaskID); err != nil {
			return err
		}
	}
	result, err := tx.Exec(`UPDATE workspace_native_writers SET assignment_id=? WHERE assignment_id IS NULL
		AND task_id=? AND task_version=? AND reservation_id IN (
			SELECT p.id FROM native_worker_provisions p JOIN workspaces w ON w.id=workspace_native_writers.workspace_id
			WHERE p.native_session_id=? AND p.project_id=? AND p.mission_id=? AND p.grant_version=? AND p.coordinator_session_id=?
			AND p.state='OBSERVED' AND w.state='READY')`, assignment.ID, assignment.TaskID, version,
		assignment.SessionID, grant.ProjectID, grant.MissionID, grant.Version, grant.SessionID)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		return errors.New("workspace writer can only claim its reserved task version once")
	}
	return nil
}

func requireScratchWriterPool(tx *sql.Tx, grant CoordinatorGrant, session string) error {
	var directory, strategy string
	err := tx.QueryRow(`SELECT w.directory,w.strategy FROM workspace_native_writers ww
		JOIN native_worker_provisions p ON p.id=ww.reservation_id JOIN workspaces w ON w.id=ww.workspace_id
		WHERE p.native_session_id=? AND p.project_id=? AND p.mission_id=? AND p.grant_version=? AND p.coordinator_session_id=?
		AND w.strategy IN ('SCRATCH_DIRECTORY','ARTIFACT_DIRECTORY')`, session, grant.ProjectID, grant.MissionID, grant.Version, grant.SessionID).Scan(&directory, &strategy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !grant.AllowsDirectoryWorkspace(strategy) || filepath.Dir(directory) != grant.WorkspacePrepareRoot {
		return errors.New("scratch writer launch requires the current workspace pool and explicit delegation")
	}
	return nil
}

// A writer reservation pins its task and version before a native session may
// exist. Both the route snapshot and the eventual transactional claim use it.
const workspaceRouteForTask = snapshotReviewerRoute + ` AND (NOT EXISTS(SELECT 1 FROM workspace_native_writers ww WHERE ww.reservation_id=p.id)
	OR EXISTS(SELECT 1 FROM workspace_native_writers ww JOIN workspaces w ON w.id=ww.workspace_id
		WHERE ww.reservation_id=p.id AND ww.task_id=t.id AND ww.task_version=t.version AND ww.assignment_id IS NULL AND w.state='READY'))`

// Both the observed archive and the one-generation operator repair must match
// the old assignment. The workspace allocation remains an independent fence.
const unreleasedWorkspaceTaskRoute = `NOT EXISTS(SELECT 1 FROM writable_worker_retirements r
	JOIN native_task_repairs repair ON repair.outbox_id=r.repair_outbox_id
	WHERE r.reservation_id=other.reservation_id AND r.finished_at IS NOT NULL
	AND repair.assignment_id=other.assignment_id AND repair.task_id=other.task_id)`

const noForeignWorkspaceRouteForTask = `NOT EXISTS(SELECT 1 FROM workspace_native_writers other JOIN native_worker_provisions wp ON wp.id=other.reservation_id
	WHERE other.task_id=t.id AND wp.state<>'FAILED_DEFINITE' AND wp.id<>p.id AND ` + unreleasedWorkspaceTaskRoute + `)`
