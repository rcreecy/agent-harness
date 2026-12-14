package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"

	"agent-harness/internal/core"
)

const MaxCommittedPrerequisiteBytes = 16 << 10

type CommittedPrerequisite struct {
	TaskID     string `json:"prerequisite_task_id"`
	EvidenceID string `json:"evidence_id"`
	Path       string `json:"relative_path"`
	Revision   string `json:"revision"`
	SHA256     string `json:"sha256"`
	Base64     string `json:"base64"`
}

type CommittedPrerequisiteTarget struct {
	CommittedPrerequisite
	Repository    string
	GitExecutable string
	GrantVersion  int
	Size          int64
}

// ReadCommittedPrerequisite releases one bounded Git blob already accepted
// for a direct prerequisite in the delivered fresh writer's task context.
func (s *Store) ReadCommittedPrerequisite(project string, assignment core.Assignment, outbox, evidence string,
	read func(CommittedPrerequisiteTarget) ([]byte, error),
) (CommittedPrerequisite, error) {
	if read == nil || validateBoundedIdentifier("outbox", outbox) != nil || validateBoundedIdentifier("prerequisite evidence", evidence) != nil {
		return CommittedPrerequisite{}, errors.New("committed prerequisite read requires an exact outbox and evidence ID")
	}
	proof, err := s.committedPrerequisiteTarget(project, assignment, outbox, evidence)
	if err != nil {
		return CommittedPrerequisite{}, err
	}
	body, err := read(proof)
	if err != nil {
		return CommittedPrerequisite{}, err
	}
	digest := sha256.Sum256(body)
	if int64(len(body)) != proof.Size || hex.EncodeToString(digest[:]) != proof.SHA256 {
		return CommittedPrerequisite{}, errors.New("committed prerequisite bytes differ from the accepted artifact")
	}
	current, err := s.committedPrerequisiteTarget(project, assignment, outbox, evidence)
	if err != nil || current != proof {
		return CommittedPrerequisite{}, errors.New("committed prerequisite binding changed during read")
	}
	result := proof.CommittedPrerequisite
	result.Base64 = base64.StdEncoding.EncodeToString(body)
	return result, nil
}

func (s *Store) committedPrerequisiteTarget(project string, assignment core.Assignment, outbox, evidence string) (CommittedPrerequisiteTarget, error) {
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return CommittedPrerequisiteTarget{}, err
	}
	defer tx.Rollback()
	var proof CommittedPrerequisiteTarget
	if _, err := assignmentTaskState(tx, project, assignment); err != nil {
		return proof, err
	}
	directive, state, err := readDirectiveBinding(tx, outbox)
	if err != nil || !directive.matches(project, assignment) ||
		(state != "SUBMITTED_UNKNOWN" && state != "DELIVERED_UNKNOWN" && state != "DELIVERED") || directive.ReceiptKind != "native_turn" ||
		validateBoundedIdentifier("native turn", directive.QueuedMessageID) != nil {
		return proof, errors.New("committed prerequisite read requires an exact fresh directive with a native turn receipt")
	}
	task, err := readWorkerDirectiveContext(tx, assignment, outbox)
	if err != nil || task.Execution == nil || task.WorkspaceStrategy != "GIT_WORKTREE" {
		return proof, errors.New("committed prerequisite read requires a fresh Git writer")
	}
	for _, input := range task.Prerequisites {
		if input.State != core.Accepted || input.Acceptance == nil || input.Artifact == nil ||
			input.Acceptance.Status != "RECORDED" || input.Acceptance.EvidenceID != evidence {
			continue
		}
		proof.CommittedPrerequisite = CommittedPrerequisite{TaskID: input.TaskID, EvidenceID: evidence,
			Path: input.Artifact.Path, Revision: input.Acceptance.Revision, SHA256: input.Artifact.ExpectedSHA256}
		break
	}
	policy := committedArtifactPolicy{Path: proof.Path, ExpectedSHA256: proof.SHA256}
	if proof.TaskID == "" || !reviewRevisionPattern.MatchString(proof.Revision) || policy.validate() != nil {
		return proof, errors.New("committed evidence is outside the delivered prerequisites")
	}
	grant, err := readCoordinatorGrant(tx, project)
	if err != nil {
		return proof, err
	}
	if !grant.FreshWriterDelegated() || !grant.AllowWorkspaceCapture || grant.ArtifactGitExecutable == "" {
		return proof, errors.New("committed prerequisite read requires the current managed Git delegation")
	}
	mission, err := requireCoordinatorGrantBinding(tx, grant)
	if err != nil || mission.status != core.MissionActive {
		return proof, errors.New("committed prerequisite read requires the active granted mission")
	}
	var generation int
	err = tx.QueryRow(`SELECT w.repository,v.blob_size,p.generation
		FROM fresh_writer_contexts f
		JOIN workspace_native_writers ww ON ww.reservation_id=f.reservation_id AND ww.assignment_id=?1 AND ww.task_id=?2
		JOIN workspaces w ON w.id=ww.workspace_id AND w.strategy='GIT_WORKTREE' AND w.state='READY'
		JOIN task_dependencies d ON d.task_id=ww.task_id AND d.prerequisite_id=?3
		JOIN tasks p ON p.id=d.prerequisite_id AND p.mission_id=w.mission_id AND p.state='ACCEPTED' AND p.required_gate='COMMITTED_ARTIFACT'
		JOIN committed_artifact_verifications v ON v.task_id=p.id AND v.evidence_id=?4 AND v.revision=?5 AND v.blob_sha256=?6
		JOIN committed_artifact_policies policy ON policy.task_id=p.id AND policy.repo_path=?7 AND policy.expected_sha256=v.blob_sha256
		WHERE f.outbox_id=?8 AND f.started_turn_id=?9 AND f.generation=?10 AND w.project_id=?11 AND w.mission_id=?12`,
		assignment.ID, assignment.TaskID, proof.TaskID, evidence, proof.Revision, proof.SHA256, proof.Path,
		outbox, directive.QueuedMessageID, assignment.Generation, project, grant.MissionID).Scan(&proof.Repository, &proof.Size, &generation)
	if err != nil || proof.Size < 0 || proof.Size > MaxCommittedPrerequisiteBytes {
		return proof, errors.New("committed prerequisite lacks a current bounded verification")
	}
	acceptance, err := readTaskAcceptance(tx, proof.TaskID, generation, CommittedArtifactGate)
	if err != nil || acceptance.Status != "RECORDED" || acceptance.EvidenceID != evidence || acceptance.Revision != proof.Revision {
		return proof, errors.New("committed prerequisite acceptance changed since delivery")
	}
	proof.GitExecutable, proof.GrantVersion = grant.ArtifactGitExecutable, grant.Version
	return proof, nil
}
