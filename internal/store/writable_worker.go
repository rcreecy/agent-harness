package store

import (
	"database/sql"
	"errors"
)

const noWritableWorkerFence = `NOT EXISTS(SELECT 1 FROM writable_worker_fences f WHERE f.project_id=m.project_id)`

func (s *Store) WritableWorkerFenceExists(projectID string) (bool, error) {
	return writableWorkerFenceExists(s.db, projectID)
}

func writableWorkerFenceExists(db interface {
	QueryRow(string, ...any) *sql.Row
}, projectID string) (bool, error) {
	var exists bool
	err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM writable_worker_fences WHERE project_id=?)`, projectID).Scan(&exists)
	return exists, err
}

// An allocation can outlive the grant and assignment that caused it. Keep
// other checkout users fenced even when an old worker's activity is unknown.
func requireWritableWorkerRoute(tx *sql.Tx, projectID, sessionID string, grant *CoordinatorGrant) error {
	var session sql.NullString
	var state, mission, coordinator string
	var version int
	var retiring bool
	err := tx.QueryRow(`SELECT p.native_session_id,p.state,p.mission_id,p.grant_version,p.coordinator_session_id,
		EXISTS(SELECT 1 FROM writable_worker_retirements WHERE reservation_id=p.id)
		FROM writable_worker_fences f JOIN native_worker_provisions p ON p.id=f.reservation_id
		WHERE f.project_id=?`, projectID).Scan(&session, &state, &mission, &version, &coordinator, &retiring)
	if errors.Is(err, sql.ErrNoRows) {
		if grant != nil && grant.WorkspaceWriters {
			return nil // The exact task and one-use workspace are fenced in the claim transaction.
		}
		if grant != nil && grant.WritableCodexProfile != "" {
			var implementation bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sessions WHERE id=? AND project_id=? AND role='implementation')`,
				sessionID, projectID).Scan(&implementation); err != nil {
				return err
			}
			if implementation {
				return errors.New("writable implementation dispatch requires a current checkout fence")
			}
		}
		return nil
	}
	if err != nil {
		return err
	}
	if retiring || grant == nil || grant.WritableCodexProfile == "" || !session.Valid || session.String != sessionID ||
		state != NativeWorkerObserved || mission != grant.MissionID || version != grant.Version || coordinator != grant.SessionID {
		return errors.New("project checkout is fenced to its exact isolated writable worker")
	}
	return nil
}
