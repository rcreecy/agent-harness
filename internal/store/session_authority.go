package store

import (
	"database/sql"
	"errors"
	"time"

	"agent-harness/internal/core"
)

func (s *Store) enrollProjectSessionRole(id, projectID, role string) error {
	return s.WithDispatchLock(func() error {
		return s.EnrollSessionForProjectRoleWithLockHeld(id, projectID, role)
	})
}

// EnrollSessionForProjectRoleWithLockHeld is for activation code that must
// serialize its enrollment projection and database update in the same lock.
func (s *Store) EnrollSessionForProjectRoleWithLockHeld(id, projectID, role string) error {
	return s.enrollSessionWithLockHeld(id, projectID, role, false)
}

// ApproveProjectCoordinatorWithLockHeld establishes one enrolled coordinator
// for an installed project. The caller holds the lock through the manifest
// update. SQLite also fences any coordinator left by an incomplete update.
func (s *Store) ApproveProjectCoordinatorWithLockHeld(id, projectID string) error {
	return s.enrollSessionWithLockHeld(id, projectID, core.RoleCoordinator, true)
}

func (s *Store) enrollSessionWithLockHeld(id, projectID, role string, exclusiveCoordinator bool) error {
	if id == "" || projectID == "" {
		return errors.New("session and project are required")
	}
	role, err := core.NormalizeRole(role)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var previousProject sql.NullString
	var previousStatus, previousRole string
	err = tx.QueryRow(`SELECT project_id,status,role FROM sessions WHERE id=?`, id).
		Scan(&previousProject, &previousStatus, &previousRole)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if previousProject.Valid && previousProject.String != projectID {
		return errors.New("session is already bound to another project")
	}
	if previousStatus != core.SessionEnrolled || previousRole != role {
		var checkpointed bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM snapshot_reviewer_goal_checkpoints WHERE thread_id=lower(?))`, id).Scan(&checkpointed); err != nil {
			return err
		}
		if checkpointed {
			return errors.New("snapshot reviewer identity is reserved for its native provisioning route")
		}
	}
	if previousProject.Valid && previousStatus == core.SessionRetired {
		var archivedForRepair bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM native_worker_provisions p
			JOIN writable_worker_retirements r ON r.reservation_id=p.id WHERE p.project_id=? AND p.native_session_id=?
			AND r.repair_outbox_id IS NOT NULL AND r.finished_at IS NOT NULL)`, projectID, id).Scan(&archivedForRepair); err != nil {
			return err
		}
		if archivedForRepair {
			return errors.New("a writer archived for repair cannot be reenrolled")
		}
	}
	if exclusiveCoordinator {
		grant, err := readCoordinatorGrant(tx, projectID)
		if err != nil {
			return err
		}
		if grant.Active && grant.SessionID != id {
			if _, err := revokeCoordinatorGrant(tx, grant, "coordinator replaced"); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`UPDATE sessions SET status=? WHERE project_id=? AND id<>? AND role=? AND status IN ('ENROLLED','PROVISIONAL')`,
			core.SessionRetired, projectID, id, core.RoleCoordinator); err != nil {
			return err
		}
	}
	if previousProject.Valid && previousStatus == core.SessionEnrolled && previousRole == role {
		return tx.Commit()
	}
	if previousRole == core.RoleCoordinator || role == core.RoleCoordinator {
		// Revocation also covers re-enrolling a legacy retired coordinator
		// whose older retirement may have left a grant active on disk.
		if err := revokeGrantForSession(tx, projectID, id, "coordinator enrollment changed"); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT INTO sessions(id,project_id,status,role,created_at) VALUES(?,?,'ENROLLED',?,?)
			ON CONFLICT(id) DO UPDATE SET project_id=excluded.project_id,status='ENROLLED',role=excluded.role`,
		id, projectID, role, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) retireProjectSession(projectID, sessionID string) error {
	return s.WithDispatchLock(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		result, err := tx.Exec(`UPDATE sessions SET status=? WHERE id=? AND project_id=?`, core.SessionRetired, sessionID, projectID)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count != 1 {
			return errors.New("session is not enrolled for project")
		}
		if err := revokeGrantForSession(tx, projectID, sessionID, "coordinator session retired"); err != nil {
			return err
		}
		return tx.Commit()
	})
}

func revokeGrantForSession(tx *sql.Tx, projectID, sessionID, reason string) error {
	grant, err := readCoordinatorGrant(tx, projectID)
	if err != nil {
		return err
	}
	if !grant.Active || grant.SessionID != sessionID {
		return nil
	}
	_, err = revokeCoordinatorGrant(tx, grant, reason)
	return err
}
