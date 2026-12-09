package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"agent-harness/internal/core"
)

const missionPendingInitialization = "PENDING_INITIALIZATION"
const coordinatorInitializationAuthority = "operator-coordinator"
const maxMissionObjectiveCharacters = 4000

// IssueCoordinatorInitializationGrant reserves one uninitialized mission slot
// for the project. An operator can reissue a grant to that same slot after a
// coordinator replacement without duplicating the mission.
func (s *Store) IssueCoordinatorInitializationGrant(projectID, sessionID string, expectedVersion, maxConcurrency int) (CoordinatorGrant, error) {
	return s.issueCoordinatorGrant(CoordinatorGrant{ProjectID: projectID, SessionID: sessionID,
		MaxConcurrency: maxConcurrency, InitializeMission: true}, expectedVersion)
}

func reserveCoordinatorMissionSlot(tx *sql.Tx, projectID string) (string, error) {
	var existing, authority string
	var slots int
	err := tx.QueryRow(`SELECT count(*), COALESCE(min(CASE WHEN length(CAST(id AS BLOB))<=256 THEN id ELSE '' END),''),
		COALESCE(min(CASE WHEN authority=? THEN authority ELSE '' END),'')
		FROM missions WHERE project_id=? AND status=?`, coordinatorInitializationAuthority, projectID, missionPendingInitialization).
		Scan(&slots, &existing, &authority)
	if err != nil {
		return "", err
	}
	if slots > 1 || (slots == 1 && (authority != coordinatorInitializationAuthority || validateCoordinatorIdentifier("mission", existing) != nil)) {
		return "", errors.New("stored coordinator initialization slot is inconsistent")
	}
	if slots == 1 {
		return existing, nil
	}
	missionID := core.NewID()
	_, err = tx.Exec(`INSERT INTO missions(id,project_id,objective,authority,policy_version,status,version,created_at)
		VALUES(?,?,'',?,1,?,1,?)`, missionID, projectID, coordinatorInitializationAuthority,
		missionPendingInitialization, time.Now().UTC().Format(time.RFC3339Nano))
	return missionID, err
}

// CoordinatorInitializationPending reports whether the current delegated slot
// is still waiting for its operator-directed objective.
func (s *Store) CoordinatorInitializationPending(grant CoordinatorGrant) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	mission, err := requireCoordinatorGrantBinding(tx, grant)
	if err != nil {
		return false, err
	}
	return grant.InitializeMission && mission.status == missionPendingInitialization, nil
}

type coordinatorMissionObjective struct {
	ProjectID string `json:"project_id"`
	MissionID string `json:"mission_id"`
	Objective string `json:"objective"`
	State     string `json:"state"`
	Version   int    `json:"version"`
}

func (r coordinatorMissionObjective) values() map[string]any {
	return map[string]any{"project_id": r.ProjectID, "mission_id": r.MissionID, "objective": r.Objective,
		"state": r.State, "version": r.Version}
}

func validateMissionObjective(objective string) error {
	if !utf8.ValidString(objective) || strings.TrimSpace(objective) == "" || utf8.RuneCountInString(objective) > maxMissionObjectiveCharacters ||
		strings.IndexFunc(objective, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' }) >= 0 {
		return errors.New("mission objective must be nonempty valid UTF-8, at most 4000 characters, with only tabs and line feeds as controls")
	}
	return nil
}

// CoordinatorInitializeMission establishes the objective of an explicitly
// delegated slot exactly once. It creates neither task ownership nor native
// execution intent.
func (s *Store) CoordinatorInitializeMission(grant CoordinatorGrant, requestID, objective string) (map[string]any, error) {
	if err := validateCoordinatorIdentifier("request", requestID); err != nil {
		return nil, err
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
	if !grant.InitializeMission || mission.Authority != coordinatorInitializationAuthority {
		return nil, errors.New("coordinator grant does not authorize mission initialization")
	}
	scope := "coordinator_mission_initialize/" + Marshal([2]string{mission.ProjectID, mission.MissionID})
	digest := sha256.Sum256([]byte(objective))
	payloadHash := hex.EncodeToString(digest[:])
	var storedHash, response sql.NullString
	err = tx.QueryRow(`SELECT CASE WHEN length(CAST(payload_hash AS BLOB))=64 THEN payload_hash END,
		CASE WHEN length(CAST(response AS BLOB))<=32768 THEN response END
		FROM idempotency WHERE scope=? AND request_id=?`, scope, requestID).
		Scan(&storedHash, &response)
	if err == nil {
		if !storedHash.Valid || !response.Valid {
			return nil, errors.New("stored mission initialization response is invalid")
		}
		if storedHash.String != payloadHash {
			return nil, errors.New("idempotency key reused with different payload")
		}
		var replay coordinatorMissionObjective
		if json.Unmarshal([]byte(response.String), &replay) != nil || Marshal(replay) != response.String ||
			replay.ProjectID != mission.ProjectID || replay.MissionID != mission.MissionID || replay.Objective != objective ||
			replay.State != core.MissionActive || replay.Version < 2 {
			return nil, errors.New("stored mission initialization response is invalid")
		}
		return replay.values(), nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if mission.status != missionPendingInitialization || mission.Objective != "" || mission.version < 1 || mission.version == math.MaxInt {
		return nil, errors.New("mission no longer has an uninitialized objective slot")
	}
	updated, err := tx.Exec(`UPDATE missions SET objective=?1,status=?2,version=version+1
		WHERE id=?3 AND project_id=?4 AND status=?5 AND version=?6 AND objective=''
		AND NOT EXISTS (SELECT 1 FROM tasks WHERE mission_id=?3)`, objective, core.MissionActive, mission.MissionID,
		mission.ProjectID, missionPendingInitialization, mission.version)
	if err != nil {
		return nil, err
	}
	if count, err := updated.RowsAffected(); err != nil || count != 1 {
		return nil, errors.New("mission initialization requires the unchanged empty slot")
	}
	result := coordinatorMissionObjective{ProjectID: mission.ProjectID, MissionID: mission.MissionID, Objective: objective,
		State: core.MissionActive, Version: mission.version + 1}
	if err := insertMissionEvent(tx, mission.MissionID, "MISSION_INITIALIZED", map[string]any{"project_id": mission.ProjectID,
		"mission_version": result.Version, "grant_version": grant.Version, "request_id": requestID}); err != nil {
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
