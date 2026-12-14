package store

import (
	"database/sql"
	"errors"
	"path/filepath"

	"agent-harness/internal/core"
)

const unassignedManagedWriter = `
	FROM workspace_native_writers ww JOIN native_worker_provisions p ON p.id=ww.reservation_id
	JOIN sessions s ON s.id=p.native_session_id AND s.project_id=p.project_id AND s.role=p.role
	JOIN workspaces w ON w.id=ww.workspace_id AND w.project_id=p.project_id AND w.mission_id=p.mission_id
	JOIN tasks t ON t.id=ww.task_id AND t.mission_id=p.mission_id AND t.version=ww.task_version
	JOIN workspace_writer_runtime_routes route ON route.reservation_id=p.id
	WHERE p.project_id=?1 AND p.mission_id=?2 AND p.state='OBSERVED' AND p.role='implementation'
	AND route.socket_path=?3 AND route.profile_path=?4 AND ww.assignment_id IS NULL AND w.state='READY'
	AND s.status='ENROLLED' AND t.state IN ('PENDING','READY','BLOCKED')
	AND (t.required_gate<>'COMMITTED_ARTIFACT' OR ?5 OR NOT EXISTS(SELECT 1 FROM team_stage_tasks st WHERE st.task_id=t.id))
	AND NOT EXISTS(SELECT 1 FROM assignments a WHERE a.session_id=s.id)
	AND NOT EXISTS(SELECT 1 FROM fresh_writer_contexts f WHERE f.reservation_id=p.id)
	AND NOT EXISTS(SELECT 1 FROM writable_worker_retirements r WHERE r.reservation_id=p.id)
	AND ` + noUnresolvedNativeGoalForRoute + ` AND ` + noUnresolvedNativeInterruptForRoute

type UnassignedWriterRecovery struct {
	ReservationID string `json:"reservation_id"`
	TaskID        string `json:"task_id"`
	WorkspaceID   string `json:"workspace_id"`
}

func loadWorkerProvisionAuthority(tx *sql.Tx, worker *NativeWorkerReservation) error {
	if worker.WorkspaceID == "" {
		return nil
	}
	err := tx.QueryRow(`SELECT provision_grant_version,provision_coordinator_session_id FROM workspace_writer_runtime_routes WHERE reservation_id=?`, worker.ID).
		Scan(&worker.ProvisionGrantVersion, &worker.ProvisionCoordinatorSessionID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

func (s *Store) CoordinatorUnassignedWriterRecoveries(grant CoordinatorGrant) ([]UnassignedWriterRecovery, bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if err := requireUnassignedWriterGrant(tx, grant); err != nil {
		return nil, false, err
	}
	const limit = 8
	rows, err := tx.Query(`SELECT p.id,t.id,w.id`+unassignedManagedWriter+` AND p.grant_version<?6 ORDER BY p.created_at,p.id LIMIT ?7`,
		grant.ProjectID, grant.MissionID, grant.NativeSocket, grant.WritableCodexProfile, grant.AllowWorkspaceCapture, grant.Version, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var items []UnassignedWriterRecovery
	for rows.Next() {
		if len(items) == limit {
			return items, true, nil
		}
		var item UnassignedWriterRecovery
		if err := rows.Scan(&item.ReservationID, &item.TaskID, &item.WorkspaceID); err != nil {
			return nil, false, err
		}
		items = append(items, item)
	}
	return items, false, rows.Err()
}

func requireUnassignedWriterGrant(tx *sql.Tx, grant CoordinatorGrant) error {
	if !validWorkspaceWriterGrant(grant) || grant.NativeSocket == "" {
		return errors.New("writer recovery requires a current managed native dispatch grant")
	}
	return requireCoordinatorDispatch(tx, grant, "")
}

func readUnassignedWriterRecovery(tx *sql.Tx, grant CoordinatorGrant, id string) (NativeWorkerReservation, WorkspaceWriter, error) {
	if err := requireUnassignedWriterGrant(tx, grant); err != nil {
		return NativeWorkerReservation{}, WorkspaceWriter{}, err
	}
	var found string
	err := tx.QueryRow(`SELECT p.id`+unassignedManagedWriter+` AND p.id=?6 AND (p.grant_version<?7 OR (p.grant_version=?7 AND p.coordinator_session_id=?8))`,
		grant.ProjectID, grant.MissionID, grant.NativeSocket, grant.WritableCodexProfile, grant.AllowWorkspaceCapture, id, grant.Version, grant.SessionID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return NativeWorkerReservation{}, WorkspaceWriter{}, errors.New("no unassigned managed writer on this exact runtime route")
	}
	if err != nil {
		return NativeWorkerReservation{}, WorkspaceWriter{}, err
	}
	worker, err := readNativeWorker(tx.QueryRow(`SELECT `+nativeWorkerColumns+` FROM native_worker_provisions WHERE id=?`, found))
	if err != nil {
		return worker, WorkspaceWriter{}, err
	}
	writer, present, err := readWorkspaceWriter(tx, worker.ID)
	if err != nil || !present {
		return worker, writer, errors.Join(err, errors.New("managed writer binding is unavailable"))
	}
	if IsDirectoryWorkspace(writer.Workspace.Strategy) &&
		(!grant.AllowsDirectoryWorkspace(writer.Workspace.Strategy) || filepath.Dir(writer.Workspace.Directory) != grant.WorkspacePrepareRoot) {
		return worker, writer, errors.New("scratch worker adoption requires the current workspace pool and explicit delegation")
	}
	worker.WorkspaceID = writer.Workspace.ID
	return worker, writer, loadWorkerProvisionAuthority(tx, &worker)
}

func (s *Store) CoordinatorUnassignedWriterForRecovery(grant CoordinatorGrant, id string) (NativeWorkerReservation, WorkspaceWriter, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return NativeWorkerReservation{}, WorkspaceWriter{}, err
	}
	defer tx.Rollback()
	return readUnassignedWriterRecovery(tx, grant, id)
}

func (s *Store) CoordinatorAdoptedWriter(grant CoordinatorGrant, id string) (NativeWorkerReservation, error) {
	worker, _, err := s.CoordinatorNativeWorker(grant, id)
	if err != nil || worker.ProvisionGrantVersion == 0 || worker.ProvisionGrantVersion >= grant.Version {
		return NativeWorkerReservation{}, err
	}
	return worker, nil
}

// AdoptUnassignedWriterWithLockHeld requires a native no-turn observation
// for this exact binding while the caller holds the dispatch lock.
func (s *Store) AdoptUnassignedWriterWithLockHeld(grant CoordinatorGrant, prior NativeWorkerReservation, binding WorkspaceWriter) (NativeWorkerReservation, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return NativeWorkerReservation{}, err
	}
	defer tx.Rollback()
	worker, writer, err := readUnassignedWriterRecovery(tx, grant, prior.ID)
	if err != nil {
		return worker, err
	}
	if worker != prior || writer != binding {
		return worker, core.ErrStaleVersion
	}
	if worker.GrantVersion == grant.Version {
		return worker, nil
	}
	if _, err := tx.Exec(`UPDATE native_worker_provisions SET grant_version=?,coordinator_session_id=? WHERE id=?`, grant.Version, grant.SessionID, worker.ID); err != nil {
		return worker, err
	}
	if err := insertMissionEvent(tx, grant.MissionID, "NATIVE_UNASSIGNED_WRITER_ADOPTED", map[string]any{
		"reservation_id": worker.ID, "task_id": writer.TaskID, "workspace_id": writer.Workspace.ID,
		"previous_grant_version": worker.GrantVersion, "grant_version": grant.Version, "coordinator_session_id": grant.SessionID,
	}); err != nil {
		return worker, err
	}
	worker.GrantVersion, worker.CoordinatorSessionID = grant.Version, grant.SessionID
	return worker, tx.Commit()
}
