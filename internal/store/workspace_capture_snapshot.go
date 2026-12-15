package store

import (
	"database/sql"
	"errors"
	"path/filepath"

	"agent-harness/internal/core"
)

// A pre-acceptance capture review is an obligation for the source assignment.
// The binding survives snapshot removal and replay.
func requireCapturedArtifactReview(tx *sql.Tx, target CommittedArtifactVerificationTarget) error {
	repair, err := readCaptureRepairContext(tx, target.TaskID)
	if err != nil {
		return err
	}
	rows, err := tx.Query(`SELECT r.review_task_id,t.generation,t.state,c.revision,
		EXISTS(SELECT 1 FROM workspaces w JOIN workspace_native_reviewers n ON n.workspace_id=w.id
			JOIN assignments a ON a.id=n.assignment_id
			JOIN native_worker_provisions p ON p.id=n.reservation_id AND p.native_session_id=a.session_id
			WHERE w.id=r.workspace_id AND w.project_id=r.project_id AND w.mission_id=r.mission_id
			AND w.strategy='READ_ONLY_SNAPSHOT' AND w.base_revision=c.revision
			AND n.task_id=t.id AND a.task_id=t.id AND p.project_id=r.project_id AND p.mission_id=r.mission_id
			AND p.role='reviewer'
			AND (?=0 OR EXISTS(SELECT 1 FROM fresh_writer_contexts f WHERE f.reservation_id=n.reservation_id
				AND f.generation=a.generation AND f.started_turn_id IS NOT NULL))
			AND a.generation=t.generation AND a.state='RELEASED')
		FROM workspace_artifact_captures f JOIN workspace_candidates c ON c.workspace_id=f.workspace_id
		JOIN coordinator_capture_snapshot_requests r ON r.source_workspace_id=f.workspace_id
		JOIN tasks t ON t.id=r.review_task_id AND t.mission_id=r.mission_id
		WHERE f.task_id=? AND f.assignment_id=? AND f.generation=? AND r.project_id=? AND r.mission_id=?`,
		repair != nil || target.OpenEndedScope != "", target.TaskID, target.Assignment.ID, target.Assignment.Generation, target.ProjectID, target.MissionID)
	if err != nil {
		return err
	}
	defer rows.Close()
	// A removed unused snapshot can have a replacement for the same task.
	// Count such a task once, and require a settled review on an exact route.
	obligations := make(map[string]bool)
	for rows.Next() {
		var task, state, revision string
		var generation int
		var bound bool
		if err := rows.Scan(&task, &generation, &state, &revision, &bound); err != nil {
			return err
		}
		stage, _, err := readTaskTeamStage(tx, task)
		if err != nil {
			return err
		}
		if stage != nil && stage.AcceptedArtifactFrom != "" {
			continue
		}
		obligations[task] = obligations[task] || (bound && state == core.Accepted)
		if bound && state == core.Accepted {
			accepted, err := readTaskAcceptance(tx, task, generation, IndependentReviewGate)
			if err != nil {
				return err
			}
			if accepted.Assurance != OperatorAttestedAssurance || accepted.Revision != revision {
				return errors.New("captured artifact needs an operator-attested review of its exact revision")
			}
			if target.OpenEndedScope != "" {
				var matches bool
				err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM events att
					JOIN workspace_artifact_captures c ON c.task_id=? AND c.assignment_id=? AND c.generation=?
					WHERE att.kind='REVIEW_ATTESTED' AND att.task_id=? AND att.generation=?
					AND json_extract(att.payload,'$.evidence_id')=?
					AND json_extract(att.payload,'$.open_ended_capture_sha256')=c.sha256)`,
					target.TaskID, target.Assignment.ID, target.Assignment.Generation, task, generation, accepted.EvidenceID).Scan(&matches)
				if err != nil || !matches {
					return errors.New("open-ended Git requires the attestation of this exact capture manifest")
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(obligations) == 0 && (repair != nil || target.OpenEndedScope != "") {
		return errors.New("artifact requires a fresh independent capture review")
	}
	for _, accepted := range obligations {
		if !accepted {
			return errors.New("captured artifact is awaiting its independent review acceptance")
		}
	}
	return nil
}

type CaptureSnapshotSource struct {
	Workspace     Workspace
	Capture       WorkspaceArtifactCapture
	Revision      string
	IntegrationID string
}

// CoordinatorCaptureSnapshotSource rechecks the persisted source binding.
// The actuator separately verifies the Git refs and bytes.
func (s *Store) CoordinatorCaptureSnapshotSource(grant CoordinatorGrant, snapshot Workspace, sourceID, taskID string) (CaptureSnapshotSource, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return CaptureSnapshotSource{}, err
	}
	defer tx.Rollback()
	w, capture, err := captureSnapshotSource(tx, grant, sourceID)
	if err != nil {
		return CaptureSnapshotSource{}, err
	}
	return readBoundCaptureSnapshotSource(tx, snapshot, w, capture, taskID)
}

func readBoundCaptureSnapshotSource(tx *sql.Tx, snapshot, source Workspace, capture WorkspaceArtifactCapture, task string) (CaptureSnapshotSource, error) {
	var boundIntegration string
	if err := tx.QueryRow(`SELECT COALESCE(integration_candidate_id,'') FROM coordinator_capture_snapshot_requests
		WHERE workspace_id=? AND project_id=? AND mission_id=? AND review_task_id=? AND source_workspace_id=?`,
		snapshot.ID, source.ProjectID, source.MissionID, task, source.ID).Scan(&boundIntegration); err != nil {
		return CaptureSnapshotSource{}, err
	}
	proof, err := resolveCaptureSnapshotSource(tx, source, capture, task)
	if err != nil || proof.Revision != snapshot.BaseRevision || proof.IntegrationID != boundIntegration {
		return CaptureSnapshotSource{}, errors.New("capture snapshot no longer matches its recorded source revision")
	}
	return proof, nil
}

func resolveCaptureSnapshotSource(tx *sql.Tx, source Workspace, capture WorkspaceArtifactCapture, task string) (CaptureSnapshotSource, error) {
	stage, _, err := readTaskTeamStage(tx, task)
	if err != nil {
		return CaptureSnapshotSource{}, err
	}
	revision, producer, generation, err := freshReviewArtifactRevision(tx, task, stage)
	if err != nil {
		return CaptureSnapshotSource{}, err
	}
	proof := CaptureSnapshotSource{Workspace: source, Capture: capture, Revision: capture.Revision}
	if revision == "" {
		return proof, nil
	}
	if producer != capture.TaskID || generation != capture.Generation {
		return CaptureSnapshotSource{}, errors.New("capture snapshot must match the accepted artifact revision and task generation")
	}
	if revision == capture.Revision {
		return proof, nil
	}
	// The preserved capture supplies the exact producer and bytes. The
	// recorded promoted candidate supplies the accepted snapshot revision.
	proof.IntegrationID, err = readCaptureIntegrationID(tx, source, capture, revision)
	if errors.Is(err, sql.ErrNoRows) {
		return CaptureSnapshotSource{}, errors.New("capture snapshot requires recorded integration acceptance for the exact source")
	}
	if err != nil {
		return CaptureSnapshotSource{}, err
	}
	proof.Revision = revision
	return proof, nil
}

func readCaptureIntegrationID(tx *sql.Tx, source Workspace, capture WorkspaceArtifactCapture, revision string) (string, error) {
	var id string
	err := tx.QueryRow(`SELECT i.id FROM integration_candidates i
		JOIN integration_acceptances ia ON ia.candidate_id=i.id AND ia.verification_evidence=i.evidence
		JOIN committed_artifact_verifications v ON v.task_id=?1 AND v.blob_sha256=?3
		JOIN evidence e ON e.id=v.evidence_id AND e.task_id=?1 AND e.assignment_id=?4 AND e.generation=?5
		WHERE i.project_id=?6 AND i.mission_id=?7 AND i.candidate_revision=?2 AND i.state='PROMOTED' AND i.evidence<>''
		AND (v.revision=?2 OR (v.revision=?9 AND EXISTS(SELECT 1 FROM capture_repair_closeouts r
			WHERE r.task_id=v.task_id AND json_extract(r.response,'$.workspace_id')=?8
				AND json_extract(r.response,'$.revision')=v.revision
				AND json_extract(r.response,'$.acceptance_evidence_id')=v.evidence_id)))
		AND ((i.left_workspace=?8 AND i.left_revision=?9 AND ia.left_evidence=v.evidence_id)
		OR (i.right_workspace=?8 AND i.right_revision=?9 AND COALESCE(ia.right_repair_evidence,ia.right_evidence)=v.evidence_id))
		ORDER BY i.id LIMIT 1`, capture.TaskID, revision, capture.SHA256, capture.AssignmentID, capture.Generation,
		source.ProjectID, source.MissionID, source.ID, capture.Revision).Scan(&id)
	return id, err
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
			w.WorkstreamID != source.WorkstreamID || filepath.Dir(w.Directory) != grant.WorkspacePrepareRoot {
			return Workspace{}, errors.New("capture snapshot request is already bound to different inputs")
		}
		if _, err := readBoundCaptureSnapshotSource(tx, w, source, capture, reviewTaskID); err != nil {
			return Workspace{}, err
		}
		return w, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, err
	}
	var scoped bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM tasks t LEFT JOIN task_workstreams tw ON tw.task_id=t.id
		WHERE t.id=? AND t.mission_id=? AND COALESCE(tw.workstream_id,'')=? AND t.required_role='reviewer'
		AND t.required_gate='INDEPENDENT_REVIEW' AND t.native_required=1
		AND (t.state IN ('READY','PENDING') OR (t.state='BLOCKED' AND EXISTS (
			SELECT 1 FROM task_blockers b WHERE b.task_id=t.id AND b.blocked_version=t.version
			AND b.resolved_at IS NULL AND b.previous_state IN ('READY','PENDING')
		)))
		AND NOT EXISTS(SELECT 1 FROM assignments a WHERE a.task_id=t.id AND a.state IN ('CLAIMED','ACTIVE','HANDOFF'))
	AND NOT EXISTS(SELECT 1 FROM workspace_native_reviewers sr JOIN native_worker_provisions p ON p.id=sr.reservation_id
		WHERE sr.task_id=t.id AND (sr.assignment_id IS NOT NULL OR (sr.archived=0 AND p.state<>'FAILED_DEFINITE'))))`,
		reviewTaskID, grant.MissionID, source.WorkstreamID).Scan(&scoped); err != nil || !scoped {
		return Workspace{}, errors.New("capture snapshot requires an unassigned native review task in the same workstream")
	}
	if err := requireNativeRepairClearance(tx, reviewTaskID); err != nil {
		return Workspace{}, err
	}
	stage, _, err := readTaskTeamStage(tx, reviewTaskID)
	if err != nil || stage != nil && stage.MaxReviewRepairs != 0 {
		return Workspace{}, errors.New("capture snapshot requires a stage compatible with the exact snapshot reviewer route")
	}
	proof, err := resolveCaptureSnapshotSource(tx, source, capture, reviewTaskID)
	if err != nil {
		return Workspace{}, err
	}
	// An exact post-acceptance validator adds no obligation to the source.
	if stage == nil || stage.AcceptedArtifactFrom == "" {
		var promotionStarted bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM integration_candidates
		WHERE project_id=? AND mission_id=? AND state IN ('PROMOTING','PROMOTED')
		AND ((left_workspace=? AND left_revision=?) OR (right_workspace=? AND right_revision=?)))`,
			grant.ProjectID, grant.MissionID, source.ID, capture.Revision, source.ID, capture.Revision).Scan(&promotionStarted); err != nil {
			return Workspace{}, err
		}
		if promotionStarted {
			return Workspace{}, errors.New("capture review must be bound before integration promotion begins")
		}
		var cycle bool
		err = tx.QueryRow(`WITH RECURSIVE dependencies(id) AS (
		SELECT ?1
		UNION SELECT d.prerequisite_id FROM task_dependencies d JOIN dependencies p ON p.id=d.task_id
		UNION SELECT r.review_task_id FROM coordinator_capture_snapshot_requests r
		JOIN workspace_artifact_captures c ON c.workspace_id=r.source_workspace_id
		JOIN tasks t ON t.id=c.task_id AND t.generation=c.generation
		JOIN dependencies p ON p.id=c.task_id
		WHERE r.project_id=?3 AND r.mission_id=?4 AND t.state<>'ACCEPTED'
	) SELECT EXISTS(SELECT 1 FROM dependencies WHERE id=?2)`, reviewTaskID, capture.TaskID, grant.ProjectID, grant.MissionID).Scan(&cycle)
		if err != nil {
			return Workspace{}, err
		}
		if cycle {
			return Workspace{}, errors.New("capture review would create a dependency cycle with the source task")
		}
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
		source.Repository, grant.WorkspacePrepareRoot, proof.Revision, core.NewID())
	if err != nil || !fresh {
		return Workspace{}, errors.New("could not create a unique capture snapshot reservation")
	}
	if _, err := tx.Exec(`INSERT INTO coordinator_capture_snapshot_requests(project_id,mission_id,request_id,source_workspace_id,review_task_id,workspace_id,integration_candidate_id)
		VALUES(?,?,?,?,?,?,NULLIF(?,''))`, grant.ProjectID, grant.MissionID, request, source.ID, reviewTaskID, w.ID, proof.IntegrationID); err != nil {
		return Workspace{}, err
	}
	if err := insertMissionEvent(tx, grant.MissionID, "CAPTURE_SNAPSHOT_RESERVED", map[string]any{
		"project_id": grant.ProjectID, "request_id": request, "source_workspace_id": source.ID, "workspace_id": w.ID,
		"review_task_id": reviewTaskID, "revision": proof.Revision, "assignment_id": capture.AssignmentID, "generation": capture.Generation, "grant_version": grant.Version,
	}); err != nil {
		return Workspace{}, err
	}
	return w, tx.Commit()
}
