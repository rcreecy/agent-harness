package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
)

const CommittedArtifactGate = "COMMITTED_ARTIFACT"

const committedArtifactPathMaxBytes = 512

var errCommittedArtifactPolicyRequired = errors.New("committed artifact gate requires an immutable artifact policy at operator admission")
var errInvalidCommittedArtifactPolicy = errors.New("stored committed artifact policy is invalid")

type committedArtifactPolicy struct {
	Path           string `json:"path"`
	ExpectedSHA256 string `json:"expected_sha256"`
}

// CommittedArtifactVerificationTarget is the exact local handoff the Git reader
// is asked to verify. Acceptance checks that the same handoff is still current.
type CommittedArtifactVerificationTarget struct {
	ProjectID      string          `json:"project_id"`
	MissionID      string          `json:"mission_id"`
	TaskID         string          `json:"task_id"`
	Version        int             `json:"version"`
	Assignment     core.Assignment `json:"assignment"`
	Path           string          `json:"path"`
	ExpectedSHA256 string          `json:"expected_sha256"`
}

// CommittedArtifactObservation contains bounded blob data observed by the
// trusted local Git reader. A worker's report supplies no such observation.
type CommittedArtifactObservation struct {
	Revision string `json:"revision"`
	Path     string `json:"path"`
	SHA256   string `json:"sha256"`
	Size     int64  `json:"size"`
}

type CommittedArtifactHandoff struct {
	TaskID  string `json:"task_id"`
	Version int    `json:"expected_version"`
}

const committedArtifactHandoffBinding = `
	FROM tasks t JOIN missions m ON m.id=t.mission_id
	JOIN assignments a ON a.task_id=t.id AND a.generation=t.generation
	JOIN sessions s ON s.id=a.session_id AND s.project_id=m.project_id AND s.role=t.required_role
	LEFT JOIN committed_artifact_policies p ON p.task_id=t.id
	WHERE m.project_id=?2 AND t.required_gate=?3 AND t.state='VERIFYING' AND a.state='HANDOFF'
	AND s.status IN ('ENROLLED','PROVISIONAL')`

const committedArtifactPolicyColumns = `CASE WHEN length(CAST(p.repo_path AS BLOB))<=?1 THEN p.repo_path END,
	CASE WHEN length(CAST(p.expected_sha256 AS BLOB))=64 THEN p.expected_sha256 END`

// CoordinatorCommittedArtifactHandoffs lists pending verification in the granted
// mission without opening Git or performing any task transition.
func (s *Store) CoordinatorCommittedArtifactHandoffs(grant CoordinatorGrant) ([]CommittedArtifactHandoff, bool, error) {
	const limit = 16
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if err := requireCoordinatorArtifactVerification(tx, grant); err != nil {
		return nil, false, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT t.id,t.version,`+committedArtifactPolicyColumns+committedArtifactHandoffBinding+`
		AND m.id=?4 AND p.task_id IS NOT NULL AND length(CAST(t.id AS BLOB)) BETWEEN 1 AND 256
		ORDER BY t.priority DESC,t.created_at,t.id`, committedArtifactPathMaxBytes, grant.ProjectID, CommittedArtifactGate, grant.MissionID)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var handoffs []CommittedArtifactHandoff
	for rows.Next() {
		var handoff CommittedArtifactHandoff
		var path, digest sql.NullString
		if err := rows.Scan(&handoff.TaskID, &handoff.Version, &path, &digest); err != nil {
			return nil, false, err
		}
		if err := validateCoordinatorIdentifier("task", handoff.TaskID); err != nil || handoff.Version < 1 {
			continue
		}
		if _, err := storedCommittedArtifactPolicy(path, digest); err != nil {
			continue
		}
		if len(handoffs) == limit {
			return handoffs, true, nil
		}
		handoffs = append(handoffs, handoff)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	return handoffs, false, nil
}

func (s *Store) AdmitCommittedArtifactTask(projectID, missionID, objective, role, path, expectedSHA256 string, dependencies []string) (core.Mission, core.Task, error) {
	policy := committedArtifactPolicy{Path: path, ExpectedSHA256: expectedSHA256}
	if err := policy.validate(); err != nil {
		return core.Mission{}, core.Task{}, err
	}
	return s.admitTaskForMission(projectID, missionID, objective, CommittedArtifactGate, role, dependencies, &policy)
}

func (p committedArtifactPolicy) validate() error {
	if len(p.Path) > committedArtifactPathMaxBytes || !utf8.ValidString(p.Path) ||
		strings.ContainsAny(p.Path, "\\:") || strings.IndexFunc(p.Path, unicode.IsControl) >= 0 {
		return errors.New("committed artifact requires a bounded repository-relative Git path with forward slashes")
	}
	for _, part := range strings.Split(p.Path, "/") {
		if part == "" || part == "." || part == ".." {
			return errors.New("committed artifact path contains an empty, dot, or parent component")
		}
	}
	if !reviewDigestPattern.MatchString(p.ExpectedSHA256) {
		return errors.New("committed artifact requires an exact lowercase SHA-256 digest")
	}
	return nil
}

func readCommittedArtifactPolicy(tx *sql.Tx, taskID string) (committedArtifactPolicy, error) {
	var path, digest sql.NullString
	err := tx.QueryRow(`SELECT `+committedArtifactPolicyColumns+` FROM committed_artifact_policies p WHERE p.task_id=?2`, committedArtifactPathMaxBytes, taskID).Scan(&path, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		return committedArtifactPolicy{}, errCommittedArtifactPolicyRequired
	}
	if err != nil {
		return committedArtifactPolicy{}, err
	}
	return storedCommittedArtifactPolicy(path, digest)
}

func storedCommittedArtifactPolicy(path, digest sql.NullString) (committedArtifactPolicy, error) {
	policy := committedArtifactPolicy{Path: path.String, ExpectedSHA256: digest.String}
	if !path.Valid || !digest.Valid || policy.validate() != nil {
		return committedArtifactPolicy{}, errInvalidCommittedArtifactPolicy
	}
	return policy, nil
}

func (s *Store) CommittedArtifactTarget(projectID, taskID string) (CommittedArtifactVerificationTarget, error) {
	return s.committedArtifactTarget(nil, projectID, taskID)
}

func (s *Store) CoordinatorCommittedArtifactTarget(grant CoordinatorGrant, taskID string) (CommittedArtifactVerificationTarget, error) {
	return s.committedArtifactTarget(&grant, grant.ProjectID, taskID)
}

func (s *Store) committedArtifactTarget(grant *CoordinatorGrant, projectID, taskID string) (CommittedArtifactVerificationTarget, error) {
	if err := validateBoundedIdentifier("project", projectID); err != nil {
		return CommittedArtifactVerificationTarget{}, err
	}
	if err := validateBoundedIdentifier("task", taskID); err != nil {
		return CommittedArtifactVerificationTarget{}, err
	}
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return CommittedArtifactVerificationTarget{}, err
	}
	defer tx.Rollback()
	missionID := ""
	if grant != nil {
		if err := requireCoordinatorArtifactVerification(tx, *grant); err != nil {
			return CommittedArtifactVerificationTarget{}, err
		}
		missionID = grant.MissionID
	}
	return readCommittedArtifactTarget(tx, projectID, missionID, taskID)
}

func readCommittedArtifactTarget(tx *sql.Tx, projectID, missionID, taskID string) (CommittedArtifactVerificationTarget, error) {
	var target CommittedArtifactVerificationTarget
	target.ProjectID, target.TaskID = projectID, taskID
	a := &target.Assignment
	a.TaskID, a.State = taskID, "HANDOFF"
	var path, digest sql.NullString
	var policyPresent bool
	err := tx.QueryRow(`SELECT m.id,t.version,a.id,a.session_id,a.generation,p.task_id IS NOT NULL,`+committedArtifactPolicyColumns+committedArtifactHandoffBinding+`
		AND t.id=?4 AND (?5='' OR m.id=?5)`, committedArtifactPathMaxBytes, projectID, CommittedArtifactGate, taskID, missionID).
		Scan(&target.MissionID, &target.Version, &a.ID, &a.SessionID, &a.Generation, &policyPresent, &path, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		return CommittedArtifactVerificationTarget{}, errors.New("task has no verifiable committed artifact handoff in this project")
	}
	if err != nil {
		return CommittedArtifactVerificationTarget{}, err
	}
	if !policyPresent {
		return CommittedArtifactVerificationTarget{}, errCommittedArtifactPolicyRequired
	}
	policy, err := storedCommittedArtifactPolicy(path, digest)
	if err != nil {
		return CommittedArtifactVerificationTarget{}, err
	}
	target.Path, target.ExpectedSHA256 = policy.Path, policy.ExpectedSHA256
	return target, nil
}

// AcceptCommittedArtifact records a deterministic Git observation and releases
// dependents in one transaction. confirmHead must verify that the observed
// revision is still HEAD before the transaction commits.
func (s *Store) AcceptCommittedArtifact(target CommittedArtifactVerificationTarget, observation CommittedArtifactObservation, confirmHead func() error) (string, error) {
	return s.acceptCommittedArtifact(nil, target, observation, confirmHead)
}

// CoordinatorAcceptCommittedArtifact rechecks delegated verification authority
// and the exact handoff in the transaction that commits the observation.
func (s *Store) CoordinatorAcceptCommittedArtifact(grant CoordinatorGrant, target CommittedArtifactVerificationTarget, observation CommittedArtifactObservation, confirmHead func() error) (string, error) {
	return s.acceptCommittedArtifact(&grant, target, observation, confirmHead)
}

func (s *Store) acceptCommittedArtifact(grant *CoordinatorGrant, target CommittedArtifactVerificationTarget, observation CommittedArtifactObservation, confirmHead func() error) (string, error) {
	if target.Version < 1 || confirmHead == nil || !reviewRevisionPattern.MatchString(observation.Revision) ||
		!reviewDigestPattern.MatchString(observation.SHA256) || observation.Size < 0 || observation.Size > MaxArtifactBytes {
		return "", errors.New("committed artifact acceptance requires a bounded Git observation, task version, and HEAD confirmation")
	}
	if err := validateBoundedIdentifier("project", target.ProjectID); err != nil {
		return "", err
	}
	if err := validateBoundedIdentifier("task", target.TaskID); err != nil {
		return "", err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	missionID := ""
	if grant != nil {
		if err := requireCoordinatorArtifactVerification(tx, *grant); err != nil {
			return "", err
		}
		if target.ProjectID != grant.ProjectID || target.MissionID != grant.MissionID {
			return "", errors.New("committed artifact target is outside the granted mission")
		}
		missionID = grant.MissionID
	}
	current, err := readCommittedArtifactTarget(tx, target.ProjectID, missionID, target.TaskID)
	if err != nil {
		return "", err
	}
	if current.Version != target.Version {
		return "", core.ErrStaleVersion
	}
	if current != target {
		return "", errors.New("committed artifact handoff or policy changed")
	}
	if current.Path != observation.Path || current.ExpectedSHA256 != observation.SHA256 {
		return "", errors.New("observed Git blob does not match the committed artifact policy")
	}
	a := current.Assignment
	now := time.Now().UTC().Format(time.RFC3339Nano)
	evidenceID, err := insertEvidence(tx, a, CommittedArtifactGate, "OBSERVED", "PASS", "sha256:"+observation.SHA256, "LOCAL", now)
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(`INSERT INTO committed_artifact_verifications(task_id,evidence_id,revision,blob_sha256,blob_size,verified_at)
		VALUES(?,?,?,?,?,?)`, current.TaskID, evidenceID, observation.Revision, observation.SHA256, observation.Size, now); err != nil {
		return "", err
	}
	payload := map[string]any{"project_id": current.ProjectID, "mission_id": current.MissionID,
		"task_id": current.TaskID, "assignment_id": a.ID, "generation": a.Generation, "evidence_id": evidenceID, "observation": observation}
	addTaskControlGrant(payload, grant)
	if _, err := tx.Exec(`INSERT INTO events(id,kind,task_id,assignment_id,generation,payload,created_at)
		VALUES(?,'COMMITTED_ARTIFACT_VERIFIED',?,?,?,?,?)`, core.NewID(), a.TaskID, a.ID, a.Generation, Marshal(payload), now); err != nil {
		return "", err
	}
	if err := acceptAssignment(tx, &current.ProjectID, a, evidenceID, nil, "", true); err != nil {
		return "", err
	}
	if err := confirmHead(); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return evidenceID, nil
}

func requireCoordinatorArtifactVerification(tx *sql.Tx, grant CoordinatorGrant) error {
	if _, err := requireCoordinatorGrant(tx, grant); err != nil {
		return err
	}
	if grant.ArtifactGitExecutable == "" {
		return errors.New("coordinator grant does not authorize committed artifact verification")
	}
	return validateArtifactGitExecutable(grant.ArtifactGitExecutable)
}

func validateArtifactGitExecutable(path string) error {
	if err := nativecontrol.ValidateExecutable(path); err != nil {
		return errors.New("committed artifact verification requires a clean absolute path to a direct local Git executable")
	}
	return nil
}
