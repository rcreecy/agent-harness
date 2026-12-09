package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"time"

	"agent-harness/internal/core"
)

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
