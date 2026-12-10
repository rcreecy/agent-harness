package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"agent-harness/internal/core"
)

var integrationPreparationRef = regexp.MustCompile(`^refs/heads/agent-harness/[A-Za-z0-9][A-Za-z0-9._-]{0,96}$`)

func IsIntegrationPreparationRef(ref string) bool {
	return integrationPreparationRef.MatchString(ref) && !strings.Contains(ref, "..") && !strings.HasSuffix(ref, ".") && !strings.HasSuffix(strings.ToLower(ref), ".lock")
}

func validIntegrationPreparationGrant(grant CoordinatorGrant) bool {
	return grant.IntegrationTarget == "" || (IsIntegrationPreparationRef(grant.IntegrationTarget) && !grant.InitializeMission &&
		!grant.WriterArchiveRecoveryOnly() && !grant.WorkspaceCleanupOnly() && filepath.IsAbs(grant.ArtifactGitExecutable))
}

type IntegrationCandidate struct {
	ID             string `json:"id"`
	ProjectID      string `json:"project_id"`
	MissionID      string `json:"mission_id"`
	RequestID      string `json:"request_id"`
	TargetRef      string `json:"target_ref"`
	TargetRevision string `json:"target_revision"`
	LeftWorkspace  string `json:"left_workspace_id"`
	RightWorkspace string `json:"right_workspace_id"`
	LeftRevision   string `json:"left_revision"`
	RightRevision  string `json:"right_revision"`
	Revision       string `json:"candidate_revision,omitempty"`
	State          string `json:"state"`
	Evidence       string `json:"evidence,omitempty"`
}

func (c IntegrationCandidate) Ref() string { return "refs/agent-harness/integration/" + c.ID }

const integrationColumns = `id,project_id,mission_id,request_id,target_ref,target_revision,left_workspace,right_workspace,
	left_revision,right_revision,candidate_revision,state,evidence`

func scanIntegration(row interface{ Scan(...any) error }) (IntegrationCandidate, bool, error) {
	var c IntegrationCandidate
	err := row.Scan(&c.ID, &c.ProjectID, &c.MissionID, &c.RequestID, &c.TargetRef, &c.TargetRevision, &c.LeftWorkspace,
		&c.RightWorkspace, &c.LeftRevision, &c.RightRevision, &c.Revision, &c.State, &c.Evidence)
	if errors.Is(err, sql.ErrNoRows) {
		return IntegrationCandidate{}, false, nil
	}
	return c, err == nil, err
}

func (s *Store) IntegrationRequest(project, request string) (IntegrationCandidate, bool, error) {
	return scanIntegration(s.db.QueryRow(`SELECT `+integrationColumns+` FROM integration_candidates WHERE project_id=? AND request_id=?`, project, request))
}

func (s *Store) IntegrationCandidate(project, id string) (IntegrationCandidate, bool, error) {
	return scanIntegration(s.db.QueryRow(`SELECT `+integrationColumns+` FROM integration_candidates WHERE project_id=? AND id=?`, project, id))
}

func (s *Store) WithIntegrationRequestLock(project, request string, fn func() error) error {
	return withDispatchProjectionLock(s.path+"/integration/"+project+"/"+request, fn)
}

func (s *Store) WithIntegrationTargetLock(project, target string, fn func() error) error {
	return withDispatchProjectionLock(s.path+"/integration-target/"+project+"/"+strings.ToLower(target), fn)
}

func (s *Store) ReserveIntegrationCandidate(c IntegrationCandidate) (IntegrationCandidate, error) {
	return s.reserveIntegrationCandidate(c, nil)
}

func (s *Store) ReserveCoordinatorIntegrationCandidate(grant CoordinatorGrant, c IntegrationCandidate) (IntegrationCandidate, error) {
	return s.reserveIntegrationCandidate(c, &grant)
}

func requireIntegrationPreparation(tx *sql.Tx, grant CoordinatorGrant, c IntegrationCandidate) error {
	if _, err := requireCoordinatorGrant(tx, grant); err != nil {
		return err
	}
	if grant.IntegrationTarget == "" || grant.ProjectID != c.ProjectID || grant.MissionID != c.MissionID || grant.IntegrationTarget != c.TargetRef || !validIntegrationPreparationGrant(grant) {
		return errors.New("integration candidate is outside the current preparation grant")
	}
	return nil
}

func (s *Store) ValidateIntegrationPreparation(grant CoordinatorGrant, c IntegrationCandidate) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return requireIntegrationPreparation(tx, grant, c)
}

func (s *Store) reserveIntegrationCandidate(c IntegrationCandidate, grant *CoordinatorGrant) (IntegrationCandidate, error) {
	if err := validateBoundedIdentifier("integration request", c.RequestID); err != nil {
		return IntegrationCandidate{}, err
	}
	if c.LeftWorkspace == c.RightWorkspace || c.LeftRevision == c.RightRevision ||
		(c.State != "PENDING" && c.State != "CONFLICT") || (c.State == "PENDING") != (c.Revision != "") {
		return IntegrationCandidate{}, errors.New("invalid integration candidate reservation")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return IntegrationCandidate{}, err
	}
	defer tx.Rollback()
	if grant != nil {
		if err := requireIntegrationPreparation(tx, *grant, c); err != nil {
			return IntegrationCandidate{}, err
		}
	}
	c.ID = core.NewID()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := tx.Exec(`INSERT INTO integration_candidates(`+integrationColumns+`,created_at,updated_at)
		SELECT ?,m.project_id,m.id,?,?,?,?,?,?,?,?,?,'',?,? FROM missions m
		JOIN workspaces a ON a.mission_id=m.id AND a.project_id=m.project_id
		JOIN workspaces b ON b.mission_id=m.id AND b.project_id=m.project_id
		JOIN workspace_candidates ac ON ac.workspace_id=a.id JOIN workspace_candidates bc ON bc.workspace_id=b.id
		WHERE m.project_id=? AND m.id=? AND a.id=? AND b.id=? AND ac.revision=? AND bc.revision=?
		AND ac.state='PRESERVED' AND bc.state='PRESERVED'`, c.ID, c.RequestID, c.TargetRef, c.TargetRevision, c.LeftWorkspace, c.RightWorkspace,
		c.LeftRevision, c.RightRevision, c.Revision, c.State, now, now, c.ProjectID, c.MissionID, c.LeftWorkspace, c.RightWorkspace, c.LeftRevision, c.RightRevision)
	if err != nil {
		return IntegrationCandidate{}, err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return IntegrationCandidate{}, errors.New("integration requires two exact preserved candidates in its mission")
	}
	if err := recordIntegrationEvent(tx, c, grant); err != nil {
		return IntegrationCandidate{}, err
	}
	return c, tx.Commit()
}

func (s *Store) TransitionIntegrationCandidate(c IntegrationCandidate, state, evidence string) (IntegrationCandidate, error) {
	return s.transitionIntegrationCandidate(c, state, evidence, nil)
}

func (s *Store) ConfirmCoordinatorIntegrationCandidate(grant CoordinatorGrant, c IntegrationCandidate) (IntegrationCandidate, error) {
	return s.transitionIntegrationCandidate(c, "READY", "", &grant)
}

func (s *Store) transitionIntegrationCandidate(c IntegrationCandidate, state, evidence string, grant *CoordinatorGrant) (IntegrationCandidate, error) {
	switch {
	case c.State == "PENDING" && state == "READY" && evidence == "":
	case c.State == "READY" && (state == "VERIFIED" || state == "REJECTED" || state == "STALE"):
		if err := validateBoundedIdentifier("integration evidence reference", evidence); err != nil {
			return IntegrationCandidate{}, err
		}
	case c.State == "VERIFIED" && (state == "PROMOTING" || state == "STALE") && evidence == c.Evidence:
	case c.State == "PROMOTING" && (state == "PROMOTED" || state == "STALE") && evidence == c.Evidence:
	case c.State == "PROMOTING" && state == "ABANDONED":
		if err := validateBoundedIdentifier("promotion recovery evidence", evidence); err != nil {
			return IntegrationCandidate{}, err
		}
	default:
		return IntegrationCandidate{}, errors.New("invalid integration state transition")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return IntegrationCandidate{}, err
	}
	defer tx.Rollback()
	if grant != nil {
		if err := requireIntegrationPreparation(tx, *grant, c); err != nil {
			return IntegrationCandidate{}, err
		}
	}
	result, err := tx.Exec(`UPDATE integration_candidates SET state=?,evidence=?,updated_at=?
		WHERE id=? AND project_id=? AND mission_id=? AND target_ref=? AND target_revision=? AND state=? AND candidate_revision=? AND evidence=?`,
		state, evidence, time.Now().UTC().Format(time.RFC3339Nano), c.ID, c.ProjectID, c.MissionID, c.TargetRef, c.TargetRevision, c.State, c.Revision, c.Evidence)
	if err != nil {
		return IntegrationCandidate{}, err
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		return IntegrationCandidate{}, errors.New("integration candidate changed before disposition")
	}
	c.State, c.Evidence = state, evidence
	if err := recordIntegrationEvent(tx, c, grant); err != nil {
		return IntegrationCandidate{}, err
	}
	return c, tx.Commit()
}

func (s *Store) CoordinatorIntegrationCandidates(grant CoordinatorGrant) ([]IntegrationCandidate, bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return nil, false, err
	}
	const limit = 16
	rows, err := tx.Query(`SELECT `+integrationColumns+` FROM integration_candidates WHERE project_id=? AND mission_id=?
		ORDER BY CASE WHEN state IN ('PENDING','PROMOTING') THEN 0 ELSE 1 END, updated_at DESC,id LIMIT ?`, grant.ProjectID, grant.MissionID, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	items := make([]IntegrationCandidate, 0, limit)
	for rows.Next() {
		if len(items) == limit {
			return items, true, nil
		}
		c, _, err := scanIntegration(rows)
		if err != nil {
			return nil, false, err
		}
		items = append(items, c)
	}
	return items, false, rows.Err()
}

type IntegrationInput struct {
	WorkspaceID  string `json:"workspace_id"`
	WorkstreamID string `json:"workstream_id,omitempty"`
	TaskID       string `json:"task_id,omitempty"`
	Revision     string `json:"revision"`
}

func (s *Store) CoordinatorIntegrationInputs(grant CoordinatorGrant, repository, base string) ([]IntegrationInput, bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if err := requireIntegrationPreparation(tx, grant, IntegrationCandidate{ProjectID: grant.ProjectID, MissionID: grant.MissionID, TargetRef: grant.IntegrationTarget}); err != nil {
		return nil, false, err
	}
	const limit = 16
	rows, err := tx.Query(`SELECT w.id,COALESCE(w.workstream_id,''),COALESCE(a.task_id,''),c.revision
		FROM workspaces w JOIN workspace_candidates c ON c.workspace_id=w.id
		LEFT JOIN workspace_artifact_captures a ON a.workspace_id=w.id
		WHERE w.project_id=? AND w.mission_id=? AND w.repository=? COLLATE NOCASE AND w.base_revision=?
		AND c.state='PRESERVED' AND c.revision<>w.base_revision AND c.git_ref='refs/agent-harness/candidates/'||w.id
		ORDER BY c.verified_at DESC,w.id LIMIT ?`, grant.ProjectID, grant.MissionID, repository, base, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	inputs := make([]IntegrationInput, 0, limit)
	for rows.Next() {
		if len(inputs) == limit {
			return inputs, true, nil
		}
		var input IntegrationInput
		if err := rows.Scan(&input.WorkspaceID, &input.WorkstreamID, &input.TaskID, &input.Revision); err != nil {
			return nil, false, err
		}
		inputs = append(inputs, input)
	}
	return inputs, false, rows.Err()
}

func recordIntegrationEvent(tx *sql.Tx, c IntegrationCandidate, grant *CoordinatorGrant) error {
	payload := map[string]any{
		"project_id": c.ProjectID, "candidate_id": c.ID, "target_revision": c.TargetRevision,
		"candidate_revision": c.Revision, "state": c.State, "evidence": c.Evidence, "authority_source": "operator_cli",
	}
	if grant != nil {
		payload["authority_source"] = "operator_delegated_workspace"
		payload["grant_version"] = grant.Version
		payload["coordinator_session_id"] = grant.SessionID
	}
	return insertMissionEvent(tx, c.MissionID, "INTEGRATION_"+c.State, payload)
}
