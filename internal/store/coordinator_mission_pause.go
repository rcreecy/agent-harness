package store

import (
	"errors"
	"math"

	"agent-harness/internal/core"
)

var errMissionPaused = errors.New("mission dispatch is paused")

// CheckMissionDispatchEpoch fences a persisted decision across pause or resume.
// The native sender also checks under the dispatch lock before claiming.
func (s *Store) CheckMissionDispatchEpoch(projectID, missionID string, expectedEpoch int) error {
	var status string
	var epoch int
	err := s.db.QueryRow(`SELECT status,dispatch_epoch FROM missions WHERE id=? AND project_id=?`, missionID, projectID).Scan(&status, &epoch)
	if err != nil {
		return err
	}
	if status == core.MissionPaused {
		return errMissionPaused
	}
	if epoch != expectedEpoch || (status != core.MissionActive && status != core.MissionBlocked) {
		return core.ErrStaleVersion
	}
	return nil
}

// CoordinatorSetMissionPaused fences new assignments for one mission under
// the current native dispatch grant. Existing assignments keep ownership.
func (s *Store) CoordinatorSetMissionPaused(grant CoordinatorGrant, expectedVersion int, paused bool) (map[string]any, error) {
	if expectedVersion < 1 || expectedVersion == math.MaxInt {
		return nil, errors.New("invalid expected mission version")
	}
	var result map[string]any
	err := s.WithDispatchLock(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		mission, err := requireCoordinatorGrantBinding(tx, grant)
		if err != nil {
			return err
		}
		if grant.CodexExecutable == "" || !mission.isOpen(false) {
			return errors.New("mission pause and resume require a native dispatch grant for an initialized open mission")
		}
		if mission.version != expectedVersion {
			return core.ErrStaleVersion
		}
		next := mission.status
		if paused {
			next = core.MissionPaused
		} else if mission.status == core.MissionPaused {
			next = core.MissionActive
		}
		result = map[string]any{"project_id": grant.ProjectID, "mission_id": grant.MissionID, "state": next, "version": mission.version}
		if next == mission.status {
			return nil
		}
		updated, err := tx.Exec(`UPDATE missions SET status=?,version=version+1,dispatch_epoch=dispatch_epoch+1 WHERE id=? AND project_id=? AND status=? AND version=?`,
			next, grant.MissionID, grant.ProjectID, mission.status, expectedVersion)
		if err != nil {
			return err
		}
		if count, err := updated.RowsAffected(); err != nil || count != 1 {
			return core.ErrStaleVersion
		}
		result["version"] = mission.version + 1
		kind := "MISSION_RESUMED"
		if paused {
			kind = "MISSION_PAUSED"
		}
		if err := insertMissionEvent(tx, grant.MissionID, kind, result); err != nil {
			return err
		}
		return tx.Commit()
	})
	return result, err
}
