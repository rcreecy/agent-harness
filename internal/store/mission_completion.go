package store

import (
	"context"
	"database/sql"
	"errors"
	"math"

	"agent-harness/internal/core"
)

var errUnattributedMissionDirective = errors.New("unresolved native directive scope could not be verified")
var errBlockingTaskFindings = errors.New("task or project has an unresolved P0 or P1 finding")

const missionBlockingFindings = `f.project_id=?1 AND f.impact IN ('P0','P1') AND f.status<>'DISPOSED'
	AND (f.task_id IS NULL OR f.task_id='' OR EXISTS (
		SELECT 1 FROM tasks t JOIN missions m ON m.id=t.mission_id
		WHERE t.id=f.task_id AND m.project_id=f.project_id AND m.id=?2
	))`

const confirmedCaptureSupersession = `EXISTS(
	SELECT 1 FROM capture_repair_closeouts c JOIN tasks repair ON repair.id=c.task_id AND repair.mission_id=t.mission_id
	JOIN events disposition ON disposition.task_id=t.id AND disposition.generation=t.generation
		AND disposition.kind='TASK_SUPERSEDED' AND disposition.payload=c.response
	JOIN assignments prior ON prior.id=disposition.assignment_id AND prior.task_id=t.id
		AND prior.generation=t.generation AND prior.state='RELEASED'
	WHERE (c.source_task_id=t.id OR c.review_task_id=t.id) AND repair.state='ACCEPTED'
)`

func requireTaskFindingsResolved(tx *sql.Tx, taskID string) error {
	var blocked bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM tasks t JOIN missions m ON m.id=t.mission_id
		JOIN findings f ON f.project_id=m.project_id WHERE t.id=?
		AND (f.task_id=t.id OR f.task_id IS NULL OR f.task_id='')
		AND f.impact IN ('P0','P1') AND f.status<>'DISPOSED')`, taskID).Scan(&blocked); err != nil {
		return err
	}
	if blocked {
		return errBlockingTaskFindings
	}
	return nil
}

// missionCompletionBlockers evaluates terminal gates in the caller's write
// transaction. RECONCILED_UNKNOWN records an operator disposition while
// preserving uncertainty about delivery. It no longer represents an open effect.
func missionCompletionBlockers(tx *sql.Tx, projectID, missionID string) (map[string]int, error) {
	directives, err := countUnresolvedDirectives(tx, projectID, missionID, "")
	if err != nil {
		return nil, err
	}
	var findings int
	err = tx.QueryRow(`SELECT count(*) FROM findings f WHERE `+missionBlockingFindings, projectID, missionID).Scan(&findings)
	if err != nil {
		return nil, err
	}
	var provisions int
	if err := tx.QueryRow(`SELECT count(*) FROM native_worker_provisions
		WHERE project_id=? AND mission_id=? AND state IN ('PENDING','UNKNOWN')`, projectID, missionID).Scan(&provisions); err != nil {
		return nil, err
	}
	blockers := map[string]int{"unresolved_directives": directives, "blocking_findings": findings, "unresolved_worker_provisions": provisions}
	var unconfirmedSupersession int
	if err := tx.QueryRow(`SELECT count(*) FROM tasks t JOIN missions m ON m.id=t.mission_id
		WHERE m.project_id=? AND m.id=? AND t.state='SUPERSEDED' AND NOT `+confirmedCaptureSupersession, projectID, missionID).
		Scan(&unconfirmedSupersession); err != nil {
		return nil, err
	}
	if unconfirmedSupersession != 0 {
		blockers["unconfirmed_supersessions"] = unconfirmedSupersession
	}
	goal, err := unresolvedNativeGoalEffect(tx, projectID, missionID, "")
	if err != nil {
		return nil, err
	}
	if goal {
		blockers["unresolved_native_goal_effect"] = 1
	}
	interrupts, err := countUnresolvedNativeInterrupts(tx, projectID, missionID)
	if err != nil {
		return nil, err
	}
	if interrupts != 0 {
		blockers["unresolved_native_interrupts"] = interrupts
	}
	retirements, err := countUnresolvedWriterRetirements(tx, projectID, missionID)
	if err != nil {
		return nil, err
	}
	if retirements != 0 {
		blockers["unresolved_writer_retirements"] = retirements
	}
	var freshWriters int
	if err := tx.QueryRow(`SELECT count(*) FROM workspace_native_writers ww
		JOIN native_worker_provisions p ON p.id=ww.reservation_id
		JOIN tasks t ON t.id=ww.task_id AND t.mission_id=p.mission_id
		JOIN assignments a ON a.id=ww.assignment_id AND a.task_id=t.id AND a.session_id=p.native_session_id AND a.generation=t.generation
		JOIN fresh_writer_contexts f ON f.reservation_id=p.id AND f.generation=a.generation
		WHERE p.project_id=? AND p.mission_id=? AND p.state='OBSERVED' AND p.role='implementation'
		AND t.state IN ('ACCEPTED','SUPERSEDED')
		AND NOT EXISTS(SELECT 1 FROM writable_worker_retirements r JOIN sessions s ON s.id=p.native_session_id
			WHERE r.reservation_id=p.id AND r.finished_at IS NOT NULL AND s.status='RETIRED' AND s.project_id=p.project_id)`,
		projectID, missionID).Scan(&freshWriters); err != nil {
		return nil, err
	}
	if freshWriters != 0 {
		blockers["unarchived_fresh_writers"] = freshWriters
	}
	var snapshotReviewers int
	if err := tx.QueryRow(`SELECT count(*) FROM workspace_native_reviewers r JOIN native_worker_provisions p ON p.id=r.reservation_id
		WHERE p.project_id=? AND p.mission_id=? AND p.state<>'FAILED_DEFINITE' AND r.archived=0`, projectID, missionID).Scan(&snapshotReviewers); err != nil {
		return nil, err
	}
	if snapshotReviewers != 0 {
		blockers["unarchived_snapshot_reviewers"] = snapshotReviewers
	}
	var integrations int
	if err := tx.QueryRow(`SELECT count(*) FROM integration_candidates WHERE project_id=? AND mission_id=? AND state IN ('PENDING','PROMOTING')`,
		projectID, missionID).Scan(&integrations); err != nil {
		return nil, err
	}
	if integrations != 0 {
		blockers["unresolved_integration_effects"] = integrations
	}
	rows, err := tx.Query(`SELECT COALESCE(c.workspace_id,''),COALESCE(json_extract(r.response,'$.review_integration_target'),'') FROM tasks t JOIN missions m ON m.id=t.mission_id
		JOIN committed_artifact_policies p ON p.task_id=t.id
		LEFT JOIN workspace_artifact_captures c ON c.task_id=t.id AND c.generation=t.generation
		LEFT JOIN capture_repair_closeouts r ON r.task_id=t.id
		WHERE m.project_id=? AND m.id=? AND t.state='ACCEPTED' AND p.open_ended_scope IS NOT NULL
		AND (json_array_length(p.open_ended_scope,'$.integration_checks')>0 OR COALESCE(json_extract(r.response,'$.review_integration_target'),'')<>'')`, projectID, missionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type deferredWorkspace struct{ id, target string }
	var workspaces []deferredWorkspace
	for rows.Next() {
		var workspace deferredWorkspace
		if err := rows.Scan(&workspace.id, &workspace.target); err != nil {
			return nil, err
		}
		workspaces = append(workspaces, workspace)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	var deferredChecks int
	for _, workspace := range workspaces {
		capture, found, err := readWorkspaceArtifactCapture(tx, Workspace{ID: workspace.id, ProjectID: projectID})
		if err != nil {
			return nil, err
		}
		if !found || capture.State != "PRESERVED" {
			deferredChecks++
			continue
		}
		accepted, err := acceptedRequiredOpenEndedIntegration(tx, projectID, missionID, capture, workspace.target)
		if err != nil {
			return nil, err
		}
		if !accepted {
			deferredChecks++
		}
	}
	if deferredChecks != 0 {
		blockers["unverified_integrated_checks"] = deferredChecks
	}
	return blockers, nil
}

func hasMissionCompletionBlockers(blockers map[string]int) bool {
	for _, count := range blockers {
		if count > 0 {
			return true
		}
	}
	return false
}

// CoordinatorCompleteMission is the closeout route for a coordinator that has
// current dispatch delegation. It cannot select or submit a directive.
func (s *Store) CoordinatorCompleteMission(grant CoordinatorGrant, expectedVersion int) (map[string]any, error) {
	if expectedVersion < 1 || grant.CodexExecutable == "" || grant.WorkspaceCleanupOnly() || grant.WriterArchiveRecoveryOnly() {
		return nil, errors.New("mission completion requires dispatch delegation and the expected mission version")
	}
	var result map[string]any
	err := s.WithDispatchLock(func() error {
		var err error
		result, err = s.completeMissionLocked(grant, expectedVersion)
		return err
	})
	return result, err
}

func (s *Store) completeMissionLocked(grant CoordinatorGrant, expectedVersion int) (map[string]any, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	mission, err := requireCoordinatorGrantBinding(tx, grant)
	if err != nil {
		return nil, err
	}
	result := map[string]any{"project_id": grant.ProjectID, "mission_id": grant.MissionID,
		"mission_state": mission.status, "mission_version": mission.version, "completion_state": "COMPLETED"}
	if mission.status == core.MissionCompleted {
		return result, nil
	}
	if mission.version != expectedVersion {
		return nil, core.ErrStaleVersion
	}
	if err := ensureDispatchEnabled(tx); err != nil {
		return nil, err
	}
	tasks, _, err := snapshotTaskStates(context.Background(), tx, grant.ProjectID, grant.MissionID)
	if err != nil {
		return nil, err
	}
	state, blockers := missionCompletionReadback(tx, grant.ProjectID, grant.MissionID, mission.status, tasks)
	if state != "READY" {
		result["completion_state"] = state
		if len(blockers) > 0 {
			result["completion_blockers"] = blockers
		}
		return result, nil
	}
	if err := recordMissionCompletion(tx, grant.MissionID, mission.status, mission.version, tasks[core.Superseded] > 0, result); err != nil {
		return nil, err
	}
	return result, tx.Commit()
}

func recordMissionCompletion(tx *sql.Tx, missionID, state string, version int, superseded bool, result map[string]any) error {
	if version == math.MaxInt {
		return errors.New("mission version is exhausted")
	}
	updated, err := tx.Exec(`UPDATE missions SET status='COMPLETED',version=version+1 WHERE id=? AND status=? AND version=?`, missionID, state, version)
	if err != nil {
		return err
	}
	if count, err := updated.RowsAffected(); err != nil || count != 1 {
		return core.ErrStaleVersion
	}
	result["action"], result["reason"] = "COMPLETE", "all mission tasks are accepted"
	if superseded {
		result["reason"] = "all mission tasks are accepted or superseded by an accepted repair"
	}
	result["mission_state"], result["mission_version"] = core.MissionCompleted, version+1
	return insertMissionEvent(tx, missionID, "MISSION_COMPLETED", result)
}

func countUnresolvedDirectives(tx *sql.Tx, projectID, missionID, taskID string) (int, error) {
	var count int
	var unattributed bool
	err := tx.QueryRow(nativeDirectiveBindings+`
		SELECT count(CASE WHEN mission_id IS NOT NULL AND (?1='' OR project_id=?1) AND (?2='' OR mission_id=?2)
			AND (?3='' OR task_id=?3) THEN 1 END), COALESCE(max(mission_id IS NULL),0)
		FROM directive_bindings WHERE state IN ('PENDING','SUBMITTED_UNKNOWN','UNKNOWN','DELIVERED_UNKNOWN')`,
		projectID, missionID, taskID).
		Scan(&count, &unattributed)
	if err != nil {
		return 0, err
	}
	if unattributed {
		return 0, errUnattributedMissionDirective
	}
	return count, nil
}
