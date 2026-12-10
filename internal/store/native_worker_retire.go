package store

import (
	"database/sql"
	"errors"
	"time"

	"agent-harness/internal/core"
)

// RetireDelegatedReviewerWithLockHeld retires only the exact current reviewer
// reservation. Activation holds the dispatch lock across the native read and
// this local mutation. The native thread is left available for inspection.
func (s *Store) RetireDelegatedReviewerWithLockHeld(grant CoordinatorGrant, worker NativeWorkerReservation) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, bound, err := readSnapshotReviewer(tx, worker.ID); err != nil || bound {
		return errors.New("snapshot reviewer requires exact native archive before retirement")
	}
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return err
	}
	if grant.NativeSocket == "" || worker.Role != core.RoleReviewer || worker.State != NativeWorkerObserved {
		return errors.New("reviewer retirement requires a confirmed reviewer in the delegated runtime")
	}
	current, err := readNativeWorker(tx.QueryRow(`SELECT `+nativeWorkerColumns+` FROM native_worker_provisions
		WHERE id=? AND project_id=? AND mission_id=? AND grant_version=? AND coordinator_session_id=?`,
		worker.ID, grant.ProjectID, grant.MissionID, grant.Version, grant.SessionID))
	if errors.Is(err, sql.ErrNoRows) || (err == nil && current != worker) {
		return errors.New("reviewer retirement reservation changed or is outside the current grant")
	}
	if err != nil {
		return err
	}
	var retired, outstanding, spent bool
	err = tx.QueryRow(nativeDirectiveBindings+`
		SELECT s.status='RETIRED',
			EXISTS(SELECT 1 FROM assignments a WHERE a.session_id=s.id AND a.state IN ('CLAIMED','ACTIVE','HANDOFF'))
			OR EXISTS(SELECT 1 FROM directive_bindings d JOIN assignments a ON a.id=d.assignment_id
				WHERE a.session_id=s.id AND d.state IN ('PENDING','SUBMITTED_UNKNOWN','DELIVERED_UNKNOWN','UNKNOWN'))
			OR NOT (`+noUnresolvedNativeGoalForRoute+` AND `+noUnresolvedNativeInterruptForRoute+`),
			EXISTS(SELECT 1 FROM events WHERE kind='NATIVE_REVIEWER_ENROLLMENT_RETIRED' AND id='native_reviewer_retire/'||?1)
		FROM sessions s WHERE s.id=?2 AND s.project_id=?3 AND s.role=?4 AND s.status IN ('ENROLLED','RETIRED')`,
		worker.ID, worker.NativeSessionID, grant.ProjectID, core.RoleReviewer).Scan(&retired, &outstanding, &spent)
	if err != nil {
		return err
	}
	if retired {
		return nil
	}
	if spent {
		return errors.New("reviewer retirement reservation was already used before re-enrollment")
	}
	if outstanding {
		return errors.New("reviewer still has live ownership or an unresolved native effect")
	}
	updated, err := tx.Exec(`UPDATE sessions SET status='RETIRED' WHERE id=? AND project_id=? AND role=? AND status='ENROLLED'`,
		worker.NativeSessionID, grant.ProjectID, core.RoleReviewer)
	if err != nil {
		return err
	}
	if count, err := updated.RowsAffected(); err != nil || count != 1 {
		return errors.New("reviewer enrollment changed during retirement")
	}
	payload := Marshal(map[string]any{
		"project_id": grant.ProjectID, "reservation_id": worker.ID, "native_session_id": worker.NativeSessionID,
		"mission_id": grant.MissionID, "grant_version": grant.Version, "coordinator_session_id": grant.SessionID, "enrollment": core.SessionRetired,
	})
	if _, err := tx.Exec(`INSERT INTO events(id,kind,task_id,assignment_id,generation,payload,created_at)
		VALUES(?,'NATIVE_REVIEWER_ENROLLMENT_RETIRED','','',0,?,?)`,
		"native_reviewer_retire/"+worker.ID, payload, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	return tx.Commit()
}
