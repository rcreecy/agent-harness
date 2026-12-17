package store

import (
	"database/sql"
	"errors"

	"agent-harness/internal/core"
)

// CoordinatorMissionAvailability describes the capabilities of a current grant
// separately from the ability to read its binding after mission completion.
type CoordinatorMissionAvailability struct {
	State                 string
	Objective             string
	Version               int
	PolicyVersion         int
	InitializationPending bool
	MutationsAvailable    bool
}

func (s *Store) CoordinatorMissionAvailability(grant CoordinatorGrant) (CoordinatorMissionAvailability, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return CoordinatorMissionAvailability{}, err
	}
	defer tx.Rollback()
	mission, err := requireCoordinatorGrantBinding(tx, grant)
	if err != nil {
		return CoordinatorMissionAvailability{}, err
	}
	return CoordinatorMissionAvailability{
		State:                 mission.status,
		Objective:             mission.Objective,
		Version:               mission.version,
		PolicyVersion:         mission.PolicyVersion,
		InitializationPending: grant.InitializeMission && mission.status == missionPendingInitialization,
		MutationsAvailable:    !grant.WriterArchiveRecoveryOnly() && !grant.WorkspaceCleanupOnly() && mission.isOpen(false),
	}, nil
}

// RequireCompletedCoordinatorTransfer checks the previous grant and enrollment before
// retaining its workspace, including replay after an interrupted manifest update.
func (s *Store) RequireCompletedCoordinatorTransfer(projectID, previous, replacement string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	grant, err := readCoordinatorGrant(tx, projectID)
	if err != nil {
		return err
	}
	if grant.Version < 1 || grant.SessionID != previous || previous == replacement {
		return errors.New("stable transfer requires the previous coordinator grant")
	}
	var completed bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM missions WHERE project_id=? AND id=? AND status=?)`,
		projectID, grant.MissionID, core.MissionCompleted).Scan(&completed); err != nil {
		return err
	}
	if !completed {
		return errors.New("native stable transfer requires a completed prior mission")
	}
	if grant.Active {
		return requireEnrolledRole(tx, projectID, previous, core.RoleCoordinator)
	}
	// The previous grant was revoked before the manifest could be updated.
	var retired bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sessions WHERE project_id=? AND id=? AND role=? AND status=?)`,
		projectID, previous, core.RoleCoordinator, core.SessionRetired).Scan(&retired); err != nil {
		return err
	}
	if !retired {
		return errors.New("revoked stable transfer requires a retired previous coordinator")
	}
	return requireEnrolledRole(tx, projectID, replacement, core.RoleCoordinator)
}

func (s *Store) CoordinatorSetTaskPriority(grant CoordinatorGrant, taskID string, expectedVersion, priority int) (map[string]any, error) {
	return s.setTaskPriority(grant.ProjectID, taskID, expectedVersion, priority, &grant)
}

func (s *Store) CoordinatorBlockTask(grant CoordinatorGrant, taskID string, expectedVersion int, cause, detail, condition string) (map[string]any, error) {
	return s.blockTask(grant.ProjectID, taskID, expectedVersion, cause, detail, condition, &grant)
}

func (s *Store) CoordinatorUnblockTask(grant CoordinatorGrant, taskID string, expectedVersion int, resolution string) (map[string]any, error) {
	return s.unblockTask(grant.ProjectID, taskID, expectedVersion, resolution, &grant)
}

// taskControlMission validates the delegated grant in the caller's mutation
// transaction. A nil grant selects the existing operator-only project scope.
func taskControlMission(tx *sql.Tx, grant *CoordinatorGrant) (string, error) {
	if grant == nil {
		return "", nil
	}
	mission, err := requireCoordinatorGrant(tx, *grant)
	return mission.MissionID, err
}

func addTaskControlGrant(result map[string]any, grant *CoordinatorGrant) {
	if grant != nil {
		result["actor"] = "coordinator"
		result["grant_version"] = grant.Version
		result["mission_id"] = grant.MissionID
	}
}
