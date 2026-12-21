package store

import (
	"context"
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

const coordinatorWorkstreamLimit = 10

type Workstream struct {
	ID        string `json:"workstream_id"`
	ProjectID string `json:"project_id"`
	MissionID string `json:"mission_id"`
	Name      string `json:"name"`
	Objective string `json:"objective"`
	CreatedAt string `json:"created_at"`
}

type WorkstreamSummary struct {
	Workstream
	TaskCounts  map[string]int `json:"task_counts"`
	TotalTasks  int            `json:"total_tasks"`
	Held        bool           `json:"held"`
	HoldVersion int            `json:"hold_version"`
}

type WorkstreamListing struct {
	Items     []WorkstreamSummary `json:"items"`
	Truncated bool                `json:"truncated"`
}

var errWorkstreamHeld = errors.New("workstream is held from new harness dispatch")

// The surrounding query supplies a task as t.
const noWorkstreamHold = `NOT EXISTS(SELECT 1 FROM task_workstreams tw
	JOIN workstream_holds h ON h.workstream_id=tw.workstream_id
	WHERE tw.task_id=t.id AND h.held=1)`

const noDispatchHold = `(` + noWorkstreamHold + ` AND ` + noTeamHold + `)`

func requireTaskDispatchAvailable(tx *sql.Tx, taskID string) error {
	var workstreamAvailable, teamAvailable bool
	if err := tx.QueryRow(`SELECT `+noWorkstreamHold+`,`+noTeamHold+` FROM tasks t WHERE t.id=?`, taskID).Scan(&workstreamAvailable, &teamAvailable); err != nil {
		return err
	}
	if !workstreamAvailable {
		return errWorkstreamHeld
	}
	if !teamAvailable {
		return errTeamHeld
	}
	return nil
}

type WorkstreamHold struct {
	WorkstreamID string `json:"workstream_id"`
	Held         bool   `json:"held"`
	Version      int    `json:"hold_version"`
}

// CoordinatorSetWorkstreamHold controls new dispatch without changing task
// versions, lease ownership, or the disposition of prior native operations.
func (s *Store) CoordinatorSetWorkstreamHold(grant CoordinatorGrant, workstreamID string, expectedVersion int, held bool) (WorkstreamHold, error) {
	if err := validateCoordinatorIdentifier("workstream", workstreamID); err != nil {
		return WorkstreamHold{}, err
	}
	if expectedVersion < 0 || expectedVersion == math.MaxInt {
		return WorkstreamHold{}, errors.New("invalid expected workstream hold version")
	}
	var result WorkstreamHold
	err := s.WithDispatchLock(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		mission, err := requireCoordinatorGrant(tx, grant)
		if err != nil {
			return err
		}
		current := WorkstreamHold{WorkstreamID: workstreamID}
		err = tx.QueryRow(`SELECT COALESCE(h.held,0),COALESCE(h.version,0) FROM workstreams w
			LEFT JOIN workstream_holds h ON h.workstream_id=w.id WHERE w.id=? AND w.mission_id=?`,
			workstreamID, mission.MissionID).Scan(&current.Held, &current.Version)
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("workstream is not available in the granted mission")
		}
		if err != nil {
			return err
		}
		if current.Version != expectedVersion {
			return core.ErrStaleVersion
		}
		if current.Held != held {
			current.Held = held
			current.Version++
			if _, err := tx.Exec(`INSERT INTO workstream_holds(workstream_id,held,version) VALUES(?,?,?)
				ON CONFLICT(workstream_id) DO UPDATE SET held=excluded.held,version=excluded.version`,
				workstreamID, held, current.Version); err != nil {
				return err
			}
			if err := insertMissionEvent(tx, mission.MissionID, "WORKSTREAM_DISPATCH_HOLD_CHANGED", map[string]any{
				"project_id": mission.ProjectID, "grant_version": grant.Version,
				"coordinator_session_id": grant.SessionID, "workstream_hold": current,
			}); err != nil {
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		result = current
		return nil
	})
	return result, err
}

// CoordinatorCreateWorkstream records one scoped planning operation. Its
// request identity survives authorized coordinator replacement in this mission.
func (s *Store) CoordinatorCreateWorkstream(grant CoordinatorGrant, requestID, name, objective string) (Workstream, error) {
	if err := validateCoordinatorIdentifier("request", requestID); err != nil {
		return Workstream{}, err
	}
	name = strings.TrimSpace(name)
	if err := validateBlockerText("workstream name", name, 128); err != nil {
		return Workstream{}, err
	}
	if !utf8.ValidString(objective) || strings.TrimSpace(objective) == "" || utf8.RuneCountInString(objective) > 1000 ||
		strings.IndexFunc(objective, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' }) >= 0 {
		return Workstream{}, errors.New("workstream objective must be nonempty valid UTF-8, at most 1000 characters, with only tabs and line feeds as controls")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Workstream{}, err
	}
	defer tx.Rollback()
	mission, err := requireCoordinatorGrant(tx, grant)
	if err != nil {
		return Workstream{}, err
	}
	scope := "coordinator_workstream_create/" + Marshal([2]string{mission.ProjectID, mission.MissionID})
	digest := sha256.Sum256([]byte(Marshal([2]string{name, objective})))
	payloadHash := hex.EncodeToString(digest[:])
	var storedHash, response sql.NullString
	err = tx.QueryRow(`SELECT CASE WHEN length(CAST(payload_hash AS BLOB))=64 THEN payload_hash END,
		CASE WHEN length(CAST(response AS BLOB))<=16384 THEN response END
		FROM idempotency WHERE scope=? AND request_id=?`, scope, requestID).Scan(&storedHash, &response)
	if err == nil {
		if !storedHash.Valid || !response.Valid {
			return Workstream{}, errors.New("stored workstream creation response is invalid")
		}
		if storedHash.String != payloadHash {
			return Workstream{}, errors.New("idempotency key reused with different payload")
		}
		var replay Workstream
		if json.Unmarshal([]byte(response.String), &replay) != nil || Marshal(replay) != response.String || replay.ID == "" ||
			replay.ProjectID != mission.ProjectID || replay.MissionID != mission.MissionID || replay.Name != name || replay.Objective != objective {
			return Workstream{}, errors.New("stored workstream creation response is invalid")
		}
		return replay, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Workstream{}, err
	}
	nameKey := strings.ToLower(name)
	var exists bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM workstreams WHERE mission_id=? AND name_key=?)`,
		mission.MissionID, nameKey).Scan(&exists); err != nil {
		return Workstream{}, err
	}
	if exists {
		return Workstream{}, errors.New("a workstream with that name already exists in the granted mission")
	}
	result := Workstream{ID: core.NewID(), ProjectID: mission.ProjectID, MissionID: mission.MissionID,
		Name: name, Objective: objective, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if _, err := tx.Exec(`INSERT INTO workstreams(id,mission_id,name,name_key,objective,created_at) VALUES(?,?,?,?,?,?)`,
		result.ID, result.MissionID, name, nameKey, objective, result.CreatedAt); err != nil {
		return Workstream{}, err
	}
	if err := insertMissionEvent(tx, result.MissionID, "WORKSTREAM_CREATED", map[string]any{
		"project_id": result.ProjectID, "workstream_id": result.ID, "name": name, "grant_version": grant.Version, "request_id": requestID,
	}); err != nil {
		return Workstream{}, err
	}
	if _, err := tx.Exec(`INSERT INTO idempotency(scope,request_id,payload_hash,response,created_at) VALUES(?,?,?,?,?)`,
		scope, requestID, payloadHash, Marshal(result), result.CreatedAt); err != nil {
		return Workstream{}, err
	}
	if err := tx.Commit(); err != nil {
		return Workstream{}, err
	}
	return result, nil
}

// CoordinatorWorkstreams reports ten recent workstreams for the current mission.
// State counts are derived from member tasks in the same read transaction.
func (s *Store) CoordinatorWorkstreams(grant CoordinatorGrant) (WorkstreamListing, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return WorkstreamListing{}, err
	}
	defer tx.Rollback()
	mission, err := requireCoordinatorGrantBinding(tx, grant)
	if err != nil {
		return WorkstreamListing{}, err
	}
	return readMissionWorkstreams(ctx, tx, mission.ProjectID, mission.MissionID)
}

func readMissionWorkstreams(ctx context.Context, tx *sql.Tx, project, missionID string) (WorkstreamListing, error) {
	rows, err := tx.QueryContext(ctx, `WITH recent AS (
		SELECT id,mission_id,name,objective,created_at FROM workstreams WHERE mission_id=?1
		ORDER BY rtrim(created_at,'Z') DESC,id DESC LIMIT ?2
	)
	SELECT CASE WHEN length(CAST(w.id AS BLOB))<=256 THEN w.id END,
		CASE WHEN length(CAST(w.name AS BLOB))<=128 THEN w.name END,
		CASE WHEN length(CAST(w.objective AS BLOB))<=4000 THEN w.objective END,
		CASE WHEN length(CAST(w.created_at AS BLOB))<=64 THEN w.created_at END,
		COALESCE(h.held,0),COALESCE(h.version,0),
		(SELECT json_group_object(task_state,entry_count) FROM (
			SELECT CASE WHEN t.state IN ('PENDING','READY','ASSIGNED','RUNNING','VERIFYING','ACCEPTED','BLOCKED')
				THEN t.state ELSE 'UNKNOWN' END AS task_state,count(*) AS entry_count
			FROM task_workstreams tw JOIN tasks t ON t.id=tw.task_id AND t.mission_id=tw.mission_id
			WHERE tw.workstream_id=w.id AND tw.mission_id=w.mission_id GROUP BY task_state
		))
	FROM recent w LEFT JOIN workstream_holds h ON h.workstream_id=w.id
	ORDER BY rtrim(w.created_at,'Z') DESC,w.id DESC`, missionID, coordinatorWorkstreamLimit+1)
	if err != nil {
		return WorkstreamListing{}, err
	}
	defer rows.Close()
	result := WorkstreamListing{Items: make([]WorkstreamSummary, 0, coordinatorWorkstreamLimit)}
	for rows.Next() {
		if len(result.Items) == coordinatorWorkstreamLimit {
			result.Truncated = true
			break
		}
		var item WorkstreamSummary
		var counts string
		if err := rows.Scan(&item.ID, &item.Name, &item.Objective, &item.CreatedAt, &item.Held, &item.HoldVersion, &counts); err != nil {
			return WorkstreamListing{}, err
		}
		item.ProjectID, item.MissionID = project, missionID
		if err := json.Unmarshal([]byte(counts), &item.TaskCounts); err != nil {
			return WorkstreamListing{}, errors.New("workstream task state counts are invalid")
		}
		for _, count := range item.TaskCounts {
			item.TotalTasks += count
		}
		result.Items = append(result.Items, item)
	}
	if err := rows.Err(); err != nil {
		return WorkstreamListing{}, err
	}
	return result, nil
}
