package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"unicode/utf8"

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
	Repository         string
	GitExecutable      string
	GrantVersion       int
	Size               int64
	Mode               string
	CaptureSHA256      string
	CaptureWorkspaceID string
	SnapshotID         string
	SizeLimitOnly      bool
}

type ReviewCaptureFile struct {
	SourceTaskID string `json:"source_task_id"`
	Revision     string `json:"snapshot_revision"`
	Path         string `json:"relative_path"`
	SHA256       string `json:"sha256"`
	Base64       string `json:"base64"`
	Text         string `json:"text,omitempty"`
	ReadSource   string `json:"read_source"`
}

// ReadReviewCapture reads only a bounded Git blob in the fresh reviewer's
// exact frozen capture. The read does not attest a review or accept the blob.
func (s *Store) ReadReviewCapture(project string, assignment core.Assignment, outbox, path string, read func(CommittedPrerequisiteTarget) ([]byte, error)) (ReviewCaptureFile, error) {
	if read == nil || validateBoundedIdentifier("outbox", outbox) != nil || path == "" {
		return ReviewCaptureFile{}, errors.New("review capture read requires the exact outbox and path")
	}
	proof, err := s.reviewCaptureTarget(project, assignment, outbox, path)
	if err != nil {
		return ReviewCaptureFile{}, err
	}
	body, err := read(proof)
	if err != nil {
		return ReviewCaptureFile{}, err
	}
	digest := sha256.Sum256(body)
	if int64(len(body)) > proof.Size || (!proof.SizeLimitOnly && int64(len(body)) != proof.Size) || hex.EncodeToString(digest[:]) != proof.SHA256 {
		return ReviewCaptureFile{}, errors.New("review capture bytes differ from the pinned artifact")
	}
	current, err := s.reviewCaptureTarget(project, assignment, outbox, path)
	if err != nil || current != proof {
		return ReviewCaptureFile{}, errors.New("review capture binding changed during read")
	}
	result := ReviewCaptureFile{SourceTaskID: proof.TaskID, Revision: proof.Revision, Path: proof.Path, SHA256: proof.SHA256,
		Base64: base64.StdEncoding.EncodeToString(body), ReadSource: "PRESERVED_GIT_CAPTURE"}
	if utf8.Valid(body) {
		result.Text = string(body)
	}
	return result, nil
}

func (s *Store) reviewCaptureTarget(project string, assignment core.Assignment, outbox, path string) (CommittedPrerequisiteTarget, error) {
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return CommittedPrerequisiteTarget{}, err
	}
	defer tx.Rollback()
	var proof CommittedPrerequisiteTarget
	if pending, _, err := readRestoreCustody(tx); err != nil || pending {
		return proof, errors.New("review capture read requires resolved restore custody")
	}
	grant, err := readCoordinatorGrant(tx, project)
	if err != nil || grant.SnapshotReviewerProfile == "" || !grant.AllowWorkspaceCapture || grant.ArtifactGitExecutable == "" {
		return proof, errors.New("review capture read requires current snapshot delegation")
	}
	if _, err := assignmentTaskState(tx, project, assignment); err != nil {
		return proof, err
	}
	var reservation string
	if err := tx.QueryRow(`SELECT reservation_id FROM fresh_writer_contexts WHERE outbox_id=? AND generation=?`, outbox, assignment.Generation).Scan(&reservation); err != nil {
		return proof, errors.New("review capture read requires an exact fresh delivery")
	}
	target, err := readFreshRecoveryTarget(tx, grant, reservation)
	if err != nil || target.Role != core.RoleReviewer || target.Assignment.ID != assignment.ID || target.OutboxID != outbox || target.StartedTurnID == "" || target.Workspace.State != "READY" {
		return proof, errors.New("review capture read requires the original active snapshot assignment and start receipt")
	}
	task, err := readWorkerDirectiveContext(tx, assignment, outbox)
	if err != nil || task.Execution == nil || task.SnapshotCapture == nil || task.SnapshotRevision != target.Workspace.BaseRevision {
		return proof, errors.New("review capture read requires a frozen snapshot capture")
	}
	current, err := readDirectiveSnapshotCapture(tx, target.Workspace.ID, assignment.TaskID)
	if err != nil || current == nil || *current != *task.SnapshotCapture {
		return proof, errors.New("review capture differs from the delivered snapshot")
	}
	source, capture, err := captureSnapshotSource(tx, grant, current.SourceWorkspaceID)
	if err != nil || capture.Revision != task.SnapshotRevision || source.Repository != target.Workspace.Repository {
		return proof, errors.New("review capture read requires the exact direct preserved revision")
	}
	proof.CommittedPrerequisite = CommittedPrerequisite{TaskID: capture.TaskID, Revision: capture.Revision, Path: capture.Path, SHA256: capture.SHA256}
	proof.Repository, proof.GitExecutable, proof.GrantVersion = source.Repository, grant.ArtifactGitExecutable, grant.Version
	proof.SnapshotID, proof.CaptureWorkspaceID, proof.CaptureSHA256 = target.Workspace.ID, source.ID, capture.SHA256
	if capture.ScopeJSON == "" {
		if path != capture.Path || (committedArtifactPolicy{Path: capture.Path, ExpectedSHA256: capture.SHA256}).validate() != nil {
			return CommittedPrerequisiteTarget{}, errors.New("path does not match the pinned review artifact")
		}
		proof.Size, proof.SizeLimitOnly = MaxCommittedPrerequisiteBytes, true
		return proof, nil
	}
	if !grant.AllowOpenEndedGit {
		return CommittedPrerequisiteTarget{}, errors.New("review capture requires current open-ended Git delegation")
	}
	manifest, err := capture.OpenEndedMeasurement()
	if err != nil {
		return CommittedPrerequisiteTarget{}, err
	}
	for _, file := range manifest.Files {
		if file.Path == path && file.Size <= MaxCommittedPrerequisiteBytes {
			proof.Path, proof.Mode, proof.SHA256, proof.Size = file.Path, file.Mode, file.SHA256, file.Size
			return proof, nil
		}
	}
	return CommittedPrerequisiteTarget{}, errors.New("path does not identify a bounded measured file in this capture")
}

// ReadCommittedPrerequisite releases one bounded Git blob from an accepted
// direct prerequisite or the exact rejected capture of an authorized repair.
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
	if int64(len(body)) > proof.Size || (!proof.SizeLimitOnly && int64(len(body)) != proof.Size) || hex.EncodeToString(digest[:]) != proof.SHA256 {
		return CommittedPrerequisite{}, errors.New("committed prerequisite bytes differ from the pinned artifact")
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
	if task.CaptureRepair != nil && task.CaptureRepair.EvidenceID == evidence {
		return rejectedCaptureReadTarget(tx, project, assignment, outbox, directive.QueuedMessageID, *task.CaptureRepair, path)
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

// rejectedCaptureReadTarget releases only the rejected input of the authorized
// repair, without treating that input as accepted prerequisite evidence.
func rejectedCaptureReadTarget(tx *sql.Tx, project string, assignment core.Assignment, outbox, turn string, frozen CaptureRepairContext, path string) (CommittedPrerequisiteTarget, error) {
	var proof CommittedPrerequisiteTarget
	if pending, _, err := readRestoreCustody(tx); err != nil || pending {
		return proof, errors.New("repair input read requires resolved restore custody")
	}
	grant, err := readCoordinatorGrant(tx, project)
	if err != nil || !grant.FreshWriterDelegated() || !grant.AllowWorkspaceCapture || grant.ArtifactGitExecutable == "" {
		return proof, errors.New("repair input read requires the current managed Git delegation")
	}
	if err := requireCoordinatorDispatch(tx, grant, assignment.TaskID); err != nil {
		return proof, err
	}
	current, err := readCaptureRepairContext(tx, assignment.TaskID)
	if err != nil || current == nil || *current != frozen {
		return proof, errors.New("repair input differs from the delivered capture context")
	}
	var authorization string
	var prior CaptureRepairInput
	if err := tx.QueryRow(`SELECT request FROM capture_repairs r JOIN findings f ON f.id=r.finding_id
		WHERE r.task_id=? AND r.source_workspace_id=? AND r.evidence_id=? AND r.finding_id=?
		AND f.project_id=? AND f.task_id=? AND f.source_revision=? AND f.status='OPEN'`,
		assignment.TaskID, frozen.SourceWorkspaceID, frozen.EvidenceID, frozen.FindingID, project, frozen.SourceTaskID, frozen.Revision).Scan(&authorization); err != nil || json.Unmarshal([]byte(authorization), &prior) != nil ||
		prior.EvidenceID != frozen.EvidenceID || prior.Revision != frozen.Revision || prior.ReportSHA256 != frozen.ReportSHA256 || prior.Reason != frozen.Reason {
		return proof, errors.New("repair input lacks an exact open finding and authorization")
	}
	review, err := readFailedCaptureReviewSettlement(tx, grant, prior.ReservationID, frozen.EvidenceID)
	if err != nil || review.SettledTurnID == "" || review.Capture != frozen.DirectiveSnapshotCapture || review.ReportSHA256 != frozen.ReportSHA256 {
		return proof, errors.New("repair input lacks the original settled failed review")
	}
	source, capture, err := captureRepairSource(tx, grant, frozen)
	if err != nil {
		return proof, err
	}
	if err := tx.QueryRow(`SELECT w.repository FROM fresh_writer_contexts f
		JOIN workspace_native_writers ww ON ww.reservation_id=f.reservation_id AND ww.assignment_id=? AND ww.task_id=?
		JOIN workspaces w ON w.id=ww.workspace_id AND w.strategy='GIT_WORKTREE' AND w.state='READY'
		WHERE f.outbox_id=? AND f.started_turn_id=? AND f.generation=? AND w.project_id=? AND w.mission_id=?`,
		assignment.ID, assignment.TaskID, outbox, turn, assignment.Generation, project, grant.MissionID).Scan(&proof.Repository); err != nil || proof.Repository != source.Repository {
		return proof, errors.New("repair input lacks the exact fresh writer workspace")
	}
	proof.CommittedPrerequisite = CommittedPrerequisite{TaskID: capture.TaskID, EvidenceID: frozen.EvidenceID,
		Revision: capture.Revision, Path: capture.Path, SHA256: capture.SHA256}
	proof.GitExecutable, proof.GrantVersion, proof.CaptureWorkspaceID = grant.ArtifactGitExecutable, grant.Version, source.ID
	proof.CaptureSHA256 = capture.SHA256
	if capture.ScopeJSON == "" {
		if path != "" && path != capture.Path {
			return CommittedPrerequisiteTarget{}, errors.New("path does not match the rejected known-answer artifact")
		}
		proof.Size, proof.SizeLimitOnly = MaxCommittedPrerequisiteBytes, true
		return proof, nil
	}
	if !grant.AllowOpenEndedGit {
		return CommittedPrerequisiteTarget{}, errors.New("repair input requires the current open-ended Git delegation")
	}
	manifest, err := capture.OpenEndedMeasurement()
	if err != nil {
		return CommittedPrerequisiteTarget{}, err
	}
	for _, file := range manifest.Files {
		if file.Path == path && file.Size <= MaxCommittedPrerequisiteBytes {
			proof.Path, proof.Mode, proof.SHA256, proof.Size = file.Path, file.Mode, file.SHA256, file.Size
			return proof, nil
		}
	}
	return CommittedPrerequisiteTarget{}, errors.New("path does not identify a bounded measured file in the rejected capture")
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
