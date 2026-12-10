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

type CoordinatorInterruption struct {
	ReservationID     string                  `json:"reservation_id"`
	SessionID         string                  `json:"session_id"`
	Enrollment        string                  `json:"current_enrollment"`
	TurnID            string                  `json:"turn_id"`
	RequestID         string                  `json:"request_id"`
	State             string                  `json:"state"`
	RecordedAt        string                  `json:"recorded_at"`
	CurrentAssignment *InterruptionAssignment `json:"current_assignment,omitempty"`
}

// InterruptionAssignment describes current ownership for the same worker.
// The interruption ledger does not establish that this native turn ran it.
type InterruptionAssignment struct {
	TaskID        string `json:"task_id"`
	AssignmentID  string `json:"assignment_id"`
	Generation    int    `json:"generation"`
	State         string `json:"assignment_state"`
	TaskState     string `json:"task_state"`
	DeliveryState string `json:"delivery_state"`
}

// CoordinatorInterruptions includes prior grant versions in the bound mission
// so a replacement coordinator can discover unresolved effects and active owners.
func (s *Store) CoordinatorInterruptions(grant CoordinatorGrant) ([]CoordinatorInterruption, bool, error) {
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
	rows, err := tx.QueryContext(ctx, nativeDirectiveBindings+`,
	candidates AS MATERIALIZED (
		SELECT p.id AS reservation_id,i.session_id,i.turn_id,i.request_id,i.state,i.created_at,
			COALESCE(s.status,'UNKNOWN') AS enrollment,CASE WHEN `+openNativeInterrupts+` THEN 0 ELSE 1 END AS priority,
			a.id AS assignment_id,t.state AS task_state
		FROM native_turn_interrupts i
		JOIN native_worker_provisions p ON p.native_session_id=i.session_id AND p.project_id=i.project_id
			AND p.mission_id=i.mission_id AND p.state='OBSERVED'
		LEFT JOIN sessions s ON s.id=i.session_id AND s.project_id=i.project_id AND s.role=p.role
		LEFT JOIN assignments a ON a.id=(
			SELECT owned.id FROM assignments owned JOIN tasks current ON current.id=owned.task_id AND current.generation=owned.generation
			WHERE owned.session_id=i.session_id AND current.mission_id=i.mission_id AND owned.state IN ('CLAIMED','ACTIVE','HANDOFF')
			ORDER BY owned.created_at DESC,owned.id DESC LIMIT 1)
		LEFT JOIN tasks t ON t.id=a.task_id
		WHERE i.project_id=? AND i.mission_id=? AND ((`+openNativeInterrupts+`) OR
			(i.state='OBSERVED' AND rtrim(a.created_at,'Z')<=rtrim(i.created_at,'Z')))
		ORDER BY priority,i.created_at DESC,i.request_id LIMIT ?
	)
		SELECT c.reservation_id,c.session_id,c.enrollment,c.turn_id,c.request_id,c.state,c.created_at,
			COALESCE(a.task_id,''),COALESCE(a.id,''),COALESCE(a.generation,0),COALESCE(a.state,''),COALESCE(c.task_state,''),
			CASE WHEN a.id IS NULL THEN ''
				WHEN count(d.id)=1 THEN min(d.state)
				ELSE 'UNKNOWN' END
		FROM candidates c
		LEFT JOIN assignments a ON a.id=c.assignment_id
		LEFT JOIN directive_bindings d ON d.assignment_id=c.assignment_id
		GROUP BY c.reservation_id,c.session_id,c.enrollment,c.turn_id,c.request_id,c.state,c.created_at,c.priority,a.task_id,a.id,a.generation,a.state,c.task_state
		ORDER BY c.priority,c.created_at DESC,c.request_id`,
		grant.ProjectID, grant.MissionID, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var items []CoordinatorInterruption
	for rows.Next() {
		if len(items) == limit {
			return items, true, nil
		}
		var item CoordinatorInterruption
		var assignment InterruptionAssignment
		if err := rows.Scan(&item.ReservationID, &item.SessionID, &item.Enrollment, &item.TurnID, &item.RequestID, &item.State, &item.RecordedAt,
			&assignment.TaskID, &assignment.AssignmentID, &assignment.Generation, &assignment.State, &assignment.TaskState, &assignment.DeliveryState); err != nil {
			return nil, false, err
		}
		if assignment.AssignmentID != "" {
			item.CurrentAssignment = &assignment
		}
		items = append(items, item)
	}
	return items, false, rows.Err()
}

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
