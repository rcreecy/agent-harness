package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"agent-harness/internal/core"
)

const openWriterRetirement = ` FROM writable_worker_retirements r
	JOIN native_worker_provisions p ON p.id=r.reservation_id
	WHERE p.project_id=?1 AND (?2='' OR p.mission_id=?2) AND r.finished_at IS NULL`

func countUnresolvedWriterRetirements(tx *sql.Tx, projectID, missionID string) (int, error) {
	var count int
	err := tx.QueryRow(`SELECT count(*)`+openWriterRetirement, projectID, missionID).Scan(&count)
	return count, err
}

func (s *Store) unresolvedWriterRetirementItems(ctx context.Context, projectID string) (int, []map[string]string, error) {
	items := []map[string]string{}
	var installed bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='writable_worker_retirements')`).Scan(&installed); err != nil || !installed {
		return 0, items, err
	}
	var repairColumns bool
	if err := s.db.QueryRowContext(ctx, `SELECT count(*)=3 FROM pragma_table_info('writable_worker_retirements')
		WHERE name IN ('repair_outbox_id','repair_turn_id','repair_attempt_id')`).Scan(&repairColumns); err != nil {
		return 0, nil, err
	}
	columns := `NULL,NULL,NULL`
	if repairColumns {
		columns = `r.repair_outbox_id,r.repair_turn_id,r.repair_attempt_id`
	}
	rows, err := s.db.QueryContext(ctx, `SELECT p.id,p.mission_id,p.native_session_id,r.requested_at,count(*) OVER(),`+columns+
		openWriterRetirement+` ORDER BY r.requested_at,p.id LIMIT 50`, projectID, "")
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	var count int
	for rows.Next() {
		var reservationID, missionID, sessionID, requestedAt string
		var outbox, turn, attempt sql.NullString
		if err := rows.Scan(&reservationID, &missionID, &sessionID, &requestedAt, &count, &outbox, &turn, &attempt); err != nil {
			return 0, nil, err
		}
		item := map[string]string{
			"reservation_id": reservationID, "mission_id": missionID, "session_id": sessionID, "requested_at": requestedAt,
		}
		if outbox.Valid && turn.Valid && attempt.Valid {
			item["repair_outbox_id"], item["repair_turn_id"], item["repair_attempt_id"] = outbox.String, turn.String, attempt.String
		}
		items = append(items, item)
	}
	return count, items, rows.Err()
}

// ReserveUnusedWriterRetirementWithLockHeld fences dispatch before the native
// archive. An in-flight reservation can be inspected but never sent twice.
func (s *Store) ReserveUnusedWriterRetirementWithLockHeld(grant CoordinatorGrant, worker NativeWorkerReservation) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err := requireUnusedWriterRetirement(tx, grant, worker); err != nil {
		return false, err
	}
	result, err := tx.Exec(`INSERT INTO writable_worker_retirements(reservation_id,requested_at,runtime_socket,runtime_profile)
		VALUES(?,?,?,?) ON CONFLICT DO NOTHING`,
		worker.ID, time.Now().UTC().Format(time.RFC3339Nano), grant.NativeSocket, grant.WritableCodexProfile)
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if changed == 0 {
		// A pre-upgrade reservation can only learn its runtime from the
		// still-current original grant checked above.
		if _, err := tx.Exec(`UPDATE writable_worker_retirements SET runtime_socket=?,runtime_profile=?
			WHERE reservation_id=? AND finished_at IS NULL AND runtime_socket IS NULL AND runtime_profile IS NULL`,
			grant.NativeSocket, grant.WritableCodexProfile, worker.ID); err != nil {
			return false, err
		}
	}
	return changed == 1, tx.Commit()
}

// FinishUnusedWriterRetirementWithLockHeld is called only after the native
// archive and unloaded state have been read back from the bound profile.
func (s *Store) FinishUnusedWriterRetirementWithLockHeld(grant CoordinatorGrant, worker NativeWorkerReservation) error {
	return s.finishUnusedWriterRetirement(grant, worker, false)
}

// FinishRecoveredWriterRetirementWithLockHeld settles a prior grant's exact
// reservation after native readback. It cannot authorize an archive request.
func (s *Store) FinishRecoveredWriterRetirementWithLockHeld(grant CoordinatorGrant, worker NativeWorkerReservation) error {
	return s.finishUnusedWriterRetirement(grant, worker, true)
}

func (s *Store) finishUnusedWriterRetirement(grant CoordinatorGrant, worker NativeWorkerReservation, recovery bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if recovery {
		current, finished, err := readRecoverableWriterRetirement(tx, grant, worker.ID)
		if err != nil {
			return err
		}
		if finished || current != worker {
			return errors.New("writer archive recovery reservation changed")
		}
	} else if err := requireUnusedWriterRetirement(tx, grant, worker); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	mutations := []struct {
		query string
		args  []any
	}{
		{`UPDATE writable_worker_retirements SET finished_at=? WHERE reservation_id=? AND finished_at IS NULL`, []any{now, worker.ID}},
		{`UPDATE sessions SET status='RETIRED' WHERE id=? AND project_id=? AND role='implementation' AND status='ENROLLED'`, []any{worker.NativeSessionID, grant.ProjectID}},
		{`DELETE FROM writable_worker_fences WHERE project_id=? AND reservation_id=?`, []any{grant.ProjectID, worker.ID}},
	}
	for _, update := range mutations {
		result, err := tx.Exec(update.query, update.args...)
		if err != nil {
			return err
		}
		if count, err := result.RowsAffected(); err != nil || count != 1 {
			return errors.New("writable worker retirement changed before completion")
		}
	}
	if err := recordNativeWorkerEvent(tx, worker, "NATIVE_UNUSED_WRITER_ARCHIVED"); err != nil {
		return err
	}
	if recovery {
		if err := insertMissionEvent(tx, grant.MissionID, "NATIVE_WRITER_ARCHIVE_RECOVERED", map[string]any{
			"project_id": grant.ProjectID, "reservation_id": worker.ID, "native_session_id": worker.NativeSessionID,
			"original_grant_version": worker.GrantVersion, "grant_version": grant.Version, "coordinator_session_id": grant.SessionID,
		}); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// CoordinatorRecoverableWriterRetirement returns the original reservation only
// to a current writable grant for the same mission and pinned native runtime.
// An empty ID discovers the single fenced unfinished reservation.
func (s *Store) CoordinatorRecoverableWriterRetirement(grant CoordinatorGrant, reservationID string) (NativeWorkerReservation, bool, error) {
	if reservationID != "" {
		if err := validateCoordinatorIdentifier("reservation", reservationID); err != nil {
			return NativeWorkerReservation{}, false, err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return NativeWorkerReservation{}, false, err
	}
	defer tx.Rollback()
	return readRecoverableWriterRetirement(tx, grant, reservationID)
}

func readRecoverableWriterRetirement(tx *sql.Tx, grant CoordinatorGrant, reservationID string) (NativeWorkerReservation, bool, error) {
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return NativeWorkerReservation{}, false, err
	}
	if !validWritableRuntimeGrant(grant) {
		return NativeWorkerReservation{}, false, errors.New("writer archive recovery requires a current writable grant")
	}
	id, finished, err := findRecoverableWriterRetirement(tx, grant, reservationID)
	if errors.Is(err, sql.ErrNoRows) {
		return NativeWorkerReservation{}, false, nil
	}
	if err != nil {
		return NativeWorkerReservation{}, false, err
	}
	worker, err := readNativeWorker(tx.QueryRow(`SELECT `+nativeWorkerColumns+` FROM native_worker_provisions WHERE id=?`, id))
	if err != nil {
		return worker, finished, err
	}
	writer, found, err := readWorkspaceWriter(tx, worker.ID)
	if err != nil {
		return worker, finished, err
	}
	if found {
		worker.WorkspaceID = writer.Workspace.ID
		if err := loadWorkerProvisionAuthority(tx, &worker); err != nil {
			return worker, finished, err
		}
		if !finished {
			if err := requireDisposedManagedWriter(tx, worker, false); err != nil {
				return NativeWorkerReservation{}, false, err
			}
		}
	}
	return worker, finished, nil
}

func findRecoverableWriterRetirement(tx *sql.Tx, grant CoordinatorGrant, reservationID string) (id string, finished bool, err error) {
	err = tx.QueryRow(`SELECT p.id,r.finished_at IS NOT NULL FROM native_worker_provisions p
		JOIN writable_worker_retirements r ON r.reservation_id=p.id
		JOIN sessions s ON s.id=p.native_session_id AND s.project_id=p.project_id AND s.role=p.role
		WHERE p.project_id=?1 AND p.mission_id=?2 AND p.grant_version<?3 AND p.role='implementation' AND p.state='OBSERVED'
		AND r.runtime_socket=?4 AND r.runtime_profile=?5
		AND r.repair_outbox_id IS NULL
		AND (p.id=?6 OR (?6='' AND r.finished_at IS NULL))
		AND (?7 OR NOT EXISTS(SELECT 1 FROM workspace_native_writers ww WHERE ww.reservation_id=p.id))
		AND ((r.finished_at IS NOT NULL AND s.status='RETIRED') OR (
			r.finished_at IS NULL AND s.status='ENROLLED'
			AND ((EXISTS(SELECT 1 FROM writable_worker_fences f WHERE f.project_id=p.project_id AND f.reservation_id=p.id)
				AND NOT EXISTS(SELECT 1 FROM assignments a WHERE a.session_id=s.id))
				OR EXISTS(SELECT 1 FROM workspace_native_writers ww WHERE ww.reservation_id=p.id))
			AND `+noUnresolvedNativeInterruptForRoute+` AND `+noUnresolvedNativeGoalForRoute+`)) ORDER BY r.requested_at,p.id LIMIT 1`,
		grant.ProjectID, grant.MissionID, grant.Version, grant.NativeSocket, grant.WritableCodexProfile, reservationID,
		grant.WriterArchiveRecoveryOnly() || grant.AllowManagedRetirement).Scan(&id, &finished)
	return id, finished, err
}

func requireUnusedWriterRetirement(tx *sql.Tx, grant CoordinatorGrant, worker NativeWorkerReservation) error {
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return err
	}
	if grant.WritableCodexProfile == "" || grant.CodexExecutable == "" || worker.Role != core.RoleImplementation || worker.State != NativeWorkerObserved ||
		worker.ProjectID != grant.ProjectID || worker.MissionID != grant.MissionID || worker.GrantVersion != grant.Version ||
		worker.CoordinatorSessionID != grant.SessionID {
		return errors.New("writer retirement requires the exact current writable allocation")
	}
	var bound, used bool
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM writable_worker_fences f
		JOIN native_worker_provisions p ON p.id=f.reservation_id
		JOIN sessions s ON s.id=p.native_session_id AND s.project_id=p.project_id AND s.role=p.role AND s.status='ENROLLED'
		WHERE f.project_id=?1 AND p.id=?2 AND s.id=?3 AND p.state='OBSERVED'
		AND p.mission_id=?4 AND p.grant_version=?5 AND p.coordinator_session_id=?6),
		EXISTS(SELECT 1 FROM assignments WHERE session_id=?3) OR
		EXISTS(SELECT 1 FROM native_turn_interrupts i WHERE i.project_id=?1 AND i.session_id=?3 AND `+openNativeInterrupts+`) OR
		EXISTS(SELECT 1 FROM sessions s WHERE s.id=?3 AND NOT (`+noUnresolvedNativeGoalForRoute+`))`,
		grant.ProjectID, worker.ID, worker.NativeSessionID, grant.MissionID, grant.Version, grant.SessionID).Scan(&bound, &used)
	if err != nil {
		return err
	}
	if !bound || used {
		return errors.New("automatic checkout release requires an enrolled writable worker with no assignment history")
	}
	return nil
}

func (s *Store) CompletedWritableRetirement(projectID, reservationID string) (bool, error) {
	var done bool
	err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM writable_worker_retirements r
		JOIN native_worker_provisions p ON p.id=r.reservation_id
		WHERE p.project_id=? AND r.reservation_id=? AND r.finished_at IS NOT NULL)`, projectID, reservationID).Scan(&done)
	return done, err
}
