package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"time"

	"agent-harness/internal/core"
)

func (s *Store) CoordinatorWorkspaceForWriterArchive(grant CoordinatorGrant, worker NativeWorkerReservation) (Workspace, string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return Workspace{}, "", err
	}
	defer tx.Rollback()
	if worker.GrantVersion == grant.Version && !grant.WriterArchiveRecoveryOnly() {
		if err := requireCompletedManagedWriter(tx, grant, worker); err != nil {
			return Workspace{}, "", err
		}
	} else {
		if err := requireCompletedManagedWriter(tx, grant, worker); err != nil {
			prior, finished, err := readRecoverableWriterRetirement(tx, grant, worker.ID)
			if err != nil || prior != worker || finished {
				return Workspace{}, "", errors.New("managed archive recovery no longer matches the bound runtime")
			}
		}
	}
	writer, found, err := readWorkspaceWriter(tx, worker.ID)
	if err != nil || !found || writer.Workspace.ID != worker.WorkspaceID {
		return Workspace{}, "", errors.New("managed writer has no matching workspace")
	}
	var settledTurn string
	err = tx.QueryRow(`SELECT COALESCE((SELECT f.settled_turn_id FROM fresh_writer_contexts f
		JOIN workspace_native_writers ww ON ww.reservation_id=f.reservation_id
		JOIN assignments a ON a.id=ww.assignment_id AND a.generation=f.generation
		WHERE f.reservation_id=? AND f.settled_turn_id=f.started_turn_id),'')`,
		worker.ID).Scan(&settledTurn)
	return writer.Workspace, settledTurn, err
}

// ReserveManagedWriterRetirementWithLockHeld records the archive effect before
// the native call. Only the current grant can submit it, at most once.
func (s *Store) ReserveManagedWriterRetirementWithLockHeld(grant CoordinatorGrant, worker NativeWorkerReservation, alreadyArchived bool) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err := requireCompletedManagedWriter(tx, grant, worker); err != nil {
		return false, err
	}
	if alreadyArchived {
		var pending bool
		err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM writable_worker_retirements WHERE reservation_id=? AND finished_at IS NULL
			AND runtime_socket=? AND runtime_profile=?)`, worker.ID, grant.NativeSocket, grant.WritableCodexProfile).Scan(&pending)
		if err != nil {
			return false, err
		}
		if !pending {
			return false, errors.New("observed archive has no prior authorized managed writer retirement")
		}
		return false, nil
	}
	result, err := tx.Exec(`INSERT INTO writable_worker_retirements(reservation_id,requested_at,runtime_socket,runtime_profile)
		VALUES(?,?,?,?) ON CONFLICT DO NOTHING`, worker.ID, time.Now().UTC().Format(time.RFC3339Nano), grant.NativeSocket, grant.WritableCodexProfile)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if count == 1 {
		if err := recordNativeWorkerEvent(tx, worker, "NATIVE_MANAGED_WRITER_ARCHIVE_RESERVED"); err != nil {
			return false, err
		}
		if worker.GrantVersion != grant.Version {
			if err := recordPriorWriterArchiveActor(tx, grant, worker, "DELEGATED"); err != nil {
				return false, err
			}
		}
	}
	return count == 1, tx.Commit()
}

// FinishManagedWriterRetirementWithLockHeld requires terminal archive evidence
// from the caller. It retains the workspace and all assignment history.
func (s *Store) FinishManagedWriterRetirementWithLockHeld(grant CoordinatorGrant, worker NativeWorkerReservation, recovery bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if recovery {
		if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
			return err
		}
		if !grant.WriterArchiveRecoveryOnly() && !grant.AllowManagedRetirement {
			return errors.New("managed archive readback has no current delegation")
		}
		item, finished, err := readRecoverableWriterRetirement(tx, grant, worker.ID)
		if err != nil || item != worker || finished {
			return errors.New("managed archive recovery no longer matches the bound runtime")
		}
	} else if err := requireCompletedManagedWriter(tx, grant, worker); err != nil {
		return err
	}
	if err := requireDisposedManagedWriter(tx, worker, false); err != nil {
		return err
	}
	if err := finishManagedWriterRetirement(tx, worker, grant.NativeSocket, grant.WritableCodexProfile); err != nil {
		return err
	}
	if err := recordNativeWorkerEvent(tx, worker, "NATIVE_MANAGED_WRITER_ARCHIVED"); err != nil {
		return err
	}
	if recovery {
		if err := insertMissionEvent(tx, grant.MissionID, "NATIVE_MANAGED_WRITER_ARCHIVE_RECOVERED", map[string]any{
			"project_id": grant.ProjectID, "reservation_id": worker.ID, "original_grant_version": worker.GrantVersion,
			"provision_grant_version": worker.ProvisionGrantVersion,
			"grant_version":           grant.Version, "coordinator_session_id": grant.SessionID,
		}); err != nil {
			return err
		}
	}
	if !recovery && worker.GrantVersion != grant.Version {
		if err := recordPriorWriterArchiveActor(tx, grant, worker, "CONFIRMED"); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func recordPriorWriterArchiveActor(tx *sql.Tx, grant CoordinatorGrant, worker NativeWorkerReservation, disposition string) error {
	var strategy string
	if err := tx.QueryRow("SELECT strategy FROM workspaces WHERE id=?", worker.WorkspaceID).Scan(&strategy); err != nil {
		return err
	}
	kind := "NATIVE_CAPTURE_WRITER_ARCHIVE_" + disposition
	if strategy == "ARTIFACT_DIRECTORY" {
		kind = "NATIVE_DIRECTORY_WRITER_ARCHIVE_" + disposition
	}
	return insertMissionEvent(tx, grant.MissionID, kind, map[string]any{
		"project_id": grant.ProjectID, "reservation_id": worker.ID, "workspace_id": worker.WorkspaceID,
		"original_grant_version": worker.GrantVersion, "original_coordinator_session_id": worker.CoordinatorSessionID,
		"grant_version": grant.Version, "coordinator_session_id": grant.SessionID,
	})
}

func finishManagedWriterRetirement(tx *sql.Tx, worker NativeWorkerReservation, socket, profile string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, mutation := range []struct {
		query string
		args  []any
	}{
		{`UPDATE writable_worker_retirements SET finished_at=? WHERE reservation_id=? AND finished_at IS NULL
			AND runtime_socket=? AND runtime_profile=?`, []any{now, worker.ID, socket, profile}},
		{`UPDATE sessions SET status='RETIRED' WHERE id=? AND project_id=? AND role='implementation' AND status='ENROLLED'`,
			[]any{worker.NativeSessionID, worker.ProjectID}},
	} {
		result, err := tx.Exec(mutation.query, mutation.args...)
		if err != nil {
			return err
		}
		if count, err := result.RowsAffected(); err != nil || count != 1 {
			return errors.New("managed writer retirement changed before completion")
		}
	}
	return nil
}

func requireCompletedManagedWriter(tx *sql.Tx, grant CoordinatorGrant, worker NativeWorkerReservation) error {
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return err
	}
	if !grant.AllowManagedRetirement || !validWorkspaceWriterGrant(grant) || worker.Role != core.RoleImplementation || worker.State != NativeWorkerObserved ||
		worker.ProjectID != grant.ProjectID || worker.MissionID != grant.MissionID || worker.WorkspaceID == "" {
		return errors.New("managed writer retirement requires the exact current managed allocation")
	}
	if worker.GrantVersion != grant.Version || worker.CoordinatorSessionID != grant.SessionID {
		if prior, err := readPriorManagedWriterForArchive(tx, grant, worker.ID); err != nil {
			return err
		} else if prior != worker {
			return errors.New("prior archive does not match the recorded writer")
		}
	}
	return requireDisposedManagedWriter(tx, worker, false)
}

// PriorManagedWriterForArchive binds replacement archive authority to the
// original accepted output or superseded capture and its private runtime.
func (s *Store) PriorManagedWriterForArchive(grant CoordinatorGrant, id string) (NativeWorkerReservation, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return NativeWorkerReservation{}, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return NativeWorkerReservation{}, err
	}
	return readPriorManagedWriterForArchive(tx, grant, id)
}

func readPriorManagedWriterForArchive(tx *sql.Tx, grant CoordinatorGrant, id string) (NativeWorkerReservation, error) {
	if !validWorkspaceWriterGrant(grant) || !grant.AllowManagedRetirement || grant.WorkspacePrepareRoot == "" {
		return NativeWorkerReservation{}, errors.New("prior writer archive requires explicit retirement delegation and workspace pool")
	}
	item, err := readNativeWorker(tx.QueryRow("SELECT "+nativeWorkerColumns+` FROM native_worker_provisions p WHERE p.id=? AND p.project_id=? AND p.mission_id=?
		AND p.grant_version<? AND EXISTS(SELECT 1 FROM workspace_writer_runtime_routes r WHERE r.reservation_id=p.id
			AND r.socket_path=? AND r.profile_path=?)`, id, grant.ProjectID, grant.MissionID, grant.Version, grant.NativeSocket, grant.WritableCodexProfile))
	if err != nil {
		return NativeWorkerReservation{}, err
	}
	writer, found, err := readWorkspaceWriter(tx, id)
	if err != nil || !found || filepath.Dir(writer.Workspace.Directory) != grant.WorkspacePrepareRoot {
		return NativeWorkerReservation{}, errors.New("prior writer archive requires the original workspace and pool")
	}
	item.WorkspaceID = writer.Workspace.ID
	if err := loadWorkerProvisionAuthority(tx, &item); err != nil {
		return NativeWorkerReservation{}, err
	}
	if writer.Workspace.Strategy == "GIT_WORKTREE" {
		if err := requireDisposedManagedWriter(tx, item, true); err == nil {
			return item, nil
		}
		return item, requirePriorAcceptedCaptureArchive(tx, grant, item, writer.Workspace)
	}
	if writer.Workspace.Strategy != "ARTIFACT_DIRECTORY" || !directoryWorkspaceInGrant(grant, writer.Workspace) {
		return NativeWorkerReservation{}, errors.New("prior directory archive requires explicit artifact delegation")
	}
	if err := requireDisposedManagedWriter(tx, item, false); err != nil {
		return NativeWorkerReservation{}, err
	}
	deliverable, err := readDirectoryDeliverable(tx, writer.Workspace.ID)
	if err != nil {
		return NativeWorkerReservation{}, err
	}
	report, err := readNativeReviewArtifact(tx, grant.ProjectID, grant.MissionID, writer.TaskID, deliverable.EvidenceID)
	if err != nil || report.DecisionState != "ACCEPTANCE_RECORDED" || !reportPinsDirectoryDeliverable(report.Text, deliverable.SHA256) {
		return NativeWorkerReservation{}, errors.New("prior directory archive requires the exact accepted preserved deliverable")
	}
	return item, nil
}

func requirePriorAcceptedCaptureArchive(tx *sql.Tx, grant CoordinatorGrant, worker NativeWorkerReservation, workspace Workspace) error {
	capture, found, err := readWorkspaceArtifactCapture(tx, workspace)
	if err != nil || !found || capture.State != "PRESERVED" || workspace.BaseRevision != grant.WorkspacePrepareBase {
		return errors.New("prior writer archive requires a preserved capture on the delegated base")
	}
	accepted, err := acceptedWorkspaceArtifact(tx, workspace, capture)
	if err != nil || !accepted {
		return errors.New("prior writer archive requires acceptance of the exact capture")
	}
	var settled bool
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM fresh_writer_contexts f
		JOIN workspace_native_writers w ON w.reservation_id=f.reservation_id
		JOIN workspace_writer_runtime_routes r ON r.reservation_id=f.reservation_id
		WHERE f.reservation_id=? AND w.workspace_id=? AND w.task_id=? AND w.assignment_id=?
		AND f.generation=? AND f.started_turn_id=f.settled_turn_id
		AND r.provision_grant_version=? AND r.provision_coordinator_session_id=?)`,
		worker.ID, workspace.ID, capture.TaskID, capture.AssignmentID, capture.Generation,
		worker.GrantVersion, worker.CoordinatorSessionID).Scan(&settled)
	if err != nil {
		return err
	}
	if !settled {
		return errors.New("prior accepted capture archive requires the exact settled fresh writer")
	}
	return requireDisposedManagedWriter(tx, worker, false)
}

func requireDisposedManagedWriter(tx *sql.Tx, worker NativeWorkerReservation, supersededOnly bool) error {
	var taskID, assignmentID string
	err := tx.QueryRow(`SELECT t.id,a.id FROM native_worker_provisions p
		JOIN sessions s ON s.id=p.native_session_id AND s.project_id=p.project_id AND s.role=p.role
		JOIN workspace_native_writers ww ON ww.reservation_id=p.id JOIN workspaces w ON w.id=ww.workspace_id
		JOIN tasks t ON t.id=ww.task_id AND t.mission_id=p.mission_id
		JOIN assignments a ON a.id=ww.assignment_id AND a.task_id=t.id AND a.generation=t.generation AND a.session_id=s.id
		WHERE p.id=?1 AND p.project_id=?2 AND p.mission_id=?3 AND p.grant_version=?4 AND p.coordinator_session_id=?5
		AND s.id=?6 AND w.id=?7 AND w.project_id=p.project_id AND w.mission_id=p.mission_id AND w.state='READY'
		AND p.state='OBSERVED' AND p.role='implementation' AND s.status='ENROLLED'
		AND ((NOT ?8 AND t.state='ACCEPTED') OR `+supersededCaptureWriterProof+`) AND a.state='RELEASED'
		AND NOT EXISTS(SELECT 1 FROM assignments other WHERE other.session_id=s.id AND other.id<>a.id)
		AND `+noUnresolvedNativeGoalForRoute+` AND `+noUnresolvedNativeInterruptForRoute,
		worker.ID, worker.ProjectID, worker.MissionID, worker.GrantVersion, worker.CoordinatorSessionID, worker.NativeSessionID, worker.WorkspaceID, supersededOnly).
		Scan(&taskID, &assignmentID)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("managed writer retirement requires an accepted or superseded, released assignment with reconciled native effects")
	}
	if err != nil {
		return err
	}
	var deliveries, delivered int
	err = tx.QueryRow(nativeDirectiveBindings+` SELECT count(*),count(CASE WHEN d.state='DELIVERED' AND h.outbox_id IS NOT NULL THEN 1 END)
		FROM directive_bindings d LEFT JOIN native_handoffs h ON h.outbox_id=d.id
		WHERE d.project_id=? AND d.mission_id=? AND d.task_id=? AND d.assignment_id=?`,
		worker.ProjectID, worker.MissionID, taskID, assignmentID).Scan(&deliveries, &delivered)
	if err != nil {
		return err
	}
	if deliveries != 1 || delivered != 1 {
		return errors.New("managed writer retirement requires the assignment's exact combined native handoff and settled delivery")
	}
	return nil
}

// The outer aliases bind the exact workspace, task, assignment, and native
// writer. Supersession is terminal custody evidence, not artifact acceptance.
const supersededCaptureWriterProof = `EXISTS(
	SELECT 1 FROM workspace_artifact_captures c
	JOIN workspace_candidates candidate ON candidate.workspace_id=c.workspace_id AND candidate.state='PRESERVED'
	JOIN capture_repairs repair ON repair.source_workspace_id=c.workspace_id
	JOIN capture_repair_closeouts closed ON closed.task_id=repair.task_id AND closed.source_task_id=c.task_id
	JOIN tasks repaired ON repaired.id=closed.task_id AND repaired.mission_id=w.mission_id AND repaired.state='ACCEPTED'
	JOIN committed_artifact_verifications verification ON verification.task_id=repaired.id
		AND verification.revision=json_extract(closed.response,'$.revision')
		AND verification.evidence_id=json_extract(closed.response,'$.acceptance_evidence_id')
	JOIN events disposition ON disposition.kind='TASK_SUPERSEDED' AND disposition.task_id=t.id
		AND disposition.assignment_id=a.id AND disposition.generation=a.generation AND disposition.payload=closed.response
	JOIN fresh_writer_contexts fresh ON fresh.reservation_id=ww.reservation_id AND fresh.generation=a.generation
		AND fresh.settled_turn_id=fresh.started_turn_id
	WHERE w.strategy='GIT_WORKTREE' AND t.state='SUPERSEDED' AND c.workspace_id=w.id AND c.task_id=t.id
	AND c.assignment_id=a.id AND c.generation=a.generation AND t.version=c.task_version+1
	AND candidate.revision=json_extract(repair.context,'$.rejected_revision')
)`
