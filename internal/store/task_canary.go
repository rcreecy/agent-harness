package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"agent-harness/internal/core"
)

const taskCanaryScope = "task_canary/"

// TaskCanaryReservation is durable local intent for one native canary. Fresh
// identifies the caller that committed the reservation. An authorized native
// attempt can only start from that result; replays only expose the reservation.
type TaskCanaryReservation struct {
	ProjectID    string `json:"project_id"`
	MissionID    string `json:"mission_id"`
	TaskID       string `json:"task_id"`
	AssignmentID string `json:"assignment_id"`
	SessionID    string `json:"session_id"`
	OutboxID     string `json:"outbox_id"`
	Generation   int    `json:"generation"`
	Fresh        bool   `json:"fresh"`
}

// ReserveTaskCanary atomically reserves one read-only test directive. The
// caller needs the dispatch lock around its first reservation and native send.
// Replays never authorize another send, even when the outbox remains PENDING.
func (s *Store) ReserveTaskCanary(projectID, sessionID, key string) (TaskCanaryReservation, error) {
	for _, field := range []struct{ name, value string }{{"project", projectID}, {"session", sessionID}, {"canary request", key}} {
		if err := validateCoordinatorIdentifier(field.name, field.value); err != nil {
			return TaskCanaryReservation{}, err
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return TaskCanaryReservation{}, err
	}
	defer tx.Rollback()
	if err := requireTaskCanaryCoordinator(tx, projectID, sessionID); err != nil {
		return TaskCanaryReservation{}, err
	}
	digest := sha256.Sum256([]byte(Marshal([2]string{projectID, sessionID})))
	payloadHash := hex.EncodeToString(digest[:])
	scope := taskCanaryScope + projectID
	var storedHash, response sql.NullString
	err = tx.QueryRow(`SELECT CASE WHEN length(CAST(payload_hash AS BLOB))=64 THEN payload_hash END,
		CASE WHEN length(CAST(response AS BLOB))<=8192 THEN response END
		FROM idempotency WHERE scope=? AND request_id=?`, scope, key).Scan(&storedHash, &response)
	if err == nil {
		if !storedHash.Valid || !response.Valid {
			return TaskCanaryReservation{}, errors.New("stored task canary reservation is invalid")
		}
		if storedHash.String != payloadHash {
			return TaskCanaryReservation{}, errors.New("canary request is already bound to a different coordinator")
		}
		return readTaskCanaryReservation(response.String, projectID, sessionID)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return TaskCanaryReservation{}, err
	}
	mission := core.Mission{ProjectID: projectID, MissionID: core.NewID(), Objective: "Agent Harness task canary",
		Authority: "operator-dogfood", PolicyVersion: 1, MaxDispatches: 1}
	task := core.Task{ID: core.NewID(), MissionID: mission.MissionID,
		Objective: "Perform one read-only Agent Harness task canary and report AGENT_HARNESS_TASK_CANARY_OK",
		Version:   1, RequiredGate: "CANARY", RequiredRole: core.RoleCoordinator}
	if err := admitTask(tx, mission, &task, false); err != nil {
		return TaskCanaryReservation{}, err
	}
	assignment, err := claimTask(tx, task.ID, sessionID, 1, core.NewID(), projectID, nil)
	if err != nil {
		return TaskCanaryReservation{}, err
	}
	reservation := TaskCanaryReservation{ProjectID: projectID, MissionID: mission.MissionID, TaskID: task.ID,
		AssignmentID: assignment.ID, SessionID: sessionID, OutboxID: core.NewID(), Generation: assignment.Generation}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	payload := Marshal(map[string]any{"project_id": projectID, "task_id": task.ID, "assignment_id": assignment.ID,
		"generation": assignment.Generation, "session_id": sessionID, "objective": task.Objective})
	if _, err := tx.Exec(`INSERT INTO outbox(id,kind,payload,state,created_at) VALUES(?,'TASK_DIRECTIVE',?,'PENDING',?)`,
		reservation.OutboxID, payload, now); err != nil {
		return TaskCanaryReservation{}, err
	}
	if _, err := tx.Exec(`INSERT INTO idempotency(scope,request_id,payload_hash,response,created_at) VALUES(?,?,?,?,?)`,
		scope, key, payloadHash, Marshal(reservation), now); err != nil {
		return TaskCanaryReservation{}, err
	}
	if err := tx.Commit(); err != nil {
		return TaskCanaryReservation{}, err
	}
	reservation.Fresh = true
	return reservation, nil
}

func requireTaskCanaryCoordinator(tx *sql.Tx, projectID, sessionID string) error {
	var enrolled bool
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sessions
		WHERE id=? AND project_id=? AND status='ENROLLED' AND role='coordinator')`, sessionID, projectID).Scan(&enrolled)
	if err != nil {
		return err
	}
	if !enrolled {
		return errors.New("task canary requires the explicitly enrolled coordinator for this project")
	}
	return nil
}

func readTaskCanaryReservation(response, projectID, sessionID string) (TaskCanaryReservation, error) {
	var reservation TaskCanaryReservation
	if err := json.Unmarshal([]byte(response), &reservation); err != nil || Marshal(reservation) != response || reservation.Fresh ||
		reservation.ProjectID != projectID || reservation.SessionID != sessionID || reservation.Generation < 1 ||
		reservation.MissionID == "" || reservation.TaskID == "" || reservation.AssignmentID == "" || reservation.OutboxID == "" {
		return TaskCanaryReservation{}, errors.New("stored task canary reservation is invalid")
	}
	return reservation, nil
}
