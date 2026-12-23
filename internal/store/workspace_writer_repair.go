package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"time"

	"agent-harness/internal/core"
)

type ManagedWriterRepairStatus struct {
	TaskID           string `json:"task_id"`
	TaskVersion      int    `json:"task_version"`
	AssignmentID     string `json:"assignment_id"`
	Generation       int    `json:"generation"`
	WorkspaceID      string `json:"workspace_id"`
	SessionID        string `json:"session_id"`
	TurnID           string `json:"turn_id"`
	OutboxID         string `json:"outbox_id"`
	Delivery         string `json:"delivery_state"`
	AttemptID        string `json:"archive_attempt_id,omitempty"`
	State            string `json:"state"`
	UnhandedArtifact bool   `json:"unhanded_artifact,omitempty"`
}

// Legacy writers use observed interruption history. A fresh writer MUST
// identify the single task-first turn recorded for its exact directive.
const managedRepairTurnBinding = `(f.reservation_id IS NULL OR (f.generation=a.generation AND f.outbox_id=d.id
	AND f.started_turn_id=i.turn_id AND json_extract(receipt.payload,'$.receipt_kind')='native_turn'
	AND json_extract(receipt.payload,'$.queued_message_id')=i.turn_id))`

// The receipt establishes the original turn identity. Native completion is observed separately.
const unhandedArtifactTurnBinding = `((w.strategy='ARTIFACT_DIRECTORY' OR (w.strategy='GIT_WORKTREE'
	AND t.required_gate='COMMITTED_ARTIFACT' AND NOT EXISTS(SELECT 1 FROM workspace_candidates candidate WHERE candidate.workspace_id=w.id)))
	AND f.generation=a.generation AND f.outbox_id=d.id AND f.started_turn_id<>'' AND f.settled_turn_id IS NULL
	AND json_extract(receipt.payload,'$.receipt_kind')='native_turn' AND json_extract(receipt.payload,'$.queued_message_id')=f.started_turn_id
	AND NOT EXISTS(SELECT 1 FROM native_turn_interrupts observed WHERE observed.project_id=d.project_id AND observed.mission_id=d.mission_id
		AND observed.session_id=a.session_id AND observed.turn_id=f.started_turn_id AND observed.state='OBSERVED')
	AND NOT EXISTS(SELECT 1 FROM native_handoffs h WHERE h.outbox_id=d.id)
	AND NOT EXISTS(SELECT 1 FROM checkpoints c WHERE c.assignment_id=a.id)
	AND NOT EXISTS(SELECT 1 FROM evidence e WHERE e.assignment_id=a.id))`

// CoordinatorManagedWriterRepairs reports actionable history for the current
// mission. States describe recorded obligations. Native custody and eligibility
// still require the separately authorized operation and its fresh checks.
func (s *Store) CoordinatorManagedWriterRepairs(grant CoordinatorGrant) ([]ManagedWriterRepairStatus, bool, error) {
	const limit = 8
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return nil, false, err
	}
	rows, err := tx.QueryContext(ctx, nativeDirectiveBindings+` SELECT t.id,t.version,a.id,a.generation,w.id,p.native_session_id,COALESCE(i.turn_id,f.started_turn_id),
		d.id,d.state,COALESCE(r.repair_attempt_id,''),CASE
		WHEN a.state IN ('CLAIMED','ACTIVE') THEN 'INTERRUPTED_ASSIGNMENT_RETAINED'
		WHEN d.state NOT IN ('RECONCILED_UNKNOWN','DELIVERED','FAILED_DEFINITE') THEN 'DIRECTIVE_DISPOSITION_REQUIRED'
		WHEN r.finished_at IS NOT NULL AND EXISTS(SELECT 1 FROM native_task_repairs past
			WHERE past.task_id=t.id AND past.assignment_id<>a.id) THEN 'REPAIR_BUDGET_EXHAUSTED'
		WHEN (SELECT value FROM runtime_state WHERE key='dispatch_mode')<>'PAUSED' THEN 'DISPATCH_PAUSE_REQUIRED'
		WHEN r.finished_at IS NOT NULL THEN 'REPAIR_AUTHORIZATION_REQUIRED'
		WHEN r.repair_attempt_id IS NOT NULL THEN 'ARCHIVE_READBACK_REQUIRED'
		WHEN p.grant_version<>?3 OR p.coordinator_session_id<>?4 THEN 'ORIGINAL_RUNTIME_GRANT_REQUIRED'
		ELSE 'WRITER_ARCHIVE_REQUIRED' END,
		CASE WHEN length(CAST(i.response AS BLOB))<=8192 THEN i.response END,p.id,i.turn_id IS NULL
		FROM workspace_native_writers ww JOIN native_worker_provisions p ON p.id=ww.reservation_id
		JOIN workspaces w ON w.id=ww.workspace_id AND w.project_id=p.project_id AND w.mission_id=p.mission_id
		JOIN assignments a ON a.id=ww.assignment_id AND a.task_id=ww.task_id AND a.session_id=p.native_session_id
		JOIN tasks t ON t.id=a.task_id AND t.mission_id=p.mission_id AND t.generation=a.generation
		LEFT JOIN writable_worker_retirements r ON r.reservation_id=p.id
		LEFT JOIN fresh_writer_contexts f ON f.reservation_id=p.id
		JOIN directive_bindings d ON d.id=COALESCE(r.repair_outbox_id,(SELECT item.id FROM directive_bindings item WHERE item.assignment_id=a.id
			AND item.project_id=p.project_id AND item.mission_id=p.mission_id ORDER BY item.created_at DESC,item.id DESC LIMIT 1))
			AND d.assignment_id=a.id AND d.mission_id=p.mission_id AND d.project_id=p.project_id
		JOIN directives receipt ON receipt.id=d.id
		LEFT JOIN native_turn_interrupts i ON i.request_id=(SELECT observed.request_id FROM native_turn_interrupts observed
			WHERE observed.project_id=p.project_id AND observed.mission_id=p.mission_id AND observed.session_id=p.native_session_id
			AND observed.state='OBSERVED' AND rtrim(observed.created_at,'Z')>=rtrim(a.created_at,'Z')
			AND (r.repair_turn_id IS NULL OR observed.turn_id=r.repair_turn_id)
			AND (f.reservation_id IS NULL OR observed.turn_id=f.started_turn_id)
			ORDER BY observed.created_at DESC,observed.request_id DESC LIMIT 1)
			AND i.project_id=p.project_id AND i.mission_id=p.mission_id
		WHERE p.project_id=?1 AND p.mission_id=?2 AND p.state='OBSERVED' AND p.role='implementation'
		AND ((i.turn_id IS NOT NULL AND `+managedRepairTurnBinding+`) OR (i.turn_id IS NULL AND a.state='QUARANTINED'
			AND d.state IN ('SUBMITTED_UNKNOWN','UNKNOWN','RECONCILED_UNKNOWN','DELIVERED')
			AND (r.repair_turn_id IS NULL OR r.repair_turn_id=f.started_turn_id) AND `+unhandedArtifactTurnBinding+`))
		AND ((a.state IN ('CLAIMED','ACTIVE') AND t.state='ASSIGNED') OR (a.state='QUARANTINED' AND (
			EXISTS(SELECT 1 FROM task_blockers b WHERE b.task_id=t.id AND b.blocked_version=t.version
				AND b.cause='`+nativeRecoveryCause+`' AND b.resolved_at IS NULL)
			OR (r.finished_at IS NULL AND EXISTS(SELECT 1 FROM native_task_repairs repair
				WHERE repair.outbox_id=d.id AND repair.assignment_id=a.id AND repair.generation=a.generation)))))
		ORDER BY COALESCE(i.created_at,a.created_at) DESC,a.id LIMIT ?5`, grant.ProjectID, grant.MissionID, grant.Version, grant.SessionID, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var items []ManagedWriterRepairStatus
	truncated := false
	for rows.Next() {
		if len(items) == limit {
			truncated = true
			break
		}
		var item ManagedWriterRepairStatus
		var response sql.NullString
		var provision string
		if err := rows.Scan(&item.TaskID, &item.TaskVersion, &item.AssignmentID, &item.Generation, &item.WorkspaceID,
			&item.SessionID, &item.TurnID, &item.OutboxID, &item.Delivery, &item.AttemptID, &item.State, &response, &provision, &item.UnhandedArtifact); err != nil {
			return nil, false, err
		}
		if !item.UnhandedArtifact && !observedManagedRepairInterrupt(response, grant.ProjectID, grant.MissionID, provision, item.SessionID, item.TurnID) {
			return nil, false, errors.New("managed writer repair history has an unconfirmed interruption binding")
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if err := rows.Close(); err != nil {
		return nil, false, err
	}
	for i := range items {
		item := &items[i]
		if item.State == "ORIGINAL_RUNTIME_GRANT_REQUIRED" && item.UnhandedArtifact {
			if _, err := readManagedWriterRepair(tx, grant.ProjectID, item.OutboxID, item.TurnID, true); err == nil {
				item.State = "WRITER_ARCHIVE_REQUIRED"
			}
		}
	}
	return items, truncated, nil
}

// ManagedWriterRepair identifies the exact stopped execution whose workspace
// and history will be retained after its native session is archived.
type ManagedWriterRepair struct {
	Worker           NativeWorkerReservation
	Workspace        Workspace
	TurnID           string
	OutboxID         string
	Socket           string
	Profile          string
	Attempt          string
	Archived         bool
	TerminalUnhanded bool
}

func (s *Store) ManagedWriterRepairForArchive(project, outbox, turn string, terminalUnhanded bool) (ManagedWriterRepair, error) {
	if err := validateBoundedIdentifier("repair directive", outbox); err != nil {
		return ManagedWriterRepair{}, err
	}
	if err := validateBoundedIdentifier("repair turn", turn); err != nil {
		return ManagedWriterRepair{}, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return ManagedWriterRepair{}, err
	}
	defer tx.Rollback()
	return readManagedWriterRepair(tx, project, outbox, turn, terminalUnhanded)
}

func readManagedWriterRepair(tx *sql.Tx, project, outbox, turn string, terminalUnhanded bool) (ManagedWriterRepair, error) {
	target := ManagedWriterRepair{OutboxID: outbox, TurnID: turn, TerminalUnhanded: terminalUnhanded}
	var reservation, session string
	var currentSocket, currentProfile, priorTurn, priorOutbox sql.NullString
	var requested, retirement, interruptResponse, attemptID sql.NullString
	// Repair remains an operator operation under paused dispatch. The archived
	// path can replay after repair advances the task or the grant changes.
	var mission string
	err := tx.QueryRow(nativeDirectiveBindings+` SELECT p.id,s.id,r.runtime_socket,r.runtime_profile,r.repair_turn_id,
		r.repair_outbox_id,r.requested_at,r.finished_at,
		CASE WHEN length(CAST(i.response AS BLOB))<=8192 THEN i.response END,r.repair_attempt_id,p.mission_id
		FROM directive_bindings d JOIN assignments a ON a.id=d.assignment_id JOIN tasks t ON t.id=a.task_id
		JOIN workspace_native_writers ww ON ww.assignment_id=a.id AND ww.task_id=t.id
		JOIN workspaces w ON w.id=ww.workspace_id AND w.project_id=d.project_id AND w.mission_id=d.mission_id
		JOIN native_worker_provisions p ON p.id=ww.reservation_id AND p.project_id=d.project_id AND p.mission_id=d.mission_id
		JOIN sessions s ON s.id=p.native_session_id AND s.id=a.session_id AND s.project_id=p.project_id AND s.role='implementation'
		LEFT JOIN native_turn_interrupts i ON i.session_id=s.id AND i.project_id=p.project_id AND i.mission_id=p.mission_id
			AND i.turn_id=?3 AND i.state='OBSERVED'
		JOIN directives receipt ON receipt.id=d.id
		LEFT JOIN fresh_writer_contexts f ON f.reservation_id=p.id
		LEFT JOIN writable_worker_retirements r ON r.reservation_id=p.id
		WHERE d.id=?1 AND d.project_id=?2 AND p.state='OBSERVED' AND p.role='implementation'
		AND ((NOT ?4 AND i.turn_id=?3 AND `+managedRepairTurnBinding+`) OR (?4
			AND i.turn_id IS NULL AND f.started_turn_id=?3 AND d.state IN ('RECONCILED_UNKNOWN','DELIVERED')
			AND `+unhandedArtifactTurnBinding+`))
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
		outbox, project, turn, terminalUnhanded).Scan(&reservation, &session, &currentSocket, &currentProfile, &priorTurn, &priorOutbox, &requested, &retirement, &interruptResponse, &attemptID, &mission)
	if errors.Is(err, sql.ErrNoRows) {
		return target, errors.New("repair archive requires paused dispatch and the exact quarantined writer, settled directive and selected turn binding")
	}
	if err != nil {
		return target, err
	}
	if !terminalUnhanded && !observedManagedRepairInterrupt(interruptResponse, project, mission, reservation, session, turn) {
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
		if recoveredErr := requireRecoveredUnhandedRepairGrant(tx, target, grant); recoveredErr != nil {
			return target, errors.Join(err, recoveredErr)
		}
	}
	target.Socket, target.Profile = grant.NativeSocket, grant.WritableCodexProfile
	return target, nil
}

func observedManagedRepairInterrupt(response sql.NullString, project, mission, reservation, session, turn string) bool {
	var interruption NativeInterruptAttempt
	return response.Valid && json.Unmarshal([]byte(response.String), &interruption) == nil &&
		interruption.ProjectID == project && interruption.MissionID == mission && interruption.ProvisionID == reservation &&
		interruption.SessionID == session && interruption.TurnID == turn && interruption.State == "OBSERVED" &&
		interruption.Observation != nil && interruption.Observation.State == "OBSERVED" && interruption.Observation.Attempted &&
		interruption.Observation.ThreadID == session && interruption.Observation.TurnID == turn && interruption.Observation.TurnStatus == "interrupted"
}

func (s *Store) ReserveManagedWriterRepairArchiveWithLockHeld(target ManagedWriterRepair, alreadyArchived bool) (string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	current, err := readManagedWriterRepair(tx, target.Worker.ProjectID, target.OutboxID, target.TurnID, target.TerminalUnhanded)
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
	current, err := readManagedWriterRepair(tx, target.Worker.ProjectID, target.OutboxID, target.TurnID, target.TerminalUnhanded)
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
	current, err := readManagedWriterRepair(tx, target.Worker.ProjectID, target.OutboxID, target.TurnID, target.TerminalUnhanded)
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

// A replacement grant can archive only a completed, unhanded Git writer whose
// exact original fresh start was recovered under this grant. Interrupted writers
// and abandonment of an earlier uncertain archive retain the original-grant fence.
func requireRecoveredUnhandedRepairGrant(tx *sql.Tx, target ManagedWriterRepair, grant CoordinatorGrant) error {
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil || !target.TerminalUnhanded ||
		target.Workspace.Strategy != "GIT_WORKTREE" || !validWorkspaceWriterGrant(grant) || !grant.AllowManagedRetirement ||
		!grant.AllowWorkspaceCapture || grant.MissionID != target.Worker.MissionID || grant.Version <= target.Worker.GrantVersion ||
		grant.WorkspacePrepareRoot == "" || filepath.Dir(target.Workspace.Directory) != grant.WorkspacePrepareRoot ||
		target.Workspace.BaseRevision != grant.WorkspacePrepareBase || !validWorkspacePreparationGrant(grant) {
		return errors.New("recovered unhanded archive requires the current exact managed workspace and retirement grant")
	}
	pending, _, err := readRestoreCustody(tx)
	if err != nil || pending {
		return errors.New("recovered unhanded archive requires reconciled restore custody")
	}
	var observed bool
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM workspace_writer_runtime_routes r
		JOIN fresh_writer_contexts f ON f.reservation_id=r.reservation_id
		JOIN workspace_native_writers w ON w.reservation_id=r.reservation_id
		JOIN events e ON e.kind='FRESH_EXECUTION_START_RECOVERED'
		AND json_extract(e.payload,'$.mission_id')=? AND json_extract(e.payload,'$.result.project_id')=?
		AND json_extract(e.payload,'$.result.grant_version')=? AND json_extract(e.payload,'$.result.reservation_id')=r.reservation_id
		AND json_extract(e.payload,'$.result.assignment_id')=w.assignment_id AND json_extract(e.payload,'$.result.generation')=f.generation
		AND json_extract(e.payload,'$.result.outbox_id')=f.outbox_id AND json_extract(e.payload,'$.result.native_turn_id')=f.started_turn_id
		WHERE r.reservation_id=? AND r.socket_path=? AND r.profile_path=? AND r.provision_grant_version=?
		AND r.provision_coordinator_session_id=? AND f.outbox_id=? AND f.started_turn_id=?)`,
		grant.MissionID, grant.ProjectID, grant.Version, target.Worker.ID, grant.NativeSocket, grant.WritableCodexProfile,
		target.Worker.GrantVersion, target.Worker.CoordinatorSessionID, target.OutboxID, target.TurnID).Scan(&observed)
	if err != nil || !observed {
		return errors.New("recovered unhanded archive requires the exact prior native receipt recovered by the current grant")
	}
	return nil
}

func recordManagedRepairArchive(tx *sql.Tx, target ManagedWriterRepair, event string) error {
	return insertMissionEvent(tx, target.Worker.MissionID, event, map[string]any{
		"project_id": target.Worker.ProjectID, "reservation_id": target.Worker.ID, "workspace_id": target.Workspace.ID,
		"session_id": target.Worker.NativeSessionID, "turn_id": target.TurnID, "outbox_id": target.OutboxID, "attempt": target.Attempt, "actor": "operator",
		"terminal_unhanded": target.TerminalUnhanded,
	})
}
