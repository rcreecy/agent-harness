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
	Mode          string
	CaptureSHA256 string
}

// ReadCommittedPrerequisite releases one bounded Git blob already accepted
// for a direct prerequisite in the delivered fresh writer's task context.
func (s *Store) ReadCommittedPrerequisite(project string, assignment core.Assignment, outbox, evidence, path string,
	read func(CommittedPrerequisiteTarget) ([]byte, error),
) (CommittedPrerequisite, error) {
	if read == nil || validateBoundedIdentifier("outbox", outbox) != nil || validateBoundedIdentifier("prerequisite evidence", evidence) != nil {
		return CommittedPrerequisite{}, errors.New("committed prerequisite read requires an exact outbox and evidence ID")
	}
	proof, err := s.committedPrerequisiteTarget(project, assignment, outbox, evidence, path)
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
	current, err := s.committedPrerequisiteTarget(project, assignment, outbox, evidence, path)
	if err != nil || current != proof {
		return CommittedPrerequisite{}, errors.New("committed prerequisite binding changed during read")
	}
	result := proof.CommittedPrerequisite
	result.Base64 = base64.StdEncoding.EncodeToString(body)
	return result, nil
}

func (s *Store) committedPrerequisiteTarget(project string, assignment core.Assignment, outbox, evidence, path string) (CommittedPrerequisiteTarget, error) {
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
	var frozenScope string
	for _, input := range task.Prerequisites {
		if input.State != core.Accepted || input.Acceptance == nil || input.Artifact == nil ||
			input.Acceptance.Status != "RECORDED" || input.Acceptance.EvidenceID != evidence {
			continue
		}
		proof.CommittedPrerequisite = CommittedPrerequisite{TaskID: input.TaskID, EvidenceID: evidence,
			Path: input.Artifact.Path, Revision: input.Acceptance.Revision, SHA256: input.Artifact.ExpectedSHA256}
		if input.Artifact.OpenEnded != nil {
			frozenScope = Marshal(input.Artifact.OpenEnded)
		}
		break
	}
	policy := committedArtifactPolicy{Path: proof.Path, ExpectedSHA256: proof.SHA256}
	if proof.TaskID == "" || !reviewRevisionPattern.MatchString(proof.Revision) {
		return proof, errors.New("committed evidence is outside the delivered prerequisites")
	}
	if frozenScope == "" && (policy.validate() != nil || (path != "" && path != proof.Path)) {
		return proof, errors.New("path does not match the delivered known-answer artifact")
	}
	if frozenScope != "" && (path == "" || len(path) > committedArtifactPathMaxBytes) {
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
	var verifiedSHA string
	err = tx.QueryRow(`SELECT w.repository,v.blob_size,p.generation,v.blob_sha256
		FROM fresh_writer_contexts f
		JOIN workspace_native_writers ww ON ww.reservation_id=f.reservation_id AND ww.assignment_id=?1 AND ww.task_id=?2
		JOIN workspaces w ON w.id=ww.workspace_id AND w.strategy='GIT_WORKTREE' AND w.state='READY'
		JOIN task_dependencies d ON d.task_id=ww.task_id AND d.prerequisite_id=?3
		JOIN tasks p ON p.id=d.prerequisite_id AND p.mission_id=w.mission_id AND p.state='ACCEPTED' AND p.required_gate='COMMITTED_ARTIFACT'
		JOIN committed_artifact_verifications v ON v.task_id=p.id AND v.evidence_id=?4 AND v.revision=?5
		JOIN committed_artifact_policies policy ON policy.task_id=p.id
			AND ((?13='' AND policy.open_ended_scope IS NULL AND policy.repo_path=?7 AND policy.expected_sha256=?6 AND v.blob_sha256=?6)
				OR (?13<>'' AND policy.open_ended_scope=?13))
		WHERE f.outbox_id=?8 AND f.started_turn_id=?9 AND f.generation=?10 AND w.project_id=?11 AND w.mission_id=?12`,
		assignment.ID, assignment.TaskID, proof.TaskID, evidence, proof.Revision, proof.SHA256, proof.Path,
		outbox, directive.QueuedMessageID, assignment.Generation, project, grant.MissionID, frozenScope).Scan(&proof.Repository, &proof.Size, &generation, &verifiedSHA)
	if err != nil || proof.Size < 0 || (frozenScope == "" && proof.Size > MaxCommittedPrerequisiteBytes) {
		return proof, errors.New("committed prerequisite lacks a current bounded verification")
	}
	acceptance, err := readTaskAcceptance(tx, proof.TaskID, generation, CommittedArtifactGate)
	if err != nil || acceptance.Status != "RECORDED" || acceptance.EvidenceID != evidence || acceptance.Revision != proof.Revision {
		return proof, errors.New("committed prerequisite acceptance changed since delivery")
	}
	if frozenScope != "" {
		file, err := readAcceptedOpenEndedFile(tx, grant, openEndedArtifactRead{
			TaskID: proof.TaskID, EvidenceID: evidence, Revision: proof.Revision, Repository: proof.Repository,
			Generation: generation, Scope: frozenScope, SHA256: verifiedSHA, Size: proof.Size,
		}, path)
		if err != nil {
			return proof, err
		}
		proof.Path, proof.Mode, proof.SHA256, proof.Size = file.Path, file.Mode, file.SHA256, file.Size
		proof.CaptureSHA256 = verifiedSHA
	}
	proof.GitExecutable, proof.GrantVersion = grant.ArtifactGitExecutable, grant.Version
	return proof, nil
}

type openEndedArtifactRead struct {
	TaskID, EvidenceID, Revision, Repository, Scope, SHA256 string
	Generation                                              int
	Size                                                    int64
}

func readAcceptedOpenEndedFile(tx *sql.Tx, grant CoordinatorGrant, accepted openEndedArtifactRead, path string) (OpenEndedGitMeasuredFile, error) {
	if !grant.AllowOpenEndedGit {
		return OpenEndedGitMeasuredFile{}, errors.New("open-ended artifact read requires the current disposable delegation")
	}
	source := Workspace{ProjectID: grant.ProjectID, MissionID: grant.MissionID}
	err := tx.QueryRow(`SELECT c.workspace_id FROM workspace_artifact_captures c
		JOIN evidence e ON e.id=? AND e.task_id=c.task_id AND e.assignment_id=c.assignment_id AND e.generation=c.generation
		JOIN workspaces w ON w.id=c.workspace_id AND w.project_id=? AND w.mission_id=? AND w.repository=?
		WHERE c.task_id=? AND c.generation=? AND c.sha256=?`, accepted.EvidenceID, source.ProjectID, source.MissionID, accepted.Repository,
		accepted.TaskID, accepted.Generation, accepted.SHA256).Scan(&source.ID)
	if err != nil {
		return OpenEndedGitMeasuredFile{}, errors.New("accepted Git evidence has no exact retained source capture")
	}
	capture, found, err := readWorkspaceArtifactCapture(tx, source)
	if err != nil || !found || capture.State != "PRESERVED" || capture.ScopeJSON != accepted.Scope || capture.SHA256 != accepted.SHA256 {
		return OpenEndedGitMeasuredFile{}, errors.New("accepted Git source capture differs from the delivered scope")
	}
	if accepted.Revision != capture.Revision {
		if _, err := readCaptureIntegrationID(tx, source, capture, accepted.Revision); err != nil {
			return OpenEndedGitMeasuredFile{}, errors.New("accepted combined revision has no exact integration linkage")
		}
	}
	manifest, err := capture.OpenEndedMeasurement()
	if err != nil || manifest.totalBytes() != accepted.Size {
		return OpenEndedGitMeasuredFile{}, errors.New("accepted Git manifest differs from the recorded verification")
	}
	for _, file := range manifest.Files {
		if file.Path == path && file.Size <= MaxCommittedPrerequisiteBytes {
			return file, nil
		}
	}
	return OpenEndedGitMeasuredFile{}, errors.New("path does not identify a bounded measured file in the accepted Git artifact")
}
