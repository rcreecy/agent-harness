package store

import (
	"database/sql"
	"errors"
	"path/filepath"

	"agent-harness/internal/core"
)

// CoordinatorCaptureSnapshotSource reads only a preserved capture in the active
// granted mission. The actuator separately verifies the Git ref and bytes.
func (s *Store) CoordinatorCaptureSnapshotSource(grant CoordinatorGrant, sourceID string) (Workspace, WorkspaceArtifactCapture, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return Workspace{}, WorkspaceArtifactCapture{}, err
	}
	defer tx.Rollback()
	return captureSnapshotSource(tx, grant, sourceID)
}

func captureSnapshotSource(tx *sql.Tx, grant CoordinatorGrant, sourceID string) (Workspace, WorkspaceArtifactCapture, error) {
	mission, err := requireCoordinatorGrantBinding(tx, grant)
	if err != nil {
		return Workspace{}, WorkspaceArtifactCapture{}, err
	}
	if mission.status != core.MissionActive || grant.SnapshotReviewerProfile == "" || !grant.AllowWorkspaceCapture ||
		grant.WorkspacePrepareRoot == "" || !validWorkspacePreparationGrant(grant) {
		return Workspace{}, WorkspaceArtifactCapture{}, errors.New("capture snapshot requires an active managed workspace and snapshot reviewer grant")
	}
	w, err := readScopedWorkspace(tx, workspaceColumns, grant, sourceID)
	if err != nil || w.Strategy != "GIT_WORKTREE" {
		return Workspace{}, WorkspaceArtifactCapture{}, errors.New("capture snapshot requires an exact managed source workspace in this mission")
	}
	capture, found, err := readWorkspaceArtifactCapture(tx, w)
	if err != nil {
		return Workspace{}, WorkspaceArtifactCapture{}, err
	}
	if !found || capture.State != "PRESERVED" || !reviewRevisionPattern.MatchString(capture.Revision) ||
		capture.Ref != "refs/agent-harness/candidates/"+sourceID {
		return Workspace{}, WorkspaceArtifactCapture{}, errors.New("capture snapshot requires a confirmed preserved artifact and revision")
	}
	var managed bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM workspace_native_writers r
		JOIN native_worker_provisions p ON p.id=r.reservation_id JOIN assignments a ON a.id=r.assignment_id
		JOIN tasks t ON t.id=a.task_id WHERE r.workspace_id=? AND t.mission_id=? AND p.project_id=? AND p.mission_id=t.mission_id
		AND r.task_id=t.id AND a.task_id=? AND a.id=? AND a.generation=? AND a.session_id=p.native_session_id AND p.role='implementation')`,
		w.ID, w.MissionID, w.ProjectID, capture.TaskID, capture.AssignmentID, capture.Generation).Scan(&managed); err != nil {
		return Workspace{}, WorkspaceArtifactCapture{}, err
	}
	if !managed {
		return Workspace{}, WorkspaceArtifactCapture{}, errors.New("preserved capture has no exact managed writer and generation")
	}
	return w, capture, nil
}

// CoordinatorReserveCaptureSnapshot records custody before any directory is
// created. The source capture revision and workstream are derived in SQLite.
func (s *Store) CoordinatorReserveCaptureSnapshot(grant CoordinatorGrant, request, sourceID, reviewTaskID string) (Workspace, error) {
	if err := validateCoordinatorIdentifier("request", request); err != nil {
		return Workspace{}, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Workspace{}, err
	}
	defer tx.Rollback()
	source, capture, err := captureSnapshotSource(tx, grant, sourceID)
	if err != nil {
		return Workspace{}, err
	}
	var previousID, previousSource, previousTask string
	err = tx.QueryRow(`SELECT workspace_id,source_workspace_id,review_task_id FROM coordinator_capture_snapshot_requests
		WHERE project_id=? AND mission_id=? AND request_id=?`, grant.ProjectID, grant.MissionID, request).Scan(&previousID, &previousSource, &previousTask)
	if err == nil {
		w, err := readScopedWorkspace(tx, workspaceColumns, grant, previousID)
		if err != nil || previousSource != source.ID || previousTask != reviewTaskID || w.Strategy != "READ_ONLY_SNAPSHOT" || w.Repository != source.Repository ||
			w.BaseRevision != capture.Revision || w.WorkstreamID != source.WorkstreamID || filepath.Dir(w.Directory) != grant.WorkspacePrepareRoot {
			return Workspace{}, errors.New("capture snapshot request is already bound to different inputs")
		}
		return w, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, err
	}
	var scoped bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM tasks t LEFT JOIN task_workstreams tw ON tw.task_id=t.id
		WHERE t.id=? AND t.mission_id=? AND COALESCE(tw.workstream_id,'')=? AND t.required_role='reviewer'
		AND t.required_gate='INDEPENDENT_REVIEW' AND t.native_required=1 AND t.state IN ('READY','PENDING')
	AND NOT EXISTS(SELECT 1 FROM workspace_native_reviewers sr JOIN native_worker_provisions p ON p.id=sr.reservation_id
		WHERE sr.task_id=t.id AND (sr.assignment_id IS NOT NULL OR (sr.archived=0 AND p.state<>'FAILED_DEFINITE'))))`,
		reviewTaskID, grant.MissionID, source.WorkstreamID).Scan(&scoped); err != nil || !scoped {
		return Workspace{}, errors.New("capture snapshot requires an unassigned native review task in the same workstream")
	}
	stage, _, err := readTaskTeamStage(tx, reviewTaskID)
	if err != nil || stage != nil && stage.MaxReviewRepairs != 0 {
		return Workspace{}, errors.New("capture snapshot requires a stage compatible with the exact snapshot reviewer route")
	}
	var outstanding int
	var duplicate bool
	if err := tx.QueryRow(`SELECT count(CASE WHEN w.state<>'REMOVED' THEN 1 END),
		COALESCE(max((w.state<>'REMOVED' AND (r.source_workspace_id=?1 OR r.review_task_id=?2))
			OR (r.review_task_id=?2 AND r.source_workspace_id<>?1)),0) FROM coordinator_capture_snapshot_requests r
		JOIN workspaces w ON w.id=r.workspace_id WHERE r.project_id=?3`, source.ID, reviewTaskID, grant.ProjectID).Scan(&outstanding, &duplicate); err != nil {
		return Workspace{}, err
	}
	if duplicate || outstanding >= instanceConcurrencyLimit {
		return Workspace{}, errors.New("capture snapshot already exists or the project has reached its snapshot reservation limit")
	}
	w, fresh, err := reserveWorkspace(tx, "READ_ONLY_SNAPSHOT", source.ProjectID, source.MissionID, source.WorkstreamID,
		source.Repository, grant.WorkspacePrepareRoot, capture.Revision, core.NewID())
	if err != nil || !fresh {
		return Workspace{}, errors.New("could not create a unique capture snapshot reservation")
	}
	if _, err := tx.Exec(`INSERT INTO coordinator_capture_snapshot_requests(project_id,mission_id,request_id,source_workspace_id,review_task_id,workspace_id)
		VALUES(?,?,?,?,?,?)`, grant.ProjectID, grant.MissionID, request, source.ID, reviewTaskID, w.ID); err != nil {
		return Workspace{}, err
	}
	if err := insertMissionEvent(tx, grant.MissionID, "CAPTURE_SNAPSHOT_RESERVED", map[string]any{
		"project_id": grant.ProjectID, "request_id": request, "source_workspace_id": source.ID, "workspace_id": w.ID,
		"review_task_id": reviewTaskID, "revision": capture.Revision, "assignment_id": capture.AssignmentID, "generation": capture.Generation, "grant_version": grant.Version,
	}); err != nil {
		return Workspace{}, err
	}
	return w, tx.Commit()
}
