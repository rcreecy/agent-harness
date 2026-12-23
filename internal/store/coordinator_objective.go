package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"time"

	"agent-harness/internal/core"
)

// ObjectiveHistory is derived from the existing atomic amendment receipts.
// The current mission may have advanced for reasons other than an amendment.
type ObjectiveHistory struct {
	MissionID      string            `json:"mission_id"`
	MissionVersion int               `json:"mission_version"`
	Objective      string            `json:"current_objective"`
	Amendments     []ObjectiveChange `json:"amendments"`
	Truncated      bool              `json:"truncated"`
	Rationale      string            `json:"rationale"`
}

type ObjectiveChange struct {
	RequestID string `json:"request_id"`
	Version   int    `json:"mission_version"`
	Objective string `json:"objective"`
	Status    string `json:"status"`
}

func (s *Store) CoordinatorObjectiveHistory(grant CoordinatorGrant) (ObjectiveHistory, error) {
	const maxChanges = 8
	unavailable := errors.New("objective history unavailable in the granted mission")
	if grant.WorkspaceCleanupOnly() || grant.WriterArchiveRecoveryOnly() || grant.InitializeMission {
		return ObjectiveHistory{}, unavailable
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ObjectiveHistory{}, err
	}
	defer tx.Rollback()
	mission, err := requireCoordinatorGrantBinding(tx, grant)
	if err != nil {
		return ObjectiveHistory{}, unavailable
	}
	view := ObjectiveHistory{MissionID: mission.MissionID, MissionVersion: mission.version, Objective: mission.Objective, Amendments: []ObjectiveChange{}, Rationale: "UNAVAILABLE"}
	scope := "coordinator_mission_amend/" + Marshal([2]string{mission.ProjectID, mission.MissionID})
	const scopedEvents = `FROM events e WHERE e.kind='MISSION_OBJECTIVE_AMENDED'
		AND CASE WHEN json_valid(e.payload) THEN json_extract(e.payload,'$.mission_id') END=?
		AND CASE WHEN json_valid(e.payload) THEN json_extract(e.payload,'$.result.project_id') END=?`
	var events, receipts int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) `+scopedEvents, mission.MissionID, mission.ProjectID).Scan(&events); err != nil {
		return ObjectiveHistory{}, unavailable
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM idempotency WHERE scope=?`, scope).Scan(&receipts); err != nil || receipts != events {
		return ObjectiveHistory{}, unavailable
	}
	rows, err := tx.QueryContext(ctx, `SELECT
		CASE WHEN length(CAST(e.payload AS BLOB))<=32768 THEN e.payload END,
		i.request_id, i.payload_hash, CASE WHEN length(CAST(i.response AS BLOB))<=32768 THEN i.response END
		FROM events e LEFT JOIN idempotency i ON i.scope=?
		AND i.request_id=CASE WHEN json_valid(e.payload) THEN json_extract(e.payload,'$.result.request_id') END
		WHERE e.kind='MISSION_OBJECTIVE_AMENDED'
		AND CASE WHEN json_valid(e.payload) THEN json_extract(e.payload,'$.mission_id') END=?
		AND CASE WHEN json_valid(e.payload) THEN json_extract(e.payload,'$.result.project_id') END=?
		ORDER BY json_extract(e.payload,'$.result.mission_version') DESC, e.id LIMIT ?`, scope, mission.MissionID, mission.ProjectID, maxChanges+1)
	if err != nil {
		return ObjectiveHistory{}, unavailable
	}
	defer rows.Close()
	previous := 0
	for rows.Next() {
		var request, hash string
		var body, eventBody sql.NullString
		var event struct {
			MissionID string `json:"mission_id"`
			Kind      string `json:"kind"`
			Result    struct {
				ProjectID       string `json:"project_id"`
				RequestID       string `json:"request_id"`
				PreviousVersion int    `json:"previous_mission_version"`
				Version         int    `json:"mission_version"`
				GrantVersion    int    `json:"grant_version"`
			} `json:"result"`
		}
		var receipt coordinatorMissionObjective
		if err := rows.Scan(&eventBody, &request, &hash, &body); err != nil || !body.Valid || !eventBody.Valid ||
			json.Unmarshal([]byte(eventBody.String), &event) != nil || event.Kind != "MISSION_OBJECTIVE_AMENDED" ||
			event.MissionID != mission.MissionID || event.Result.ProjectID != mission.ProjectID ||
			event.Result.RequestID != request || event.Result.GrantVersion < 1 ||
			json.Unmarshal([]byte(body.String), &receipt) != nil || Marshal(receipt) != body.String ||
			receipt.ProjectID != mission.ProjectID || receipt.MissionID != mission.MissionID ||
			event.Result.Version != receipt.Version || event.Result.PreviousVersion != receipt.Version-1 ||
			receipt.Version < 2 || receipt.Version > mission.version || previous != 0 && receipt.Version >= previous ||
			(receipt.State != core.MissionActive && receipt.State != core.MissionBlocked && receipt.State != core.MissionPaused) ||
			validateMissionObjective(receipt.Objective) != nil ||
			validateCoordinatorIdentifier("request", request) != nil {
			return ObjectiveHistory{}, unavailable
		}
		expected := sha256.Sum256([]byte(Marshal(map[string]any{"expected_version": receipt.Version - 1, "objective": receipt.Objective})))
		if hex.EncodeToString(expected[:]) != hash {
			return ObjectiveHistory{}, unavailable
		}
		previous = receipt.Version
		if len(view.Amendments) == maxChanges {
			view.Truncated = true
			break
		}
		status := "SUPERSEDED"
		if len(view.Amendments) == 0 {
			if receipt.Objective != mission.Objective {
				return ObjectiveHistory{}, unavailable
			}
			status = "CURRENT_OBJECTIVE"
		}
		view.Amendments = append(view.Amendments, ObjectiveChange{RequestID: request, Version: receipt.Version, Objective: receipt.Objective, Status: status})
	}
	if err := rows.Err(); err != nil {
		return ObjectiveHistory{}, unavailable
	}
	if err := rows.Close(); err != nil {
		return ObjectiveHistory{}, unavailable
	}
	if err := tx.Rollback(); err != nil {
		return ObjectiveHistory{}, err
	}
	if err := s.validateCoordinatorGrant(ctx, grant); err != nil {
		return ObjectiveHistory{}, unavailable
	}
	return view, nil
}

// IssueCoordinatorObjectiveGrant explicitly delegates objective amendment for
// an existing mission. Optional native bindings retain their regular checks.
func (s *Store) IssueCoordinatorObjectiveGrant(projectID, missionID, sessionID string, expectedVersion, maxConcurrency int, codexExecutable, workerSocket string) (CoordinatorGrant, error) {
	return s.issueCoordinatorGrant(CoordinatorGrant{ProjectID: projectID, MissionID: missionID, SessionID: sessionID,
		MaxConcurrency: maxConcurrency, CodexExecutable: codexExecutable, NativeSocket: workerSocket,
		AllowObjectiveAmendment: true}, expectedVersion)
}

// CoordinatorAmendObjective changes only the current mission objective and
// version. The stable mission request can replay under a current opted-in grant.
func (s *Store) CoordinatorAmendObjective(grant CoordinatorGrant, requestID string, expectedVersion int, objective string) (map[string]any, error) {
	if err := validateCoordinatorIdentifier("request", requestID); err != nil {
		return nil, err
	}
	if expectedVersion < 1 || expectedVersion == math.MaxInt {
		return nil, errors.New("invalid expected mission version")
	}
	if err := validateMissionObjective(objective); err != nil {
		return nil, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	mission, err := requireCoordinatorGrantBinding(tx, grant)
	if err != nil {
		return nil, err
	}
	if !grant.AllowObjectiveAmendment {
		return nil, errors.New("coordinator grant does not authorize objective amendment")
	}
	scope := "coordinator_mission_amend/" + Marshal([2]string{mission.ProjectID, mission.MissionID})
	digest := sha256.Sum256([]byte(Marshal(map[string]any{"expected_version": expectedVersion, "objective": objective})))
	payloadHash := hex.EncodeToString(digest[:])
	var storedHash, response sql.NullString
	err = tx.QueryRow(`SELECT CASE WHEN length(CAST(payload_hash AS BLOB))=64 THEN payload_hash END,
		CASE WHEN length(CAST(response AS BLOB))<=32768 THEN response END
		FROM idempotency WHERE scope=? AND request_id=?`, scope, requestID).Scan(&storedHash, &response)
	if err == nil {
		if !storedHash.Valid || !response.Valid {
			return nil, errors.New("stored mission amendment response is invalid")
		}
		if storedHash.String != payloadHash {
			return nil, errors.New("idempotency key reused with different payload")
		}
		var replay coordinatorMissionObjective
		if json.Unmarshal([]byte(response.String), &replay) != nil || Marshal(replay) != response.String ||
			replay.ProjectID != mission.ProjectID || replay.MissionID != mission.MissionID || replay.Objective != objective ||
			(replay.State != core.MissionActive && replay.State != core.MissionBlocked && replay.State != core.MissionPaused) || replay.Version != expectedVersion+1 {
			return nil, errors.New("stored mission amendment response is invalid")
		}
		return replay.values(), nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if !mission.isOpen(false) {
		return nil, errors.New("objective amendment requires an initialized open mission")
	}
	if mission.version != expectedVersion {
		return nil, core.ErrStaleVersion
	}
	updated, err := tx.Exec(`UPDATE missions SET objective=?,version=version+1
		WHERE id=? AND project_id=? AND status=? AND version=?`, objective, mission.MissionID, mission.ProjectID, mission.status, expectedVersion)
	if err != nil {
		return nil, err
	}
	if count, err := updated.RowsAffected(); err != nil || count != 1 {
		return nil, core.ErrStaleVersion
	}
	result := coordinatorMissionObjective{ProjectID: mission.ProjectID, MissionID: mission.MissionID, Objective: objective,
		State: mission.status, Version: expectedVersion + 1}
	if err := insertMissionEvent(tx, mission.MissionID, "MISSION_OBJECTIVE_AMENDED", map[string]any{"project_id": mission.ProjectID,
		"previous_mission_version": expectedVersion, "mission_version": result.Version, "grant_version": grant.Version, "request_id": requestID}); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`INSERT INTO idempotency(scope,request_id,payload_hash,response,created_at) VALUES(?,?,?,?,?)`,
		scope, requestID, payloadHash, Marshal(result), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result.values(), nil
}
