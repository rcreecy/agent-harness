package store

import (
	"context"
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

func validIntegrationCheckGrant(grant CoordinatorGrant) bool {
	if grant.IntegrationRecipePath == "" && grant.IntegrationRecipeSHA256 == "" {
		return true
	}
	return grant.IntegrationTarget != "" && len(grant.IntegrationRecipePath) <= 4096 &&
		filepath.IsAbs(grant.IntegrationRecipePath) && validObservationDigest(grant.IntegrationRecipeSHA256)
}

type IntegrationCandidate struct {
	ID             string `json:"id"`
	ProjectID      string `json:"project_id"`
	MissionID      string `json:"mission_id"`
	RequestID      string `json:"request_id"`
	TargetRef      string `json:"target_ref"`
	TargetRevision string `json:"target_revision"`
	LeftWorkspace  string `json:"left_workspace_id"`
	RightWorkspace string `json:"right_workspace_id,omitempty"`
	LeftRevision   string `json:"left_revision"`
	RightRevision  string `json:"right_revision,omitempty"`
	Revision       string `json:"candidate_revision,omitempty"`
	State          string `json:"state"`
	Evidence       string `json:"evidence,omitempty"`
}

type IntegrationCheckEvidence struct {
	ID               string `json:"id"`
	CandidateID      string `json:"candidate_id"`
	Revision         string `json:"candidate_revision"`
	RecipeSHA256     string `json:"recipe_sha256"`
	ExecutableSHA256 string `json:"executable_sha256"`
	ExitCode         int    `json:"exit_code"`
	DurationMs       int64  `json:"duration_ms"`
	RecordedAt       string `json:"recorded_at"`
}

type IntegrationCandidateReadback struct {
	IntegrationCandidate
	ObservedCheck *IntegrationCheckEvidence `json:"observed_check,omitempty"`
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
	if err == nil && c.RightWorkspace == c.LeftWorkspace && c.RightRevision == "" {
		// Single-input rows retain the existing non-null foreign key by
		// referencing the one real workspace in both storage slots.
		c.RightWorkspace = ""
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
	if c.LeftWorkspace == "" || c.LeftRevision == "" || c.LeftWorkspace == c.RightWorkspace || c.LeftRevision == c.RightRevision ||
		(c.State != "PENDING" && c.State != "CONFLICT") || (c.State == "PENDING") != (c.Revision != "") {
		return IntegrationCandidate{}, errors.New("invalid integration candidate reservation")
	}
	rightWorkspace, rightRevision := c.RightWorkspace, c.RightRevision
	if c.RightWorkspace == "" {
		if c.RightRevision != "" || (c.State == "PENDING" && c.Revision == c.TargetRevision) {
			return IntegrationCandidate{}, errors.New("invalid single-workspace integration revision")
		}
		rightWorkspace, rightRevision = c.LeftWorkspace, c.LeftRevision
	} else if c.RightRevision == "" {
		return IntegrationCandidate{}, errors.New("two-workspace integration requires both preserved revisions")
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
		AND ac.state='PRESERVED' AND bc.state='PRESERVED'`, c.ID, c.RequestID, c.TargetRef, c.TargetRevision, c.LeftWorkspace, rightWorkspace,
		c.LeftRevision, c.RightRevision, c.Revision, c.State, now, now, c.ProjectID, c.MissionID, c.LeftWorkspace, rightWorkspace, c.LeftRevision, rightRevision)
	if err != nil {
		return IntegrationCandidate{}, err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return IntegrationCandidate{}, errors.New("integration requires exact preserved candidates in its mission")
	}
	if err := recordIntegrationEvent(tx, c, grant, nil); err != nil {
		return IntegrationCandidate{}, err
	}
	return c, tx.Commit()
}

func (s *Store) TransitionIntegrationCandidate(c IntegrationCandidate, state, evidence string) (IntegrationCandidate, error) {
	return s.transitionIntegrationCandidate(c, state, evidence, nil, nil, nil)
}

func (s *Store) ConfirmCoordinatorIntegrationCandidate(grant CoordinatorGrant, c IntegrationCandidate) (IntegrationCandidate, error) {
	return s.transitionIntegrationCandidate(c, "READY", "", &grant, nil, nil)
}

func (s *Store) RecordIntegrationCheck(c IntegrationCandidate, state string, check IntegrationCheckEvidence) (IntegrationCandidate, error) {
	return s.recordIntegrationCheck(c, state, check, nil)
}

func (s *Store) RecordCoordinatorIntegrationCheck(grant CoordinatorGrant, c IntegrationCandidate, state string, check IntegrationCheckEvidence) (IntegrationCandidate, error) {
	return s.recordIntegrationCheck(c, state, check, &grant)
}

func (s *Store) IntegrationCheckObligation(c IntegrationCandidate) (string, error) {
	var path string
	var exists bool
	err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='integration_check_leases')`).Scan(&exists)
	if err != nil || !exists {
		return "", err
	}
	err = s.db.QueryRow(`SELECT l.snapshot_path FROM integration_check_leases l JOIN integration_candidates c ON c.id=l.candidate_id
		WHERE c.project_id=? AND c.mission_id=? AND c.id=? AND c.candidate_revision=?`, c.ProjectID, c.MissionID, c.ID, c.Revision).Scan(&path)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return path, err
}

func (s *Store) ReserveIntegrationCheckExecution(c IntegrationCandidate, recipe, path string, grant *CoordinatorGrant) (string, error) {
	if !validObservationDigest(recipe) || !filepath.IsAbs(path) || len(path) > 4096 {
		return "", errors.New("invalid integration check execution identity")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if grant != nil {
		if err := requireIntegrationPreparation(tx, *grant, c); err != nil {
			return "", err
		}
		if grant.IntegrationRecipeSHA256 != recipe {
			return "", errors.New("requested recipe is outside the current integration grant")
		}
	} else if err := rejectUnscopedOpenEndedCheck(tx, c); err != nil {
		return "", err
	}
	id := core.NewID()
	result, err := tx.Exec(`INSERT INTO integration_check_leases(candidate_id,operation_id,recipe_sha256,snapshot_path,created_at)
		SELECT id,?,?,?,? FROM integration_candidates WHERE id=? AND project_id=? AND mission_id=? AND candidate_revision=? AND state='READY'`,
		id, recipe, path, time.Now().UTC().Format(time.RFC3339Nano), c.ID, c.ProjectID, c.MissionID, c.Revision)
	if err != nil {
		return "", err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return "", errors.New("integration check candidate is no longer ready")
	}
	return id, tx.Commit()
}

func (s *Store) ReleaseIntegrationCheckExecution(c IntegrationCandidate, operation string) error {
	result, err := s.db.Exec(`DELETE FROM integration_check_leases WHERE candidate_id=? AND operation_id=?`, c.ID, operation)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errors.New("integration check execution reservation changed")
	}
	return nil
}

func (s *Store) ReconcileIntegrationCheckExecution(c IntegrationCandidate, snapshot string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.Exec(`DELETE FROM integration_check_leases WHERE candidate_id=? AND snapshot_path=?
		AND EXISTS(SELECT 1 FROM integration_candidates WHERE id=? AND project_id=? AND mission_id=? AND candidate_revision=?)`,
		c.ID, snapshot, c.ID, c.ProjectID, c.MissionID, c.Revision)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errors.New("integration check execution reservation changed before reconciliation")
	}
	if err := insertMissionEvent(tx, c.MissionID, "INTEGRATION_CHECK_RECONCILED", map[string]any{
		"project_id": c.ProjectID, "candidate_id": c.ID, "candidate_revision": c.Revision,
		"authority_source": "operator_cli", "disposition": "operator_attested_quiescence_and_observed_absence",
	}); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) recordIntegrationCheck(c IntegrationCandidate, state string, check IntegrationCheckEvidence, grant *CoordinatorGrant) (IntegrationCandidate, error) {
	if c.State != "READY" || (state != "VERIFIED" && state != "REJECTED" && state != "STALE") ||
		(state == "REJECTED") != (check.ExitCode != 0) || !validObservationDigest(check.RecipeSHA256) ||
		!validObservationDigest(check.ExecutableSHA256) || check.DurationMs < 0 || check.DurationMs > 75000 {
		return IntegrationCandidate{}, errors.New("invalid observed integration check")
	}
	check.ID, check.CandidateID, check.Revision = core.NewID(), c.ID, c.Revision
	check.RecordedAt = time.Now().UTC().Format(time.RFC3339Nano)
	return s.transitionIntegrationCandidate(c, state, check.ID, grant, &check, nil)
}

func validObservationDigest(value string) bool {
	return len(value) == 64 && strings.IndexFunc(value, func(r rune) bool {
		return !strings.ContainsRune("0123456789abcdef", r)
	}) < 0
}

func (s *Store) IntegrationCheckEvidence(c IntegrationCandidate) (IntegrationCheckEvidence, bool, error) {
	return readIntegrationCheckEvidence(s.db, c)
}

func readIntegrationCheckEvidence(db interface{ QueryRow(string, ...any) *sql.Row }, c IntegrationCandidate) (IntegrationCheckEvidence, bool, error) {
	var check IntegrationCheckEvidence
	var exists bool
	err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='integration_check_evidence')`).Scan(&exists)
	if err != nil || !exists {
		return check, false, err
	}
	err = db.QueryRow(`SELECT e.id,e.candidate_id,e.candidate_revision,e.recipe_sha256,e.executable_sha256,e.exit_code,e.duration_ms,e.recorded_at
		FROM integration_check_evidence e JOIN integration_candidates c ON c.id=e.candidate_id
		WHERE c.project_id=? AND c.mission_id=? AND c.id=? AND e.candidate_revision=?`, c.ProjectID, c.MissionID, c.ID, c.Revision).
		Scan(&check.ID, &check.CandidateID, &check.Revision, &check.RecipeSHA256, &check.ExecutableSHA256, &check.ExitCode, &check.DurationMs, &check.RecordedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return check, false, nil
	}
	return check, err == nil, err
}

func (s *Store) transitionIntegrationCandidate(c IntegrationCandidate, state, evidence string, grant *CoordinatorGrant, check *IntegrationCheckEvidence, openProof *openEndedPromotionProof) (IntegrationCandidate, error) {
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
		if check != nil && (grant.IntegrationRecipeSHA256 == "" || grant.IntegrationRecipeSHA256 != check.RecipeSHA256) {
			return IntegrationCandidate{}, errors.New("observed check is outside the current integration recipe grant")
		}
	}
	if c.State == "READY" {
		var pending bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM integration_check_leases WHERE candidate_id=?)`, c.ID).Scan(&pending); err != nil {
			return IntegrationCandidate{}, err
		}
		if pending {
			return IntegrationCandidate{}, errors.New("integration check execution still requires reconciliation")
		}
	}
	if state == "VERIFIED" && (grant == nil || check == nil) {
		if err := rejectUnscopedOpenEndedCheck(tx, c); err != nil {
			return IntegrationCandidate{}, err
		}
	}
	if state == "PROMOTING" {
		current, found, err := scanIntegration(tx.QueryRow(`SELECT `+integrationColumns+` FROM integration_candidates WHERE project_id=? AND id=?`, c.ProjectID, c.ID))
		if err != nil {
			return IntegrationCandidate{}, err
		}
		if !found || current != c {
			return IntegrationCandidate{}, errors.New("integration candidate changed before promotion")
		}
		var priorPending bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM integration_candidates p
			JOIN workspace_artifact_captures a ON a.workspace_id IN (p.left_workspace,p.right_workspace)
			JOIN tasks t ON t.id=a.task_id
			WHERE p.project_id=? AND p.target_ref=? COLLATE NOCASE AND p.candidate_revision=? AND p.state='PROMOTED'
			AND (t.state='VERIFYING' OR a.open_ended_measurement IS NOT NULL)
			AND NOT EXISTS(SELECT 1 FROM integration_acceptances z WHERE z.candidate_id=p.id))`,
			c.ProjectID, c.TargetRef, c.TargetRevision).Scan(&priorPending); err != nil {
			return IntegrationCandidate{}, err
		}
		if priorPending {
			return IntegrationCandidate{}, errors.New("accept the previous promoted captured handoffs before advancing this target")
		}
		openEnded := false
		for _, input := range [][2]string{{current.LeftWorkspace, current.LeftRevision}, {current.RightWorkspace, current.RightRevision}} {
			workspace := input[0]
			if workspace == "" {
				continue
			}
			capture, found, err := readWorkspaceArtifactCapture(tx, Workspace{ID: workspace, ProjectID: c.ProjectID})
			if err != nil {
				return IntegrationCandidate{}, err
			}
			if !found {
				var specialized bool
				if err := tx.QueryRow(`SELECT EXISTS(`+specializedWorkspaceCapture+`?)`, workspace).Scan(&specialized); err != nil {
					return IntegrationCandidate{}, err
				}
				if specialized {
					return IntegrationCandidate{}, errors.New("promotion requires the specialized writer's exact capture and fresh independent review")
				}
			}
			if found {
				if capture.ScopeJSON != "" {
					openEnded = true
					if grant == nil || !grant.AllowOpenEndedGit || openProof == nil {
						return IntegrationCandidate{}, errors.New("open-ended Git promotion requires delegated exact-revision verification")
					}
					continue
				}
				repair, err := readCaptureRepairContext(tx, capture.TaskID)
				if err != nil {
					return IntegrationCandidate{}, err
				}
				if repair != nil {
					var closed bool
					if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM capture_repair_closeouts z JOIN tasks t ON t.id=z.task_id
						JOIN committed_artifact_verifications v ON v.task_id=z.task_id
						WHERE z.task_id=? AND t.state='ACCEPTED' AND v.revision=?)`,
						capture.TaskID, capture.Revision).Scan(&closed); err != nil {
						return IntegrationCandidate{}, err
					}
					if !closed || input[1] != capture.Revision {
						return IntegrationCandidate{}, errors.New("repair promotion requires protected closeout of its exact reviewed capture")
					}
				}
				target := CommittedArtifactVerificationTarget{ProjectID: c.ProjectID, MissionID: c.MissionID, TaskID: capture.TaskID,
					Assignment: core.Assignment{ID: capture.AssignmentID, Generation: capture.Generation}}
				if err := requireCapturedArtifactReview(tx, target); err != nil {
					return IntegrationCandidate{}, err
				}
			}
		}
		if openProof != nil {
			if !openEnded {
				return IntegrationCandidate{}, errors.New("named Git check attestation requires an open-ended capture")
			}
			if err := authorizeOpenEndedIntegrationPromotion(tx, *grant, current, *openProof); err != nil {
				return IntegrationCandidate{}, err
			}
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
	if check != nil {
		if _, err := tx.Exec(`INSERT INTO integration_check_evidence(candidate_id,id,candidate_revision,recipe_sha256,executable_sha256,exit_code,duration_ms,recorded_at)
			VALUES(?,?,?,?,?,?,?,?)`, check.CandidateID, check.ID, check.Revision, check.RecipeSHA256, check.ExecutableSHA256,
			check.ExitCode, check.DurationMs, check.RecordedAt); err != nil {
			return IntegrationCandidate{}, err
		}
	}
	c.State, c.Evidence = state, evidence
	if err := recordIntegrationEvent(tx, c, grant, check); err != nil {
		return IntegrationCandidate{}, err
	}
	return c, tx.Commit()
}

func (s *Store) CoordinatorIntegrationCandidates(grant CoordinatorGrant) ([]IntegrationCandidateReadback, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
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
	items := make([]IntegrationCandidateReadback, 0, limit)
	truncated := false
	for rows.Next() {
		if len(items) == limit {
			truncated = true
			break
		}
		c, _, err := scanIntegration(rows)
		if err != nil {
			return nil, false, err
		}
		items = append(items, IntegrationCandidateReadback{IntegrationCandidate: c})
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, false, err
	}
	for i := range items {
		item := &items[i]
		check, found, err := readIntegrationCheckEvidence(tx, item.IntegrationCandidate)
		if err != nil {
			return nil, false, err
		}
		if found {
			item.ObservedCheck = &check
		}
	}
	if err := tx.Rollback(); err != nil {
		return nil, false, err
	}
	if err := s.validateCoordinatorGrant(ctx, grant); err != nil {
		return nil, false, err
	}
	return items, truncated, nil
}

type IntegrationInput struct {
	WorkspaceID  string `json:"workspace_id"`
	WorkstreamID string `json:"workstream_id,omitempty"`
	TaskID       string `json:"task_id,omitempty"`
	Revision     string `json:"revision"`
	BaseRevision string `json:"base_revision"`
}

func (s *Store) CoordinatorIntegrationInputs(grant CoordinatorGrant, repository, base string, otherBase bool) ([]IntegrationInput, bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if err := requireIntegrationPreparation(tx, grant, IntegrationCandidate{ProjectID: grant.ProjectID, MissionID: grant.MissionID, TargetRef: grant.IntegrationTarget}); err != nil {
		return nil, false, err
	}
	const limit = 16
	rows, err := tx.Query(`SELECT w.id,COALESCE(w.workstream_id,''),COALESCE(a.task_id,''),c.revision,w.base_revision
		FROM workspaces w JOIN workspace_candidates c ON c.workspace_id=w.id
		LEFT JOIN workspace_artifact_captures a ON a.workspace_id=w.id
		WHERE w.project_id=? AND w.mission_id=? AND w.repository=? COLLATE NOCASE AND ((w.base_revision=?)<>?)
		AND c.state='PRESERVED' AND c.revision<>w.base_revision AND c.git_ref='refs/agent-harness/candidates/'||w.id
		ORDER BY c.verified_at DESC,w.id LIMIT ?`, grant.ProjectID, grant.MissionID, repository, base, otherBase, limit+1)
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
		if err := rows.Scan(&input.WorkspaceID, &input.WorkstreamID, &input.TaskID, &input.Revision, &input.BaseRevision); err != nil {
			return nil, false, err
		}
		inputs = append(inputs, input)
	}
	return inputs, false, rows.Err()
}

func recordIntegrationEvent(tx *sql.Tx, c IntegrationCandidate, grant *CoordinatorGrant, check *IntegrationCheckEvidence) error {
	payload := map[string]any{
		"project_id": c.ProjectID, "candidate_id": c.ID, "target_revision": c.TargetRevision,
		"candidate_revision": c.Revision, "state": c.State, "evidence": c.Evidence, "authority_source": "operator_cli",
	}
	if grant != nil {
		payload["authority_source"] = "operator_delegated_workspace"
		payload["grant_version"] = grant.Version
		payload["coordinator_session_id"] = grant.SessionID
	}
	if check != nil {
		payload["assurance"] = "OBSERVED"
		payload["recipe_sha256"] = check.RecipeSHA256
	}
	return insertMissionEvent(tx, c.MissionID, "INTEGRATION_"+c.State, payload)
}
