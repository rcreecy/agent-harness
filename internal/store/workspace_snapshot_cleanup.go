package store

import (
	"errors"
	"path/filepath"
)

// SnapshotHasCapturedReview reports whether the snapshot was assigned to a
// native reviewer of the preserved source. Assigned snapshots need scoped
// cleanup proof. Other obligations still protect unassigned live reviewers.
func (s *Store) SnapshotHasCapturedReview(w Workspace) (bool, error) {
	var found bool
	err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM coordinator_capture_snapshot_requests c
		JOIN workspace_native_reviewers r ON r.workspace_id=c.workspace_id
		WHERE c.workspace_id=? AND c.project_id=? AND c.mission_id=? AND r.assignment_id IS NOT NULL)`,
		w.ID, w.ProjectID, w.MissionID).Scan(&found)
	return found, err
}

// The outer workspace alias is w. All cleanup paths require the original
// reviewer to be archived and its exact assignment to be released.
const archivedSnapshotReviewerRows = `
	JOIN workspace_native_reviewers r ON r.workspace_id=w.id AND r.archived=1
	JOIN snapshot_reviewer_archive_attempts archive ON archive.reservation_id=r.reservation_id
	JOIN native_worker_provisions p ON p.id=r.reservation_id AND p.project_id=w.project_id AND p.mission_id=w.mission_id AND p.role='reviewer' AND p.state='OBSERVED'
	JOIN sessions s ON s.id=p.native_session_id AND s.project_id=w.project_id AND s.role=p.role AND s.status='RETIRED'
	JOIN assignments a ON a.id=r.assignment_id AND a.task_id=r.task_id AND a.session_id=s.id AND a.state='RELEASED'
	JOIN tasks t ON t.id=a.task_id AND t.generation=a.generation AND t.mission_id=w.mission_id AND t.required_gate='INDEPENDENT_REVIEW'`

const archivedSnapshotReviewerGuard = `
	AND NOT EXISTS(SELECT 1 FROM workspace_retention_pins pin WHERE pin.workspace_id=w.id)
	AND NOT (` + snapshotCleanupObligation + `)
	AND NOT EXISTS(SELECT 1 FROM assignments active WHERE active.session_id=s.id AND active.state IN ('CLAIMED','ACTIVE','HANDOFF'))
	AND NOT EXISTS(SELECT 1 FROM directive_bindings d JOIN assignments owner ON owner.id=d.assignment_id WHERE owner.session_id=s.id
		AND d.state IN ('PENDING','SUBMITTED_UNKNOWN','DELIVERED_UNKNOWN','UNKNOWN'))
	AND ` + noUnresolvedNativeGoalForRoute + ` AND ` + noUnresolvedNativeInterruptForRoute

const snapshotCleanupRouteRows = `
	JOIN coordinator_capture_snapshot_requests request ON request.workspace_id=w.id
	JOIN workspace_artifact_captures source ON source.workspace_id=request.source_workspace_id
	JOIN workspace_candidates candidate ON candidate.workspace_id=source.workspace_id AND candidate.state='PRESERVED'
	JOIN workspaces origin ON origin.id=source.workspace_id AND origin.project_id=w.project_id AND origin.mission_id=w.mission_id AND origin.repository=w.repository` +
	archivedSnapshotReviewerRows

const snapshotCleanupGuard = `
	AND request.workspace_id=w.id AND request.project_id=w.project_id AND request.mission_id=w.mission_id AND r.task_id=request.review_task_id` +
	archivedSnapshotReviewerGuard

const acceptedSnapshotReportRows = `
	JOIN events accepted ON accepted.kind='TASK_ACCEPTED' AND accepted.task_id=t.id AND accepted.assignment_id=a.id AND accepted.generation=a.generation
	JOIN evidence e ON e.id=json_extract(accepted.payload,'$.evidence_id') AND e.task_id=t.id AND e.assignment_id=a.id AND e.generation=a.generation
	JOIN native_review_artifacts artifact ON artifact.evidence_id=e.id AND e.digest='sha256:'||artifact.sha256
	JOIN events review ON review.kind='REVIEW_ATTESTED' AND review.task_id=t.id AND review.assignment_id=a.id AND review.generation=a.generation`

const acceptedSnapshotReportGuard = `
	AND json_extract(review.payload,'$.project_id')=w.project_id AND json_extract(review.payload,'$.mission_id')=w.mission_id
	AND json_extract(review.payload,'$.revision')=w.base_revision AND json_extract(review.payload,'$.submitted_artifact')=1
	AND json_extract(review.payload,'$.evidence_id')=e.id AND json_extract(review.payload,'$.artifact_id')=e.id
	AND json_extract(review.payload,'$.artifact_sha256')=artifact.sha256 AND json_extract(review.payload,'$.assurance')='OPERATOR_ATTESTED'`

const snapshotCleanupProofRows = snapshotCleanupRouteRows + acceptedSnapshotReportRows + `
	WHERE t.state='ACCEPTED' AND (candidate.revision=w.base_revision OR request.integration_candidate_id IS NOT NULL)` +
	acceptedSnapshotReportGuard + snapshotCleanupGuard

const baseSnapshotCleanupProofRows = archivedSnapshotReviewerRows + acceptedSnapshotReportRows + `
	JOIN coordinator_worktree_requests preparation ON preparation.workspace_id=w.id
		AND preparation.project_id=w.project_id AND preparation.mission_id=w.mission_id
	JOIN fresh_writer_contexts f ON f.reservation_id=r.reservation_id AND f.generation=a.generation
		AND f.outbox_id=artifact.outbox_id AND f.started_turn_id IS NOT NULL
	JOIN directive_bindings delivered ON delivered.id=f.outbox_id AND delivered.assignment_id=a.id
		AND delivered.generation=a.generation AND delivered.state='DELIVERED'
	JOIN directives receipt ON receipt.id=delivered.id AND json_extract(receipt.payload,'$.receipt_kind')='native_turn'
		AND json_extract(receipt.payload,'$.queued_message_id')=f.started_turn_id
	WHERE t.state='ACCEPTED'
	AND NOT EXISTS(SELECT 1 FROM coordinator_capture_snapshot_requests c WHERE c.workspace_id=w.id)
	AND EXISTS(SELECT 1 FROM events retired WHERE retired.kind='SNAPSHOT_REVIEWER_ARCHIVED'
		AND CASE WHEN json_valid(retired.payload) AND length(CAST(retired.payload AS BLOB))<=4096 THEN
			json_extract(retired.payload,'$.mission_id')=w.mission_id AND json_extract(retired.payload,'$.result.project_id')=w.project_id
			AND json_extract(retired.payload,'$.result.workspace_id')=w.id AND json_extract(retired.payload,'$.result.reservation_id')=r.reservation_id
			AND json_extract(retired.payload,'$.result.native_turn_id')=f.started_turn_id END)` +
	acceptedSnapshotReportGuard + archivedSnapshotReviewerGuard

const supersededSnapshotCleanupProofRows = snapshotCleanupRouteRows + `
	JOIN capture_repair_closeouts closed ON closed.review_task_id=t.id AND closed.source_task_id=source.task_id
	JOIN capture_repairs repair ON repair.task_id=closed.task_id AND repair.source_workspace_id=source.workspace_id
	JOIN tasks repaired ON repaired.id=closed.task_id AND repaired.mission_id=w.mission_id AND repaired.state='ACCEPTED'
	JOIN committed_artifact_verifications proof ON proof.task_id=repaired.id
		AND proof.revision=json_extract(closed.response,'$.revision')
		AND proof.evidence_id=json_extract(closed.response,'$.acceptance_evidence_id')
	JOIN events disposition ON disposition.kind='TASK_SUPERSEDED' AND disposition.task_id=t.id
		AND disposition.assignment_id=a.id AND disposition.generation=a.generation AND disposition.payload=closed.response
	JOIN evidence e ON e.id=repair.evidence_id AND e.task_id=t.id AND e.assignment_id=a.id AND e.generation=a.generation
		AND e.kind='INDEPENDENT_REVIEW' AND e.assurance='CLAIM' AND e.source='WORKER' AND e.outcome='FAIL'
	JOIN native_review_artifacts artifact ON artifact.evidence_id=e.id AND e.digest='sha256:'||artifact.sha256
	JOIN fresh_writer_contexts f ON f.reservation_id=r.reservation_id AND f.generation=a.generation
		AND f.outbox_id=artifact.outbox_id AND f.settled_turn_id=f.started_turn_id
	JOIN directive_bindings delivered ON delivered.id=f.outbox_id AND delivered.assignment_id=a.id
		AND delivered.generation=a.generation AND delivered.state='DELIVERED'
	WHERE t.state='SUPERSEDED' AND candidate.revision=w.base_revision AND request.integration_candidate_id IS NULL` + snapshotCleanupGuard

type SnapshotCleanupSource struct {
	CaptureSnapshotSource
	Socket       string
	Profile      string
	BaseRevision string
}

// CoordinatorSnapshotCleanupSource confirms provenance and verifies the
// retained report bytes independently of the snapshot directory.
func (s *Store) CoordinatorSnapshotCleanupSource(grant CoordinatorGrant, snapshot Workspace) (SnapshotCleanupSource, error) {
	if !grant.AllowSnapshotCleanup || !validSnapshotCleanupGrant(grant) || snapshot.Strategy != "READ_ONLY_SNAPSHOT" ||
		snapshot.ProjectID != grant.ProjectID || snapshot.MissionID != grant.MissionID {
		return SnapshotCleanupSource{}, errors.New("snapshot cleanup requires the scoped cleanup grant")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return SnapshotCleanupSource{}, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return SnapshotCleanupSource{}, err
	}
	var origin, task, evidence string
	var superseded bool
	var proof SnapshotCleanupSource
	err = tx.QueryRow(nativeDirectiveBindings+` SELECT request.source_workspace_id,t.id,e.id,r.socket_path,r.profile_path,0
		FROM workspaces w `+snapshotCleanupProofRows+`
		AND w.id=?1 AND w.project_id=?2 AND w.mission_id=?3 AND w.version=?4
		UNION ALL SELECT request.source_workspace_id,t.id,e.id,r.socket_path,r.profile_path,1
		FROM workspaces w `+supersededSnapshotCleanupProofRows+`
		AND w.id=?1 AND w.project_id=?2 AND w.mission_id=?3 AND w.version=?4
		UNION ALL SELECT '',t.id,e.id,r.socket_path,r.profile_path,0 FROM workspaces w `+baseSnapshotCleanupProofRows+`
		AND w.id=?1 AND w.project_id=?2 AND w.mission_id=?3 AND w.version=?4`,
		snapshot.ID, snapshot.ProjectID, snapshot.MissionID, snapshot.Version).Scan(&origin, &task, &evidence, &proof.Socket, &proof.Profile, &superseded)
	if err != nil {
		return SnapshotCleanupSource{}, errors.New("snapshot cleanup requires its archived reviewer and exact accepted report or verified repair closeout")
	}
	report, err := readNativeReviewArtifactForDecision(tx, grant.ProjectID, grant.MissionID, task, evidence, superseded)
	if err != nil {
		return SnapshotCleanupSource{}, err
	}
	if superseded && report.DecisionState != "SUPERSEDED_REVIEW_CLAIM" {
		return SnapshotCleanupSource{}, errors.New("snapshot cleanup requires the retained superseded review claim")
	}
	if origin == "" {
		if !grant.AllowsBaseSnapshot() || snapshot.BaseRevision != grant.WorkspacePrepareBase ||
			snapshot.Directory != filepath.Join(grant.WorkspacePrepareRoot, snapshot.ID) || proof.Socket != grant.NativeSocket ||
			proof.Profile != grant.SnapshotReviewerProfile || report.DecisionState != "ACCEPTANCE_RECORDED" ||
			report.AttestedRevision != snapshot.BaseRevision {
			return SnapshotCleanupSource{}, errors.New("base snapshot cleanup requires the exact accepted review and current base, pool and runtime grant")
		}
		proof.BaseRevision = snapshot.BaseRevision
		return proof, nil
	}
	w, err := readScopedWorkspace(tx, workspaceColumns, grant, origin)
	if err != nil {
		return SnapshotCleanupSource{}, err
	}
	capture, found, err := readWorkspaceArtifactCapture(tx, w)
	if err != nil || !found || capture.State != "PRESERVED" {
		return SnapshotCleanupSource{}, errors.New("snapshot cleanup requires its exact preserved source revision")
	}
	proof.CaptureSnapshotSource, err = readBoundCaptureSnapshotSource(tx, snapshot, w, capture, task)
	if err != nil {
		return SnapshotCleanupSource{}, err
	}
	return proof, nil
}
