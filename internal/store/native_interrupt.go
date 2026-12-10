package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/nativequeue"
)

// NativeInterruptAttempt records the outcome of one authorized attempt for a
// specific native turn. PENDING means the outcome remains uncertain.
// PreflightDeclined means the turn reservation was released without a write.
type NativeInterruptAttempt struct {
	ProjectID         string                         `json:"project_id"`
	MissionID         string                         `json:"mission_id"`
	GrantVersion      int                            `json:"grant_version"`
	ProvisionID       string                         `json:"provision_id"`
	SessionID         string                         `json:"session_id"`
	TurnID            string                         `json:"turn_id"`
	RequestID         string                         `json:"request_id"`
	State             string                         `json:"state"`
	Reason            string                         `json:"reason,omitempty"`
	Observation       *nativecontrol.InterruptResult `json:"native_observation,omitempty"`
	PreflightDeclined bool                           `json:"preflight_declined,omitempty"`
	Replayed          bool                           `json:"replayed"`
	AuthoritySource   string                         `json:"authority_source,omitempty"`
}

// InterruptNativeTurn is for the explicitly authorized operator path. The
// caller provides the trusted exact-turn adapter. Neither interruption nor
// readback transfers an assignment or changes dispatch policy.
func (s *Store) InterruptNativeTurn(grant CoordinatorGrant, requestID, sessionID, turnID string,
	interrupt func(socketPath, threadID, turnID string) (nativecontrol.InterruptResult, error),
) (NativeInterruptAttempt, error) {
	return s.interruptNativeTurn(grant, requestID, sessionID, turnID, "", "", nil, interrupt)
}

// CoordinatorInterruptReviewer accepts the Harness reservation in place of a
// caller-supplied native session. The durable reservation rechecks this binding
// before invoking the exact-turn adapter.
func (s *Store) CoordinatorInterruptReviewer(grant CoordinatorGrant, reservationID, turnID, requestID string,
	checkEnrollment func() error,
	interrupt func(socketPath, threadID, turnID string) (nativecontrol.InterruptResult, error),
) (NativeInterruptAttempt, error) {
	if !grant.AllowReviewerInterrupt || checkEnrollment == nil {
		return NativeInterruptAttempt{}, errors.New("coordinator grant does not authorize reviewer interruption")
	}
	return s.coordinatorInterruptWorker(grant, reservationID, turnID, requestID, core.RoleReviewer, checkEnrollment, interrupt)
}

func (s *Store) CoordinatorInterruptWriter(grant CoordinatorGrant, reservationID, turnID, requestID string,
	checkEnrollment func() error,
	interrupt func(socketPath, threadID, turnID string) (nativecontrol.InterruptResult, error),
) (NativeInterruptAttempt, error) {
	if !grant.AllowWriterInterrupt || grant.WritableCodexProfile == "" || grant.CodexExecutable == "" || checkEnrollment == nil {
		return NativeInterruptAttempt{}, errors.New("coordinator grant does not authorize writable worker interruption")
	}
	return s.coordinatorInterruptWorker(grant, reservationID, turnID, requestID, core.RoleImplementation, checkEnrollment, interrupt)
}

func (s *Store) coordinatorInterruptWorker(grant CoordinatorGrant, reservationID, turnID, requestID, role string,
	checkEnrollment func() error,
	interrupt func(socketPath, threadID, turnID string) (nativecontrol.InterruptResult, error),
) (NativeInterruptAttempt, error) {
	worker, _, err := s.CoordinatorNativeWorker(grant, reservationID)
	if err != nil {
		return NativeInterruptAttempt{}, err
	}
	if worker.Role != role || worker.State != NativeWorkerObserved {
		return NativeInterruptAttempt{}, errors.New("interruption requires an observed worker reservation with the delegated role")
	}
	return s.interruptNativeTurn(grant, requestID, worker.NativeSessionID, turnID, reservationID, role, checkEnrollment, interrupt)
}

func (s *Store) interruptNativeTurn(grant CoordinatorGrant, requestID, sessionID, turnID, reservationID, role string,
	checkEnrollment func() error,
	interrupt func(socketPath, threadID, turnID string) (nativecontrol.InterruptResult, error),
) (NativeInterruptAttempt, error) {
	for _, field := range []struct{ name, value string }{
		{"project", grant.ProjectID}, {"mission", grant.MissionID}, {"request", requestID},
	} {
		if err := validateCoordinatorIdentifier(field.name, field.value); err != nil {
			return NativeInterruptAttempt{}, err
		}
	}
	const nilUUID = "00000000-0000-0000-0000-000000000000"
	if !nativequeue.ValidThreadID(sessionID) || sessionID == nilUUID || !nativequeue.ValidThreadID(turnID) || turnID == nilUUID {
		return NativeInterruptAttempt{}, errors.New("native interruption requires exact native session and turn UUIDs")
	}
	if interrupt == nil {
		return NativeInterruptAttempt{}, errors.New("native interruption requires an authorized client")
	}
	sessionID, turnID = strings.ToLower(sessionID), strings.ToLower(turnID)
	var attempt NativeInterruptAttempt
	err := s.WithDispatchLock(func() error {
		if checkEnrollment != nil {
			if err := checkEnrollment(); err != nil {
				return err
			}
		}
		var err error
		attempt, err = s.reserveNativeInterrupt(grant, requestID, sessionID, turnID, reservationID, role)
		if err != nil || attempt.Replayed {
			return err
		}
		observation, callErr := interrupt(grant.NativeSocket, sessionID, turnID)
		finished := attempt
		if callErr != nil {
			finished.State, finished.Reason = string(nativecontrol.Unknown), "native_interrupt_call_failed"
		} else {
			finished.PreflightDeclined = isDefiniteNativeInterruptPreflight(observation, sessionID, turnID)
			observation = checkNativeInterruptObservation(observation, sessionID, turnID)
			finished.State, finished.Reason, finished.Observation = string(observation.State), observation.Reason, &observation
		}
		if err := s.finishNativeInterrupt(attempt, finished); err != nil {
			attempt.Reason = "native_interrupt_disposition_not_committed"
			return err
		}
		attempt = finished
		return nil
	})
	return attempt, err
}

func (s *Store) reserveNativeInterrupt(grant CoordinatorGrant, requestID, sessionID, turnID, reservationID, role string) (NativeInterruptAttempt, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return NativeInterruptAttempt{}, err
	}
	defer tx.Rollback()
	if err := requireNativeWorkerGrant(tx, grant); err != nil {
		return NativeInterruptAttempt{}, err
	}
	var priorSessionID, priorTurnID, priorState string
	var response sql.NullString
	var permitRetry bool
	err = tx.QueryRow(`SELECT session_id,turn_id,state,CASE WHEN length(CAST(response AS BLOB))<=8192 THEN response END,permit_retry
		FROM native_turn_interrupts WHERE project_id=? AND mission_id=? AND request_id=?`, grant.ProjectID, grant.MissionID, requestID).
		Scan(&priorSessionID, &priorTurnID, &priorState, &response, &permitRetry)
	if err == nil {
		if priorSessionID != sessionID || priorTurnID != turnID {
			return NativeInterruptAttempt{}, errors.New("native interrupt request ID reused for a different turn")
		}
		var prior NativeInterruptAttempt
		if !response.Valid || json.Unmarshal([]byte(response.String), &prior) != nil || Marshal(prior) != response.String ||
			prior.ProjectID != grant.ProjectID || prior.MissionID != grant.MissionID || prior.RequestID != requestID ||
			prior.SessionID != sessionID || prior.TurnID != turnID || prior.State != priorState || prior.Replayed || prior.PreflightDeclined != permitRetry {
			return NativeInterruptAttempt{}, errors.New("stored native interrupt attempt is invalid")
		}
		if reservationID != "" && (prior.ProvisionID != reservationID || prior.GrantVersion != grant.Version) {
			return NativeInterruptAttempt{}, errors.New("native interrupt request is outside the current worker reservation")
		}
		prior.Replayed = true
		return prior, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return NativeInterruptAttempt{}, err
	}
	var provisionID string
	err = tx.QueryRow(`SELECT p.id FROM sessions s JOIN native_worker_provisions p ON `+observedNativeWorkerBinding+`
		WHERE s.id=? AND s.status='ENROLLED' AND p.project_id=? AND p.mission_id=? AND p.grant_version=?
		AND p.coordinator_session_id=? AND p.role<>'coordinator'
		AND (?6='' OR (p.id=?6 AND p.role=?7))`,
		sessionID, grant.ProjectID, grant.MissionID, grant.Version, grant.SessionID, reservationID, role).Scan(&provisionID)
	if errors.Is(err, sql.ErrNoRows) {
		return NativeInterruptAttempt{}, errors.New("native interruption requires an enrolled worker observed under the current runtime grant")
	}
	if err != nil {
		return NativeInterruptAttempt{}, err
	}
	if role == core.RoleImplementation {
		if err := requireWritableWorkerRoute(tx, grant.ProjectID, sessionID, &grant); err != nil {
			return NativeInterruptAttempt{}, err
		}
		var assigned bool
		err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM assignments a JOIN tasks t ON t.id=a.task_id AND t.generation=a.generation
			WHERE a.session_id=? AND t.mission_id=? AND a.state IN ('CLAIMED','ACTIVE','HANDOFF')
			AND (?=0 OR EXISTS(SELECT 1 FROM workspace_native_writers ww JOIN workspaces w ON w.id=ww.workspace_id
				WHERE ww.reservation_id=? AND ww.assignment_id=a.id AND ww.task_id=a.task_id
				AND w.project_id=? AND w.mission_id=t.mission_id AND w.state='READY')))`,
			sessionID, grant.MissionID, grant.WorkspaceWriters, provisionID, grant.ProjectID).Scan(&assigned)
		if err != nil {
			return NativeInterruptAttempt{}, err
		}
		if !assigned {
			return NativeInterruptAttempt{}, errors.New("writable worker interruption requires a current mission assignment")
		}
	}
	if reservationID != "" {
		var unresolved bool
		err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM native_turn_interrupts i
			WHERE i.project_id=? AND i.session_id=? AND `+openNativeInterrupts+`)`, grant.ProjectID, sessionID).Scan(&unresolved)
		if err != nil {
			return NativeInterruptAttempt{}, err
		}
		if unresolved {
			return NativeInterruptAttempt{}, errors.New("interruption requires disposition of the worker's unresolved interruption")
		}
	}
	if unresolved, err := unresolvedNativeGoalEffect(tx, grant.ProjectID, "", sessionID); err != nil {
		return NativeInterruptAttempt{}, err
	} else if unresolved {
		return NativeInterruptAttempt{}, errors.New("native interruption requires reconciliation of the worker's unresolved Goal edit")
	}
	result := NativeInterruptAttempt{ProjectID: grant.ProjectID, MissionID: grant.MissionID, GrantVersion: grant.Version,
		ProvisionID: provisionID, SessionID: sessionID, TurnID: turnID, RequestID: requestID, State: NativeWorkerPending,
		Reason: "native_interrupt_may_be_unconfirmed", AuthoritySource: "operator_cli"}
	if reservationID != "" {
		result.AuthoritySource = "operator_delegated_workspace"
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	// The partial unique index reserves the exact turn across request IDs,
	// projects, and grant generations while permit_retry remains false.
	reserved, err := tx.Exec(`INSERT INTO native_turn_interrupts(project_id,mission_id,request_id,session_id,turn_id,state,response,created_at)
		VALUES(?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`, grant.ProjectID, grant.MissionID, requestID, sessionID, turnID, result.State, Marshal(result), now)
	if err != nil {
		return NativeInterruptAttempt{}, err
	}
	if rows, err := reserved.RowsAffected(); err != nil || rows != 1 {
		return NativeInterruptAttempt{}, errors.New("an interruption attempt has already been reserved for this native turn")
	}
	if err := recordNativeInterrupt(tx, "NATIVE_TURN_INTERRUPT_RESERVED", result); err != nil {
		return NativeInterruptAttempt{}, err
	}
	if err := tx.Commit(); err != nil {
		return NativeInterruptAttempt{}, err
	}
	return result, nil
}

// Match only the structured outcomes produced by the trusted adapter before
// turn/interrupt. Other absence of a confirmed write leaves the turn reserved.
func isDefiniteNativeInterruptPreflight(observation nativecontrol.InterruptResult, sessionID, turnID string) bool {
	if observation.Attempted || observation.TurnStatus != "" ||
		!strings.EqualFold(observation.ThreadID, sessionID) || !strings.EqualFold(observation.TurnID, turnID) {
		return false
	}
	switch observation.State {
	case nativecontrol.Unknown:
		switch observation.Reason {
		case "control_socket_directory_unavailable", "control_socket_unavailable", "control_socket_upgrade_unavailable",
			"initialization_unavailable", "thread_read_unavailable", "goal_read_unavailable", "latest_turn_unconfirmed",
			"interrupt_cancelled_before_write":
			return true
		}
	case nativecontrol.Mismatch:
		switch observation.Reason {
		case "interrupt_requires_active_persistent_thread", "interrupt_requires_paused_or_absent_goal", "expected_turn_is_not_active",
			"workspace_write_profile_mismatch", "workspace_write_paths_unavailable":
			return true
		}
	}
	return false
}

func checkNativeInterruptObservation(observation nativecontrol.InterruptResult, sessionID, turnID string) nativecontrol.InterruptResult {
	result := nativecontrol.InterruptResult{State: observation.State, Attempted: observation.Attempted}
	if len(observation.Reason) <= 100 && strings.IndexFunc(observation.Reason, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_'
	}) < 0 {
		result.Reason = observation.Reason
	}
	if (observation.ThreadID != "" && !strings.EqualFold(observation.ThreadID, sessionID)) ||
		(observation.TurnID != "" && !strings.EqualFold(observation.TurnID, turnID)) {
		result.State, result.Reason = nativecontrol.Mismatch, "interrupt_observation_identity_mismatch"
		return result
	}
	if observation.ThreadID != "" {
		result.ThreadID = sessionID
	}
	if observation.TurnID != "" {
		result.TurnID = turnID
	}
	if result.ThreadID != "" && result.TurnID != "" {
		switch observation.TurnStatus {
		case "inProgress", "completed", "failed", "interrupted":
			result.TurnStatus = observation.TurnStatus
		}
	}
	switch result.State {
	case nativecontrol.Observed:
		if !result.Attempted || result.TurnStatus != "interrupted" {
			result.State, result.Reason = nativecontrol.Unknown, "interrupt_terminal_observation_unconfirmed"
		}
	case nativecontrol.Unknown, nativecontrol.Mismatch:
		if result.Reason == "" {
			result.Reason = "interrupt_observation_unconfirmed"
		}
	default:
		result.State, result.Reason = nativecontrol.Unknown, "interrupt_observation_unrecognized"
	}
	return result
}

func (s *Store) finishNativeInterrupt(previous, result NativeInterruptAttempt) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	updated, err := tx.Exec(`UPDATE native_turn_interrupts SET response=?,state=?,permit_retry=?
		WHERE project_id=? AND mission_id=? AND request_id=? AND session_id=? AND turn_id=?
		AND state='PENDING' AND disposition IS NULL AND permit_retry=0 AND response=?`,
		Marshal(result), result.State, result.PreflightDeclined, previous.ProjectID, previous.MissionID,
		previous.RequestID, previous.SessionID, previous.TurnID, Marshal(previous))
	if err != nil {
		return err
	}
	if rows, err := updated.RowsAffected(); err != nil || rows != 1 {
		return errors.New("native interruption changed before the disposition was recorded")
	}
	if err := recordNativeInterrupt(tx, "NATIVE_TURN_INTERRUPT_FINISHED", result); err != nil {
		return err
	}
	return tx.Commit()
}

func recordNativeInterrupt(tx *sql.Tx, kind string, attempt NativeInterruptAttempt) error {
	return insertMissionEvent(tx, attempt.MissionID, kind, map[string]any{
		"project_id": attempt.ProjectID, "grant_version": attempt.GrantVersion, "provision_id": attempt.ProvisionID,
		"session_id": attempt.SessionID, "turn_id": attempt.TurnID, "request_id": attempt.RequestID, "state": attempt.State,
		"reason": attempt.Reason, "native_observation": attempt.Observation,
		"preflight_declined": attempt.PreflightDeclined, "authority_source": attempt.AuthoritySource,
	})
}
