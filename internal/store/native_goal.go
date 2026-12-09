package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/nativequeue"
)

const (
	nativeGoalPauseScope     = "native-goal-pause:"
	nativeGoalReconcileScope = "native-goal-reconcile:"
	uncertainNativeGoalSQL   = `(json_extract(response,'$.state')='PENDING' OR
		(json_extract(response,'$.state') IN ('UNKNOWN','MISMATCH') AND json_extract(response,'$.native_observation.attempted')=1))`
)

// NativeGoalPauseAttempt records the disposition of one operator request. A
// PENDING record left by interruption is uncertain and is never submitted again.
type NativeGoalPauseAttempt struct {
	ProjectID    string                        `json:"project_id"`
	MissionID    string                        `json:"mission_id"`
	GrantVersion int                           `json:"grant_version"`
	ProvisionID  string                        `json:"provision_id"`
	SessionID    string                        `json:"session_id"`
	RequestID    string                        `json:"request_id"`
	State        string                        `json:"state"`
	Reason       string                        `json:"reason,omitempty"`
	Observation  *nativecontrol.GoalEditResult `json:"native_observation,omitempty"`
	Replayed     bool                          `json:"replayed"`
}

// PauseNativeGoal serializes a single explicitly confirmed operator edit with
// dispatch, grant changes, and enrollment changes. The caller provides a
// trusted client which only pauses Goals and takes its endpoint from the grant.
// Dispatch mode is deliberately independent of this emergency operation.
func (s *Store) PauseNativeGoal(grant CoordinatorGrant, requestID, sessionID, objective string, budget int64,
	edit func(socketPath, threadID, objective string, budget int64) (nativecontrol.GoalEditResult, error),
) (NativeGoalPauseAttempt, error) {
	if err := validateCoordinatorIdentifier("request", requestID); err != nil {
		return NativeGoalPauseAttempt{}, err
	}
	if !nativequeue.ValidThreadID(sessionID) || sessionID == "00000000-0000-0000-0000-000000000000" {
		return NativeGoalPauseAttempt{}, errors.New("paused Goal edit requires an exact native session UUID")
	}
	if !utf8.ValidString(objective) || utf8.RuneCountInString(objective) > 4000 ||
		(objective != "" && strings.TrimSpace(objective) == "") || budget < 0 {
		return NativeGoalPauseAttempt{}, errors.New("invalid paused Goal objective or budget")
	}
	sessionID = strings.ToLower(sessionID)
	scope := nativeGoalPauseScope + grant.ProjectID
	payload := Marshal([]any{grant.MissionID, grant.Version, grant.NativeSocket, sessionID, objective, budget})
	digest := sha256.Sum256([]byte(payload))
	hash := hex.EncodeToString(digest[:])
	var result NativeGoalPauseAttempt
	err := s.WithDispatchLock(func() error {
		var err error
		result, err = s.reserveNativeGoalPause(grant, scope, requestID, hash, sessionID)
		if err != nil || result.Replayed {
			return err
		}
		observation, editErr := edit(grant.NativeSocket, sessionID, objective, budget)
		finished := result
		if editErr != nil {
			finished.State, finished.Reason = NativeWorkerFailedDefinite, "native_goal_preflight_failed"
		} else {
			finished.State, finished.Reason, finished.Observation = string(observation.State), observation.Reason, &observation
		}
		if err := s.finishNativeGoalPause(scope, hash, result, finished); err != nil {
			result.Reason = "native_goal_disposition_not_committed"
			return err
		}
		result = finished
		return nil
	})
	return result, err
}

func (s *Store) reserveNativeGoalPause(grant CoordinatorGrant, scope, requestID, hash, sessionID string) (NativeGoalPauseAttempt, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return NativeGoalPauseAttempt{}, err
	}
	defer tx.Rollback()
	if err := requireNativeWorkerGrant(tx, grant); err != nil {
		return NativeGoalPauseAttempt{}, err
	}
	var provisionID string
	err = tx.QueryRow(`SELECT p.id FROM native_worker_provisions p JOIN sessions s ON s.id=p.native_session_id
		WHERE p.project_id=? AND p.mission_id=? AND p.grant_version=? AND p.coordinator_session_id=?
		AND p.native_session_id=? AND p.state='OBSERVED' AND p.role='reviewer'
		AND s.project_id=p.project_id AND s.status='ENROLLED' AND s.role=p.role`,
		grant.ProjectID, grant.MissionID, grant.Version, grant.SessionID, sessionID).Scan(&provisionID)
	if errors.Is(err, sql.ErrNoRows) {
		return NativeGoalPauseAttempt{}, errors.New("paused Goal edit requires a current enrolled reviewer provisioned by this grant")
	}
	if err != nil {
		return NativeGoalPauseAttempt{}, err
	}
	var priorHash, response string
	err = tx.QueryRow(`SELECT payload_hash,response FROM idempotency WHERE scope=? AND request_id=?`, scope, requestID).Scan(&priorHash, &response)
	if err == nil {
		if priorHash != hash {
			return NativeGoalPauseAttempt{}, errors.New("paused Goal request ID reused with a different payload or grant")
		}
		var prior NativeGoalPauseAttempt
		if err := json.Unmarshal([]byte(response), &prior); err != nil {
			return NativeGoalPauseAttempt{}, err
		}
		prior.Replayed = true
		return prior, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return NativeGoalPauseAttempt{}, err
	}
	priorRequest, err := unresolvedNativeGoalRequest(tx, grant.ProjectID, "", sessionID)
	if err != nil {
		return NativeGoalPauseAttempt{}, err
	}
	if priorRequest != "" {
		return NativeGoalPauseAttempt{}, fmt.Errorf("unresolved native Goal request %q requires session reconcile-goal", priorRequest)
	}
	result := NativeGoalPauseAttempt{ProjectID: grant.ProjectID, MissionID: grant.MissionID, GrantVersion: grant.Version,
		ProvisionID: provisionID, SessionID: sessionID, RequestID: requestID, State: NativeWorkerPending,
		Reason: "native_goal_write_may_be_unconfirmed"}
	if _, err := tx.Exec(`INSERT INTO idempotency(scope,request_id,payload_hash,response,created_at) VALUES(?,?,?,?,?)`,
		scope, requestID, hash, Marshal(result), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return NativeGoalPauseAttempt{}, err
	}
	if err := recordNativeGoalPause(tx, result); err != nil {
		return NativeGoalPauseAttempt{}, err
	}
	if err := tx.Commit(); err != nil {
		return NativeGoalPauseAttempt{}, err
	}
	return result, nil
}

// unresolvedNativeGoalEffect checks for a possibly submitted Goal write
// regardless of grant generation. Empty mission or session filters include
// every matching attempt in the supplied project.
func unresolvedNativeGoalEffect(tx *sql.Tx, projectID, missionID, sessionID string) (bool, error) {
	request, err := unresolvedNativeGoalRequest(tx, projectID, missionID, sessionID)
	return request != "", err
}

func unresolvedNativeGoalRequest(tx *sql.Tx, projectID, missionID, sessionID string) (string, error) {
	sessionID = strings.ToLower(sessionID)
	var request string
	err := tx.QueryRow(`SELECT original.request_id FROM idempotency original WHERE original.scope=? AND `+uncertainNativeGoalSQL+`
		AND (?='' OR json_extract(original.response,'$.mission_id')=?)
		AND (?='' OR json_extract(original.response,'$.session_id')=?)
		AND NOT EXISTS(SELECT 1 FROM idempotency disposition WHERE disposition.scope=? AND disposition.request_id=original.request_id)
		ORDER BY original.request_id LIMIT 1`, nativeGoalPauseScope+projectID, missionID, missionID, sessionID,
		sessionID, nativeGoalReconcileScope+projectID).Scan(&request)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return request, err
}

func (s *Store) unresolvedNativeGoalItems(projectID string) (int, []map[string]string, error) {
	rows, err := s.db.Query(`SELECT original.request_id, json_extract(original.response,'$.mission_id'),
		json_extract(original.response,'$.session_id'), json_extract(original.response,'$.state'), count(*) OVER()
		FROM idempotency original WHERE original.scope=? AND `+uncertainNativeGoalSQL+`
		AND NOT EXISTS(SELECT 1 FROM idempotency disposition WHERE disposition.scope=? AND disposition.request_id=original.request_id)
		ORDER BY original.created_at,original.request_id LIMIT 50`, nativeGoalPauseScope+projectID, nativeGoalReconcileScope+projectID)
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	var count int
	items := []map[string]string{}
	for rows.Next() {
		var requestID, missionID, sessionID, state string
		if err := rows.Scan(&requestID, &missionID, &sessionID, &state, &count); err != nil {
			return 0, nil, err
		}
		items = append(items, map[string]string{"request_id": requestID, "mission_id": missionID, "session_id": sessionID, "state": state})
	}
	return count, items, rows.Err()
}

// NativeGoalReconciliation records the operator's disposition separately
// from the original immutable Goal attempt and its native observation.
type NativeGoalReconciliation struct {
	ProjectID    string `json:"project_id"`
	MissionID    string `json:"mission_id"`
	GrantVersion int    `json:"original_grant_version"`
	SessionID    string `json:"session_id"`
	RequestID    string `json:"request_id"`
	PriorState   string `json:"original_state"`
	State        string `json:"state"`
	Reason       string `json:"reason"`
	RecordedAt   string `json:"recorded_at"`
}

// ReconcileNativeGoal records a terminal operator disposition without making
// any native call. It remains available after a grant has rotated or revoked.
func (s *Store) ReconcileNativeGoal(projectID, missionID, sessionID, requestID, reason string) (NativeGoalReconciliation, error) {
	for _, field := range []struct{ name, value string }{
		{"project", projectID}, {"mission", missionID}, {"request", requestID}, {"reconciliation reason", reason},
	} {
		if err := validateBoundedIdentifier(field.name, field.value); err != nil {
			return NativeGoalReconciliation{}, err
		}
	}
	if !nativequeue.ValidThreadID(sessionID) || sessionID == "00000000-0000-0000-0000-000000000000" {
		return NativeGoalReconciliation{}, errors.New("Goal reconciliation requires the original native session UUID")
	}
	sessionID = strings.ToLower(sessionID)
	var result NativeGoalReconciliation
	err := s.WithDispatchLock(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		var response string
		err = tx.QueryRow(`SELECT response FROM idempotency WHERE scope=? AND request_id=? AND `+uncertainNativeGoalSQL+`
			AND json_extract(response,'$.project_id')=? AND json_extract(response,'$.mission_id')=?
			AND json_extract(response,'$.session_id')=? AND EXISTS(SELECT 1 FROM missions WHERE id=? AND project_id=?)`,
			nativeGoalPauseScope+projectID, requestID, projectID, missionID, sessionID, missionID, projectID).Scan(&response)
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("no uncertain native Goal write matches the project, mission, session and request")
		}
		if err != nil {
			return err
		}
		var original NativeGoalPauseAttempt
		if err := json.Unmarshal([]byte(response), &original); err != nil {
			return err
		}
		scope := nativeGoalReconcileScope + projectID
		err = tx.QueryRow(`SELECT response FROM idempotency WHERE scope=? AND request_id=?`, scope, requestID).Scan(&response)
		if err == nil {
			var previous NativeGoalReconciliation
			if err := json.Unmarshal([]byte(response), &previous); err != nil {
				return err
			}
			if previous.Reason != reason {
				return errors.New("native Goal reconciliation already has a different operator disposition")
			}
			result = previous
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		disposition := NativeGoalReconciliation{ProjectID: projectID, MissionID: missionID, GrantVersion: original.GrantVersion,
			SessionID: sessionID, RequestID: requestID, PriorState: original.State, State: "RECONCILED_UNKNOWN",
			Reason: reason, RecordedAt: time.Now().UTC().Format(time.RFC3339Nano)}
		encoded := Marshal(disposition)
		digest := sha256.Sum256([]byte(encoded))
		if _, err := tx.Exec(`INSERT INTO idempotency(scope,request_id,payload_hash,response,created_at) VALUES(?,?,?,?,?)`,
			scope, requestID, hex.EncodeToString(digest[:]), encoded, disposition.RecordedAt); err != nil {
			return err
		}
		if err := insertMissionEvent(tx, missionID, "NATIVE_GOAL_PAUSE_RECONCILED", map[string]any{
			"project_id": projectID, "grant_version": original.GrantVersion, "provision_id": original.ProvisionID,
			"session_id": sessionID, "request_id": requestID, "previous_state": original.State, "state": disposition.State,
			"reason": reason,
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

func (s *Store) finishNativeGoalPause(scope, hash string, previous, result NativeGoalPauseAttempt) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	updated, err := tx.Exec(`UPDATE idempotency SET response=? WHERE scope=? AND request_id=? AND payload_hash=? AND response=?`,
		Marshal(result), scope, result.RequestID, hash, Marshal(previous))
	if err != nil {
		return err
	}
	if rows, err := updated.RowsAffected(); err != nil || rows != 1 {
		return errors.New("paused Goal attempt changed before disposition was recorded")
	}
	if err := recordNativeGoalPause(tx, result); err != nil {
		return err
	}
	return tx.Commit()
}

func recordNativeGoalPause(tx *sql.Tx, attempt NativeGoalPauseAttempt) error {
	return insertMissionEvent(tx, attempt.MissionID, "NATIVE_GOAL_PAUSE_"+attempt.State, map[string]any{
		"project_id": attempt.ProjectID, "grant_version": attempt.GrantVersion, "provision_id": attempt.ProvisionID,
		"session_id": attempt.SessionID, "request_id": attempt.RequestID, "state": attempt.State,
		"reason": attempt.Reason, "native_observation": attempt.Observation,
	})
}
