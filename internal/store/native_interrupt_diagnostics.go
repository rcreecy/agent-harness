package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"agent-harness/internal/nativequeue"
)

const uncertainNativeInterrupt = `i.state IN ('PENDING','UNKNOWN','MISMATCH')
	AND i.permit_retry=0`
const openNativeInterrupts = uncertainNativeInterrupt + ` AND i.disposition IS NULL`

// The surrounding route query supplies a registered session named s. The
// interruption ledger is independent of worker-controlled idempotency keys.
const noUnresolvedNativeInterruptForRoute = `NOT EXISTS(SELECT 1 FROM native_turn_interrupts i
	WHERE i.project_id=s.project_id AND i.session_id=lower(s.id) AND ` + openNativeInterrupts + `)`

func countUnresolvedNativeInterrupts(tx *sql.Tx, projectID, missionID string) (int, error) {
	var count int
	err := tx.QueryRow(`SELECT count(*) FROM native_turn_interrupts i WHERE i.project_id=?1
		AND (?2='' OR i.mission_id=?2) AND `+openNativeInterrupts, projectID, missionID).Scan(&count)
	return count, err
}

func (s *Store) unresolvedNativeInterruptItems(ctx context.Context, projectID string) (int, []map[string]string, error) {
	items := []map[string]string{}
	// This read-only entry point can inspect a pre-upgrade database. A
	// database that has never received the feature has no such attempts.
	var installed bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='native_turn_interrupts')`).Scan(&installed); err != nil || !installed {
		return 0, items, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT i.request_id,i.mission_id,i.session_id,i.turn_id,
		i.state, count(*) OVER() FROM native_turn_interrupts i WHERE i.project_id=? AND `+
		openNativeInterrupts+` ORDER BY i.created_at,i.request_id LIMIT 50`, projectID)
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	var count int
	for rows.Next() {
		var requestID, missionID, sessionID, turnID, state string
		if err := rows.Scan(&requestID, &missionID, &sessionID, &turnID, &state, &count); err != nil {
			return 0, nil, err
		}
		items = append(items, map[string]string{
			"request_id": requestID, "mission_id": missionID, "session_id": sessionID, "turn_id": turnID, "state": state,
		})
	}
	return count, items, rows.Err()
}

type NativeInterruptDisposition struct {
	ProjectID  string `json:"project_id"`
	MissionID  string `json:"mission_id"`
	SessionID  string `json:"session_id"`
	TurnID     string `json:"turn_id"`
	RequestID  string `json:"request_id"`
	PriorState string `json:"prior_state"`
	State      string `json:"state"`
	Reason     string `json:"reason"`
	RecordedAt string `json:"recorded_at"`
}

// ReconcileNativeInterrupt records a local operator disposition. The original
// observation, no-repeat marker and task ownership remain authoritative.
func (s *Store) ReconcileNativeInterrupt(projectID, missionID, sessionID, turnID, requestID, reason string) (NativeInterruptDisposition, error) {
	for _, field := range []struct{ name, value string }{
		{"project", projectID}, {"mission", missionID}, {"request", requestID}, {"reconciliation reason", reason},
	} {
		if err := validateBoundedIdentifier(field.name, field.value); err != nil {
			return NativeInterruptDisposition{}, err
		}
	}
	if !nativequeue.ValidThreadID(sessionID) || !nativequeue.ValidThreadID(turnID) {
		return NativeInterruptDisposition{}, errors.New("interruption reconciliation requires the original session and turn UUIDs")
	}
	sessionID, turnID = strings.ToLower(sessionID), strings.ToLower(turnID)
	var result NativeInterruptDisposition
	err := s.WithDispatchLock(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		var priorState string
		var encoded sql.NullString
		err = tx.QueryRow(`SELECT i.state,i.disposition FROM native_turn_interrupts i
			WHERE i.project_id=? AND i.mission_id=? AND i.request_id=? AND i.session_id=? AND i.turn_id=?
			AND `+uncertainNativeInterrupt, projectID, missionID, requestID, sessionID, turnID).Scan(&priorState, &encoded)
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("no unresolved native interruption matches the project, mission, session, turn and request")
		}
		if err != nil {
			return err
		}
		if encoded.Valid {
			var recorded NativeInterruptDisposition
			if err := json.Unmarshal([]byte(encoded.String), &recorded); err != nil {
				return err
			}
			if recorded.Reason != reason {
				return errors.New("native interruption already has a different operator disposition")
			}
			result = recorded
			return nil
		}
		disposition := NativeInterruptDisposition{ProjectID: projectID, MissionID: missionID, SessionID: sessionID,
			TurnID: turnID, RequestID: requestID, PriorState: priorState, State: "RECONCILED_UNKNOWN", Reason: reason,
			RecordedAt: time.Now().UTC().Format(time.RFC3339Nano)}
		if _, err := tx.Exec(`UPDATE native_turn_interrupts SET disposition=? WHERE project_id=? AND mission_id=? AND request_id=?`,
			Marshal(disposition), projectID, missionID, requestID); err != nil {
			return err
		}
		if err := insertMissionEvent(tx, missionID, "NATIVE_TURN_INTERRUPT_RECONCILED", map[string]any{
			"project_id": projectID, "session_id": sessionID, "turn_id": turnID, "request_id": requestID,
			"prior_state": priorState, "state": disposition.State, "reason": reason,
		}); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		result = disposition
		return nil
	})
	return result, err
}
