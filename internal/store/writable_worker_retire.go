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
	rows, err := s.db.QueryContext(ctx, `SELECT p.id,p.mission_id,p.native_session_id,r.requested_at,count(*) OVER()`+
		openWriterRetirement+` ORDER BY r.requested_at,p.id LIMIT 50`, projectID, "")
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	var count int
	for rows.Next() {
		var reservationID, missionID, sessionID, requestedAt string
		if err := rows.Scan(&reservationID, &missionID, &sessionID, &requestedAt, &count); err != nil {
			return 0, nil, err
		}
		items = append(items, map[string]string{
			"reservation_id": reservationID, "mission_id": missionID, "session_id": sessionID, "requested_at": requestedAt,
		})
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
	result, err := tx.Exec(`INSERT INTO writable_worker_retirements(reservation_id,requested_at) VALUES(?,?) ON CONFLICT DO NOTHING`,
		worker.ID, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return changed == 1, tx.Commit()
}

// FinishUnusedWriterRetirementWithLockHeld is called only after the native
// archive and unloaded state have been read back from the bound profile.
func (s *Store) FinishUnusedWriterRetirementWithLockHeld(grant CoordinatorGrant, worker NativeWorkerReservation) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := requireUnusedWriterRetirement(tx, grant, worker); err != nil {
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
	return tx.Commit()
}

func requireUnusedWriterRetirement(tx *sql.Tx, grant CoordinatorGrant, worker NativeWorkerReservation) error {
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return err
	}
	if grant.WritableCodexProfile == "" || worker.Role != core.RoleImplementation || worker.State != NativeWorkerObserved ||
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
