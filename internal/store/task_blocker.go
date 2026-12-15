package store

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"agent-harness/internal/core"
)

const taskBlockerCauseBytes = 64
const taskBlockerConditionBytes = 512

// TaskBlocker is an operator-recorded hold on an unassigned task. The blocker
// version is the task version at which the hold took effect.
type TaskBlocker struct {
	TaskID           string `json:"task_id"`
	BlockedVersion   int    `json:"blocked_version"`
	PreviousState    string `json:"previous_state"`
	Cause            string `json:"cause"`
	Detail           string `json:"detail"`
	UnblockCondition string `json:"unblock_condition"`
	OpenedAt         string `json:"opened_at"`
	ResolvedAt       string `json:"resolved_at,omitempty"`
	Resolution       string `json:"resolution,omitempty"`
}

type blockerTaskState struct {
	missionID  string
	state      string
	version    int
	generation int
}

// BlockTask applies a local hold to READY or PENDING work. It does not attempt
// to stop a runtime, interrupt a turn, or transfer assignment ownership.
func (s *Store) BlockTask(projectID, taskID string, expectedVersion int, cause, detail, condition string) (map[string]any, error) {
	return s.blockTask(projectID, taskID, expectedVersion, cause, detail, condition, nil)
}

func (s *Store) blockTask(projectID, taskID string, expectedVersion int, cause, detail, condition string, grant *CoordinatorGrant) (map[string]any, error) {
	var result map[string]any
	err := s.WithDispatchLock(func() error {
		var err error
		result, err = s.blockTaskWithLockHeld(projectID, taskID, expectedVersion, cause, detail, condition, grant)
		return err
	})
	return result, err
}

func (s *Store) blockTaskWithLockHeld(projectID, taskID string, expectedVersion int, cause, detail, condition string, grant *CoordinatorGrant) (map[string]any, error) {
	for _, field := range []struct {
		name  string
		value string
		limit int
	}{{"cause", cause, taskBlockerCauseBytes}, {"detail", detail, 512}, {"unblock condition", condition, taskBlockerConditionBytes}} {
		if err := validateBlockerText(field.name, field.value, field.limit); err != nil {
			return nil, err
		}
	}
	if err := validateTaskBlockerTarget(projectID, taskID, expectedVersion); err != nil {
		return nil, err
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
	task, err := readUnassignedBlockerTask(tx, projectID, missionID, taskID, expectedVersion)
	if err != nil {
		return nil, err
	}
	if task.state != core.Ready && task.state != core.Pending {
		return nil, errors.New("only an unassigned ready or pending task can be blocked")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	blocker := TaskBlocker{TaskID: taskID, BlockedVersion: task.version + 1, PreviousState: task.state,
		Cause: cause, Detail: detail, UnblockCondition: condition, OpenedAt: now}
	if _, err := tx.Exec(`INSERT INTO task_blockers(task_id,blocked_version,previous_state,cause,detail,unblock_condition,opened_at)
		VALUES(?,?,?,?,?,?,?)`, taskID, blocker.BlockedVersion, blocker.PreviousState, cause, detail, condition, now); err != nil {
		return nil, err
	}
	result, err := recordTaskBlockerTransition(tx, projectID, taskID, task, core.Blocked, blocker, "TASK_BLOCKED", now, grant)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

// UnblockTask resolves the operator hold and derives readiness from the
// prerequisite records in this transaction.
func (s *Store) UnblockTask(projectID, taskID string, expectedVersion int, resolution string) (map[string]any, error) {
	return s.unblockTask(projectID, taskID, expectedVersion, resolution, nil)
}

func (s *Store) unblockTask(projectID, taskID string, expectedVersion int, resolution string, grant *CoordinatorGrant) (map[string]any, error) {
	if err := validateBlockerText("resolution", resolution, 512); err != nil {
		return nil, err
	}
	if err := validateTaskBlockerTarget(projectID, taskID, expectedVersion); err != nil {
		return nil, err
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
	task, err := readUnassignedBlockerTask(tx, projectID, missionID, taskID, expectedVersion)
	if err != nil {
		return nil, err
	}
	if err := requireNativeRepairClearance(tx, taskID); err != nil {
		return nil, err
	}
	blocker, err := readTaskBlocker(tx, taskID)
	if err != nil {
		return nil, err
	}
	if blocker == nil {
		return nil, errors.New("task has no current operator blocker")
	}
	state, err := blockerPrerequisiteState(tx, taskID, task.missionID)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	change, err := tx.Exec(`UPDATE task_blockers SET resolved_at=?,resolution=?
		WHERE task_id=? AND blocked_version=? AND resolved_at IS NULL`, now, resolution, taskID, blocker.BlockedVersion)
	if err != nil {
		return nil, err
	}
	if rows, err := change.RowsAffected(); err != nil || rows != 1 {
		return nil, errors.New("task blocker changed before it could be resolved")
	}
	blocker.ResolvedAt, blocker.Resolution = now, resolution
	result, err := recordTaskBlockerTransition(tx, projectID, taskID, task, state, *blocker, "TASK_UNBLOCKED", now, grant)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

const currentTaskBlocker = `b.task_id=t.id AND t.version=b.blocked_version AND b.resolved_at IS NULL AND t.state='BLOCKED'`

func readTaskBlocker(db interface {
	QueryRow(string, ...any) *sql.Row
}, taskID string) (*TaskBlocker, error) {
	var blocker TaskBlocker
	err := db.QueryRow(`SELECT b.task_id,b.blocked_version,b.previous_state,b.cause,b.detail,b.unblock_condition,b.opened_at
		FROM task_blockers b JOIN tasks t ON `+currentTaskBlocker+`
		WHERE b.task_id=?`, taskID).
		Scan(&blocker.TaskID, &blocker.BlockedVersion, &blocker.PreviousState, &blocker.Cause, &blocker.Detail, &blocker.UnblockCondition, &blocker.OpenedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &blocker, nil
}

func validateTaskBlockerTarget(projectID, taskID string, expectedVersion int) error {
	if err := validateBoundedIdentifier("project", projectID); err != nil {
		return err
	}
	if err := validateBoundedIdentifier("task", taskID); err != nil {
		return err
	}
	if expectedVersion < 1 {
		return errors.New("expected task version must be positive")
	}
	return nil
}

func readUnassignedBlockerTask(tx *sql.Tx, projectID, missionID, taskID string, expectedVersion int) (blockerTaskState, error) {
	var task blockerTaskState
	var occupied bool
	err := tx.QueryRow(`SELECT t.mission_id,t.state,t.version,t.generation,EXISTS (
			SELECT 1 FROM assignments a WHERE a.task_id=t.id AND a.state IN ('CLAIMED','ACTIVE','HANDOFF')
		)
		FROM tasks t JOIN missions m ON m.id=t.mission_id
		WHERE t.id=?1 AND m.project_id=?2 AND (?3='' OR m.id=?3) AND m.status IN ('ACTIVE','BLOCKED','PAUSED')`, taskID, projectID, missionID).
		Scan(&task.missionID, &task.state, &task.version, &task.generation, &occupied)
	if errors.Is(err, sql.ErrNoRows) {
		if missionID != "" {
			return blockerTaskState{}, errors.New("task is not in the granted mission")
		}
		return blockerTaskState{}, errors.New("task is not in an open mission in the project")
	}
	if err != nil {
		return blockerTaskState{}, err
	}
	if task.version != expectedVersion {
		return blockerTaskState{}, core.ErrStaleVersion
	}
	if task.version == math.MaxInt {
		return blockerTaskState{}, errors.New("task version is exhausted")
	}
	if occupied {
		return blockerTaskState{}, errors.New("task still has a live assignment")
	}
	return task, nil
}

func blockerPrerequisiteState(tx *sql.Tx, taskID, missionID string) (string, error) {
	task := core.Task{ID: taskID, MissionID: missionID}
	rows, err := tx.Query(`SELECT prerequisite_id FROM task_dependencies WHERE task_id=? ORDER BY prerequisite_id LIMIT 33`, taskID)
	if err != nil {
		return "", err
	}
	for rows.Next() {
		var prerequisite string
		if err := rows.Scan(&prerequisite); err != nil {
			rows.Close()
			return "", err
		}
		task.Dependencies = append(task.Dependencies, prerequisite)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return "", err
	}
	if err := rows.Close(); err != nil {
		return "", err
	}
	if len(task.Dependencies) > 32 {
		return "", errors.New("task exceeds the stored prerequisite limit")
	}
	return prerequisiteState(tx, task)
}

func recordTaskBlockerTransition(tx *sql.Tx, projectID, taskID string, task blockerTaskState, next string, blocker TaskBlocker, kind, now string, grant *CoordinatorGrant) (map[string]any, error) {
	updated, err := tx.Exec(`UPDATE tasks SET state=?,version=version+1 WHERE id=? AND version=? AND generation=? AND state=?`,
		next, taskID, task.version, task.generation, task.state)
	if err != nil {
		return nil, err
	}
	if rows, err := updated.RowsAffected(); err != nil || rows != 1 {
		return nil, core.ErrStaleVersion
	}
	if err := carryUnassignedWorkspaceTaskVersion(tx, taskID, task.version); err != nil {
		return nil, err
	}
	result := map[string]any{"project_id": projectID, "mission_id": task.missionID, "task_id": taskID,
		"previous_state": task.state, "state": next, "version": task.version + 1, "generation": task.generation,
		"blocker": blocker, "actor": "operator"}
	addTaskControlGrant(result, grant)
	if _, err := tx.Exec(`INSERT INTO events(id,kind,task_id,generation,payload,created_at) VALUES(?,?,?,?,?,?)`,
		core.NewID(), kind, taskID, task.generation, Marshal(result), now); err != nil {
		return nil, err
	}
	return result, nil
}

func validateBlockerText(name, value string, maxBytes int) error {
	if len(value) > maxBytes || !utf8.ValidString(value) || strings.TrimSpace(value) == "" ||
		strings.IndexFunc(value, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return fmt.Errorf("%s must be nonempty and at most %d UTF-8 bytes without control characters", name, maxBytes)
	}
	return nil
}
