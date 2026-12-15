package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const openEndedScopeVersion = 1
const maxOpenEndedFiles = 8

// OpenEndedGitScope freezes the authorized paths and observable behavior
// before a disposable task starts. It contains no predicted file digests.
type OpenEndedGitScope struct {
	Version      int                 `json:"version"`
	BaseRevision string              `json:"base_revision"`
	Paths        []OpenEndedGitPath  `json:"paths"`
	MaxFiles     int                 `json:"max_files"`
	MaxBytes     int64               `json:"max_bytes"`
	Checks       []OpenEndedGitCheck `json:"checks"`
}

type OpenEndedGitPath struct {
	Path string `json:"path"`
	Mode string `json:"mode"`
}

type OpenEndedGitCheck struct {
	ID          string `json:"id"`
	Requirement string `json:"requirement"`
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
		len(Marshal(s)) > 4096 {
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
	checks := make(map[string]bool, len(s.Checks))
	for _, check := range s.Checks {
		if !workflowKey.MatchString(check.ID) || checks[check.ID] || validateBlockerText("behavior", check.Requirement, 240) != nil {
			return errors.New("open-ended Git checks require distinct names and bounded observable requirements")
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
	if Marshal(measurement) != capture.MeasurementJSON {
		return "", errors.New("open-ended Git acceptance observation differs from its preserved candidate")
	}
	if err := requireCapturedArtifactReview(tx, target); err != nil {
		return "", err
	}
	var size int64
	for _, file := range measurement.Files {
		size += file.Size
	}
	evidence, err := recordArtifactVerification(tx, target, CommittedArtifactObservation{Revision: capture.Revision, SHA256: capture.SHA256, Size: size}, &grant)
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
