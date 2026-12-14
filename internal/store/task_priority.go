package store

import (
	"database/sql"
	"errors"
	"math"
	"time"

	"agent-harness/internal/core"
)

func (s *Store) SetTaskPriority(projectID, taskID string, expectedVersion, priority int) (map[string]any, error) {
	return s.setTaskPriority(projectID, taskID, expectedVersion, priority, nil)
}

func (s *Store) setTaskPriority(projectID, taskID string, expectedVersion, priority int, grant *CoordinatorGrant) (map[string]any, error) {
	var result map[string]any
	err := s.WithDispatchLock(func() error {
		var err error
		result, err = s.setTaskPriorityWithLockHeld(projectID, taskID, expectedVersion, priority, grant)
		return err
	})
	return result, err
}

func (s *Store) setTaskPriorityWithLockHeld(projectID, taskID string, expectedVersion, priority int, grant *CoordinatorGrant) (map[string]any, error) {
	if err := validateBoundedIdentifier("project", projectID); err != nil {
		return nil, err
	}
	if err := validateBoundedIdentifier("task", taskID); err != nil {
		return nil, err
	}
	if expectedVersion < 1 || expectedVersion == math.MaxInt {
		return nil, errors.New("invalid expected task version")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	missionID, err := taskControlMission(tx, grant)
	if err != nil {
		return nil, err
	}
	var state string
	var version, generation, previous int
	err = tx.QueryRow(`SELECT t.state,t.version,t.generation,t.priority FROM tasks t JOIN missions m ON m.id=t.mission_id
		WHERE t.id=?1 AND m.project_id=?2 AND (?3='' OR m.id=?3)`, taskID, projectID, missionID).
		Scan(&state, &version, &generation, &previous)
	if errors.Is(err, sql.ErrNoRows) {
		if grant != nil {
			return nil, errors.New("task is not in the granted mission")
		}
		return nil, errors.New("task is not in project")
	}
	if err != nil {
		return nil, err
	}
	if expectedVersion != version {
		return nil, core.ErrStaleVersion
	}
	if state != core.Ready && state != core.Pending {
		return nil, errors.New("only pending and ready tasks can be prioritized")
	}
	result := map[string]any{"task_id": taskID, "project_id": projectID, "version": version, "priority": priority, "state": state}
	addTaskControlGrant(result, grant)
	if previous == priority {
		return result, nil
	}
	update, err := tx.Exec(`UPDATE tasks SET priority=?,version=version+1 WHERE id=? AND version=?`, priority, taskID, version)
	if err != nil {
		return nil, err
	}
	if changed, err := update.RowsAffected(); err != nil || changed != 1 {
		return nil, core.ErrStaleVersion
	}
	if err := carryUnassignedWorkspaceTaskVersion(tx, taskID, version); err != nil {
		return nil, err
	}
	result["version"] = version + 1
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.Exec(`INSERT INTO events(id,kind,task_id,generation,payload,created_at)
		VALUES(?,'TASK_PRIORITY_CHANGED',?,?,?,?)`, core.NewID(), taskID, generation, Marshal(result), now); err != nil {
		return nil, err
	}
	return result, tx.Commit()
}
