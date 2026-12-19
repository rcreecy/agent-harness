package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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
	Path           string             `json:"path"`
	ExpectedSHA256 string             `json:"expected_sha256"`
	OpenEnded      *OpenEndedGitScope `json:"open_ended,omitempty"`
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
	OpenEndedScope string          `json:"-"`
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
	TaskID      string `json:"task_id"`
	Version     int    `json:"expected_version"`
	WorkspaceID string `json:"workspace_id,omitempty"`
}

type PendingArtifactContinuation struct {
	TaskID              string `json:"task_id"`
	Version             int    `json:"expected_version"`
	Revision            string `json:"revision"`
	EvidenceID          string `json:"evidence_id"`
	CapacityLimit       int    `json:"capacity_limit,omitempty"`
	IntegrationID       string `json:"integration_candidate_id,omitempty"`
	UnstartedPriorGrant bool   `json:"unstarted_prior_grant,omitempty"`
}

// A previous coordinator may already have acted once a batch was reserved.
// Integration acceptance and legacy single-slot dispatch keep their original
// grant binding. Only unstarted standalone capacity intents can be rebound.
const canRebindArtifactContinuation = `c.grant_version<:current_version AND c.capacity_limit=:current_capacity
	AND c.capacity_limit>0 AND :managed_dispatch
	AND NOT EXISTS(SELECT 1 FROM integration_acceptances i WHERE i.right_evidence=c.evidence_id)
	AND NOT EXISTS(SELECT 1 FROM mission_dispatch_batches b
		WHERE b.project_id=m.project_id AND b.mission_id=m.id AND b.request_id=c.request_id)`

func artifactContinuationGrantArgs(grant CoordinatorGrant) []any {
	return []any{
		sql.Named("current_version", grant.Version), sql.Named("current_capacity", grant.MaxConcurrency),
		sql.Named("managed_dispatch", validWorkspaceWriterGrant(grant) && grant.NativeSocket != ""),
	}
}

func ArtifactContinuationRequestID(evidenceID string) string {
	return fmt.Sprintf("artifact-accepted-%x", sha256.Sum256([]byte(evidenceID)))
}

const artifactCapacityPrefix = "artifact-capacity-"

func IsArtifactCapacityRequest(request string) bool {
	return strings.HasPrefix(request, artifactCapacityPrefix)
}

func ArtifactCapacityRequestID(evidenceID string) string {
	return fmt.Sprintf("%s%x", artifactCapacityPrefix, sha256.Sum256([]byte(evidenceID)))
}

// Existing markers already authorize the deterministic request ID used before
// it became an indexed discovery field.
func (s *Store) backfillArtifactContinuationRequests() error {
	for {
		rows, err := s.db.Query(`SELECT task_id,evidence_id FROM committed_artifact_continuations
			WHERE request_id IS NULL ORDER BY task_id LIMIT 128`)
		if err != nil {
			return err
		}
		type marker struct{ task, evidence string }
		var batch []marker
		for rows.Next() {
			var item marker
			if err := rows.Scan(&item.task, &item.evidence); err != nil {
				rows.Close()
				return err
			}
			batch = append(batch, item)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(batch) == 0 {
			return nil
		}
		for _, item := range batch {
			if _, err := s.db.Exec(`UPDATE committed_artifact_continuations SET request_id=? WHERE task_id=? AND request_id IS NULL`,
				ArtifactContinuationRequestID(item.evidence), item.task); err != nil {
				return err
			}
		}
	}
}

// CoordinatorPendingArtifactContinuations discovers accepted work whose
// combined operation stopped before the first continuation decision.
func (s *Store) CoordinatorPendingArtifactContinuations(grant CoordinatorGrant) ([]PendingArtifactContinuation, bool, error) {
	const limit = 8
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if err := requireCoordinatorDispatch(tx, grant, ""); err != nil {
		mission, bindingErr := requireCoordinatorGrantBinding(tx, grant)
		if !grant.WorkspaceWriters || bindingErr != nil || mission.status != core.MissionCompleted {
			return nil, false, err
		}
	}
	if grant.ArtifactGitExecutable == "" {
		return nil, false, errors.New("artifact continuation discovery requires verification authority")
	}
	rows, err := tx.QueryContext(ctx, `SELECT c.task_id,t.version-1,v.revision,c.evidence_id,c.capacity_limit,COALESCE(i2.id,''),
		c.grant_version<>:current_version FROM committed_artifact_continuations c
		JOIN committed_artifact_verifications v ON v.task_id=c.task_id AND v.evidence_id=c.evidence_id
		JOIN tasks t ON t.id=c.task_id JOIN missions m ON m.id=t.mission_id
		LEFT JOIN integration_acceptances ia ON ia.right_evidence=c.evidence_id
		LEFT JOIN integration_candidates i2 ON i2.id=ia.candidate_id AND i2.project_id=m.project_id AND i2.mission_id=m.id
		WHERE m.project_id=:project AND m.id=:mission
		AND ((c.coordinator_session_id=:session AND c.grant_version=:current_version) OR (`+canRebindArtifactContinuation+`))
		AND t.state='ACCEPTED' AND t.required_gate=:gate AND t.version>1
		AND c.request_id IS NOT NULL AND ((c.capacity_limit=0 AND m.status<>:closed AND NOT EXISTS(SELECT 1 FROM idempotency i
			WHERE i.scope='mission_continue/'||m.id AND i.request_id=c.request_id AND i.payload_hash=:continuation_hash
			AND CASE WHEN length(CAST(i.response AS BLOB))<=16384 AND json_valid(i.response)
				THEN json_extract(i.response,'$.project_id')=:project AND json_extract(i.response,'$.mission_id')=:mission
					AND json_extract(i.response,'$.coordinator_session')=:session
					AND NOT (json_extract(i.response,'$.action')='DISPATCH' AND json_type(i.response,'$.dispatch') IS NULL)
				ELSE 0 END)) OR (c.capacity_limit>0 AND NOT EXISTS(SELECT 1 FROM mission_dispatch_batches b
				WHERE b.project_id=:project AND b.mission_id=:mission AND b.coordinator_session_id=:session AND b.grant_version=:current_version
				AND b.request_id=c.request_id AND b.artifact_evidence_id=c.evidence_id AND b.slot_limit=c.capacity_limit AND b.stop_reason<>'')))
		ORDER BY v.verified_at,c.task_id LIMIT :limit`, append(artifactContinuationGrantArgs(grant),
		sql.Named("project", grant.ProjectID), sql.Named("mission", grant.MissionID), sql.Named("session", grant.SessionID),
		sql.Named("gate", CommittedArtifactGate), sql.Named("closed", core.MissionCompleted),
		sql.Named("continuation_hash", hashMissionContinuation(grant.ProjectID, grant.MissionID)), sql.Named("limit", limit+1))...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var pending []PendingArtifactContinuation
	for rows.Next() {
		var item PendingArtifactContinuation
		if err := rows.Scan(&item.TaskID, &item.Version, &item.Revision, &item.EvidenceID, &item.CapacityLimit, &item.IntegrationID, &item.UnstartedPriorGrant); err != nil {
			return nil, false, err
		}
		if validateCoordinatorIdentifier("task", item.TaskID) != nil || !reviewRevisionPattern.MatchString(item.Revision) ||
			validateCoordinatorIdentifier("evidence", item.EvidenceID) != nil || item.CapacityLimit < 0 || item.CapacityLimit > grant.MaxConcurrency ||
			(item.CapacityLimit > 0 && !grant.WorkspaceWriters) {
			return nil, false, errors.New("invalid persisted artifact continuation")
		}
		if len(pending) == limit {
			return pending, true, nil
		}
		pending = append(pending, item)
	}
	return pending, false, rows.Err()
}

// CoordinatorAcceptedArtifact reads the exact acceptance after a completed
// verification, including when the original MCP reply was lost. The version
// is the original handoff version, and no Git or native runtime is called.
func (s *Store) CoordinatorAcceptedArtifact(grant CoordinatorGrant, taskID string, version int, revision string) (map[string]any, error) {
	if err := validateCoordinatorIdentifier("task", taskID); err != nil {
		return nil, err
	}
	if version < 1 || (revision != "" && !reviewRevisionPattern.MatchString(revision)) {
		return nil, errors.New("artifact continuation requires the handoff version and an optional full Git revision")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return nil, err
	}
	if grant.ArtifactGitExecutable == "" {
		return nil, errors.New("committed artifact verification is unavailable on this grant")
	}
	var generation, acceptedVersion int
	var state string
	err = tx.QueryRowContext(ctx, `SELECT t.generation,t.version,t.state FROM tasks t JOIN missions m ON m.id=t.mission_id
		WHERE t.id=? AND m.project_id=? AND m.id=? AND t.required_gate=?`,
		taskID, grant.ProjectID, grant.MissionID, CommittedArtifactGate).Scan(&generation, &acceptedVersion, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errors.New("no committed artifact task in the granted mission matches the request")
	}
	if err != nil {
		return nil, err
	}
	if state != core.Accepted {
		return nil, nil
	}
	if acceptedVersion-1 != version {
		return nil, core.ErrStaleVersion
	}
	acceptance, err := readTaskAcceptance(tx, taskID, generation, CommittedArtifactGate)
	if err != nil {
		return nil, err
	}
	if acceptance.Status != "RECORDED" || (revision != "" && acceptance.Revision != revision) {
		return nil, errors.New("recorded artifact acceptance does not match the exact handoff and revision")
	}
	var capacity int
	err = tx.QueryRowContext(ctx, `SELECT c.capacity_limit FROM committed_artifact_continuations c
		JOIN tasks t ON t.id=c.task_id JOIN missions m ON m.id=t.mission_id
		WHERE c.task_id=:task AND c.evidence_id=:evidence
		AND ((c.coordinator_session_id=:session AND c.grant_version=:current_version) OR (`+canRebindArtifactContinuation+`))
		AND NOT EXISTS(SELECT 1 FROM integration_acceptances i WHERE i.right_evidence=c.evidence_id)`,
		append(artifactContinuationGrantArgs(grant), sql.Named("task", taskID),
			sql.Named("evidence", acceptance.EvidenceID), sql.Named("session", grant.SessionID))...).Scan(&capacity)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errors.New("the recorded artifact was accepted without continuation authority under this grant")
	}
	if err != nil {
		return nil, err
	}
	result := map[string]any{"task_id": taskID, "state": core.Accepted, "evidence_id": acceptance.EvidenceID,
		"revision": acceptance.Revision, "assurance": acceptance.Assurance}
	if capacity > 0 {
		if !grant.WorkspaceWriters || capacity > grant.MaxConcurrency {
			return nil, errors.New("recorded artifact capacity exceeds the current grant")
		}
		result["capacity_limit"] = capacity
	}
	return result, nil
}

// CoordinatorCompletedArtifactContinuation recovers a recorded decision on
// a completed mission, where the regular actuator no longer accepts requests.
func (s *Store) CoordinatorCompletedArtifactContinuation(grant CoordinatorGrant, requestID string) (map[string]any, error) {
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	mission, err := requireCoordinatorGrantBinding(tx, grant)
	if err != nil || mission.status != core.MissionCompleted {
		return nil, err
	}
	var raw string
	err = tx.QueryRow(`SELECT response FROM idempotency WHERE scope=? AND request_id=? AND payload_hash=?
		AND length(CAST(response AS BLOB))<=16384`, "mission_continue/"+grant.MissionID, requestID,
		hashMissionContinuation(grant.ProjectID, grant.MissionID)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return map[string]any{"mission_state": core.MissionCompleted}, nil
	}
	if err != nil {
		return nil, err
	}
	var decision map[string]any
	if json.Unmarshal([]byte(raw), &decision) != nil || decision["project_id"] != grant.ProjectID ||
		decision["mission_id"] != grant.MissionID || decision["coordinator_session"] != grant.SessionID {
		return nil, errors.New("recorded artifact continuation could not be verified")
	}
	if decision["action"] == "DISPATCH" && decision["dispatch"] == nil {
		found, err := recoverMissionDispatch(tx, grant.ProjectID, MissionDispatch{
			MissionID: grant.MissionID, RequestID: requestID, Coordinator: grant.SessionID,
		})
		if err != nil || found == nil {
			return nil, errors.New("completed mission has an unconfirmed artifact dispatch")
		}
		decision["dispatch"] = map[string]any{"project_id": grant.ProjectID, "mission_id": grant.MissionID,
			"limit": 1, "considered": 1, "results": []map[string]any{found}}
	}
	return map[string]any{"ok": true, "operation": "mission_continue", "decision": decision}, nil
}

const committedArtifactHandoffBinding = `
	FROM tasks t JOIN missions m ON m.id=t.mission_id
	JOIN assignments a ON a.task_id=t.id AND a.generation=t.generation
	JOIN sessions s ON s.id=a.session_id AND s.project_id=m.project_id AND s.role=t.required_role
	LEFT JOIN committed_artifact_policies p ON p.task_id=t.id
	WHERE m.project_id=?2 AND t.required_gate=?3 AND t.state='VERIFYING' AND a.state='HANDOFF'
	AND s.status IN ('ENROLLED','PROVISIONAL')`

const committedArtifactPolicyColumns = `CASE WHEN length(CAST(p.repo_path AS BLOB))<=?1 THEN p.repo_path END,
	CASE WHEN length(CAST(p.expected_sha256 AS BLOB)) IN (0,64) THEN p.expected_sha256 END,
	CASE WHEN length(CAST(p.open_ended_scope AS BLOB))<=4096 THEN p.open_ended_scope WHEN p.open_ended_scope IS NOT NULL THEN '' END`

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
	rows, err := tx.QueryContext(ctx, `SELECT t.id,t.version,COALESCE((SELECT w.id FROM workspace_native_writers ww JOIN workspaces w ON w.id=ww.workspace_id
		WHERE ww.assignment_id=a.id AND w.project_id=m.project_id AND w.mission_id=m.id AND w.state='READY'),''),`+committedArtifactPolicyColumns+committedArtifactHandoffBinding+`
		AND m.id=?4 AND p.task_id IS NOT NULL AND length(CAST(t.id AS BLOB)) BETWEEN 1 AND 256
		ORDER BY t.priority DESC,t.created_at,t.id`, committedArtifactPathMaxBytes, grant.ProjectID, CommittedArtifactGate, grant.MissionID)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var handoffs []CommittedArtifactHandoff
	for rows.Next() {
		var handoff CommittedArtifactHandoff
		var path, digest, scope sql.NullString
		if err := rows.Scan(&handoff.TaskID, &handoff.Version, &handoff.WorkspaceID, &path, &digest, &scope); err != nil {
			return nil, false, err
		}
		if err := validateCoordinatorIdentifier("task", handoff.TaskID); err != nil || handoff.Version < 1 {
			continue
		}
		if _, err := storedCommittedArtifactPolicy(path, digest, scope); err != nil {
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
	if p.OpenEnded != nil {
		if p.Path != "" || p.ExpectedSHA256 != "" {
			return errors.New("open-ended Git scope cannot include a known-answer path or digest")
		}
		return p.OpenEnded.validate()
	}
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

func insertCommittedArtifactPolicy(tx *sql.Tx, taskID string, policy committedArtifactPolicy) error {
	var scope any
	if policy.OpenEnded != nil {
		for _, check := range append(slices.Clone(policy.OpenEnded.Checks), policy.OpenEnded.IntegrationChecks...) {
			for _, peer := range check.PeerTasks {
				var scoped bool
				if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM tasks t JOIN tasks p ON p.mission_id=t.mission_id
					WHERE t.id=? AND p.id=? AND p.id<>t.id AND p.required_gate=?)`, taskID, peer, CommittedArtifactGate).Scan(&scoped); err != nil {
					return err
				}
				if !scoped {
					return errors.New("behavioral check peer must be another artifact task in this mission")
				}
				if check.Basis == "DEPENDENCY_AWARE" {
					if _, err := readReviewPeerBinding(tx, taskID, peer, false); err != nil {
						return err
					}
				}
			}
		}
		scope = Marshal(policy.OpenEnded)
	}
	_, err := tx.Exec(`INSERT INTO committed_artifact_policies(task_id,repo_path,expected_sha256,open_ended_scope) VALUES(?,?,?,?)`,
		taskID, policy.Path, policy.ExpectedSHA256, scope)
	return err
}

func readCommittedArtifactPolicy(tx *sql.Tx, taskID string) (committedArtifactPolicy, error) {
	var path, digest, scope sql.NullString
	err := tx.QueryRow(`SELECT `+committedArtifactPolicyColumns+` FROM committed_artifact_policies p WHERE p.task_id=?2`, committedArtifactPathMaxBytes, taskID).Scan(&path, &digest, &scope)
	if errors.Is(err, sql.ErrNoRows) {
		return committedArtifactPolicy{}, errCommittedArtifactPolicyRequired
	}
	if err != nil {
		return committedArtifactPolicy{}, err
	}
	return storedCommittedArtifactPolicy(path, digest, scope)
}

func storedCommittedArtifactPolicy(path, digest, scope sql.NullString) (committedArtifactPolicy, error) {
	policy := committedArtifactPolicy{Path: path.String, ExpectedSHA256: digest.String}
	if scope.Valid {
		if json.Unmarshal([]byte(scope.String), &policy.OpenEnded) != nil || policy.OpenEnded == nil ||
			Marshal(policy.OpenEnded) != scope.String {
			return committedArtifactPolicy{}, errInvalidCommittedArtifactPolicy
		}
	}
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
	var path, digest, scope sql.NullString
	var policyPresent bool
	err := tx.QueryRow(`SELECT m.id,t.version,a.id,a.session_id,a.generation,p.task_id IS NOT NULL,`+committedArtifactPolicyColumns+committedArtifactHandoffBinding+`
		AND t.id=?4 AND (?5='' OR m.id=?5)`, committedArtifactPathMaxBytes, projectID, CommittedArtifactGate, taskID, missionID).
		Scan(&target.MissionID, &target.Version, &a.ID, &a.SessionID, &a.Generation, &policyPresent, &path, &digest, &scope)
	if errors.Is(err, sql.ErrNoRows) {
		return CommittedArtifactVerificationTarget{}, errors.New("task has no verifiable committed artifact handoff in this project")
	}
	if err != nil {
		return CommittedArtifactVerificationTarget{}, err
	}
	if !policyPresent {
		return CommittedArtifactVerificationTarget{}, errCommittedArtifactPolicyRequired
	}
	policy, err := storedCommittedArtifactPolicy(path, digest, scope)
	if err != nil {
		return CommittedArtifactVerificationTarget{}, err
	}
	if policy.OpenEnded != nil {
		target.OpenEndedScope = scope.String
	}
	target.Path, target.ExpectedSHA256 = policy.Path, policy.ExpectedSHA256
	return target, nil
}

// AcceptCommittedArtifact records a deterministic Git observation and releases
// dependents in one transaction. confirmHead must verify that the observed
// revision is still HEAD before the transaction commits.
func (s *Store) AcceptCommittedArtifact(target CommittedArtifactVerificationTarget, observation CommittedArtifactObservation, confirmHead func() error) (string, error) {
	return s.acceptCommittedArtifact(nil, target, observation, confirmHead, false)
}

// CoordinatorAcceptCommittedArtifact rechecks delegated verification authority
// and the exact handoff in the transaction that commits the observation.
func (s *Store) CoordinatorAcceptCommittedArtifact(grant CoordinatorGrant, target CommittedArtifactVerificationTarget, observation CommittedArtifactObservation, confirmHead func() error) (string, error) {
	return s.acceptCommittedArtifact(&grant, target, observation, confirmHead, false)
}

func (s *Store) CoordinatorAcceptArtifactForContinuation(grant CoordinatorGrant, target CommittedArtifactVerificationTarget, observation CommittedArtifactObservation, confirmHead func() error) (string, error) {
	return s.acceptCommittedArtifact(&grant, target, observation, confirmHead, true)
}

func (s *Store) acceptCommittedArtifact(grant *CoordinatorGrant, target CommittedArtifactVerificationTarget, observation CommittedArtifactObservation, confirmHead func() error, continuation bool) (string, error) {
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
		if continuation {
			if err := requireCoordinatorDispatch(tx, *grant, target.TaskID); err != nil {
				return "", err
			}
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
	evidenceID, err := recordCommittedArtifactAcceptance(tx, current, observation, grant)
	if err != nil {
		return "", err
	}
	if continuation {
		if err := recordArtifactContinuation(tx, *grant, current.TaskID, evidenceID); err != nil {
			return "", err
		}
	}
	if err := confirmHead(); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return evidenceID, nil
}

func recordArtifactContinuation(tx *sql.Tx, grant CoordinatorGrant, taskID, evidenceID string) error {
	capacity := 0
	request := ArtifactContinuationRequestID(evidenceID)
	if grant.WorkspaceWriters {
		capacity = grant.MaxConcurrency
		request = ArtifactCapacityRequestID(evidenceID)
	}
	_, err := tx.Exec(`INSERT INTO committed_artifact_continuations(task_id,evidence_id,coordinator_session_id,grant_version,request_id,capacity_limit)
		VALUES(?,?,?,?,?,?)`, taskID, evidenceID, grant.SessionID, grant.Version, request, capacity)
	return err
}

func artifactCapacityAuthorized(tx *sql.Tx, grant CoordinatorGrant, request string, limit int, evidence string) error {
	var task, owner string
	var version int
	err := tx.QueryRow(`SELECT c.task_id,c.coordinator_session_id,c.grant_version FROM committed_artifact_continuations c
		JOIN committed_artifact_verifications v ON v.task_id=c.task_id AND v.evidence_id=c.evidence_id
		JOIN tasks t ON t.id=c.task_id JOIN missions m ON m.id=t.mission_id
		WHERE m.project_id=:project AND m.id=:mission AND t.state='ACCEPTED' AND t.required_gate=:gate
		AND c.request_id=:request AND c.capacity_limit=:limit AND c.evidence_id=:evidence
		AND ((c.coordinator_session_id=:session AND c.grant_version=:current_version) OR (`+canRebindArtifactContinuation+`))`,
		append(artifactContinuationGrantArgs(grant), sql.Named("project", grant.ProjectID), sql.Named("mission", grant.MissionID),
			sql.Named("gate", CommittedArtifactGate), sql.Named("request", request), sql.Named("limit", limit),
			sql.Named("evidence", evidence), sql.Named("session", grant.SessionID))...).Scan(&task, &owner, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("artifact capacity request has no matching accepted continuation")
	}
	if err != nil || version == grant.Version {
		return err
	}
	// This transaction also creates the first batch. A failure to reserve
	// leaves the previous grant and its audit history intact.
	result, err := tx.Exec(`UPDATE committed_artifact_continuations SET coordinator_session_id=?,grant_version=?
		WHERE task_id=? AND evidence_id=? AND coordinator_session_id=? AND grant_version=?`,
		grant.SessionID, grant.Version, task, evidence, owner, version)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errors.New("prior artifact continuation changed before reservation")
	}
	_, err = tx.Exec(`INSERT INTO events(id,kind,task_id,payload,created_at)
		VALUES(?,'ARTIFACT_CONTINUATION_REBOUND',?,?,?)`, core.NewID(), task, Marshal(map[string]any{
		"project_id": grant.ProjectID, "mission_id": grant.MissionID, "evidence_id": evidence, "request_id": request,
		"prior_session_id": owner, "prior_grant_version": version, "coordinator_session_id": grant.SessionID, "grant_version": grant.Version,
	}), time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

func recordCommittedArtifactAcceptance(tx *sql.Tx, current CommittedArtifactVerificationTarget, observation CommittedArtifactObservation, grant *CoordinatorGrant) (string, error) {
	repair, err := readCaptureRepairContext(tx, current.TaskID)
	if err != nil {
		return "", err
	}
	if repair != nil {
		return "", errors.New("repair acceptance requires protected capture repair closeout")
	}
	return recordVerifiedCommittedArtifactAcceptance(tx, current, observation, grant)
}

func recordVerifiedCommittedArtifactAcceptance(tx *sql.Tx, current CommittedArtifactVerificationTarget,
	observation CommittedArtifactObservation, grant *CoordinatorGrant,
) (string, error) {
	if !reviewRevisionPattern.MatchString(observation.Revision) || observation.Size < 0 || observation.Size > MaxArtifactBytes {
		return "", errors.New("committed artifact requires a bounded exact Git observation")
	}
	if current.OpenEndedScope != "" {
		return "", errors.New("open-ended Git acceptance requires exact reviewed candidate verification")
	}
	if current.Path != observation.Path || current.ExpectedSHA256 != observation.SHA256 {
		return "", errors.New("observed Git blob does not match the committed artifact policy")
	}
	if err := requireFreshCaptureForAcceptance(tx, current); err != nil {
		return "", err
	}
	if err := requireCapturedArtifactReview(tx, current); err != nil {
		return "", err
	}
	return recordArtifactVerification(tx, current, observation, grant)
}

func recordArtifactVerification(tx *sql.Tx, current CommittedArtifactVerificationTarget,
	observation CommittedArtifactObservation, grant *CoordinatorGrant) (string, error) {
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
	return evidenceID, nil
}

func requireFreshCaptureForAcceptance(tx *sql.Tx, target CommittedArtifactVerificationTarget) error {
	var unsettled bool
	err := tx.QueryRow(`SELECT EXISTS(
		SELECT 1 FROM workspace_native_writers w
		JOIN fresh_writer_contexts f ON f.reservation_id=w.reservation_id
		WHERE w.assignment_id=? AND w.task_id=?
		AND NOT EXISTS (SELECT 1 FROM workspace_artifact_captures c
			JOIN workspace_candidates g ON g.workspace_id=c.workspace_id
			WHERE c.workspace_id=w.workspace_id AND c.task_id=w.task_id AND c.assignment_id=w.assignment_id
			AND c.generation=? AND f.generation=c.generation AND c.path=? AND c.sha256=?
			AND g.state='PRESERVED' AND f.started_turn_id IS NOT NULL AND f.settled_turn_id=f.started_turn_id))`,
		target.Assignment.ID, target.TaskID, target.Assignment.Generation, target.Path, target.ExpectedSHA256).Scan(&unsettled)
	if err != nil {
		return err
	}
	if unsettled {
		return errors.New("fresh committed artifact acceptance requires a preserved capture settled on its exact native turn")
	}
	return nil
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
