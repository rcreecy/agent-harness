package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type IntegrationAcceptance struct {
	CandidateID          string `json:"candidate_id"`
	Revision             string `json:"candidate_revision"`
	LeftEvidence         string `json:"left_evidence_id"`
	RightEvidence        string `json:"right_evidence_id,omitempty"`
	VerificationEvidence string `json:"integration_verification_evidence"`
}

func (a IntegrationAcceptance) ContinuationEvidence() string {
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
	err := tx.QueryRow(`SELECT left_evidence,right_evidence,verification_evidence FROM integration_acceptances WHERE candidate_id=?`, c.ID).
		Scan(&result.LeftEvidence, &result.RightEvidence, &result.VerificationEvidence)
	if err == nil && c.RightWorkspace == "" {
		if result.LeftEvidence != result.RightEvidence {
			return IntegrationAcceptance{}, errors.New("single-workspace acceptance has inconsistent stored evidence")
		}
		result.RightEvidence = ""
	}
	return result, err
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
	if len(inputs) == 2 && (inputs[0].TaskID == inputs[1].TaskID || inputs[0].AssignmentID == inputs[1].AssignmentID || inputs[0].Path == inputs[1].Path) {
		return inputs, errors.New("integration acceptance requires two distinct assignments and artifact paths")
	}
	return inputs, nil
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
	for i, input := range inputs {
		observation := observations[i]
		if observation.Revision != c.Revision || observation.Path != input.Path || observation.SHA256 != input.SHA256 {
			return IntegrationAcceptance{}, errors.New("combined revision does not contain the exact preserved artifact bytes")
		}
		target, err := readCommittedArtifactTarget(tx, c.ProjectID, c.MissionID, input.TaskID)
		if err != nil || target.Version != input.TaskVersion || target.Assignment.ID != input.AssignmentID || target.Assignment.Generation != input.Generation {
			return IntegrationAcceptance{}, errors.New("integration acceptance requires exact pending artifact handoffs")
		}
		evidence[i], err = recordCommittedArtifactAcceptance(tx, target, observation, &grant)
		if err != nil {
			return IntegrationAcceptance{}, err
		}
	}
	result := IntegrationAcceptance{c.ID, c.Revision, evidence[0], evidence[1], c.Evidence}
	// Keep the legacy right-evidence index as the continuation lookup for
	// either arity. The single-input row references its one real evidence.
	if _, err := tx.Exec(`INSERT INTO integration_acceptances(candidate_id,left_evidence,right_evidence,verification_evidence,created_at)
		VALUES(?,?,?,?,?)`, c.ID, evidence[0], result.ContinuationEvidence(), c.Evidence, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return IntegrationAcceptance{}, err
	}
	if continueAfter {
		if err := recordArtifactContinuation(tx, grant, inputs[len(inputs)-1].TaskID, result.ContinuationEvidence()); err != nil {
			return IntegrationAcceptance{}, err
		}
	}
	if err := insertMissionEvent(tx, c.MissionID, "INTEGRATION_ARTIFACTS_ACCEPTED", map[string]any{
		"project_id": c.ProjectID, "candidate_id": c.ID, "candidate_revision": c.Revision, "verification_evidence": c.Evidence,
		"left_evidence_id": evidence[0], "right_evidence_id": evidence[1], "grant_version": grant.Version, "coordinator_session_id": grant.SessionID,
	}); err != nil {
		return IntegrationAcceptance{}, err
	}
	if err := confirmTarget(); err != nil {
		return IntegrationAcceptance{}, err
	}
	return result, tx.Commit()
}
