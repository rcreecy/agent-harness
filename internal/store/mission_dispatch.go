package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"agent-harness/internal/core"
)

// CoordinatorUnfinishedDispatchRequests reveals linked requests that the
// current coordinator can replay without sending another directive.
func (s *Store) CoordinatorUnfinishedDispatchRequests(grant CoordinatorGrant) ([]string, bool, error) {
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
	if grant.CodexExecutable == "" {
		return nil, false, errors.New("dispatch request discovery requires the current native dispatch grant")
	}
	rows, err := tx.QueryContext(ctx, `WITH decisions AS (
		SELECT l.request_id,i.created_at,CASE WHEN length(CAST(i.response AS BLOB))<=16384 AND json_valid(i.response) THEN i.response END AS response
		FROM mission_dispatch_links l JOIN idempotency i ON i.scope='mission_continue/'||l.mission_id AND i.request_id=l.request_id
		WHERE l.mission_id=?1 AND i.payload_hash=?2 AND length(CAST(l.request_id AS BLOB)) BETWEEN 1 AND 256
		AND NOT EXISTS(SELECT 1 FROM mission_dispatch_batches b WHERE b.mission_id=l.mission_id
			AND l.request_id GLOB ('capacity-slot/'||b.nonce||'/[1-4]'))
	)
	SELECT request_id FROM decisions WHERE json_extract(response,'$.coordinator_session')=?3
	AND json_extract(response,'$.project_id')=?4 AND json_extract(response,'$.mission_id')=?1
	AND json_extract(response,'$.action')='DISPATCH' AND json_type(response,'$.dispatch') IS NULL
	ORDER BY created_at,request_id LIMIT ?5`, grant.MissionID, hashMissionContinuation(grant.ProjectID, grant.MissionID), grant.SessionID, grant.ProjectID, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var items []string
	for rows.Next() {
		var requestID string
		if err := rows.Scan(&requestID); err != nil {
			return nil, false, err
		}
		if err := validateCoordinatorIdentifier("request", requestID); err != nil {
			return nil, false, err
		}
		if len(items) == limit {
			return items, true, nil
		}
		items = append(items, requestID)
	}
	return items, false, rows.Err()
}

// MissionDispatch identifies the persisted continuation selected for a claim.
type MissionDispatch struct {
	MissionID   string
	RequestID   string
	Coordinator string
}

func (s *Store) ClaimAndQueueMissionDispatch(projectID, taskID, sessionID string, version int, claimRequest string,
	grant *CoordinatorGrant, dispatch MissionDispatch,
) (core.Assignment, string, string, error) {
	if grant != nil && (grant.ProjectID != projectID || grant.MissionID != dispatch.MissionID || grant.SessionID != dispatch.Coordinator) {
		return core.Assignment{}, "", "", errors.New("continuation dispatch does not match its coordinator grant")
	}
	return s.claimAndQueueTaskDirective(taskID, sessionID, projectID, version, claimRequest, grant, &dispatch)
}

type missionDispatchDecision struct {
	TaskID, Coordinator, Target string
	TaskVersion, DispatchEpoch  int
	PolicyVersions              taskDispatchPolicyVersions
	Finalized                   bool
}

type taskDispatchPolicyVersions struct {
	Workstream int `json:"workstream"`
	Team       int `json:"team"`
}

func readTaskDispatchPolicyVersions(tx *sql.Tx, missionID, taskID string) (taskDispatchPolicyVersions, error) {
	var versions taskDispatchPolicyVersions
	err := tx.QueryRow(`SELECT COALESCE(h.version,0),COALESCE(l.version,0)
		FROM tasks t LEFT JOIN task_workstreams tw ON tw.task_id=t.id AND tw.mission_id=t.mission_id
		LEFT JOIN workstream_holds h ON h.workstream_id=tw.workstream_id
		LEFT JOIN team_stage_tasks st ON st.task_id=t.id
		LEFT JOIN team_lifecycle l ON l.team_id=st.team_id
		WHERE t.id=? AND t.mission_id=?`, taskID, missionID).Scan(&versions.Workstream, &versions.Team)
	return versions, err
}

func readMissionDispatchDecision(tx *sql.Tx, projectID, missionID, requestID string) (missionDispatchDecision, error) {
	var raw string
	if err := tx.QueryRow(`SELECT response FROM idempotency WHERE scope=? AND request_id=? AND payload_hash=?
		AND length(CAST(response AS BLOB))<=16384`, "mission_continue/"+missionID, requestID, hashMissionContinuation(projectID, missionID)).Scan(&raw); err != nil {
		return missionDispatchDecision{}, err
	}
	var value struct {
		ProjectID      string                     `json:"project_id"`
		MissionID      string                     `json:"mission_id"`
		TaskID         string                     `json:"task_id"`
		Coordinator    string                     `json:"coordinator_session"`
		Target         string                     `json:"target_session"`
		TaskVersion    int                        `json:"task_version"`
		DispatchEpoch  int                        `json:"dispatch_epoch"`
		PolicyVersions taskDispatchPolicyVersions `json:"dispatch_policy_versions"`
		Action         string                     `json:"action"`
		Dispatch       json.RawMessage
	}
	if json.Unmarshal([]byte(raw), &value) != nil || value.ProjectID != projectID || value.MissionID != missionID ||
		value.Action != "DISPATCH" || value.Coordinator == "" || value.TaskID == "" || value.TaskVersion < 1 || value.DispatchEpoch < 0 {
		return missionDispatchDecision{}, errors.New("continuation has no valid dispatch decision")
	}
	return missionDispatchDecision{TaskID: value.TaskID, Coordinator: value.Coordinator, Target: value.Target,
		TaskVersion: value.TaskVersion, DispatchEpoch: value.DispatchEpoch, PolicyVersions: value.PolicyVersions, Finalized: len(value.Dispatch) != 0}, nil
}

func linkMissionDispatch(tx *sql.Tx, projectID, missionID string, version int, scope MissionDispatch, a core.Assignment, outboxID string) error {
	if missionID != scope.MissionID {
		return errors.New("continuation selected a different mission")
	}
	decision, err := readMissionDispatchDecision(tx, projectID, missionID, scope.RequestID)
	if err != nil {
		return err
	}
	var epoch int
	if err := tx.QueryRow(`SELECT dispatch_epoch FROM missions WHERE id=? AND project_id=?`, missionID, projectID).Scan(&epoch); err != nil {
		return err
	}
	if decision.Finalized || decision.TaskID != a.TaskID || decision.TaskVersion != version || decision.DispatchEpoch != epoch || decision.Coordinator != scope.Coordinator ||
		(decision.Target != "" && decision.Target != a.SessionID) {
		return errors.New("continuation decision does not match the current claim")
	}
	// Legacy selections did not record policy versions. They remain usable
	// before any scoped policy change. Linked receipts bypass this claim check.
	current, err := readTaskDispatchPolicyVersions(tx, missionID, a.TaskID)
	if err != nil {
		return err
	}
	if current != decision.PolicyVersions {
		return errors.New("team or workstream dispatch policy changed after selection")
	}
	_, err = tx.Exec(`INSERT INTO mission_dispatch_links(mission_id,request_id,assignment_id,outbox_id) VALUES(?,?,?,?)`,
		missionID, scope.RequestID, a.ID, outboxID)
	return err
}

// RecoverMissionDispatch reads the exact linked attempt for an unfinished
// continuation. PENDING is ambiguous because the sending process may have
// stopped after submitting to Codex. A linked attempt is never submitted again.
func (s *Store) RecoverMissionDispatch(projectID string, scope MissionDispatch) (map[string]any, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return recoverMissionDispatch(tx, projectID, scope)
}

func recoverMissionDispatch(tx *sql.Tx, projectID string, scope MissionDispatch) (map[string]any, error) {
	return readLinkedMissionDispatch(tx, projectID, scope, false)
}

func readLinkedMissionDispatch(tx *sql.Tx, projectID string, scope MissionDispatch, allowFinalized bool) (map[string]any, error) {
	var a core.Assignment
	var outbox, role string
	err := tx.QueryRow(`SELECT a.id,a.task_id,a.session_id,a.generation,l.outbox_id,t.required_role
		FROM mission_dispatch_links l LEFT JOIN assignments a ON a.id=l.assignment_id
		LEFT JOIN tasks t ON t.id=a.task_id AND t.mission_id=l.mission_id
		WHERE l.mission_id=? AND l.request_id=?`,
		scope.MissionID, scope.RequestID).Scan(&a.ID, &a.TaskID, &a.SessionID, &a.Generation, &outbox, &role)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	decision, err := readMissionDispatchDecision(tx, projectID, scope.MissionID, scope.RequestID)
	if err != nil {
		return nil, err
	}
	if decision.Finalized && !allowFinalized {
		return nil, errors.New("continuation has no unfinished dispatch decision")
	}
	directive, state, err := readDirectiveBinding(tx, outbox)
	if err != nil || !directive.matches(projectID, a) || a.TaskID != decision.TaskID || decision.Coordinator != scope.Coordinator ||
		(decision.Target != "" && decision.Target != a.SessionID) {
		return nil, errors.New("continuation delivery link could not be verified")
	}
	result := map[string]any{"task_id": a.TaskID, "assignment_id": a.ID, "outbox_id": outbox, "session_id": a.SessionID,
		"required_role": role, "state": state, "recovered": true}
	if allowFinalized {
		result["generation"] = a.Generation
	}
	switch state {
	case "SUBMITTED_UNKNOWN", "DELIVERED_UNKNOWN", "DELIVERED":
		if err := validateBoundedIdentifier("queued message", directive.QueuedMessageID); err != nil {
			return nil, err
		}
		result["queued_message_id"] = directive.QueuedMessageID
	case "PENDING", "UNKNOWN", "FAILED_DEFINITE", "RECONCILED_UNKNOWN":
	default:
		return nil, errors.New("continuation delivery has an invalid state")
	}
	if state == "PENDING" || state == "UNKNOWN" || state == "DELIVERED_UNKNOWN" || state == "SUBMITTED_UNKNOWN" || state == "RECONCILED_UNKNOWN" {
		result["delivery_unconfirmed"] = true
	}
	return result, nil
}
