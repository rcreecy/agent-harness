package store

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/nativequeue"
)

var errWorkerDispatchHeld = errors.New("worker is held from new harness dispatch")

// WorkerDispatchHold applies to new work on an observed worker. Version 0
// denotes the default, available state before any change has been recorded.
type WorkerDispatchHold struct {
	ReservationID string `json:"reservation_id"`
	SessionID     string `json:"session_id"`
	Role          string `json:"role"`
	Held          bool   `json:"held"`
	Version       int    `json:"version"`
	UpdatedAt     string `json:"updated_at,omitempty"`
}

// The surrounding query supplies the enrolled session as s. A hold continues
// to fence the same native identity even if local enrollment later changes role.
const noWorkerDispatchHold = `NOT EXISTS(
	SELECT 1 FROM native_worker_provisions p JOIN worker_dispatch_holds h ON h.reservation_id=p.id
	WHERE ` + knownSocketNativeWorker + ` AND p.project_id=s.project_id AND h.held=1)`

func requireWorkerDispatchAvailable(tx *sql.Tx, projectID, sessionID string) error {
	var available bool
	if err := tx.QueryRow(`SELECT `+noWorkerDispatchHold+` FROM sessions s WHERE s.id=? AND s.project_id=?`,
		sessionID, projectID).Scan(&available); err != nil {
		return err
	}
	if !available {
		return errWorkerDispatchHeld
	}
	return nil
}

func (s *Store) CoordinatorWorkerDispatchHold(grant CoordinatorGrant, reservationID string) (WorkerDispatchHold, error) {
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return WorkerDispatchHold{}, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return WorkerDispatchHold{}, err
	}
	return readBoundWorkerDispatchHold(tx, grant, reservationID)
}

// CoordinatorSetWorkerDispatchHold fences future harness work. It leaves any
// existing assignment owned and performs no native runtime operation.
func (s *Store) CoordinatorSetWorkerDispatchHold(grant CoordinatorGrant, reservationID string, expectedVersion int, held bool) (WorkerDispatchHold, error) {
	if expectedVersion < 0 || expectedVersion == math.MaxInt {
		return WorkerDispatchHold{}, errors.New("invalid expected worker hold version")
	}
	var result WorkerDispatchHold
	err := s.WithDispatchLock(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := requireCoordinatorDispatch(tx, grant, ""); err != nil {
			return err
		}
		current, err := readBoundWorkerDispatchHold(tx, grant, reservationID)
		if err != nil {
			return err
		}
		if current.Version != expectedVersion {
			return core.ErrStaleVersion
		}
		if current.Held == held {
			result = current
			return nil
		}
		current.Held = held
		current.Version++
		current.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		if _, err := tx.Exec(`INSERT INTO worker_dispatch_holds(reservation_id,held,version,updated_at) VALUES(?,?,?,?)
			ON CONFLICT(reservation_id) DO UPDATE SET held=excluded.held,version=excluded.version,updated_at=excluded.updated_at`,
			current.ReservationID, current.Held, current.Version, current.UpdatedAt); err != nil {
			return err
		}
		payload := Marshal(map[string]any{"project_id": grant.ProjectID, "mission_id": grant.MissionID,
			"grant_version": grant.Version, "coordinator_session_id": grant.SessionID, "worker_dispatch_hold": current})
		if _, err := tx.Exec(`INSERT INTO events(id,kind,payload,created_at) VALUES(?,'WORKER_DISPATCH_HOLD_CHANGED',?,?)`,
			core.NewID(), payload, current.UpdatedAt); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		result = current
		return nil
	})
	return result, err
}

func readBoundWorkerDispatchHold(tx *sql.Tx, grant CoordinatorGrant, reservationID string) (WorkerDispatchHold, error) {
	if err := validateCoordinatorIdentifier("reservation", reservationID); err != nil {
		return WorkerDispatchHold{}, err
	}
	if grant.NativeSocket == "" || grant.CodexExecutable == "" {
		return WorkerDispatchHold{}, errors.New("worker dispatch hold requires a delegated native runtime and dispatch grant")
	}
	var hold WorkerDispatchHold
	err := tx.QueryRow(`SELECT p.id,s.id,p.role,COALESCE(h.held,0),COALESCE(h.version,0),COALESCE(h.updated_at,'')
		FROM sessions s JOIN native_worker_provisions p ON `+observedNativeWorkerBinding+`
		LEFT JOIN worker_dispatch_holds h ON h.reservation_id=p.id
		WHERE p.id=? AND p.project_id=? AND p.mission_id=? AND p.grant_version=? AND p.coordinator_session_id=?
		AND s.status='ENROLLED' AND (p.role='reviewer' OR (p.role='implementation' AND ? AND EXISTS(
			SELECT 1 FROM writable_worker_fences f WHERE f.project_id=p.project_id AND f.reservation_id=p.id)))`,
		reservationID, grant.ProjectID, grant.MissionID, grant.Version, grant.SessionID, grant.WritableCodexProfile != "").
		Scan(&hold.ReservationID, &hold.SessionID, &hold.Role, &hold.Held, &hold.Version, &hold.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !nativequeue.ValidThreadID(hold.SessionID)) {
		return WorkerDispatchHold{}, errors.New("worker dispatch hold requires an observed, enrolled worker within the current runtime grant")
	}
	if err != nil {
		return WorkerDispatchHold{}, err
	}
	return hold, nil
}
