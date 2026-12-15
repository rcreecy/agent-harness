package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
)

type AcceptedCommittedArtifact struct {
	TaskID     string `json:"task_id"`
	EvidenceID string `json:"evidence_id"`
	Path       string `json:"relative_path"`
	Revision   string `json:"revision"`
	SHA256     string `json:"sha256"`
	Base64     string `json:"base64"`
}

type acceptedCommittedArtifactProof struct {
	AcceptedCommittedArtifact
	Size       int64
	Generation int
	EventID    string
}

// CoordinatorReadCommittedArtifact returns the bounded blob selected by the
// mission task's recorded acceptance, including after workspace removal.
func (s *Store) CoordinatorReadCommittedArtifact(grant CoordinatorGrant, task, evidence string,
	read func(revision, path string, size int64) ([]byte, error),
) (AcceptedCommittedArtifact, error) {
	if !grant.AllowWorkspaceCapture || grant.ArtifactGitExecutable == "" || read == nil ||
		validateCoordinatorIdentifier("task", task) != nil || validateCoordinatorIdentifier("evidence", evidence) != nil {
		return AcceptedCommittedArtifact{}, errors.New("committed artifact read requires a managed Git grant and exact task and evidence IDs")
	}
	proof, err := s.coordinatorCommittedArtifactProof(grant, task, evidence)
	if err != nil {
		return AcceptedCommittedArtifact{}, err
	}
	body, err := read(proof.Revision, proof.Path, proof.Size)
	if err != nil {
		return AcceptedCommittedArtifact{}, err
	}
	digest := sha256.Sum256(body)
	if int64(len(body)) != proof.Size || hex.EncodeToString(digest[:]) != proof.SHA256 {
		return AcceptedCommittedArtifact{}, errors.New("Git bytes differ from the accepted artifact")
	}
	current, err := s.coordinatorCommittedArtifactProof(grant, task, evidence)
	if err != nil || current != proof {
		return AcceptedCommittedArtifact{}, errors.New("committed artifact binding changed during read")
	}
	result := proof.AcceptedCommittedArtifact
	result.Base64 = base64.StdEncoding.EncodeToString(body)
	return result, nil
}

func (s *Store) coordinatorCommittedArtifactProof(grant CoordinatorGrant, task, evidence string) (acceptedCommittedArtifactProof, error) {
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return acceptedCommittedArtifactProof{}, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return acceptedCommittedArtifactProof{}, err
	}
	proof := acceptedCommittedArtifactProof{AcceptedCommittedArtifact: AcceptedCommittedArtifact{TaskID: task, EvidenceID: evidence}}
	err = tx.QueryRow(`SELECT t.generation,p.repo_path,v.revision,v.blob_sha256,v.blob_size
		FROM tasks t JOIN missions m ON m.id=t.mission_id
		JOIN committed_artifact_verifications v ON v.task_id=t.id
		JOIN committed_artifact_policies p ON p.task_id=t.id AND p.expected_sha256=v.blob_sha256
		WHERE m.project_id=? AND m.id=? AND t.id=? AND t.state='ACCEPTED' AND t.required_gate='COMMITTED_ARTIFACT'
		AND v.evidence_id=?`, grant.ProjectID, grant.MissionID, task, evidence).
		Scan(&proof.Generation, &proof.Path, &proof.Revision, &proof.SHA256, &proof.Size)
	policy := committedArtifactPolicy{Path: proof.Path, ExpectedSHA256: proof.SHA256}
	if err != nil || proof.Size < 0 || proof.Size > MaxCommittedPrerequisiteBytes || !reviewRevisionPattern.MatchString(proof.Revision) || policy.validate() != nil {
		return acceptedCommittedArtifactProof{}, errors.New("task and evidence do not identify a bounded accepted Git artifact in this mission")
	}
	accepted, err := readTaskAcceptance(tx, task, proof.Generation, CommittedArtifactGate)
	if err != nil || accepted.Status != "RECORDED" || accepted.EvidenceID != evidence || accepted.Revision != proof.Revision {
		return acceptedCommittedArtifactProof{}, errors.New("committed artifact requires the exact recorded acceptance")
	}
	proof.EventID = accepted.EventID
	return proof, nil
}
