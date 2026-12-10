package store

import (
	"database/sql"
	"errors"
	"fmt"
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
	TaskID     string `json:"task_id"`
	Version    int    `json:"task_version"`
	EvidenceID string `json:"evidence_id"`
	SHA256     string `json:"sha256"`
	Text       string `json:"text"`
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
	return readNativeReviewArtifact(tx, grant.ProjectID, grant.MissionID, task, evidence)
}

func readPendingNativeReviewReference(tx *sql.Tx, task string, generation int) (map[string]string, error) {
	if installed, err := hasNativeReviewArtifacts(tx); err != nil || !installed {
		return nil, err
	}
	var evidence, digest string
	err := tx.QueryRow(`SELECT e.id, ar.sha256 FROM native_review_artifacts ar JOIN evidence e ON e.id=ar.evidence_id
		JOIN assignments a ON a.id=e.assignment_id AND a.task_id=e.task_id AND a.generation=e.generation
		WHERE e.task_id=? AND e.generation=? AND a.state='HANDOFF' AND e.digest='sha256:'||ar.sha256`, task, generation).Scan(&evidence, &digest)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !reviewDigestPattern.MatchString(digest)) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return map[string]string{"evidence_id": evidence, "sha256": digest, "assurance": "CLAIM"}, nil
}

func readNativeReviewArtifact(tx *sql.Tx, project, mission, task, evidence string) (NativeReviewArtifact, error) {
	artifact := NativeReviewArtifact{TaskID: task, EvidenceID: evidence}
	err := tx.QueryRow(`SELECT t.version, ar.sha256, ar.body FROM native_review_artifacts ar
		JOIN evidence e ON e.id=ar.evidence_id AND e.digest='sha256:'||ar.sha256
		JOIN assignments a ON a.id=e.assignment_id AND a.task_id=e.task_id AND a.generation=e.generation
		JOIN tasks t ON t.id=a.task_id AND t.generation=a.generation
		JOIN missions m ON m.id=t.mission_id
		WHERE m.project_id=? AND (?='' OR m.id=?) AND t.id=? AND e.id=? AND t.required_gate='INDEPENDENT_REVIEW'
		AND e.kind=t.required_gate AND e.assurance='CLAIM' AND e.source='WORKER' AND e.outcome='PASS'
		AND ((t.state='VERIFYING' AND a.state='HANDOFF') OR (t.state='ACCEPTED' AND a.state='RELEASED'))`,
		project, mission, mission, task, evidence).Scan(&artifact.Version, &artifact.SHA256, &artifact.Text)
	if errors.Is(err, sql.ErrNoRows) {
		return NativeReviewArtifact{}, errors.New("no submitted review artifact matches this task, evidence and mission")
	}
	if err != nil {
		return NativeReviewArtifact{}, err
	}
	if err := validateReviewText(artifact.Text, artifact.SHA256); err != nil {
		return NativeReviewArtifact{}, err
	}
	return artifact, nil
}
