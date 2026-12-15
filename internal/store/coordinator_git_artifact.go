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
	Size          int64
	Generation    int
	EventID       string
	Mode          string
	CaptureSHA256 string
}

// CoordinatorReadCommittedArtifact returns the bounded blob selected by the
// mission task's recorded acceptance, including after workspace removal.
func (s *Store) CoordinatorReadCommittedArtifact(grant CoordinatorGrant, task, evidence string,
	read func(revision, path string, size int64) ([]byte, error),
) (AcceptedCommittedArtifact, error) {
	if read == nil {
		return AcceptedCommittedArtifact{}, errors.New("committed artifact read requires a Git reader")
	}
	return s.CoordinatorReadCommittedArtifactFile(grant, task, evidence, "", "",
		func(revision, path string, size int64, _ string) ([]byte, error) {
			return read(revision, path, size)
		})
}

// CoordinatorReadCommittedArtifactFile verifies the selected file against the
// recorded acceptance and retained capture before and after reading its bytes.
func (s *Store) CoordinatorReadCommittedArtifactFile(grant CoordinatorGrant, task, evidence, path, repository string,
	read func(revision, path string, size int64, mode string) ([]byte, error),
) (AcceptedCommittedArtifact, error) {
	if !grant.AllowWorkspaceCapture || grant.ArtifactGitExecutable == "" || read == nil ||
		validateCoordinatorIdentifier("task", task) != nil || validateCoordinatorIdentifier("evidence", evidence) != nil {
		return AcceptedCommittedArtifact{}, errors.New("committed artifact read requires a managed Git grant and exact task and evidence IDs")
	}
	proof, err := s.coordinatorCommittedArtifactProof(grant, task, evidence, path, repository)
	if err != nil {
		return AcceptedCommittedArtifact{}, err
	}
	body, err := read(proof.Revision, proof.Path, proof.Size, proof.Mode)
	if err != nil {
		return AcceptedCommittedArtifact{}, err
	}
	digest := sha256.Sum256(body)
	if int64(len(body)) != proof.Size || hex.EncodeToString(digest[:]) != proof.SHA256 {
		return AcceptedCommittedArtifact{}, errors.New("Git bytes differ from the accepted artifact")
	}
	current, err := s.coordinatorCommittedArtifactProof(grant, task, evidence, path, repository)
	if err != nil || current != proof {
		return AcceptedCommittedArtifact{}, errors.New("committed artifact binding changed during read")
	}
	result := proof.AcceptedCommittedArtifact
	result.Base64 = base64.StdEncoding.EncodeToString(body)
	return result, nil
}

func (s *Store) coordinatorCommittedArtifactProof(grant CoordinatorGrant, task, evidence, path, repository string) (acceptedCommittedArtifactProof, error) {
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return acceptedCommittedArtifactProof{}, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return acceptedCommittedArtifactProof{}, err
	}
	proof := acceptedCommittedArtifactProof{AcceptedCommittedArtifact: AcceptedCommittedArtifact{TaskID: task, EvidenceID: evidence}}
	var pinnedPath, pinnedDigest, scope sql.NullString
	err = tx.QueryRow(`SELECT t.generation,v.revision,v.blob_sha256,v.blob_size,`+committedArtifactPolicyColumns+`
		FROM tasks t JOIN missions m ON m.id=t.mission_id
		JOIN committed_artifact_verifications v ON v.task_id=t.id
		JOIN committed_artifact_policies p ON p.task_id=t.id
		WHERE m.project_id=?2 AND m.id=?3 AND t.id=?4 AND t.state='ACCEPTED' AND t.required_gate='COMMITTED_ARTIFACT'
		AND v.evidence_id=?5`, committedArtifactPathMaxBytes, grant.ProjectID, grant.MissionID, task, evidence).
		Scan(&proof.Generation, &proof.Revision, &proof.SHA256, &proof.Size, &pinnedPath, &pinnedDigest, &scope)
	if err != nil || proof.Size < 0 || !reviewRevisionPattern.MatchString(proof.Revision) || !reviewDigestPattern.MatchString(proof.SHA256) {
		return acceptedCommittedArtifactProof{}, errors.New("task and evidence do not identify a bounded accepted Git artifact in this mission")
	}
	policy, err := storedCommittedArtifactPolicy(pinnedPath, pinnedDigest, scope)
	if err != nil {
		return acceptedCommittedArtifactProof{}, err
	}
	accepted, err := readTaskAcceptance(tx, task, proof.Generation, CommittedArtifactGate)
	if err != nil || accepted.Status != "RECORDED" || accepted.EvidenceID != evidence || accepted.Revision != proof.Revision {
		return acceptedCommittedArtifactProof{}, errors.New("committed artifact requires the exact recorded acceptance")
	}
	if policy.OpenEnded == nil {
		if proof.Size > MaxCommittedPrerequisiteBytes || policy.ExpectedSHA256 != proof.SHA256 || (path != "" && path != policy.Path) {
			return acceptedCommittedArtifactProof{}, errors.New("path and evidence do not identify the bounded accepted known-answer file")
		}
		proof.Path = policy.Path
	} else {
		if path == "" || len(path) > committedArtifactPathMaxBytes || repository == "" {
			return acceptedCommittedArtifactProof{}, errors.New("open-ended artifact read requires an exact measured path and installed repository")
		}
		file, err := readAcceptedOpenEndedFile(tx, grant, openEndedArtifactRead{
			TaskID: task, EvidenceID: evidence, Revision: proof.Revision, Repository: repository, Generation: proof.Generation,
			Scope: scope.String, SHA256: proof.SHA256, Size: proof.Size,
		}, path)
		if err != nil {
			return acceptedCommittedArtifactProof{}, err
		}
		proof.CaptureSHA256 = proof.SHA256
		proof.Path, proof.SHA256, proof.Size, proof.Mode = file.Path, file.SHA256, file.Size, file.Mode
	}

	proof.EventID = accepted.EventID
	return proof, nil
}
