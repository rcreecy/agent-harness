package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"agent-harness/internal/core"
)

// DispatchGeneration returns the local dispatch fence used for an explicit
// operator resume.
func (s *Store) DispatchGeneration() (int, error) {
	return readDispatchGeneration(s.db)
}

func readDispatchGeneration(db interface {
	QueryRow(string, ...any) *sql.Row
}) (int, error) {
	var raw sql.NullString
	if err := db.QueryRow(`SELECT CASE WHEN length(CAST(value AS BLOB))<=20 THEN value END
		FROM runtime_state WHERE key='generation'`).Scan(&raw); err != nil {
		return 0, err
	}
	generation, err := strconv.Atoi(raw.String)
	if !raw.Valid || err != nil || generation < 1 || strconv.Itoa(generation) != raw.String {
		return 0, errors.New("runtime dispatch generation is invalid")
	}
	return generation, nil
}

// ResumeDispatchWithManifest returns a reconciled, paused database to ENABLED.
// The optional callback projects ACTIVE in the manifest and supplies a restore
// function if it changed external state. The callback must not access SQLite.
func (s *Store) ResumeDispatchWithManifest(projectID, sessionID string, expectedGeneration int, writeManifest func() (func() error, error)) error {
	if expectedGeneration < 1 {
		return errors.New("expected dispatch generation must be positive")
	}
	return s.WithDispatchLock(func() error {
		ctx := context.Background()
		conn, err := s.db.Conn(ctx)
		if err != nil {
			return err
		}
		defer conn.Close()
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(`UPDATE runtime_state SET value=value WHERE key='dispatch_mode'`); err != nil {
			return err
		}
		var mode string
		if err := tx.QueryRow(`SELECT value FROM runtime_state WHERE key='dispatch_mode'`).Scan(&mode); err != nil {
			return err
		}
		generation, err := readDispatchGeneration(tx)
		if err != nil {
			return err
		}
		if generation != expectedGeneration {
			return core.ErrStaleVersion
		}
		if mode != "PAUSED" {
			return errors.New("dispatch resume requires a paused runtime")
		}
		if generation == math.MaxInt {
			return errors.New("runtime dispatch generation is exhausted")
		}
		if err := requireEnrolledRole(tx, projectID, sessionID, core.RoleCoordinator); err != nil {
			return err
		}
		if err := ensureResumeEffectsResolved(tx, projectID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE runtime_state SET value='ENABLED' WHERE key='dispatch_mode'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE runtime_state SET value=? WHERE key='generation'`, strconv.Itoa(generation+1)); err != nil {
			return err
		}
		payload := Marshal(map[string]any{"previous_mode": "PAUSED", "runtime_mode": "ENABLED",
			"previous_generation": generation, "generation": generation + 1, "actor": "operator",
			"project_id": projectID, "coordinator_session_id": sessionID})
		if _, err := tx.Exec(`INSERT INTO events(id,kind,generation,payload,created_at) VALUES(?,'DISPATCH_RESUMED',?,?,?)`,
			core.NewID(), generation+1, payload, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
		var restore func() error
		if writeManifest != nil {
			restore, err = writeManifest()
			if err != nil {
				return restoreDispatchResumeManifest(restore, err)
			}
		}
		if err := tx.Commit(); err != nil {
			// SQLite can retain an open transaction after a failed COMMIT
			// while database/sql considers the Tx finished. Discard the
			// pinned connection so the pending write cannot reach its pool.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			return restoreDispatchResumeManifest(restore, fmt.Errorf("dispatch resume commit failed: %w", err))
		}
		return nil
	})
}

func ensureResumeEffectsResolved(tx *sql.Tx, projectID string) error {
	var directives, provisions bool
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM outbox WHERE kind='TASK_DIRECTIVE'
		AND state IN ('PENDING','SUBMITTED_UNKNOWN','DELIVERED_UNKNOWN','UNKNOWN')),
		EXISTS(SELECT 1 FROM native_worker_provisions WHERE state IN ('PENDING','UNKNOWN'))`).Scan(&directives, &provisions)
	if err != nil {
		return err
	}
	if directives || provisions {
		return errors.New("dispatch resume requires reconciliation of unresolved native directives or provisioning attempts")
	}
	goal, err := unresolvedNativeGoalEffect(tx, projectID, "", "")
	if err != nil {
		return err
	}
	if goal {
		return errors.New("dispatch resume requires reconciliation of unresolved native Goal edits")
	}
	interrupts, err := countUnresolvedNativeInterrupts(tx, projectID, "")
	if err != nil {
		return err
	}
	if interrupts != 0 {
		return errors.New("dispatch resume requires reconciliation of unresolved native interruptions")
	}
	retirements, err := countUnresolvedWriterRetirements(tx, projectID, "")
	if err != nil {
		return err
	}
	if retirements != 0 {
		return errors.New("dispatch resume requires reconciliation of unresolved writer retirements")
	}
	return nil
}

func restoreDispatchResumeManifest(restore func() error, failure error) error {
	if restore != nil {
		if err := restore(); err != nil {
			return errors.Join(failure, fmt.Errorf("dispatch manifest restoration failed: %w", err))
		}
	}
	return failure
}
