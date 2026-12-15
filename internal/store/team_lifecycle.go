package store

import (
	"database/sql"
	"errors"
	"math"

	"agent-harness/internal/core"
)

const teamRetired = "RETIRED"
const noTeamHold = `NOT EXISTS(SELECT 1 FROM team_stage_tasks st JOIN team_lifecycle l ON l.team_id=st.team_id
	WHERE st.task_id=t.id AND l.state IN ('PAUSED','RETIRED'))`

var errTeamHeld = errors.New("team is held from new harness dispatch")

// SelectedTaskDispatchHold reports a hold only for the unchanged, unclaimed
// task. The continuation caller holds the dispatch lock and has already
// checked the exact decision for a linked effect.
func (s *Store) SelectedTaskDispatchHold(projectID, missionID, taskID string, version int) (string, error) {
	var reason string
	err := s.db.QueryRow(`SELECT CASE WHEN NOT (`+noTeamHold+`) THEN 'TEAM_HOLD'
		WHEN NOT (`+noWorkstreamHold+`) THEN 'WORKSTREAM_HOLD' ELSE '' END
		FROM tasks t JOIN missions m ON m.id=t.mission_id WHERE m.project_id=? AND m.id=? AND t.id=?
		AND t.version=? AND t.state='READY' AND NOT EXISTS(
			SELECT 1 FROM assignments a WHERE a.task_id=t.id AND a.state IN ('CLAIMED','ACTIVE','HANDOFF'))`,
		projectID, missionID, taskID, version).Scan(&reason)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return reason, err
}

type TeamLifecycle struct {
	State   string `json:"state"`
	Version int    `json:"lifecycle_version"`
}

// CoordinatorSetTeamState changes future dispatch eligibility without touching
// task or assignment versions. Retirement requires acceptance or a verified
// repair closeout for every stage and all stage assignments to be settled.
func (s *Store) CoordinatorSetTeamState(grant CoordinatorGrant, id string, expectedVersion int, state string) (TeamInstance, error) {
	if err := validateCoordinatorIdentifier("team", id); err != nil {
		return TeamInstance{}, err
	}
	if expectedVersion < 0 || expectedVersion == math.MaxInt {
		return TeamInstance{}, errors.New("invalid expected team lifecycle version")
	}
	switch state {
	case core.MissionActive, core.MissionPaused, teamRetired:
	default:
		return TeamInstance{}, errors.New("team state must be ACTIVE, PAUSED, or RETIRED")
	}
	var result TeamInstance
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
		if grant.WorkspaceCleanupOnly() || grant.WriterArchiveRecoveryOnly() ||
			(!mission.isOpen(false) && (mission.status != core.MissionCompleted || state != teamRetired)) {
			return errors.New("team lifecycle change requires a planning grant for the mission")
		}
		current, err := readTeamInstance(tx, grant, id)
		if err != nil {
			return err
		}
		if current.Lifecycle.Version != expectedVersion {
			return core.ErrStaleVersion
		}
		if current.Lifecycle.State == state {
			result = current
			return nil
		}
		if current.Lifecycle.State == teamRetired {
			return errors.New("retired teams cannot resume")
		}
		if state == teamRetired {
			var unfinished bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM team_stage_tasks st JOIN tasks t ON t.id=st.task_id
				WHERE st.team_id=? AND NOT (t.state='ACCEPTED' OR (t.state='SUPERSEDED' AND `+confirmedCaptureSupersession+`)))`, id).
				Scan(&unfinished); err != nil {
				return err
			}
			if unfinished {
				return errors.New("team retirement requires accepted stages or verified repair closeout")
			}
			var live bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM team_stage_tasks st JOIN assignments a ON a.task_id=st.task_id
				WHERE st.team_id=? AND a.state IN ('CLAIMED','ACTIVE','HANDOFF'))`, id).Scan(&live); err != nil {
				return err
			}
			if live {
				return errors.New("team retirement requires all assignments to be settled")
			}
		}
		next := TeamLifecycle{State: state, Version: expectedVersion + 1}
		if _, err := tx.Exec(`INSERT INTO team_lifecycle(team_id,state,version) VALUES(?,?,?)
			ON CONFLICT(team_id) DO UPDATE SET state=excluded.state,version=excluded.version`, id, next.State, next.Version); err != nil {
			return err
		}
		if err := insertMissionEvent(tx, grant.MissionID, "TEAM_STATE_CHANGED", map[string]any{
			"team_id": id, "previous": current.Lifecycle, "lifecycle": next, "grant_version": grant.Version,
		}); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		current.Lifecycle = next
		result = current
		return nil
	})
	return result, err
}
