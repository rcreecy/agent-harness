package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"agent-harness/internal/core"
)

// ManagedWriterRepair identifies the exact stopped execution whose workspace
// and history will be retained after its native session is archived.
type ManagedWriterRepair struct {
	Worker    NativeWorkerReservation
	Workspace Workspace
	TurnID    string
	OutboxID  string
	Socket    string
	Profile   string
	Attempt   string
	Archived  bool
}

func (s *Store) ManagedWriterRepairForArchive(project, outbox, turn string) (ManagedWriterRepair, error) {
	if err := validateBoundedIdentifier("repair directive", outbox); err != nil {
		return ManagedWriterRepair{}, err
	}
	if err := validateBoundedIdentifier("interrupted turn", turn); err != nil {
		return ManagedWriterRepair{}, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return ManagedWriterRepair{}, err
	}
	defer tx.Rollback()
	return readManagedWriterRepair(tx, project, outbox, turn)
}

func readManagedWriterRepair(tx *sql.Tx, project, outbox, turn string) (ManagedWriterRepair, error) {
	target := ManagedWriterRepair{OutboxID: outbox, TurnID: turn}
	var reservation, session string
	var currentSocket, currentProfile, priorTurn, priorOutbox sql.NullString
	var requested, retirement, interruptResponse, attemptID sql.NullString
	// Repair remains an operator operation under paused dispatch. The archived
	// path can replay after repair advances the task or the grant changes.
	err := tx.QueryRow(nativeDirectiveBindings+` SELECT p.id,s.id,r.runtime_socket,r.runtime_profile,r.repair_turn_id,
		r.repair_outbox_id,r.requested_at,r.finished_at,
		CASE WHEN length(CAST(i.response AS BLOB))<=8192 THEN i.response END,r.repair_attempt_id
		FROM directive_bindings d JOIN assignments a ON a.id=d.assignment_id JOIN tasks t ON t.id=a.task_id
		JOIN workspace_native_writers ww ON ww.assignment_id=a.id AND ww.task_id=t.id
		JOIN workspaces w ON w.id=ww.workspace_id AND w.project_id=d.project_id AND w.mission_id=d.mission_id
		JOIN native_worker_provisions p ON p.id=ww.reservation_id AND p.project_id=d.project_id AND p.mission_id=d.mission_id
		JOIN sessions s ON s.id=p.native_session_id AND s.id=a.session_id AND s.project_id=p.project_id AND s.role='implementation'
		JOIN native_turn_interrupts i ON i.session_id=s.id AND i.project_id=p.project_id AND i.mission_id=p.mission_id
		LEFT JOIN writable_worker_retirements r ON r.reservation_id=p.id
		WHERE d.id=?1 AND d.project_id=?2 AND i.turn_id=?3 AND i.state='OBSERVED' AND p.state='OBSERVED' AND p.role='implementation'
		AND d.assignment_state='QUARANTINED' AND d.state IN ('RECONCILED_UNKNOWN','DELIVERED','FAILED_DEFINITE')
		AND ((r.finished_at IS NOT NULL AND s.status='RETIRED') OR
			(s.status='ENROLLED' AND t.generation=d.generation AND w.state='READY'
			AND ((t.state='BLOCKED' AND EXISTS(SELECT 1 FROM task_blockers b WHERE b.task_id=t.id AND b.blocked_version=t.version
			AND b.cause='`+nativeRecoveryCause+`' AND b.resolved_at IS NULL))
			OR (t.state IN ('READY','PENDING') AND EXISTS(SELECT 1 FROM native_task_repairs old
				WHERE old.outbox_id=d.id AND old.assignment_id=a.id AND old.task_id=t.id
				AND old.project_id=d.project_id AND old.generation=d.generation)))
			AND NOT EXISTS(SELECT 1 FROM assignments other WHERE other.session_id=s.id AND other.id<>a.id)
			AND NOT EXISTS(SELECT 1 FROM assignments other WHERE other.task_id=t.id AND other.generation>d.generation)
			AND (SELECT value FROM runtime_state WHERE key='dispatch_mode')='PAUSED'
			AND `+noUnresolvedNativeGoalForRoute+` AND `+noUnresolvedNativeInterruptForRoute+`))`,
		outbox, project, turn).Scan(&reservation, &session, &currentSocket, &currentProfile, &priorTurn, &priorOutbox, &requested, &retirement, &interruptResponse, &attemptID)
	if errors.Is(err, sql.ErrNoRows) {
		return target, errors.New("repair archive requires paused dispatch and the exact quarantined writer, settled directive and observed interrupted turn")
	}
	if err != nil {
		return target, err
	}
	var interruption NativeInterruptAttempt
	if !interruptResponse.Valid || json.Unmarshal([]byte(interruptResponse.String), &interruption) != nil ||
		interruption.ProjectID != project || interruption.ProvisionID != reservation || interruption.SessionID != session || interruption.TurnID != turn ||
		interruption.State != "OBSERVED" || interruption.Observation == nil || interruption.Observation.State != "OBSERVED" || !interruption.Observation.Attempted ||
		interruption.Observation.ThreadID != session || interruption.Observation.TurnID != turn || interruption.Observation.TurnStatus != "interrupted" {
		return target, errors.New("repair archive requires observed native interruption evidence for the exact writer and turn")
	}
	target.Worker, err = readNativeWorker(tx.QueryRow(`SELECT `+nativeWorkerColumns+` FROM native_worker_provisions WHERE id=?`, reservation))
	if err != nil {
		return target, err
	}
	writer, found, err := readWorkspaceWriter(tx, reservation)
	if err != nil || !found {
		return target, errors.New("repair archive requires the original managed worktree")
	}
	target.Workspace, target.Worker.WorkspaceID = writer.Workspace, writer.Workspace.ID
	if requested.Valid {
		if !currentSocket.Valid || currentSocket.String == "" || !currentProfile.Valid || currentProfile.String == "" ||
			priorOutbox.String != outbox || priorTurn.String != turn || attemptID.String == "" {
			return target, errors.New("existing archive reservation does not match the repair directive and turn")
		}
		target.Socket, target.Profile, target.Attempt, target.Archived = currentSocket.String, currentProfile.String, attemptID.String, retirement.Valid
		return target, nil
	}
	grant, err := readCoordinatorGrant(tx, project)
	if err != nil {
		return target, err
	}
	if err := requireOriginalRepairGrant(tx, target, grant); err != nil {
		return target, err
	}
	target.Socket, target.Profile = grant.NativeSocket, grant.WritableCodexProfile
	return target, nil
}

func (s *Store) ReserveManagedWriterRepairArchiveWithLockHeld(target ManagedWriterRepair, alreadyArchived bool) (string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	current, err := readManagedWriterRepair(tx, target.Worker.ProjectID, target.OutboxID, target.TurnID)
	if err != nil || current != target || current.Archived {
		return "", errors.New("managed repair archive binding changed before reservation")
	}
	if target.Attempt != "" {
		return "", nil
	}
	if alreadyArchived {
		return "", errors.New("observed archive has no prior authorized repair archive reservation")
	}
	target.Attempt = core.NewID()
	if _, err := tx.Exec(`INSERT INTO writable_worker_retirements(reservation_id,requested_at,runtime_socket,runtime_profile,repair_outbox_id,repair_turn_id,repair_attempt_id)
		VALUES(?,?,?,?,?,?,?)`, target.Worker.ID, time.Now().UTC().Format(time.RFC3339Nano), target.Socket, target.Profile, target.OutboxID, target.TurnID, target.Attempt); err != nil {
		return "", err
	}
	if err := recordManagedRepairArchive(tx, target, "NATIVE_MANAGED_WRITER_REPAIR_ARCHIVE_RESERVED"); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return target.Attempt, nil
}

func (s *Store) FinishManagedWriterRepairArchiveWithLockHeld(target ManagedWriterRepair) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, err := readManagedWriterRepair(tx, target.Worker.ProjectID, target.OutboxID, target.TurnID)
	if err != nil || current != target || current.Archived {
		return errors.New("managed repair archive binding changed before finalization")
	}
	if err := finishManagedWriterRetirement(tx, target.Worker, target.Socket, target.Profile); err != nil {
		return err
	}
	if err := recordManagedRepairArchive(tx, target, "NATIVE_MANAGED_WRITER_REPAIR_ARCHIVED"); err != nil {
		return err
	}
	return tx.Commit()
}

// AbandonManagedWriterRepairArchiveWithLockHeld requires an operator-attested
// stopped prior runtime and a fresh native observation of the unarchived turn.
// The task and workspace stay fenced until a new explicit archive succeeds.
func (s *Store) AbandonManagedWriterRepairArchiveWithLockHeld(target ManagedWriterRepair) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, err := readManagedWriterRepair(tx, target.Worker.ProjectID, target.OutboxID, target.TurnID)
	if err != nil || current != target || current.Archived {
		return errors.New("managed repair archive binding changed before abandonment")
	}
	if target.Attempt == "" {
		return errors.New("abandonment requires an exact reserved archive attempt")
	}
	grant, err := readCoordinatorGrant(tx, target.Worker.ProjectID)
	if err != nil || requireOriginalRepairGrant(tx, target, grant) != nil {
		return errors.New("abandonment requires the original writer grant to permit a fresh attempt")
	}
	result, err := tx.Exec(`DELETE FROM writable_worker_retirements WHERE reservation_id=? AND finished_at IS NULL
		AND repair_outbox_id=? AND repair_turn_id=? AND runtime_socket=? AND runtime_profile=? AND repair_attempt_id=?`,
		target.Worker.ID, target.OutboxID, target.TurnID, target.Socket, target.Profile, target.Attempt)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		return errors.New("no exact unfinished repair archive can be abandoned")
	}
	if err := recordManagedRepairArchive(tx, target, "NATIVE_MANAGED_WRITER_REPAIR_ARCHIVE_ABANDONED"); err != nil {
		return err
	}
	return tx.Commit()
}

func requireOriginalRepairGrant(tx *sql.Tx, target ManagedWriterRepair, grant CoordinatorGrant) error {
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil || !validWorkspaceWriterGrant(grant) ||
		grant.MissionID != target.Worker.MissionID || grant.Version != target.Worker.GrantVersion || grant.SessionID != target.Worker.CoordinatorSessionID {
		return errors.New("fresh repair archive requires the original managed writer runtime grant")
	}
	return nil
}

func recordManagedRepairArchive(tx *sql.Tx, target ManagedWriterRepair, event string) error {
	return insertMissionEvent(tx, target.Worker.MissionID, event, map[string]any{
		"project_id": target.Worker.ProjectID, "reservation_id": target.Worker.ID, "workspace_id": target.Workspace.ID,
		"session_id": target.Worker.NativeSessionID, "turn_id": target.TurnID, "outbox_id": target.OutboxID, "attempt": target.Attempt, "actor": "operator",
	})
}
