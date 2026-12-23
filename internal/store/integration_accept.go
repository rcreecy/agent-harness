package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"agent-harness/internal/core"
)

type IntegrationAcceptance struct {
	CandidateID            string `json:"candidate_id"`
	Revision               string `json:"candidate_revision"`
	LeftEvidence           string `json:"left_evidence_id"`
	RightEvidence          string `json:"right_evidence_id,omitempty"`
	VerificationEvidence   string `json:"integration_verification_evidence"`
	ContinuationEvidenceID string `json:"continuation_evidence_id,omitempty"`
}

func (a IntegrationAcceptance) ContinuationEvidence() string {
	if a.ContinuationEvidenceID != "" {
		return a.ContinuationEvidenceID
	}
	if a.RightEvidence != "" {
		return a.RightEvidence
	}
	return a.LeftEvidence
}

// CoordinatorIntegrationContinuation returns the capacity reserved atomically
// with this acceptance under the current grant. Historical acceptance remains
// readable after replacement; its continuation authority does not transfer.
func (s *Store) CoordinatorIntegrationContinuation(grant CoordinatorGrant, id, revision string) (int, string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, "", err
	}
	defer tx.Rollback()
	c, err := integrationAcceptanceCandidate(tx, grant, id, revision)
	if err != nil {
		return 0, "", err
	}
	accepted, err := readIntegrationAcceptance(tx, c)
	if err != nil {
		return 0, "", err
	}
	var capacity int
	var version int
	var session string
	err = tx.QueryRow(`SELECT c.capacity_limit,c.grant_version,c.coordinator_session_id FROM committed_artifact_continuations c
		JOIN committed_artifact_verifications v ON v.task_id=c.task_id AND v.evidence_id=c.evidence_id
		JOIN tasks t ON t.id=c.task_id WHERE t.mission_id=? AND t.state='ACCEPTED' AND v.revision=?
		AND c.evidence_id=? AND c.request_id=?`, c.MissionID, c.Revision, accepted.ContinuationEvidence(),
		ArtifactCapacityRequestID(accepted.ContinuationEvidence())).Scan(&capacity, &version, &session)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "NO_RESERVED_CONTINUATION", nil
	}
	if err != nil {
		return 0, "", err
	}
	if version != grant.Version || session != grant.SessionID {
		return 0, "CONTINUATION_BOUND_TO_PRIOR_GRANT", nil
	}
	if !grant.WorkspaceWriters || capacity < 1 || capacity > grant.MaxConcurrency {
		return 0, "", errors.New("recorded integration continuation exceeds the current grant")
	}
	return capacity, "", nil
}

func readIntegrationAcceptance(tx *sql.Tx, c IntegrationCandidate) (IntegrationAcceptance, error) {
	result := IntegrationAcceptance{CandidateID: c.ID, Revision: c.Revision}
	err := tx.QueryRow(`SELECT left_evidence,COALESCE(right_repair_evidence,right_evidence),verification_evidence,
		CASE WHEN right_repair_evidence IS NOT NULL THEN right_evidence ELSE '' END
		FROM integration_acceptances WHERE candidate_id=?`, c.ID).
		Scan(&result.LeftEvidence, &result.RightEvidence, &result.VerificationEvidence, &result.ContinuationEvidenceID)
	if err == nil && c.RightWorkspace == "" {
		if result.LeftEvidence != result.RightEvidence {
			return IntegrationAcceptance{}, errors.New("single-workspace acceptance has inconsistent stored evidence")
		}
		result.RightEvidence = ""
	}
	return result, err
}

// A repair keeps its protected acceptance on the separately reviewed
// capture. The promoted candidate supplies a new observation of those bytes.
func readIntegrationRepairAcceptance(tx *sql.Tx, c IntegrationCandidate, capture WorkspaceArtifactCapture, size int64) (string, error) {
	var evidenceID string
	err := tx.QueryRow(`SELECT v.evidence_id FROM capture_repair_closeouts z
		JOIN tasks t ON t.id=z.task_id AND t.mission_id=?1 AND t.state='ACCEPTED' AND t.version=?2+1
		JOIN assignments a ON a.task_id=t.id AND a.generation=t.generation AND a.state='RELEASED'
		JOIN committed_artifact_verifications v ON v.task_id=t.id AND v.revision=?3 AND v.blob_sha256=?4 AND v.blob_size=?5
		WHERE z.task_id=?6 AND a.id=?7 AND a.generation=?8
		AND json_extract(z.response,'$.workspace_id')=?9 AND json_extract(z.response,'$.expected_version')=?2
		AND json_extract(z.response,'$.revision')=v.revision AND json_extract(z.response,'$.acceptance_evidence_id')=v.evidence_id`,
		c.MissionID, capture.TaskVersion, capture.Revision, capture.SHA256, size,
		capture.TaskID, capture.AssignmentID, capture.Generation, capture.WorkspaceID).Scan(&evidenceID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	accepted, err := readTaskAcceptance(tx, capture.TaskID, capture.Generation, CommittedArtifactGate)
	if err != nil {
		return "", err
	}
	if accepted.Status != "RECORDED" || accepted.EvidenceID != evidenceID || accepted.Revision != capture.Revision {
		return "", errors.New("integration repair acceptance does not match the protected closeout")
	}
	target := CommittedArtifactVerificationTarget{ProjectID: c.ProjectID, MissionID: c.MissionID, TaskID: capture.TaskID,
		Assignment: core.Assignment{ID: capture.AssignmentID, Generation: capture.Generation}}
	if err := requireCapturedArtifactReview(tx, target); err != nil {
		return "", err
	}
	return evidenceID, nil
}

func integrationAcceptanceCandidate(tx *sql.Tx, grant CoordinatorGrant, id, revision string) (IntegrationCandidate, error) {
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return IntegrationCandidate{}, err
	}
	if !grant.AllowIntegrationAccept || grant.IntegrationTarget == "" || grant.ArtifactGitExecutable == "" {
		return IntegrationCandidate{}, errors.New("integration acceptance requires the current target and Git delegation")
	}
	c, found, err := scanIntegration(tx.QueryRow(`SELECT `+integrationColumns+` FROM integration_candidates WHERE project_id=? AND id=?`, grant.ProjectID, id))
	if err != nil {
		return IntegrationCandidate{}, err
	}
	if !found || c.MissionID != grant.MissionID || c.TargetRef != grant.IntegrationTarget || c.Revision != revision || c.State != "PROMOTED" || c.Evidence == "" {
		return IntegrationCandidate{}, errors.New("integration acceptance requires an exact promoted candidate in the granted mission and target")
	}
	return c, nil
}

func (s *Store) CoordinatorIntegrationAcceptance(grant CoordinatorGrant, id, revision string) (IntegrationCandidate, IntegrationAcceptance, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return IntegrationCandidate{}, IntegrationAcceptance{}, err
	}
	defer tx.Rollback()
	c, err := integrationAcceptanceCandidate(tx, grant, id, revision)
	if err != nil {
		return c, IntegrationAcceptance{}, err
	}
	recorded, err := readIntegrationAcceptance(tx, c)
	if errors.Is(err, sql.ErrNoRows) {
		if err := requireIntegrationPreparation(tx, grant, c); err != nil {
			return c, IntegrationAcceptance{}, err
		}
		return c, IntegrationAcceptance{}, nil
	}
	return c, recorded, err
}

func integrationArtifactInputs(tx *sql.Tx, c IntegrationCandidate) ([]WorkspaceArtifactCapture, error) {
	inputs := make([]WorkspaceArtifactCapture, 0, 2)
	for i, workspace := range []string{c.LeftWorkspace, c.RightWorkspace} {
		if i == 1 && workspace == "" {
			break
		}
		w, err := scanWorkspace(tx.QueryRow(`SELECT `+workspaceColumns+` FROM workspaces WHERE id=? AND project_id=? AND mission_id=?`, workspace, c.ProjectID, c.MissionID))
		if err != nil || (w.BaseRevision != c.TargetRevision && (c.RightWorkspace != "" || c.Revision == c.LeftRevision)) {
			return inputs, errors.New("integration requires the exact captured workspaces at its pinned base")
		}
		captured, found, err := readWorkspaceArtifactCapture(tx, w)
		if err != nil || !found || captured.State != "PRESERVED" || captured.Revision != [2]string{c.LeftRevision, c.RightRevision}[i] ||
			captured.Ref != "refs/agent-harness/candidates/"+workspace {
			return nil, errors.New("integration requires exact preserved artifact handoffs")
		}
		inputs = append(inputs, captured)
	}
	if len(inputs) == 2 && (inputs[0].TaskID == inputs[1].TaskID || inputs[0].AssignmentID == inputs[1].AssignmentID) {
		return inputs, errors.New("integration acceptance requires two distinct assignments and artifact paths")
	}
	if len(inputs) == 2 {
		if err := requireDisjointIntegrationPaths(inputs[0], inputs[1]); err != nil {
			return nil, err
		}
	}
	return inputs, nil
}

func requireDisjointIntegrationPaths(left, right WorkspaceArtifactCapture) error {
	if left.ScopeJSON == "" && right.ScopeJSON == "" {
		if left.Path == right.Path {
			return errors.New("integration acceptance requires two distinct assignments and artifact paths")
		}
		return nil
	}
	paths := func(input WorkspaceArtifactCapture) ([]string, error) {
		if input.ScopeJSON == "" {
			return []string{input.Path}, nil
		}
		measured, err := input.OpenEndedMeasurement()
		if err != nil {
			return nil, err
		}
		paths := make([]string, 0, len(measured.Files))
		for _, file := range measured.Files {
			paths = append(paths, file.Path)
		}
		return paths, nil
	}
	first, err := paths(left)
	if err != nil {
		return err
	}
	second, err := paths(right)
	if err != nil {
		return err
	}
	for _, a := range first {
		for _, b := range second {
			lowerA, lowerB := strings.ToLower(a), strings.ToLower(b)
			if lowerA == lowerB || strings.HasPrefix(lowerA, lowerB+"/") || strings.HasPrefix(lowerB, lowerA+"/") {
				return errors.New("integration acceptance requires disjoint captured artifact paths")
			}
		}
	}
	return nil
}

func (s *Store) CoordinatorIntegratedArtifactInputs(grant CoordinatorGrant, c IntegrationCandidate) ([]WorkspaceArtifactCapture, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	current, err := integrationAcceptanceCandidate(tx, grant, c.ID, c.Revision)
	if err != nil || current != c {
		return nil, errors.New("integration candidate changed before artifact readback")
	}
	return integrationArtifactInputs(tx, c)
}

// AcceptCoordinatorIntegratedArtifacts updates the task gates and creates one
// durable linkage to the verified, operator-promoted revision.
func (s *Store) AcceptCoordinatorIntegratedArtifacts(grant CoordinatorGrant, c IntegrationCandidate,
	observations [2]CommittedArtifactObservation, confirmTarget func() error, continueAfter bool) (IntegrationAcceptance, error) {
	return s.acceptCoordinatorIntegratedArtifacts(grant, c, observations, confirmTarget, continueAfter, nil)
}

// RecoverPromotedArtifactAcceptance is a protected operator recovery. The caller
// holds the promotion, target and original capture refs and verifies unchanged Git entries.
func (s *Store) RecoverPromotedArtifactAcceptance(grant CoordinatorGrant, c, successor IntegrationCandidate,
	observations [2]CommittedArtifactObservation, confirmTarget func() error) (IntegrationAcceptance, error) {
	return s.acceptCoordinatorIntegratedArtifacts(grant, c, observations, confirmTarget, false, &successor)
}

func (s *Store) acceptCoordinatorIntegratedArtifacts(grant CoordinatorGrant, c IntegrationCandidate,
	observations [2]CommittedArtifactObservation, confirmTarget func() error, continueAfter bool, successor *IntegrationCandidate) (IntegrationAcceptance, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return IntegrationAcceptance{}, err
	}
	defer tx.Rollback()
	current, err := integrationAcceptanceCandidate(tx, grant, c.ID, c.Revision)
	if err != nil || current != c {
		return IntegrationAcceptance{}, errors.New("integration candidate changed before artifact acceptance")
	}
	if successor != nil {
		pending, _, err := readRestoreCustody(tx)
		if err != nil || pending {
			return IntegrationAcceptance{}, errors.New("recovery requires reconciled restore custody")
		}
		if err := requireAcceptedIntegrationSuccessor(tx, grant, c, *successor); err != nil {
			return IntegrationAcceptance{}, err
		}
	}
	if result, err := readIntegrationAcceptance(tx, c); !errors.Is(err, sql.ErrNoRows) {
		return result, err
	}
	if err := requireIntegrationPreparation(tx, grant, c); err != nil {
		return IntegrationAcceptance{}, err
	}
	if continueAfter {
		if !grant.WorkspaceWriters || grant.NativeSocket == "" {
			return IntegrationAcceptance{}, errors.New("integration continuation requires a managed native dispatch grant")
		}
		if err := requireCoordinatorDispatch(tx, grant, ""); err != nil {
			return IntegrationAcceptance{}, err
		}
	}
	if confirmTarget == nil {
		return IntegrationAcceptance{}, errors.New("integration acceptance requires a Git target confirmation")
	}
	inputs, err := integrationArtifactInputs(tx, c)
	if err != nil {
		return IntegrationAcceptance{}, err
	}
	var evidence [2]string
	latest := -1
	for i, input := range inputs {
		if successor != nil && input.ScopeJSON != "" {
			return IntegrationAcceptance{}, errors.New("late promotion recovery is limited to known-answer captures")
		}
		observation := observations[i]
		if observation.Revision != c.Revision || observation.Path != input.Path || observation.SHA256 != input.SHA256 {
			return IntegrationAcceptance{}, errors.New("combined revision does not contain the exact preserved artifact bytes")
		}
		evidence[i], err = readIntegrationRepairAcceptance(tx, c, input, observation.Size)
		if err != nil {
			return IntegrationAcceptance{}, err
		}
		if evidence[i] != "" {
			if input.ScopeJSON != "" {
				if err := requireOpenEndedIntegrationAttestation(tx, grant, c, input, observation); err != nil {
					return IntegrationAcceptance{}, err
				}
			}
			continue
		}
		target, err := readCommittedArtifactTarget(tx, c.ProjectID, c.MissionID, input.TaskID)
		if err != nil || target.Version != input.TaskVersion || target.Assignment.ID != input.AssignmentID || target.Assignment.Generation != input.Generation {
			return IntegrationAcceptance{}, errors.New("integration acceptance requires exact pending artifact handoffs")
		}
		if input.ScopeJSON != "" {
			evidence[i], err = recordOpenEndedIntegrationAcceptance(tx, grant, c, input, target, observation)
		} else {
			evidence[i], err = recordCommittedArtifactAcceptance(tx, target, observation, &grant)
		}
		if err != nil {
			return IntegrationAcceptance{}, err
		}
		latest = i
	}
	closedRepairOnly := latest < 0 && len(inputs) == 1 && inputs[0].ScopeJSON != ""
	if latest < 0 && (!closedRepairOnly || continueAfter) {
		return IntegrationAcceptance{}, errors.New("integration acceptance requires at least one pending captured handoff")
	}
	result := IntegrationAcceptance{CandidateID: c.ID, Revision: c.Revision, LeftEvidence: evidence[0], RightEvidence: evidence[1], VerificationEvidence: c.Evidence}
	indexedEvidence := evidence[0]
	var continuationEvidence, rightRepairEvidence string
	if !closedRepairOnly {
		indexedEvidence = evidence[latest]
		continuationEvidence = indexedEvidence
		if result.ContinuationEvidence() != indexedEvidence {
			result.ContinuationEvidenceID = indexedEvidence
			rightRepairEvidence = result.RightEvidence
		}
	}
	// right_evidence indexes the new acceptance for continuation, or the
	// original acceptance when only a protected repair is being integrated.
	if _, err := tx.Exec(`INSERT INTO integration_acceptances(candidate_id,left_evidence,right_evidence,verification_evidence,created_at,right_repair_evidence)
		VALUES(?,?,?,?,?,NULLIF(?,''))`, c.ID, evidence[0], indexedEvidence, c.Evidence,
		time.Now().UTC().Format(time.RFC3339Nano), rightRepairEvidence); err != nil {
		return IntegrationAcceptance{}, err
	}
	if continueAfter {
		if err := recordArtifactContinuation(tx, grant, inputs[latest].TaskID, result.ContinuationEvidence()); err != nil {
			return IntegrationAcceptance{}, err
		}
	}
	if err := insertMissionEvent(tx, c.MissionID, "INTEGRATION_ARTIFACTS_ACCEPTED", map[string]any{
		"project_id": c.ProjectID, "candidate_id": c.ID, "candidate_revision": c.Revision, "verification_evidence": c.Evidence,
		"left_evidence_id": evidence[0], "right_evidence_id": evidence[1], "grant_version": grant.Version, "coordinator_session_id": grant.SessionID,
		"continuation_evidence_id": continuationEvidence,
	}); err != nil {
		return IntegrationAcceptance{}, err
	}
	if successor != nil {
		if err := insertMissionEvent(tx, c.MissionID, "INTEGRATION_ACCEPTANCE_RECOVERED", map[string]any{
			"project_id": c.ProjectID, "candidate_id": c.ID, "candidate_revision": c.Revision,
			"successor_candidate_id": successor.ID, "successor_revision": successor.Revision, "grant_version": grant.Version,
			"authority_source": "operator_cli", "successor_verification_evidence": successor.Evidence,
		}); err != nil {
			return IntegrationAcceptance{}, err
		}
	}
	if err := confirmTarget(); err != nil {
		return IntegrationAcceptance{}, err
	}
	return result, tx.Commit()
}

func requireAcceptedIntegrationSuccessor(tx *sql.Tx, grant CoordinatorGrant, c, successor IntegrationCandidate) error {
	if successor.ID == c.ID || successor.TargetRevision != c.Revision || successor.Revision == c.Revision {
		return errors.New("recovery requires the exact direct successor promotion")
	}
	current, err := integrationAcceptanceCandidate(tx, grant, successor.ID, successor.Revision)
	if err != nil || current != successor {
		return errors.New("successor promotion is outside the current grant or changed")
	}
	accepted, err := readIntegrationAcceptance(tx, successor)
	if err != nil || accepted.VerificationEvidence != successor.Evidence {
		return errors.New("successor promotion lacks exact accepted verification evidence")
	}
	inputs, err := integrationArtifactInputs(tx, successor)
	if err != nil {
		return err
	}
	for i, input := range inputs {
		evidence := [2]string{accepted.LeftEvidence, accepted.RightEvidence}[i]
		var found bool
		if input.ScopeJSON != "" || evidence == "" {
			return errors.New("successor recovery requires known-answer acceptance evidence")
		}
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM committed_artifact_verifications v
			JOIN tasks t ON t.id=v.task_id AND t.state='ACCEPTED' AND t.mission_id=?
			WHERE v.task_id=? AND v.evidence_id=? AND v.revision=? AND v.blob_sha256=?)`,
			successor.MissionID, input.TaskID, evidence, successor.Revision, input.SHA256).Scan(&found); err != nil || !found {
			return errors.New("successor task acceptance is missing or differs from the exact revision")
		}
		record, err := readTaskAcceptance(tx, input.TaskID, input.Generation, CommittedArtifactGate)
		if err != nil || record.Status != "RECORDED" || record.EvidenceID != evidence || record.Revision != successor.Revision {
			return errors.New("successor protected task acceptance changed")
		}
	}
	return nil
}
