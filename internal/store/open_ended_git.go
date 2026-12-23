package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const openEndedScopeVersion = 1
const maxOpenEndedFiles = 8

// OpenEndedGitScope freezes the authorized paths and observable behavior
// before a disposable task starts. It contains no predicted file digests.
type OpenEndedGitScope struct {
	Version           int                 `json:"version"`
	BaseRevision      string              `json:"base_revision"`
	Paths             []OpenEndedGitPath  `json:"paths"`
	MaxFiles          int                 `json:"max_files"`
	MaxBytes          int64               `json:"max_bytes"`
	Checks            []OpenEndedGitCheck `json:"checks"`
	IntegrationChecks []OpenEndedGitCheck `json:"integration_checks,omitempty"`
}

type OpenEndedGitPath struct {
	Path string `json:"path"`
	Mode string `json:"mode"`
}

type OpenEndedGitCheck struct {
	ID          string   `json:"id"`
	Requirement string   `json:"requirement"`
	Basis       string   `json:"basis,omitempty"`
	PeerTasks   []string `json:"peer_tasks,omitempty"`
}

var openEndedPathComponent = regexp.MustCompile(`^[a-zA-Z0-9_.-]+$`)
var reservedGitComponent = regexp.MustCompile(`(?i)^(CON|PRN|AUX|NUL|COM[1-9]|LPT[1-9])(?:[.]|$)`)

func (s OpenEndedGitScope) Validate() error {
	return s.validate()
}

func (s OpenEndedGitScope) validate() error {
	if s.Version != openEndedScopeVersion || !reviewRevisionPattern.MatchString(s.BaseRevision) ||
		len(s.Paths) == 0 || len(s.Paths) > maxOpenEndedFiles || s.MaxFiles < 1 || s.MaxFiles > len(s.Paths) ||
		s.MaxBytes < 1 || s.MaxBytes > MaxArtifactBytes || len(s.Checks) == 0 || len(s.Checks) > 8 ||
		len(s.Checks)+len(s.IntegrationChecks) > 8 || len(Marshal(s)) > 4096 {
		return errors.New("open-ended Git scope requires a bounded v1 base, path and byte budget, and behavioral checks")
	}
	paths := make(map[string]bool, len(s.Paths))
	for _, entry := range s.Paths {
		if entry.Mode != "100644" || len(entry.Path) > committedArtifactPathMaxBytes || !filepath.IsLocal(filepath.FromSlash(entry.Path)) {
			return errors.New("open-ended Git v1 requires exact relative paths and non-executable regular files")
		}
		for _, part := range strings.Split(entry.Path, "/") {
			if !openEndedPathComponent.MatchString(part) || strings.HasSuffix(part, ".") || strings.EqualFold(part, ".git") ||
				reservedGitComponent.MatchString(part) {
				return errors.New("open-ended Git scope contains an ambiguous or protected path")
			}
		}
		key := strings.ToLower(entry.Path)
		for prior := range paths {
			if key == prior || strings.HasPrefix(key, prior+"/") || strings.HasPrefix(prior, key+"/") {
				return errors.New("open-ended Git scope contains overlapping paths")
			}
		}
		paths[key] = true
	}
	checks := make(map[string]bool, len(s.Checks)+len(s.IntegrationChecks))
	for i, check := range append(slices.Clone(s.Checks), s.IntegrationChecks...) {
		if !workflowKey.MatchString(check.ID) || checks[check.ID] || validateBlockerText("behavior", check.Requirement, 240) != nil {
			return errors.New("open-ended Git checks require distinct names and bounded observable requirements")
		}
		if i < len(s.Checks) {
			if !slices.Contains([]string{"", "ARTIFACT_LOCAL", "DECLARED_TARGET_CONTRACT", "DEPENDENCY_AWARE"}, check.Basis) ||
				(check.Basis == "DECLARED_TARGET_CONTRACT" && len(s.IntegrationChecks) == 0) ||
				(check.Basis == "DEPENDENCY_AWARE") != (len(check.PeerTasks) > 0) {
				return errors.New("capture review basis requires explicit graph dependencies or a downstream integration check")
			}
		} else if check.Basis != "INTEGRATED_EXECUTABLE" {
			return errors.New("integration checks require integrated executable basis")
		}
		if len(check.PeerTasks) > 8 {
			return errors.New("behavioral check exceeds peer dependency bound")
		}
		for j, peer := range check.PeerTasks {
			if validateCoordinatorIdentifier("peer task", peer) != nil || slices.Contains(check.PeerTasks[:j], peer) {
				return errors.New("behavioral check requires distinct exact peer task references")
			}
		}
		checks[check.ID] = true
	}
	return nil
}

func validOpenEndedGitGrant(g CoordinatorGrant) bool {
	return !g.AllowOpenEndedGit || (g.FreshGitTaskAdmissionDelegated() &&
		reviewRevisionPattern.MatchString(g.WorkspacePrepareBase) && g.SnapshotReviewerProfile != "")
}

func (g CoordinatorGrant) authorizeOpenEndedGit(policy *TeamStageArtifact) error {
	if policy == nil || policy.OpenEnded == nil {
		return nil
	}
	if !g.AllowOpenEndedGit || !validOpenEndedGitGrant(g) || policy.OpenEnded.BaseRevision != g.WorkspacePrepareBase {
		return errors.New("open-ended Git admission requires explicit delegation and the grant's exact base")
	}
	if len(policy.OpenEnded.IntegrationChecks) != 0 && (!g.AllowIntegrationAccept || g.IntegrationTarget == "" || g.IntegrationRecipeSHA256 == "") {
		return errors.New("integrated executable checks require a delegated target and pinned integration recipe")
	}
	return nil
}

// OpenEndedGitMeasurement records independently measured identity, not an acceptance verdict.
type OpenEndedGitMeasurement struct {
	Version      int                        `json:"version"`
	BaseRevision string                     `json:"base_revision"`
	Revision     string                     `json:"revision"`
	ScopeSHA256  string                     `json:"scope_sha256"`
	Files        []OpenEndedGitMeasuredFile `json:"files"`
}

type OpenEndedGitMeasuredFile struct {
	Path   string `json:"path"`
	Mode   string `json:"mode"`
	Size   int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

const openEndedReportDigestPrefix = "open-ended-report:"

var errIntegratedPeerMissing = errors.New("integrated executable check lacks one exact peer capture in the candidate target chain")

func ParseOpenEndedGitScope(raw string) (OpenEndedGitScope, error) {
	var scope OpenEndedGitScope
	if len(raw) > 4096 || json.Unmarshal([]byte(raw), &scope) != nil || Marshal(scope) != raw {
		return OpenEndedGitScope{}, errors.New("open-ended Git scope is invalid")
	}
	return scope, scope.Validate()
}

func (m OpenEndedGitMeasurement) validate(scope OpenEndedGitScope, revision string) error {
	if m.Version != scope.Version || m.BaseRevision != scope.BaseRevision || m.Revision != revision ||
		!reviewRevisionPattern.MatchString(revision) || len(revision) != len(scope.BaseRevision) ||
		m.ScopeSHA256 != openEndedDigest(scope) || len(m.Files) == 0 || len(m.Files) > scope.MaxFiles {
		return errors.New("candidate measurement does not match its captured scope and revision")
	}
	var total int64
	previous := ""
	for _, file := range m.Files {
		idx := slices.IndexFunc(scope.Paths, func(path OpenEndedGitPath) bool { return path.Path == file.Path && path.Mode == file.Mode })
		if idx < 0 || previous >= file.Path || !reviewDigestPattern.MatchString(file.SHA256) ||
			file.Size < 0 || file.Size > scope.MaxBytes-total {
			return errors.New("candidate measurement contains unauthorized or invalid file identity")
		}
		total += file.Size
		previous = file.Path
	}
	return nil
}

func openEndedDigest(value any) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(Marshal(value))))
}

func (s *Store) CoordinatorOpenEndedCapture(grant CoordinatorGrant, target CommittedArtifactVerificationTarget) (Workspace, WorkspaceArtifactCapture, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return Workspace{}, WorkspaceArtifactCapture{}, err
	}
	defer tx.Rollback()
	return readOpenEndedCapture(tx, grant, target)
}

func readOpenEndedCapture(tx *sql.Tx, grant CoordinatorGrant, target CommittedArtifactVerificationTarget) (Workspace, WorkspaceArtifactCapture, error) {
	if err := requireCoordinatorArtifactVerification(tx, grant); err != nil {
		return Workspace{}, WorkspaceArtifactCapture{}, err
	}
	if !grant.AllowOpenEndedGit || target.OpenEndedScope == "" || target.ProjectID != grant.ProjectID || target.MissionID != grant.MissionID {
		return Workspace{}, WorkspaceArtifactCapture{}, errors.New("open-ended Git acceptance requires its current disposable delegation")
	}
	current, err := readCommittedArtifactTarget(tx, grant.ProjectID, grant.MissionID, target.TaskID)
	if err != nil || current != target {
		return Workspace{}, WorkspaceArtifactCapture{}, errors.New("open-ended Git acceptance requires the original handoff and generation")
	}
	var id string
	err = tx.QueryRow(`SELECT c.workspace_id FROM workspace_artifact_captures c
		JOIN workspace_native_writers w ON w.workspace_id=c.workspace_id AND w.assignment_id=c.assignment_id AND w.task_id=c.task_id
		JOIN fresh_writer_contexts f ON f.reservation_id=w.reservation_id AND f.generation=c.generation
		WHERE c.task_id=? AND c.assignment_id=? AND c.generation=? AND c.task_version=?
		AND f.started_turn_id IS NOT NULL AND f.settled_turn_id=f.started_turn_id`,
		target.TaskID, target.Assignment.ID, target.Assignment.Generation, target.Version).Scan(&id)
	if err != nil {
		return Workspace{}, WorkspaceArtifactCapture{}, errors.New("open-ended Git acceptance requires a settled fresh capture")
	}
	w, err := readScopedWorkspace(tx, workspaceColumns, grant, id)
	if err != nil {
		return Workspace{}, WorkspaceArtifactCapture{}, err
	}
	capture, found, err := readWorkspaceArtifactCapture(tx, w)
	if err != nil || !found || capture.State != "PRESERVED" || !capture.MatchesTarget(target) {
		return Workspace{}, WorkspaceArtifactCapture{}, errors.New("open-ended Git acceptance requires the preserved exact candidate")
	}
	return w, capture, nil
}

func (s *Store) AcceptCoordinatorOpenEndedCapture(grant CoordinatorGrant, target CommittedArtifactVerificationTarget, measurement OpenEndedGitMeasurement, confirmRef func() error, continuation bool) (string, error) {
	if confirmRef == nil {
		return "", errors.New("open-ended Git acceptance requires exact ref confirmation")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	_, capture, err := readOpenEndedCapture(tx, grant, target)
	if err != nil {
		return "", err
	}
	if err := requireOpenEndedNonRepairCapture(tx, capture); err != nil {
		return "", err
	}
	scope, err := ParseOpenEndedGitScope(capture.ScopeJSON)
	if err != nil {
		return "", err
	}
	if len(scope.IntegrationChecks) != 0 {
		return "", errors.New("capture has deferred integrated executable checks and requires protected integration acceptance")
	}
	if err := requireUnusedOpenEndedPromotion(tx, grant, capture); err != nil {
		return "", err
	}
	if Marshal(measurement) != capture.MeasurementJSON {
		return "", errors.New("open-ended Git acceptance observation differs from its preserved candidate")
	}
	if err := requireCapturedArtifactReview(tx, target); err != nil {
		return "", err
	}
	evidence, err := recordArtifactVerification(tx, target, CommittedArtifactObservation{
		Revision: capture.Revision, SHA256: capture.SHA256, Size: measurement.totalBytes(),
	}, &grant)
	if err != nil {
		return "", err
	}
	if continuation {
		if err := requireCoordinatorDispatch(tx, grant, target.TaskID); err != nil {
			return "", err
		}
		if err := recordArtifactContinuation(tx, grant, target.TaskID, evidence); err != nil {
			return "", err
		}
	}
	if err := confirmRef(); err != nil {
		return "", err
	}
	return evidence, tx.Commit()
}

func (m OpenEndedGitMeasurement) totalBytes() int64 {
	var size int64
	for _, file := range m.Files {
		size += file.Size
	}
	return size
}

func requireOpenEndedNonRepairCapture(tx *sql.Tx, capture WorkspaceArtifactCapture) error {
	repair, err := readCaptureRepairContext(tx, capture.TaskID)
	if err != nil {
		return err
	}
	if repair != nil {
		return errors.New("open-ended repair requires protected closeout of the rejected handoffs")
	}
	return nil
}

func requireUnusedOpenEndedPromotion(tx *sql.Tx, grant CoordinatorGrant, capture WorkspaceArtifactCapture) error {
	var claimed bool
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM integration_candidates
		WHERE project_id=? AND mission_id=? AND ((left_workspace=? AND left_revision=?) OR (right_workspace=? AND right_revision=?))
		AND state IN ('PROMOTING','PROMOTED'))`, grant.ProjectID, grant.MissionID, capture.WorkspaceID, capture.Revision, capture.WorkspaceID, capture.Revision).Scan(&claimed)
	if err != nil {
		return err
	}
	if claimed {
		return errors.New("open-ended capture already has a protected integration promotion intent")
	}
	return nil
}

type openEndedPromotionProof struct {
	Composed     [2]CommittedArtifactObservation
	PassedChecks []string
	Peers        map[string]CommittedArtifactObservation
}

func (s *Store) BeginOpenEndedIntegrationPromotion(grant CoordinatorGrant, c IntegrationCandidate, combined [2]CommittedArtifactObservation, passedChecks []string, peers map[string]CommittedArtifactObservation) (IntegrationCandidate, error) {
	if !grant.AllowOpenEndedGit || !grant.AllowIntegrationAccept || len(passedChecks) == 0 || len(passedChecks) > 8 {
		return IntegrationCandidate{}, errors.New("open-ended promotion requires the delegated integration and independently passed named checks")
	}
	return s.transitionIntegrationCandidate(c, "PROMOTING", c.Evidence, &grant, nil, &openEndedPromotionProof{Composed: combined, PassedChecks: passedChecks, Peers: peers})
}

func requireOpenEndedCombinedCheck(tx *sql.Tx, grant CoordinatorGrant, c IntegrationCandidate) error {
	var passed bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM integration_check_evidence
		WHERE candidate_id=? AND candidate_revision=? AND id=? AND recipe_sha256=? AND exit_code=0)`,
		c.ID, c.Revision, c.Evidence, grant.IntegrationRecipeSHA256).Scan(&passed); err != nil {
		return err
	}
	if grant.IntegrationRecipeSHA256 == "" || !passed {
		return errors.New("open-ended promotion requires the current pinned recipe's passing result on the exact combined revision")
	}
	return nil
}

func rejectUnscopedOpenEndedCheck(tx *sql.Tx, c IntegrationCandidate) error {
	var openEnded bool
	if err := tx.QueryRow(`SELECT EXISTS(
		SELECT 1 FROM integration_candidates c
		JOIN workspaces w ON w.project_id=c.project_id AND w.mission_id=c.mission_id
			AND w.id IN (c.left_workspace,c.right_workspace)
		JOIN workspace_artifact_captures a ON a.workspace_id=w.id
		JOIN committed_artifact_policies p ON p.task_id=a.task_id
		WHERE c.project_id=? AND c.mission_id=? AND c.id=? AND p.open_ended_scope IS NOT NULL
	)`, c.ProjectID, c.MissionID, c.ID).Scan(&openEnded); err != nil {
		return err
	}
	if openEnded {
		return errors.New("open-ended Git verification requires coordinator_integration_check with the current pinned recipe")
	}
	return nil
}

func authorizeOpenEndedIntegrationPromotion(tx *sql.Tx, grant CoordinatorGrant, c IntegrationCandidate, proof openEndedPromotionProof) error {
	if err := requireOpenEndedCombinedCheck(tx, grant, c); err != nil {
		return err
	}
	inputs, err := integrationArtifactInputs(tx, c)
	if err != nil {
		return err
	}
	allChecks := make([]string, 0, len(proof.PassedChecks))
	seenPeers := make(map[string]bool)
	for i, input := range inputs {
		observation := proof.Composed[i]
		if err := matchOpenEndedIntegrationObservation(c, input, observation); err != nil {
			return err
		}
		if err := requireUnusedOpenEndedPromotion(tx, grant, input); err != nil {
			return err
		}
		closedRepair := false
		if i == 0 {
			evidence, err := readIntegrationRepairAcceptance(tx, c, input, observation.Size)
			if err != nil {
				return err
			}
			closedRepair = evidence != ""
			if len(inputs) == 2 && !closedRepair {
				return errors.New("combined open-ended promotion requires a protected repair closeout on its left input")
			}
		}
		if !closedRepair {
			if err := requirePendingOpenEndedPromotion(tx, grant, input); err != nil {
				return err
			}
		}
		checks, err := openEndedCheckIDs(input)
		if err != nil {
			return err
		}
		peerCaptures, err := readIntegratedPeerCaptures(tx, c, input)
		if err != nil {
			return err
		}
		peerObservations := make(map[string]CommittedArtifactObservation)
		for _, peer := range peerCaptures {
			want, err := expectedIntegratedPeerObservation(tx, c, peer)
			if err != nil || proof.Peers[peer.WorkspaceID] != want {
				return errors.New("combined revision does not preserve the measured bytes of a required peer capture")
			}
			peerObservations[peer.WorkspaceID] = want
			seenPeers[peer.WorkspaceID] = true
		}
		allChecks = append(allChecks, checks...)
		fields := map[string]any{
			"project_id": c.ProjectID, "candidate_id": c.ID, "target_revision": c.TargetRevision, "candidate_revision": c.Revision,
			"source_revision": input.Revision, "source_capture_sha256": input.SHA256, "verification_evidence_id": c.Evidence,
			"passed_checks": checks, "authority_source": "operator_cli",
		}
		if len(peerObservations) != 0 {
			fields["peer_observations"] = peerObservations
		}
		if err := insertMissionEvent(tx, c.MissionID, "OPEN_ENDED_INTEGRATION_ATTESTED", fields); err != nil {
			return err
		}
	}
	if len(seenPeers) != len(proof.Peers) {
		return errors.New("integration peer observations differ from the declared peer set")
	}
	provided := slices.Clone(proof.PassedChecks)
	slices.Sort(provided)
	slices.Sort(allChecks)
	if !slices.Equal(allChecks, provided) || len(slices.Compact(allChecks)) != len(provided) {
		return errors.New("combined revision verification requires every approved named check exactly once")
	}
	return nil
}

func requirePendingOpenEndedPromotion(tx *sql.Tx, grant CoordinatorGrant, input WorkspaceArtifactCapture) error {
	if err := requireOpenEndedNonRepairCapture(tx, input); err != nil {
		return err
	}
	target, err := readCommittedArtifactTarget(tx, grant.ProjectID, grant.MissionID, input.TaskID)
	if err != nil {
		return err
	}
	_, current, err := readOpenEndedCapture(tx, grant, target)
	if err != nil || current != input {
		return errors.New("open-ended promotion requires the exact settled writer capture")
	}
	return requireCapturedArtifactReview(tx, target)
}

func openEndedCheckIDs(input WorkspaceArtifactCapture) ([]string, error) {
	scope, err := ParseOpenEndedGitScope(input.ScopeJSON)
	if err != nil {
		return nil, err
	}
	want := make([]string, 0, len(scope.Checks)+len(scope.IntegrationChecks))
	for _, check := range append(slices.Clone(scope.Checks), scope.IntegrationChecks...) {
		want = append(want, check.ID)
	}
	slices.Sort(want)
	return want, nil
}

// Only exact candidate inputs and previously accepted integrations on the same
// target chain can satisfy a declared peer. A superseded peer resolves through
// its recorded repair closeout, never the rejected capture.
func readIntegratedPeerCaptures(tx *sql.Tx, c IntegrationCandidate, capture WorkspaceArtifactCapture) ([]WorkspaceArtifactCapture, error) {
	scope, err := ParseOpenEndedGitScope(capture.ScopeJSON)
	if err != nil {
		return nil, err
	}
	var captures []WorkspaceArtifactCapture
	seen := make(map[string]bool)
	for _, check := range scope.IntegrationChecks {
		for _, peer := range check.PeerTasks {
			var count int
			var workspaceID string
			err := tx.QueryRow(`WITH RECURSIVE prior(revision) AS (
				SELECT ?1 UNION SELECT i.target_revision FROM integration_candidates i JOIN prior p ON p.revision=i.candidate_revision
				JOIN integration_acceptances a ON a.candidate_id=i.id AND a.verification_evidence=i.evidence
				WHERE i.project_id=?2 AND i.mission_id=?3 AND i.target_ref=?4 AND i.state='PROMOTED' LIMIT 64
			), sources(workspace_id,revision,current_input,accepted_evidence,integrated_revision) AS (
				SELECT left_workspace,left_revision,1,'','' FROM integration_candidates WHERE id=?5
				UNION SELECT right_workspace,right_revision,1,'','' FROM integration_candidates WHERE id=?5
				UNION SELECT i.left_workspace,i.left_revision,0,a.left_evidence,i.candidate_revision FROM integration_candidates i JOIN prior p ON p.revision=i.candidate_revision
				JOIN integration_acceptances a ON a.candidate_id=i.id AND a.verification_evidence=i.evidence
				WHERE i.project_id=?2 AND i.mission_id=?3 AND i.target_ref=?4 AND i.state='PROMOTED'
				UNION SELECT i.right_workspace,i.right_revision,0,COALESCE(a.right_repair_evidence,a.right_evidence),i.candidate_revision FROM integration_candidates i JOIN prior p ON p.revision=i.candidate_revision
				JOIN integration_acceptances a ON a.candidate_id=i.id AND a.verification_evidence=i.evidence
				WHERE i.project_id=?2 AND i.mission_id=?3 AND i.target_ref=?4 AND i.state='PROMOTED'
			) SELECT count(DISTINCT a.workspace_id),COALESCE(min(a.workspace_id),'') FROM sources s JOIN workspace_artifact_captures a ON a.workspace_id=s.workspace_id
				JOIN workspace_candidates w ON w.workspace_id=a.workspace_id AND w.revision=s.revision AND w.state='PRESERVED'
				JOIN tasks t ON t.id=a.task_id AND t.mission_id=?3 AND t.generation=a.generation
				WHERE (s.current_input=1 OR (t.state='ACCEPTED' AND EXISTS(SELECT 1 FROM committed_artifact_verifications v
					JOIN evidence e ON e.id=v.evidence_id AND e.task_id=a.task_id AND e.assignment_id=a.assignment_id AND e.generation=a.generation
					WHERE v.task_id=a.task_id AND v.evidence_id=s.accepted_evidence AND v.blob_sha256=a.sha256
					AND (v.revision=s.integrated_revision OR (v.revision=s.revision AND EXISTS(SELECT 1 FROM capture_repair_closeouts r
						WHERE r.task_id=v.task_id AND json_extract(r.response,'$.workspace_id')=a.workspace_id
						AND json_extract(r.response,'$.revision')=v.revision AND json_extract(r.response,'$.acceptance_evidence_id')=v.evidence_id))))))
				AND ((t.id=?6 AND t.state<>'SUPERSEDED') OR EXISTS(SELECT 1 FROM capture_repair_closeouts r JOIN tasks original ON original.id=r.source_task_id
					WHERE r.task_id=t.id AND original.id=?6 AND original.state='SUPERSEDED' AND t.state='ACCEPTED'))`, c.TargetRevision, c.ProjectID, c.MissionID, c.TargetRef, c.ID, peer).Scan(&count, &workspaceID)
			if err != nil {
				return nil, err
			}
			if count != 1 {
				return nil, errIntegratedPeerMissing
			}
			if seen[workspaceID] {
				continue
			}
			peer, found, err := readWorkspaceArtifactCapture(tx, Workspace{ID: workspaceID, ProjectID: c.ProjectID})
			if err != nil || !found || peer.State != "PRESERVED" {
				return nil, errors.New("integration peer has no preserved capture")
			}
			captures = append(captures, peer)
			seen[workspaceID] = true
		}
	}
	return captures, nil
}

func expectedIntegratedPeerObservation(tx *sql.Tx, c IntegrationCandidate, capture WorkspaceArtifactCapture) (CommittedArtifactObservation, error) {
	observation := CommittedArtifactObservation{Revision: c.Revision, SHA256: capture.SHA256, Path: capture.Path}
	if capture.ScopeJSON != "" {
		measurement, err := capture.OpenEndedMeasurement()
		if err != nil {
			return CommittedArtifactObservation{}, err
		}
		observation.Size = measurement.totalBytes()
	} else if err := tx.QueryRow(`SELECT blob_size FROM committed_artifact_verifications WHERE task_id=? AND blob_sha256=?`, capture.TaskID, capture.SHA256).Scan(&observation.Size); err != nil {
		return CommittedArtifactObservation{}, err
	}
	return observation, nil
}

func (s *Store) CoordinatorIntegrationPeerCaptures(grant CoordinatorGrant, candidate IntegrationCandidate) ([]WorkspaceArtifactCapture, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := requireIntegrationPreparation(tx, grant, candidate); err != nil {
		return nil, err
	}
	current, found, err := scanIntegration(tx.QueryRow(`SELECT `+integrationColumns+` FROM integration_candidates WHERE project_id=? AND id=?`, grant.ProjectID, candidate.ID))
	if err != nil || !found || current != candidate || candidate.State != "VERIFIED" {
		return nil, errors.New("peer capture observation requires the current verified candidate")
	}
	inputs, err := integrationArtifactInputs(tx, candidate)
	if err != nil {
		return nil, err
	}
	var peers []WorkspaceArtifactCapture
	seen := make(map[string]bool)
	for _, input := range inputs {
		captures, err := readIntegratedPeerCaptures(tx, candidate, input)
		if err != nil {
			return nil, err
		}
		for _, peer := range captures {
			if !seen[peer.WorkspaceID] {
				peers = append(peers, peer)
				seen[peer.WorkspaceID] = true
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if err := s.validateCoordinatorGrant(ctx, grant); err != nil {
		return nil, err
	}
	return peers, nil
}

func recordOpenEndedIntegrationAcceptance(tx *sql.Tx, grant CoordinatorGrant, c IntegrationCandidate, input WorkspaceArtifactCapture,
	target CommittedArtifactVerificationTarget, observation CommittedArtifactObservation,
) (string, error) {
	_, capture, err := readOpenEndedCapture(tx, grant, target)
	if err != nil || capture != input {
		return "", errors.New("open-ended integration lost the original settled capture")
	}
	if err := requireCapturedArtifactReview(tx, target); err != nil {
		return "", err
	}
	if err := requireOpenEndedIntegrationAttestation(tx, grant, c, capture, observation); err != nil {
		return "", err
	}
	return recordArtifactVerification(tx, target, observation, &grant)
}

func requireOpenEndedIntegrationAttestation(tx *sql.Tx, grant CoordinatorGrant, c IntegrationCandidate, capture WorkspaceArtifactCapture, observation CommittedArtifactObservation) error {
	if !grant.AllowOpenEndedGit {
		return errors.New("open-ended integration acceptance requires its current disposable delegation")
	}
	if err := requireOpenEndedCombinedCheck(tx, grant, c); err != nil {
		return err
	}
	attested, err := recordedOpenEndedIntegrationAttestation(tx, c, capture, false)
	if err != nil {
		return err
	}
	if !attested {
		return errors.New("open-ended integration requires protected attestation of this exact combined revision")
	}
	return matchOpenEndedIntegrationObservation(c, capture, observation)
}

func recordedOpenEndedIntegrationAttestation(tx *sql.Tx, c IntegrationCandidate, capture WorkspaceArtifactCapture, historical bool) (bool, error) {
	peerCaptures, err := readIntegratedPeerCaptures(tx, c, capture)
	if err != nil {
		if errors.Is(err, errIntegratedPeerMissing) {
			return false, nil
		}
		return false, err
	}
	peerObservations := make(map[string]CommittedArtifactObservation)
	for _, peer := range peerCaptures {
		if historical && (peer.WorkspaceID == c.LeftWorkspace || peer.WorkspaceID == c.RightWorkspace) {
			id, err := readCaptureIntegrationID(tx, Workspace{ID: peer.WorkspaceID, ProjectID: c.ProjectID, MissionID: c.MissionID}, peer, c.Revision)
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			if err != nil || id != c.ID {
				return false, err
			}
		}
		want, err := expectedIntegratedPeerObservation(tx, c, peer)
		if err != nil {
			return false, err
		}
		peerObservations[peer.WorkspaceID] = want
	}
	want, err := openEndedCheckIDs(capture)
	if err != nil {
		return false, err
	}
	var attested bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM events
		WHERE kind='OPEN_ENDED_INTEGRATION_ATTESTED' AND json_extract(payload,'$.mission_id')=? AND json_extract(payload,'$.result.project_id')=?
		AND json_extract(payload,'$.result.candidate_id')=? AND json_extract(payload,'$.result.target_revision')=?
		AND json_extract(payload,'$.result.candidate_revision')=? AND json_extract(payload,'$.result.source_revision')=?
		AND json_extract(payload,'$.result.source_capture_sha256')=? AND json_extract(payload,'$.result.verification_evidence_id')=?
		AND json_extract(payload,'$.result.authority_source')='operator_cli' AND json_extract(payload,'$.result.passed_checks')=?
		AND COALESCE(json_extract(payload,'$.result.peer_observations'),'{}')=?)`,
		c.MissionID, c.ProjectID, c.ID, c.TargetRevision, c.Revision, capture.Revision, capture.SHA256, c.Evidence, Marshal(want), Marshal(peerObservations)).Scan(&attested); err != nil {
		return false, err
	}
	return attested, nil
}

// Deferred integration checks retain custody until the accepted candidate,
// its pinned executable check and exact protected peer observations agree.
// Historic readback uses the recorded recipe rather than the current grant.
func acceptedRequiredOpenEndedIntegration(tx *sql.Tx, project, mission string, capture WorkspaceArtifactCapture, requiredTarget string) (bool, error) {
	if _, err := capture.OpenEndedMeasurement(); err != nil {
		return false, err
	}
	candidate, found, err := scanIntegration(tx.QueryRow(`SELECT `+integrationColumns+` FROM integration_candidates i
		WHERE i.project_id=?1 AND i.mission_id=?2 AND i.state='PROMOTED' AND (?5='' OR i.target_ref=?5)
		AND ((i.left_workspace=?3 AND i.left_revision=?4) OR (i.right_workspace=?3 AND i.right_revision=?4))
		AND EXISTS(SELECT 1 FROM integration_acceptances a WHERE a.candidate_id=i.id AND a.verification_evidence=i.evidence)
		AND EXISTS(SELECT 1 FROM integration_check_evidence e WHERE e.candidate_id=i.id AND e.id=i.evidence
			AND e.candidate_revision=i.candidate_revision AND e.recipe_sha256<>'' AND e.exit_code=0)`,
		project, mission, capture.WorkspaceID, capture.Revision, requiredTarget))
	if err != nil || !found {
		return false, err
	}
	check, found, err := readIntegrationCheckEvidence(tx, candidate)
	if err != nil || !found || check.ID != candidate.Evidence || check.ExitCode != 0 || !validObservationDigest(check.RecipeSHA256) ||
		!validObservationDigest(check.ExecutableSHA256) || check.DurationMs < 0 || check.DurationMs > 75000 {
		return false, err
	}
	id, err := readCaptureIntegrationID(tx, Workspace{ID: capture.WorkspaceID, ProjectID: project, MissionID: mission}, capture, candidate.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || id != candidate.ID {
		return false, err
	}
	return recordedOpenEndedIntegrationAttestation(tx, candidate, capture, true)
}

func matchOpenEndedIntegrationObservation(c IntegrationCandidate, capture WorkspaceArtifactCapture, observation CommittedArtifactObservation) error {
	measured, err := capture.OpenEndedMeasurement()
	if err != nil || observation.Size != measured.totalBytes() ||
		observation.Revision != c.Revision || observation.SHA256 != capture.SHA256 || observation.Path != "" {
		return errors.New("combined revision does not match the exact captured file identities")
	}
	return nil
}

// CoordinatorOpenEndedAcceptanceReplay reads a completed direct acceptance.
// Integrated and repaired artifacts have their own recorded dispositions.
func (s *Store) CoordinatorOpenEndedAcceptanceReplay(grant CoordinatorGrant, task string, version int, revision string) (Workspace, WorkspaceArtifactCapture, string, error) {
	var workspace Workspace
	var capture WorkspaceArtifactCapture
	if !grant.AllowOpenEndedGit || !grant.AllowWorkspaceCapture || grant.ArtifactGitExecutable == "" ||
		version < 1 || !reviewRevisionPattern.MatchString(revision) || validateCoordinatorIdentifier("task", task) != nil {
		return workspace, capture, "", nil
	}
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return workspace, capture, "", err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return workspace, capture, "", err
	}
	var id, evidence, verifiedSHA string
	var generation int
	var size int64
	err = tx.QueryRow(`SELECT c.workspace_id,v.evidence_id,t.generation,v.blob_sha256,v.blob_size
		FROM tasks t JOIN missions m ON m.id=t.mission_id
		JOIN committed_artifact_policies p ON p.task_id=t.id AND p.open_ended_scope IS NOT NULL AND p.repo_path='' AND p.expected_sha256=''
		JOIN committed_artifact_verifications v ON v.task_id=t.id
		JOIN evidence e ON e.id=v.evidence_id AND e.task_id=t.id AND e.generation=t.generation
		JOIN workspace_artifact_captures c ON c.task_id=t.id AND c.assignment_id=e.assignment_id AND c.generation=t.generation
		JOIN workspace_candidates candidate ON candidate.workspace_id=c.workspace_id AND candidate.revision=v.revision AND candidate.state='PRESERVED'
		WHERE m.project_id=? AND m.id=? AND t.id=? AND t.required_gate='COMMITTED_ARTIFACT'
		AND t.state='ACCEPTED' AND t.version-1=? AND c.task_version=? AND c.path='' AND v.revision=? AND v.blob_sha256=c.sha256 AND e.digest='sha256:'||c.sha256
		AND NOT EXISTS(SELECT 1 FROM integration_acceptances i WHERE i.left_evidence=v.evidence_id OR i.right_evidence=v.evidence_id)
		AND NOT EXISTS(SELECT 1 FROM capture_repairs r WHERE r.task_id=t.id)
		AND NOT EXISTS(SELECT 1 FROM committed_artifact_continuations cc WHERE cc.task_id=t.id AND cc.evidence_id=v.evidence_id)`,
		grant.ProjectID, grant.MissionID, task, version, version, revision).Scan(&id, &evidence, &generation, &verifiedSHA, &size)
	if errors.Is(err, sql.ErrNoRows) {
		return workspace, capture, "", nil
	}
	if err != nil {
		return workspace, capture, "", err
	}
	acceptance, err := readTaskAcceptance(tx, task, generation, CommittedArtifactGate)
	if err != nil || acceptance.Status != "RECORDED" || acceptance.EvidenceID != evidence || acceptance.Revision != revision {
		return workspace, capture, "", errors.New("recorded open-ended acceptance does not match the exact original handoff")
	}
	workspace, err = readScopedWorkspace(tx, workspaceColumns, grant, id)
	if err != nil || workspace.Strategy != "GIT_WORKTREE" {
		return workspace, capture, "", errors.New("recorded open-ended acceptance has no managed Git workspace")
	}
	capture, found, err := readWorkspaceArtifactCapture(tx, workspace)
	if err != nil || !found || capture.State != "PRESERVED" || capture.Revision != revision || capture.SHA256 != verifiedSHA {
		return workspace, capture, "", errors.New("recorded open-ended acceptance has no exact preserved candidate")
	}
	measurement, err := capture.OpenEndedMeasurement()
	if err != nil || size != measurement.totalBytes() || measurement.BaseRevision != workspace.BaseRevision {
		return workspace, capture, "", errors.New("recorded open-ended acceptance has no valid measured manifest")
	}
	return workspace, capture, evidence, nil
}
