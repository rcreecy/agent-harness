package store

import "database/sql"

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
