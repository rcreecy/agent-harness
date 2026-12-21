package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

func hasNativeReviewArtifacts(db interface{ QueryRow(string, ...any) *sql.Row }) (bool, error) {
	var exists bool
	err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='native_review_artifacts')`).Scan(&exists)
	return exists, err
}

func verifyNativeReviewArtifacts(db *sql.DB) error {
	if installed, err := hasNativeReviewArtifacts(db); err != nil || !installed {
		return err
	}
	rows, err := db.Query(`SELECT ar.evidence_id, ar.body, ar.sha256, COALESCE(e.digest,'') FROM native_review_artifacts ar
		LEFT JOIN evidence e ON e.id=ar.evidence_id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, content, digest, evidenceDigest string
		if err := rows.Scan(&id, &content, &digest, &evidenceDigest); err != nil {
			return err
		}
		if validateReviewText(content, digest) != nil || evidenceDigest != "sha256:"+digest {
			return fmt.Errorf("submitted review artifact %s failed digest verification", id)
		}
	}
	return rows.Err()
}

type NativeReviewArtifact struct {
	TaskID                string                     `json:"task_id"`
	Version               int                        `json:"task_version"`
	EvidenceID            string                     `json:"evidence_id"`
	AssignmentID          string                     `json:"assignment_id"`
	Generation            int                        `json:"generation"`
	SHA256                string                     `json:"sha256"`
	Text                  string                     `json:"text"`
	ClaimOutcome          string                     `json:"claim_outcome"`
	AuthorizedRepairTask  string                     `json:"authorized_repair_task_id,omitempty"`
	DecisionState         string                     `json:"decision_state"`
	WorkerSessionID       string                     `json:"worker_session_id"`
	SnapshotWorkspaceID   string                     `json:"snapshot_workspace_id,omitempty"`
	SnapshotRevision      string                     `json:"snapshot_revision,omitempty"`
	SnapshotCapture       *DirectiveSnapshotCapture  `json:"snapshot_capture,omitempty"`
	AttestedRevision      string                     `json:"attested_revision,omitempty"`
	DirectoryCapture      *DirectoryCaptureReference `json:"directory_capture,omitempty"`
	DirectoryPreservation string                     `json:"directory_preservation,omitempty"`
}

type DirectoryCaptureReference struct {
	WorkspaceID         string `json:"workspace_id"`
	WorkspaceVersion    int    `json:"workspace_version"`
	SHA256              string `json:"sha256"`
	WriterReservationID string `json:"writer_reservation_id"`
}

type PendingNativeReview struct {
	TaskID     string `json:"task_id"`
	Version    int    `json:"task_version"`
	EvidenceID string `json:"evidence_id"`
	SHA256     string `json:"sha256"`
	Outcome    string `json:"claim_outcome"`
}

// A bounded list of references only. Exact report bytes and provenance are
// independently checked by CoordinatorNativeReviewArtifact.
func (s *Store) CoordinatorPendingNativeReviews(grant CoordinatorGrant) ([]PendingNativeReview, bool, error) {
	if grant.WorkspaceCleanupOnly() || grant.WriterArchiveRecoveryOnly() || grant.MissionID == "" {
		return nil, false, errors.New("pending review read requires a mission coordinator grant")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return nil, false, err
	}
	return readPendingMissionReviews(ctx, tx, grant.ProjectID, grant.MissionID)
}

func readPendingMissionReviews(ctx context.Context, tx *sql.Tx, project, mission string) ([]PendingNativeReview, bool, error) {
	const limit = 16
	if installed, err := hasNativeReviewArtifacts(tx); err != nil || !installed {
		return nil, false, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT t.id,t.version,e.id,ar.sha256,e.outcome FROM tasks t
		JOIN missions m ON m.id=t.mission_id
		JOIN assignments a ON a.task_id=t.id AND a.generation=t.generation AND a.state='HANDOFF'
		JOIN evidence e ON e.assignment_id=a.id AND e.task_id=t.id AND e.generation=t.generation
		JOIN native_review_artifacts ar ON ar.evidence_id=e.id AND e.digest='sha256:'||ar.sha256
		WHERE m.project_id=? AND m.id=? AND t.state='VERIFYING' AND t.required_gate='INDEPENDENT_REVIEW'
		AND e.kind=t.required_gate AND e.assurance='CLAIM' AND e.source='WORKER' AND e.outcome IN ('PASS','FAIL')
		AND length(CAST(t.id AS BLOB)) BETWEEN 1 AND 256 AND length(CAST(e.id AS BLOB)) BETWEEN 1 AND 256
		AND typeof(ar.sha256)='text' AND length(CAST(ar.sha256 AS BLOB))=64 AND ar.sha256 NOT GLOB '*[^0-9a-f]*'
		ORDER BY t.priority DESC,t.created_at,t.id,e.id LIMIT ?`, project, mission, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	items := make([]PendingNativeReview, 0, limit)
	for rows.Next() {
		var item PendingNativeReview
		if err := rows.Scan(&item.TaskID, &item.Version, &item.EvidenceID, &item.SHA256, &item.Outcome); err != nil {
			return nil, false, err
		}
		if len(items) == limit {
			return items, true, nil
		}
		items = append(items, item)
	}
	return items, false, rows.Err()
}

func (s *Store) CoordinatorNativeReviewArtifact(grant CoordinatorGrant, task, evidence string) (NativeReviewArtifact, error) {
	if grant.WorkspaceCleanupOnly() || grant.WriterArchiveRecoveryOnly() || grant.MissionID == "" {
		return NativeReviewArtifact{}, errors.New("review artifact read requires a mission coordinator grant")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return NativeReviewArtifact{}, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return NativeReviewArtifact{}, err
	}
	artifact, err := readNativeReviewArtifactForDecision(tx, grant.ProjectID, grant.MissionID, task, evidence, true)
	if err != nil {
		return NativeReviewArtifact{}, err
	}
	if artifact.ClaimOutcome == "FAIL" {
		var installed bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='capture_repairs' AND type='table')`).Scan(&installed); err != nil {
			return NativeReviewArtifact{}, err
		}
		if installed {
			err := tx.QueryRow(`SELECT r.task_id FROM capture_repairs r JOIN tasks t ON t.id=r.task_id
				WHERE r.evidence_id=? AND t.mission_id=?`, evidence, grant.MissionID).Scan(&artifact.AuthorizedRepairTask)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return NativeReviewArtifact{}, err
			}
		}
	}
	var hasDirectoryDeliverables bool
	if artifact.DecisionState == "AWAITING_OPERATOR_ATTESTATION" {
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='workspace_directory_deliverables' AND type='table')`).Scan(&hasDirectoryDeliverables); err != nil {
			return NativeReviewArtifact{}, err
		}
	}
	if hasDirectoryDeliverables {
		var ref DirectoryCaptureReference
		var directory, state string
		var routeMatches bool
		err := tx.QueryRow(`SELECT w.id,w.version,w.directory,w.state,ww.reservation_id,COALESCE(route.socket_path=? AND route.profile_path=?,0)
			FROM workspace_native_writers ww
			JOIN workspaces w ON w.id=ww.workspace_id AND w.project_id=? AND w.mission_id=?
			LEFT JOIN workspace_writer_runtime_routes route ON route.reservation_id=ww.reservation_id
			WHERE ww.assignment_id=? AND ww.task_id=? AND w.strategy='ARTIFACT_DIRECTORY'`,
			grant.NativeSocket, grant.WritableCodexProfile, grant.ProjectID, grant.MissionID, artifact.AssignmentID, task).
			Scan(&ref.WorkspaceID, &ref.WorkspaceVersion, &directory, &state, &ref.WriterReservationID, &routeMatches)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return NativeReviewArtifact{}, err
		}
		if err == nil {
			ref.SHA256 = directoryDeliverableReportDigest(artifact.Text)
			if ref.SHA256 != "" && state == "READY" && routeMatches &&
				directoryWorkspaceInGrant(grant, Workspace{Strategy: "ARTIFACT_DIRECTORY", Directory: directory}) {
				artifact.DirectoryCapture = &ref
			}
			artifact.DirectoryPreservation = "UNCONFIRMED"
			file, err := readDirectoryDeliverable(tx, ref.WorkspaceID)
			switch {
			case err == nil && file.EvidenceID == evidence && ref.SHA256 != "" && file.SHA256 == ref.SHA256:
				artifact.DirectoryPreservation = "VERIFIED"
			case errors.Is(err, sql.ErrNoRows) && ref.SHA256 != "":
				artifact.DirectoryPreservation = "CAPTURE_REQUIRED"
			}
		}
	}
	if s.readOnlyBeforeSnapshotReviewers {
		return artifact, nil
	}
	err = tx.QueryRow(`SELECT w.id,w.base_revision FROM workspace_native_reviewers r
		JOIN evidence e ON e.assignment_id=r.assignment_id AND e.task_id=r.task_id
		JOIN workspaces w ON w.id=r.workspace_id
		WHERE e.id=? AND r.task_id=? AND w.project_id=? AND w.mission_id=? AND w.strategy='READ_ONLY_SNAPSHOT'`,
		evidence, task, grant.ProjectID, grant.MissionID).Scan(&artifact.SnapshotWorkspaceID, &artifact.SnapshotRevision)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return NativeReviewArtifact{}, err
	}
	if artifact.SnapshotWorkspaceID != "" {
		artifact.SnapshotCapture, err = readDirectiveSnapshotCapture(tx, artifact.SnapshotWorkspaceID, task)
		if err != nil {
			return NativeReviewArtifact{}, err
		}
	}
	if artifact.SnapshotRevision != "" && artifact.AttestedRevision != "" && artifact.SnapshotRevision != artifact.AttestedRevision {
		artifact.DecisionState = "ARTIFACT_ATTESTATION_UNCONFIRMED"
		artifact.AttestedRevision = ""
	}
	return artifact, nil
}

func readPendingNativeReviewReference(tx *sql.Tx, task string, generation int) (map[string]string, error) {
	if installed, err := hasNativeReviewArtifacts(tx); err != nil || !installed {
		return nil, err
	}
	var evidence, digest, outcome string
	err := tx.QueryRow(`SELECT e.id, ar.sha256, e.outcome FROM native_review_artifacts ar JOIN evidence e ON e.id=ar.evidence_id
		JOIN assignments a ON a.id=e.assignment_id AND a.task_id=e.task_id AND a.generation=e.generation
		WHERE e.task_id=? AND e.generation=? AND a.state='HANDOFF' AND e.digest='sha256:'||ar.sha256
		AND e.kind='INDEPENDENT_REVIEW' AND e.assurance='CLAIM' AND e.source='WORKER' AND e.outcome IN ('PASS','FAIL')`,
		task, generation).Scan(&evidence, &digest, &outcome)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !reviewDigestPattern.MatchString(digest)) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return map[string]string{"evidence_id": evidence, "sha256": digest, "assurance": "CLAIM", "claim_outcome": outcome}, nil
}

func readNativeReviewArtifact(tx *sql.Tx, project, mission, task, evidence string) (NativeReviewArtifact, error) {
	return readNativeReviewArtifactForDecision(tx, project, mission, task, evidence, false)
}

func readNativeReviewArtifactForDecision(tx *sql.Tx, project, mission, task, evidence string, includeFailed bool) (NativeReviewArtifact, error) {
	artifact := NativeReviewArtifact{TaskID: task, EvidenceID: evidence}
	var taskState string
	var attestedRevision sql.NullString
	err := tx.QueryRow(`SELECT t.version, ar.sha256, CASE WHEN length(CAST(ar.body AS BLOB))<=16384 THEN ar.body END,
		CASE WHEN a.state='QUARANTINED' THEN 'ACCESS_RETRIED' ELSE t.state END, a.session_id,a.id,a.generation,e.outcome,
		CASE WHEN t.state='ACCEPTED' THEN (SELECT CASE WHEN json_valid(review.payload) THEN json_extract(review.payload,'$.revision') END
			FROM events accepted JOIN events review ON review.kind='REVIEW_ATTESTED'
			AND review.task_id=accepted.task_id AND review.assignment_id=accepted.assignment_id AND review.generation=accepted.generation
			AND review.created_at=accepted.created_at
			WHERE accepted.kind='TASK_ACCEPTED' AND accepted.task_id=t.id AND accepted.assignment_id=a.id AND accepted.generation=a.generation
			AND CASE WHEN json_valid(accepted.payload) AND length(CAST(accepted.payload AS BLOB))<=1024 THEN
				json_extract(accepted.payload,'$.evidence_id')=e.id END
			AND CASE WHEN json_valid(review.payload) AND length(CAST(review.payload AS BLOB))<=8192 THEN
				json_extract(review.payload,'$.evidence_id')=e.id AND json_extract(review.payload,'$.submitted_artifact')=1
				AND json_extract(review.payload,'$.artifact_id')=e.id AND json_extract(review.payload,'$.artifact_sha256')=ar.sha256
				AND json_extract(review.payload,'$.assurance')='OPERATOR_ATTESTED'
				AND json_extract(review.payload,'$.project_id')=m.project_id AND json_extract(review.payload,'$.mission_id')=m.id END
			ORDER BY accepted.created_at DESC,accepted.id DESC,review.id DESC LIMIT 1) END
		FROM native_review_artifacts ar
		JOIN evidence e ON e.id=ar.evidence_id AND e.digest='sha256:'||ar.sha256
		JOIN assignments a ON a.id=e.assignment_id AND a.task_id=e.task_id AND a.generation=e.generation
		JOIN tasks t ON t.id=a.task_id
		JOIN missions m ON m.id=t.mission_id
		WHERE m.project_id=? AND (?='' OR m.id=?) AND t.id=? AND e.id=? AND t.required_gate='INDEPENDENT_REVIEW'
		AND e.kind=t.required_gate AND e.assurance='CLAIM' AND e.source='WORKER'
		AND ((t.generation=a.generation AND ((e.outcome='PASS' AND ((t.state='VERIFYING' AND a.state='HANDOFF') OR (t.state='ACCEPTED' AND a.state='RELEASED')))
			OR (? AND e.outcome='FAIL' AND ((t.state='VERIFYING' AND a.state='HANDOFF')
				OR (t.state='SUPERSEDED' AND a.state='RELEASED' AND EXISTS(
					SELECT 1 FROM events p WHERE p.kind='TASK_SUPERSEDED' AND p.task_id=t.id
						AND p.assignment_id=a.id AND p.generation=a.generation))))))
 OR (? AND e.outcome='FAIL' AND a.state='QUARANTINED' AND EXISTS(
 SELECT 1 FROM native_task_repairs r WHERE r.task_id=t.id AND r.assignment_id=a.id AND r.generation=a.generation
 AND json_extract(r.response,'$.evidence_id')=e.id AND json_extract(r.response,'$.snapshot_id')<>'' AND `+isReviewRepair+`)))`,
		project, mission, mission, task, evidence, includeFailed, includeFailed).Scan(&artifact.Version, &artifact.SHA256, &artifact.Text, &taskState,
		&artifact.WorkerSessionID, &artifact.AssignmentID, &artifact.Generation, &artifact.ClaimOutcome, &attestedRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return NativeReviewArtifact{}, errors.New("no submitted review artifact matches this task, evidence and mission")
	}
	if err != nil {
		return NativeReviewArtifact{}, err
	}
	if err := validateReviewText(artifact.Text, artifact.SHA256); err != nil {
		return NativeReviewArtifact{}, err
	}
	if artifact.ClaimOutcome == "FAIL" {
		artifact.DecisionState = "FAILED_REVIEW_CLAIM"
		if taskState == "ACCESS_RETRIED" {
			artifact.DecisionState = "ACCESS_RETRIED_REVIEW_CLAIM"
		}
		if taskState == "SUPERSEDED" {
			artifact.DecisionState = "SUPERSEDED_REVIEW_CLAIM"
		}
		return artifact, nil
	}
	artifact.DecisionState = "AWAITING_OPERATOR_ATTESTATION"
	if taskState == "ACCEPTED" {
		artifact.DecisionState = "ARTIFACT_ATTESTATION_UNCONFIRMED"
		if reviewRevisionPattern.MatchString(attestedRevision.String) {
			artifact.DecisionState = "ACCEPTANCE_RECORDED"
			artifact.AttestedRevision = attestedRevision.String
		}
	}
	return artifact, nil
}
