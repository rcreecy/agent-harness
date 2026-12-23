package store

import (
	"database/sql"
	"errors"

	"agent-harness/internal/core"
)

func prerequisiteState(tx *sql.Tx, task core.Task) (string, error) {
	state := core.Ready
	seen := make(map[string]bool, len(task.Dependencies))
	for _, id := range task.Dependencies {
		if err := validateBoundedIdentifier("prerequisite", id); err != nil {
			return "", err
		}
		if id == task.ID || seen[id] {
			return "", errors.New("prerequisite is self-referential or duplicated")
		}
		seen[id] = true
		var prerequisiteState string
		err := tx.QueryRow(`SELECT state FROM tasks WHERE id=? AND mission_id=?`, id, task.MissionID).Scan(&prerequisiteState)
		if errors.Is(err, sql.ErrNoRows) {
			return "", errors.New("prerequisite must already be admitted in the same mission")
		}
		if err != nil {
			return "", err
		}
		if prerequisiteState == core.Superseded {
			return "", errors.New("use the accepted replacement for a superseded prerequisite")
		}
		if prerequisiteState != core.Accepted {
			state = core.Pending
		}
	}
	return state, nil
}

func releaseReadyDependents(tx *sql.Tx, prerequisite, now string) error {
	rows, err := tx.Query(`
		UPDATE tasks AS t SET state='READY',version=version+1
		WHERE t.state='PENDING'
		  AND t.id IN (SELECT task_id FROM task_dependencies WHERE prerequisite_id=?)
		  AND NOT EXISTS (
		    SELECT 1 FROM task_dependencies d
		    JOIN tasks p ON p.id=d.prerequisite_id
		    WHERE d.task_id=t.id AND p.state<>'ACCEPTED'
		  )
		RETURNING id,version`, prerequisite)
	if err != nil {
		return err
	}
	type releasedTask struct {
		id      string
		version int
	}
	var promoted []releasedTask
	for rows.Next() {
		var task releasedTask
		if err := rows.Scan(&task.id, &task.version); err != nil {
			rows.Close()
			return err
		}
		promoted = append(promoted, task)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, task := range promoted {
		if err := carryUnassignedWorkspaceTaskVersion(tx, task.id, task.version-1); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO events(id,kind,task_id,generation,payload,created_at) VALUES(?,'TASK_PREREQUISITES_SATISFIED',?,0,?,?)`,
			core.NewID(), task.id, `{"state":"READY"}`, now); err != nil {
			return err
		}
	}
	return nil
}

type taskPrerequisite struct {
	TaskID string `json:"task_id"`
	State  string `json:"state"`
}

func taskPrerequisites(db interface {
	Query(string, ...any) (*sql.Rows, error)
}, taskID string) ([]taskPrerequisite, error) {
	rows, err := db.Query(`
		SELECT p.id,p.state FROM task_dependencies d JOIN tasks p ON p.id=d.prerequisite_id
		WHERE d.task_id=? ORDER BY p.id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var prerequisites []taskPrerequisite
	for rows.Next() {
		var p taskPrerequisite
		if err := rows.Scan(&p.TaskID, &p.State); err != nil {
			return nil, err
		}
		prerequisites = append(prerequisites, p)
	}
	return prerequisites, rows.Err()
}
