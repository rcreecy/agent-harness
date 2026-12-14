package store

import (
	"database/sql"
	"errors"
	"strings"

	"agent-harness/internal/core"
	"agent-harness/internal/nativequeue"
)

type FreshRecoveryTarget struct {
	ReservationID string
	Assignment    core.Assignment
	OutboxID      string
	DeliveryState string
	StartedTurnID string
	Role          string
	Workspace     Workspace
	Profile       string
	Digest        string
}

// RecordFreshStartIntent binds the exact native input before the first send.
// The historical task objective or a reconstructed prompt cannot substitute.
func (s *Store) RecordFreshStartIntent(grant CoordinatorGrant, reservationID, outboxID, directive string) error {
	if len(directive) == 0 || len(directive) > 2000 {
		return errors.New("fresh start requires a bounded directive")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrant(tx, grant); err != nil {
		return err
	}
	updated, err := tx.Exec(`UPDATE fresh_writer_contexts SET start_directive_digest=?
		WHERE reservation_id=? AND outbox_id=? AND start_directive_digest IS NULL AND started_turn_id IS NULL
		AND EXISTS(SELECT 1 FROM outbox o WHERE o.id=? AND o.kind='TASK_DIRECTIVE' AND o.state='PENDING')
		AND EXISTS(SELECT 1 FROM native_worker_provisions p WHERE p.id=? AND p.project_id=? AND p.mission_id=?
			AND p.grant_version=? AND p.coordinator_session_id=? AND p.state='OBSERVED')`,
		freshExecutionDigest([]byte(directive)), reservationID, outboxID, outboxID, reservationID,
		grant.ProjectID, grant.MissionID, grant.Version, grant.SessionID)
	if err != nil {
		return err
	}
	if count, err := updated.RowsAffected(); err != nil || count != 1 {
		return errors.New("fresh start requires its original pending outbox and current launch grant")
	}
	return tx.Commit()
}

func (s *Store) FreshRecoveryTarget(grant CoordinatorGrant, reservationID string) (FreshRecoveryTarget, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return FreshRecoveryTarget{}, err
	}
	defer tx.Rollback()
	return readFreshRecoveryTarget(tx, grant, reservationID)
}

func readFreshRecoveryTarget(tx *sql.Tx, grant CoordinatorGrant, reservationID string) (FreshRecoveryTarget, error) {
	var target FreshRecoveryTarget
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return target, err
	}
	if grant.NativeSocket == "" || grant.WorkspaceCleanupOnly() || grant.WriterArchiveRecoveryOnly() {
		return target, errors.New("fresh recovery requires current native mission delegation")
	}
	target.ReservationID = reservationID
	var workspaceID, socket string
	err := tx.QueryRow(`SELECT f.outbox_id,f.start_directive_digest,COALESCE(f.started_turn_id,''),a.id,a.task_id,a.session_id,a.generation,a.state,p.role,
		COALESCE(w.workspace_id,r.workspace_id),COALESCE(wr.socket_path,r.socket_path),COALESCE(wr.profile_path,r.profile_path)
		FROM fresh_writer_contexts f JOIN native_worker_provisions p ON p.id=f.reservation_id
		LEFT JOIN workspace_native_writers w ON w.reservation_id=p.id
		LEFT JOIN workspace_writer_runtime_routes wr ON wr.reservation_id=w.reservation_id
		LEFT JOIN workspace_native_reviewers r ON r.reservation_id=p.id AND r.archived=0
		JOIN assignments a ON a.id=COALESCE(w.assignment_id,r.assignment_id)
			AND a.task_id=COALESCE(w.task_id,r.task_id) AND a.session_id=p.native_session_id AND a.generation=f.generation
		JOIN tasks t ON t.id=a.task_id AND t.mission_id=p.mission_id AND t.generation=a.generation AND t.required_role=p.role
		JOIN sessions s ON s.id=a.session_id AND s.project_id=p.project_id AND s.role=p.role AND s.status='ENROLLED'
		WHERE p.id=? AND p.project_id=? AND p.mission_id=? AND p.state='OBSERVED'
		AND ((a.state IN ('CLAIMED','ACTIVE') AND t.state IN ('ASSIGNED','RUNNING'))
			OR (a.state='HANDOFF' AND t.state='VERIFYING' AND f.started_turn_id IS NOT NULL))
		AND f.start_directive_digest IS NOT NULL`,
		reservationID, grant.ProjectID, grant.MissionID).Scan(&target.OutboxID, &target.Digest, &target.StartedTurnID, &target.Assignment.ID,
		&target.Assignment.TaskID, &target.Assignment.SessionID, &target.Assignment.Generation, &target.Assignment.State,
		&target.Role, &workspaceID, &socket, &target.Profile)
	if errors.Is(err, sql.ErrNoRows) {
		return target, errors.New("no unresolved fresh start intent for this reservation in the granted mission")
	}
	if err != nil {
		return target, err
	}
	if socket != grant.NativeSocket || len(target.Digest) != 71 || !strings.HasPrefix(target.Digest, "sha256:") {
		return target, errors.New("original fresh submission runtime or digest is unavailable")
	}
	target.Workspace, err = readScopedWorkspace(tx, workspaceColumns, grant, workspaceID)
	if err != nil {
		return target, err
	}
	switch target.Role {
	case core.RoleImplementation:
		if !grant.WorkspaceWriters || target.Profile != grant.WritableCodexProfile || target.Workspace.Strategy != "GIT_WORKTREE" {
			return target, errors.New("fresh writer recovery requires the original managed worktree runtime")
		}
	case core.RoleReviewer:
		if grant.SnapshotReviewerProfile == "" || target.Profile != grant.SnapshotReviewerProfile || target.Workspace.Strategy != "READ_ONLY_SNAPSHOT" {
			return target, errors.New("fresh reviewer recovery requires the original snapshot runtime")
		}
	default:
		return target, errors.New("unsupported fresh recovery role")
	}
	directive, state, err := readDirectiveBinding(tx, target.OutboxID)
	if err != nil || !directive.matches(grant.ProjectID, target.Assignment) {
		return target, errors.New("fresh recovery requires the exact original outbox and assignment")
	}
	if target.StartedTurnID != "" {
		if directive.ReceiptKind != "native_turn" || directive.QueuedMessageID != target.StartedTurnID {
			return target, errors.New("recorded fresh turn receipt could not be verified")
		}
	} else if directive.QueuedMessageID != "" || (state != "PENDING" && state != "UNKNOWN") {
		return target, errors.New("fresh recovery requires the original unresolved outbox and assignment")
	}
	target.DeliveryState = state
	return target, nil
}

// RecordRecoveredFreshStart records a matching native observation. It never
// reassigns work, changes authorization or accepts the task.
func (s *Store) RecordRecoveredFreshStart(grant CoordinatorGrant, expected FreshRecoveryTarget, turnID string) error {
	if !nativequeue.ValidThreadID(turnID) || turnID == "00000000-0000-0000-0000-000000000000" {
		return errors.New("fresh recovery requires an observed native turn UUID")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, err := readFreshRecoveryTarget(tx, grant, expected.ReservationID)
	if err != nil {
		return err
	}
	if current != expected {
		return errors.New("fresh recovery target changed during native observation")
	}
	if current.StartedTurnID != "" {
		return errors.New("fresh execution already has a native turn receipt")
	}
	if _, err := tx.Exec(`UPDATE fresh_writer_contexts SET started_turn_id=? WHERE reservation_id=?`, turnID, current.ReservationID); err != nil {
		return err
	}
	if err := recordOutboxSubmission(tx, current.OutboxID, turnID, true, current.DeliveryState); err != nil {
		return err
	}
	if err := insertMissionEvent(tx, grant.MissionID, "FRESH_EXECUTION_START_RECOVERED", map[string]any{
		"project_id": grant.ProjectID, "grant_version": grant.Version, "reservation_id": current.ReservationID,
		"assignment_id": current.Assignment.ID, "generation": current.Assignment.Generation,
		"outbox_id": current.OutboxID, "native_turn_id": turnID,
	}); err != nil {
		return err
	}
	return tx.Commit()
}
