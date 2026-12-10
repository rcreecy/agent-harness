package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"agent-harness/internal/core"
)

// MissionRuntimePools snapshots candidates for a bounded runtime inspection.
// The caller closes this read phase before making an App Server request.
func (s *Store) MissionRuntimePools(grant CoordinatorGrant, requestID string) ([][]string, error) {
	if err := validateCoordinatorIdentifier("request", requestID); err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := requireCoordinatorDispatch(tx, grant, ""); err != nil {
		return nil, err
	}
	var already, active bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM idempotency WHERE scope=? AND request_id=?),
		EXISTS(SELECT 1 FROM missions WHERE id=? AND status IN ('ACTIVE','BLOCKED'))`,
		"mission_continue/"+grant.MissionID, requestID, grant.MissionID).Scan(&already, &active); err != nil {
		return nil, err
	}
	if already || !active {
		return nil, nil
	}
	used, limit, err := assignmentCapacity(tx, grant.ProjectID)
	if err != nil || used >= limit {
		return nil, err
	}
	tasks, err := readyMissionRuntimeRoutes(tx, grant)
	if err != nil {
		return nil, err
	}
	var pools [][]string
	for _, task := range tasks {
		pool, err := unassignedBoundNativeWorkers(tx, grant, task.RequiredRole, task.ID)
		if err != nil {
			return nil, err
		}
		pools = append(pools, pool)
	}
	return pools, nil
}

const NativeRouteTaskLimit = 6
const NativeRouteWorkerLimit = 4

type runtimeRouteGrouping int

const (
	noRouteGrouping runtimeRouteGrouping = iota
	groupSharedRoutes
	groupWithManagedWriters
)

func readyMissionRuntimeRoutes(tx *sql.Tx, grant CoordinatorGrant) ([]core.Task, error) {
	// Shared routes consume one candidate each. Managed writers, pinned
	// reviewers and repair exclusions can offer different workers per task.
	grouping := groupSharedRoutes
	if grant.WorkspaceWriters {
		grouping = groupWithManagedWriters
	}
	return readyDispatchTasks(tx, grant.ProjectID, grant.MissionID, "", grant.SessionID,
		NativeRouteTaskLimit, grant.Version, grouping, true)
}

func probeMissionRoutes(tx *sql.Tx, grant CoordinatorGrant, probe func([]string) (string, string, error), result map[string]any) ([]core.Task, string, error) {
	candidates, err := readyMissionRuntimeRoutes(tx, grant)
	if err != nil {
		return nil, "", err
	}
	var waits []map[string]string
	for _, task := range candidates {
		pool, err := unassignedBoundNativeWorkers(tx, grant, task.RequiredRole, task.ID)
		if err != nil {
			return nil, "", err
		}
		target, reason, err := probe(pool)
		if err != nil {
			return nil, "", err
		}
		if target != "" {
			if !slices.Contains(pool, target) {
				return nil, "", errors.New("worker observation selected a session outside the eligible route")
			}
			return []core.Task{task}, target, nil
		}
		waits = append(waits, map[string]string{"task_id": task.ID, "role": task.RequiredRole, "reason": reason})
		result["runtime_waits"] = waits
	}
	return nil, "", nil
}
