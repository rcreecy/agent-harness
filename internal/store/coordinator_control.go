package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"time"
	"unicode/utf8"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
)

const coordinatorGrantKey = "coordinator_grant/"
const coordinatorGrantMaxBytes = 16 << 10

// CoordinatorGrant records operator delegation for the configured local
// control process. It is a policy record and carries no authentication secret.
type CoordinatorGrant struct {
	ProjectID                  string `json:"project_id"`
	MissionID                  string `json:"mission_id,omitempty"`
	SessionID                  string `json:"session_id,omitempty"`
	Version                    int    `json:"version"`
	MaxConcurrency             int    `json:"max_concurrency,omitempty"`
	MaxProvisionAttempts       int    `json:"max_provision_attempts,omitempty"`
	Active                     bool   `json:"active"`
	CodexExecutable            string `json:"codex_executable,omitempty"`
	NativeSocket               string `json:"native_socket,omitempty"`
	InitializeMission          bool   `json:"initialize_mission,omitempty"`
	AllowObjectiveAmendment    bool   `json:"allow_objective_amendment,omitempty"`
	ArtifactGitExecutable      string `json:"artifact_git_executable,omitempty"`
	AllowReviewerInterrupt     bool   `json:"allow_reviewer_interrupt,omitempty"`
	WritableCodexProfile       string `json:"writable_codex_profile,omitempty"`
	AllowWriterInterrupt       bool   `json:"allow_writer_interrupt,omitempty"`
	WorkspaceWriters           bool   `json:"workspace_writers,omitempty"`
	AllowManagedGoalPause      bool   `json:"allow_managed_goal_pause,omitempty"`
	AllowManagedRetirement     bool   `json:"allow_managed_retirement,omitempty"`
	AllowWorkspaceCleanup      bool   `json:"allow_workspace_cleanup,omitempty"`
	AllowSnapshotCleanup       bool   `json:"allow_snapshot_cleanup,omitempty"`
	AllowScratchWorkspace      bool   `json:"allow_scratch_workspace,omitempty"`
	AllowArtifactWorkspace     bool   `json:"allow_artifact_workspace,omitempty"`
	IntegrationTarget          string `json:"integration_target,omitempty"`
	IntegrationRecipePath      string `json:"integration_recipe_path,omitempty"`
	IntegrationRecipeSHA256    string `json:"integration_recipe_sha256,omitempty"`
	AllowWorkspaceCapture      bool   `json:"allow_workspace_capture,omitempty"`
	AllowIntegrationAccept     bool   `json:"allow_integration_accept,omitempty"`
	WorkspacePrepareRoot       string `json:"workspace_prepare_root,omitempty"`
	WorkspacePrepareBase       string `json:"workspace_prepare_base,omitempty"`
	AllowUnusedWorktreeCleanup bool   `json:"allow_unused_worktree_cleanup,omitempty"`
	AllowTeamArtifactAdmission bool   `json:"allow_team_artifact_admission,omitempty"`
	AllowOpenEndedGit          bool   `json:"allow_open_ended_git,omitempty"`
	SnapshotReviewerProfile    string `json:"snapshot_reviewer_profile,omitempty"`
}

// CoordinatorGrant returns the persisted grant. A project without a grant has
// an inactive grant at version zero.
func (s *Store) CoordinatorGrant(projectID string) (CoordinatorGrant, error) {
	if err := validateCoordinatorIdentifier("project", projectID); err != nil {
		return CoordinatorGrant{}, err
	}
	return readCoordinatorGrant(s.db, projectID)
}

func readCoordinatorGrant(db interface {
	QueryRow(string, ...any) *sql.Row
}, projectID string) (CoordinatorGrant, error) {
	var raw sql.NullString
	err := db.QueryRow(`SELECT CASE WHEN length(CAST(value AS BLOB))<=? THEN value END
		FROM runtime_state WHERE key=?`, coordinatorGrantMaxBytes, coordinatorGrantKey+projectID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return CoordinatorGrant{ProjectID: projectID}, nil
	}
	if err != nil {
		return CoordinatorGrant{}, err
	}
	var grant CoordinatorGrant
	if !raw.Valid || json.Unmarshal([]byte(raw.String), &grant) != nil || Marshal(grant) != raw.String ||
		grant.ProjectID != projectID || grant.Version < 1 || grant.MaxConcurrency < 1 || grant.MaxConcurrency > instanceConcurrencyLimit ||
		!validNativeWorkerProvisionBudget(grant) ||
		validateCoordinatorIdentifier("mission", grant.MissionID) != nil || validateCoordinatorIdentifier("session", grant.SessionID) != nil ||
		(grant.InitializeMission && grant.AllowObjectiveAmendment) ||
		(grant.AllowReviewerInterrupt && grant.NativeSocket == "") ||
		(grant.WritableCodexProfile != "" && !validWritableRuntimeGrant(grant)) ||
		(grant.WorkspaceWriters && !validWorkspaceWriterGrant(grant)) ||
		((grant.AllowManagedGoalPause || grant.AllowManagedRetirement || grant.AllowWorkspaceCapture) && !validWorkspaceWriterGrant(grant)) ||
		(grant.AllowWorkspaceCleanup && !validWorkspaceCleanupGrant(grant)) ||
		(grant.AllowSnapshotCleanup && !validSnapshotCleanupGrant(grant)) ||
		!validWorkspacePreparationGrant(grant) || !validUnusedWorktreeCleanupGrant(grant) || !validScratchWorkspaceGrant(grant) ||
		!validTeamArtifactAdmissionGrant(grant) || !validOpenEndedGitGrant(grant) ||
		!validIntegrationPreparationGrant(grant) || !validIntegrationCheckGrant(grant) || (grant.AllowIntegrationAccept && grant.IntegrationTarget == "") ||
		(grant.AllowWriterInterrupt && (grant.WritableCodexProfile == "" || grant.CodexExecutable == "")) ||
		(grant.CodexExecutable != "" && (grant.InitializeMission || len(grant.CodexExecutable) > 4096 || !filepath.IsAbs(grant.CodexExecutable))) ||
		(grant.NativeSocket != "" && (grant.InitializeMission || len(grant.NativeSocket) > 4096 || !filepath.IsAbs(grant.NativeSocket))) ||
		(grant.ArtifactGitExecutable != "" && (grant.InitializeMission || len(grant.ArtifactGitExecutable) > 4096 || !filepath.IsAbs(grant.ArtifactGitExecutable))) {
		return CoordinatorGrant{}, errors.New("stored coordinator grant is invalid")
	}
	return grant, nil
}

// IssueCoordinatorGrant replaces any previous grant for the project with a
// new generation. The operator supplies the expected current version.
func (s *Store) IssueCoordinatorGrant(projectID, missionID, sessionID string, expectedVersion, maxConcurrency int) (CoordinatorGrant, error) {
	return s.issueCoordinatorGrant(CoordinatorGrant{ProjectID: projectID, MissionID: missionID,
		SessionID: sessionID, MaxConcurrency: maxConcurrency}, expectedVersion)
}

// IssueCoordinatorDispatchGrant adds explicit authority to send one bounded
// native task directive at a time through the approved local Codex executable.
func (s *Store) IssueCoordinatorDispatchGrant(projectID, missionID, sessionID string, expectedVersion, maxConcurrency int, codexExecutable string) (CoordinatorGrant, error) {
	if codexExecutable == "" {
		return CoordinatorGrant{}, errors.New("native dispatch requires a local Codex executable")
	}
	return s.issueCoordinatorGrant(CoordinatorGrant{ProjectID: projectID, MissionID: missionID,
		SessionID: sessionID, MaxConcurrency: maxConcurrency, CodexExecutable: codexExecutable}, expectedVersion)
}

func (s *Store) IssueCoordinatorRuntimeGrant(projectID, missionID, sessionID string, expectedVersion, maxConcurrency int, codexExecutable, socketPath string) (CoordinatorGrant, error) {
	if socketPath == "" {
		return CoordinatorGrant{}, errors.New("worker provisioning requires an explicitly selected local socket")
	}
	return s.issueCoordinatorGrant(CoordinatorGrant{ProjectID: projectID, MissionID: missionID,
		SessionID: sessionID, MaxConcurrency: maxConcurrency, CodexExecutable: codexExecutable, NativeSocket: socketPath}, expectedVersion)
}

// IssueCoordinatorArtifactGrant delegates deterministic verification of existing
// committed artifact policies. Additional capabilities remain explicitly opt-in.
func (s *Store) IssueCoordinatorArtifactGrant(projectID, missionID, sessionID string, expectedVersion, maxConcurrency int, codexExecutable, socketPath, artifactGitExecutable string, allowObjectiveAmendment bool) (CoordinatorGrant, error) {
	if artifactGitExecutable == "" {
		return CoordinatorGrant{}, errors.New("committed artifact verification requires an explicitly approved local Git executable")
	}
	return s.issueCoordinatorGrant(CoordinatorGrant{ProjectID: projectID, MissionID: missionID,
		SessionID: sessionID, MaxConcurrency: maxConcurrency, CodexExecutable: codexExecutable, NativeSocket: socketPath,
		ArtifactGitExecutable: artifactGitExecutable, AllowObjectiveAmendment: allowObjectiveAmendment}, expectedVersion)
}

func (s *Store) IssueCoordinatorIntegrationGrant(grant CoordinatorGrant, expectedVersion int) (CoordinatorGrant, error) {
	if grant.IntegrationTarget == "" || !validIntegrationPreparationGrant(grant) || grant.WorkspaceWriters || grant.WritableCodexProfile != "" || grant.AllowWorkspaceCleanup {
		return CoordinatorGrant{}, errors.New("integration preparation requires the exact approved local target and Git executable")
	}
	return s.issueCoordinatorGrant(grant, expectedVersion)
}

// IssueCoordinatorTeamArtifactGrant adds stage policy admission to the local
// artifact verifier grant. Managed writers use their separate grant issuer.
func (s *Store) IssueCoordinatorTeamArtifactGrant(projectID, missionID, sessionID string, expectedVersion, maxConcurrency int, codexExecutable, socketPath, git string, allowObjectiveAmendment bool) (CoordinatorGrant, error) {
	return s.issueCoordinatorGrant(CoordinatorGrant{ProjectID: projectID, MissionID: missionID, SessionID: sessionID, MaxConcurrency: maxConcurrency,
		CodexExecutable: codexExecutable, NativeSocket: socketPath, ArtifactGitExecutable: git,
		AllowObjectiveAmendment: allowObjectiveAmendment, AllowTeamArtifactAdmission: true}, expectedVersion)
}

// IssueCoordinatorReviewerInterruptGrant explicitly delegates exact-turn
// interruption for reviewers provisioned under this private runtime grant.
func (s *Store) IssueCoordinatorReviewerInterruptGrant(grant CoordinatorGrant, expectedVersion int) (CoordinatorGrant, error) {
	if grant.InitializeMission || grant.NativeSocket == "" {
		return CoordinatorGrant{}, errors.New("reviewer interruption requires an existing mission and an explicitly selected local socket")
	}
	grant.AllowReviewerInterrupt = true
	return s.issueCoordinatorGrant(grant, expectedVersion)
}

func (s *Store) IssueCoordinatorWritableWorkerGrant(grant CoordinatorGrant, expectedVersion int) (CoordinatorGrant, error) {
	if !validWritableRuntimeGrant(grant) || grant.CodexExecutable == "" || ((grant.WorkspaceWriters || grant.AllowManagedGoalPause || grant.AllowManagedRetirement) && !validWorkspaceWriterGrant(grant)) {
		return CoordinatorGrant{}, errors.New("writable worker delegation requires an initialized mission, a private socket and profile, and either a single-writer ceiling or a managed workspace policy")
	}
	if grant.AllowWorkspaceCleanup && !validWorkspaceCleanupGrant(grant) {
		return CoordinatorGrant{}, errors.New("invalid managed workspace cleanup grant")
	}
	return s.issueCoordinatorGrant(grant, expectedVersion)
}

func (s *Store) IssueCoordinatorSnapshotReviewerGrant(grant CoordinatorGrant, expectedVersion int) (CoordinatorGrant, error) {
	if grant.SnapshotReviewerProfile == "" || grant.WorkspaceWriters || grant.WritableCodexProfile != "" {
		return CoordinatorGrant{}, errors.New("snapshot reviewer delegation requires a private read-only worker profile")
	}
	return s.issueCoordinatorGrant(grant, expectedVersion)
}

func (s *Store) IssueCoordinatorWorkspaceCleanupGrant(project, mission, session string, expectedVersion int, git string) (CoordinatorGrant, error) {
	grant := CoordinatorGrant{ProjectID: project, MissionID: mission, SessionID: session, MaxConcurrency: 1,
		ArtifactGitExecutable: git, AllowWorkspaceCleanup: true}
	if !validWorkspaceCleanupGrant(grant) {
		return CoordinatorGrant{}, errors.New("workspace cleanup requires an approved absolute Git executable")
	}
	return s.issueCoordinatorGrant(grant, expectedVersion)
}

func (s *Store) IssueCoordinatorSnapshotCleanupGrant(project, mission, session string, expectedVersion int, git string) (CoordinatorGrant, error) {
	grant := CoordinatorGrant{ProjectID: project, MissionID: mission, SessionID: session, MaxConcurrency: 1,
		ArtifactGitExecutable: git, AllowWorkspaceCleanup: true, AllowSnapshotCleanup: true}
	return s.issueCoordinatorGrant(grant, expectedVersion)
}

func validSnapshotCleanupGrant(grant CoordinatorGrant) bool {
	return grant.AllowWorkspaceCleanup && validWorkspaceCleanupGrant(grant) && (grant.WorkspaceCleanupOnly() ||
		(grant.WorkspacePrepareRoot != "" && validWorkspacePreparationGrant(grant) && grant.SnapshotReviewerProfile != ""))
}

func validWorkspaceCleanupGrant(grant CoordinatorGrant) bool {
	return !grant.InitializeMission && filepath.IsAbs(grant.ArtifactGitExecutable) &&
		(validWorkspaceWriterGrant(grant) || (grant.WorkspaceCleanupOnly() && grant.MaxConcurrency == 1 &&
			grant.CodexExecutable == "" && grant.NativeSocket == "" && grant.WritableCodexProfile == "" &&
			!grant.AllowObjectiveAmendment && !grant.AllowReviewerInterrupt && !grant.AllowWriterInterrupt))
}

func (g CoordinatorGrant) WorkspaceCleanupOnly() bool {
	return g.AllowWorkspaceCleanup && !g.WorkspaceWriters
}

func (s *Store) IssueCoordinatorWriterRecoveryGrant(projectID, missionID, sessionID string, expectedVersion int, socket, profile string) (CoordinatorGrant, error) {
	grant := CoordinatorGrant{ProjectID: projectID, MissionID: missionID, SessionID: sessionID, MaxConcurrency: 1, NativeSocket: socket, WritableCodexProfile: profile}
	if !validWritableRuntimeGrant(grant) {
		return CoordinatorGrant{}, errors.New("writer archive recovery requires an initialized mission and its private socket and profile")
	}
	return s.issueCoordinatorGrant(grant, expectedVersion)
}

func validWritableRuntimeGrant(grant CoordinatorGrant) bool {
	return !grant.InitializeMission && grant.NativeSocket != "" && (grant.MaxConcurrency == 1 || validWorkspaceWriterGrant(grant)) &&
		len(grant.WritableCodexProfile) <= 4096 && filepath.IsAbs(grant.WritableCodexProfile)
}

func validWorkspaceWriterGrant(grant CoordinatorGrant) bool {
	return grant.WorkspaceWriters && grant.WritableCodexProfile != "" && grant.CodexExecutable != "" &&
		filepath.IsAbs(grant.ArtifactGitExecutable)
}

func validWorkspacePreparationGrant(grant CoordinatorGrant) bool {
	return (grant.WorkspacePrepareRoot == "" && grant.WorkspacePrepareBase == "") ||
		(validWorkspaceWriterGrant(grant) && len(grant.WorkspacePrepareRoot) <= 180 &&
			filepath.IsAbs(grant.WorkspacePrepareRoot) && filepath.Clean(grant.WorkspacePrepareRoot) == grant.WorkspacePrepareRoot &&
			reviewRevisionPattern.MatchString(grant.WorkspacePrepareBase))
}

func validScratchWorkspaceGrant(grant CoordinatorGrant) bool {
	return (!grant.AllowScratchWorkspace && !grant.AllowArtifactWorkspace) || (grant.WorkspacePrepareRoot != "" && validWorkspacePreparationGrant(grant))
}

func (g CoordinatorGrant) AllowsDirectoryWorkspace(strategy string) bool {
	return (strategy == "SCRATCH_DIRECTORY" && g.AllowScratchWorkspace) ||
		(strategy == "ARTIFACT_DIRECTORY" && g.AllowArtifactWorkspace)
}

func (g CoordinatorGrant) AllowsBaseSnapshot() bool {
	return g.SnapshotReviewerProfile != "" && g.WorkspacePrepareRoot != "" && validWorkspacePreparationGrant(g)
}

func IsDirectoryWorkspace(strategy string) bool {
	return strategy == "SCRATCH_DIRECTORY" || strategy == "ARTIFACT_DIRECTORY"
}

func validUnusedWorktreeCleanupGrant(grant CoordinatorGrant) bool {
	return !grant.AllowUnusedWorktreeCleanup || (grant.AllowWorkspaceCleanup && grant.WorkspacePrepareRoot != "" && validWorkspacePreparationGrant(grant))
}

func (g CoordinatorGrant) WriterArchiveRecoveryOnly() bool {
	return g.WritableCodexProfile != "" && g.CodexExecutable == ""
}

func (s *Store) issueCoordinatorGrant(grant CoordinatorGrant, expectedVersion int) (CoordinatorGrant, error) {
	if !validNativeWorkerProvisionBudget(grant) {
		return CoordinatorGrant{}, fmt.Errorf("provisioning budget requires a managed native writer grant and 1 through %d attempts", MaxNativeWorkerProvisionAttempts)
	}
	if grant.AllowSnapshotCleanup && !validSnapshotCleanupGrant(grant) {
		return CoordinatorGrant{}, errors.New("snapshot cleanup requires explicit scope, custody and approved Git")
	}
	if grant.SnapshotReviewerProfile != "" && (grant.InitializeMission || grant.NativeSocket == "" || grant.CodexExecutable == "" ||
		!filepath.IsAbs(grant.SnapshotReviewerProfile) || len(grant.SnapshotReviewerProfile) > 4096 ||
		!filepath.IsAbs(grant.ArtifactGitExecutable) || grant.WorkspaceCleanupOnly() || grant.WriterArchiveRecoveryOnly()) {
		return CoordinatorGrant{}, errors.New("snapshot reviewers require an initialized dispatch grant, private runtime, and approved Git")
	}
	if !validTeamArtifactAdmissionGrant(grant) || !validOpenEndedGitGrant(grant) {
		return CoordinatorGrant{}, errors.New("team artifact admission requires an initialized mission with delegated Git verification")
	}
	if !validWorkspacePreparationGrant(grant) || !validScratchWorkspaceGrant(grant) {
		return CoordinatorGrant{}, errors.New("workspace preparation requires a managed writer grant, an approved pool and exact base revision")
	}
	if !validUnusedWorktreeCleanupGrant(grant) {
		return CoordinatorGrant{}, errors.New("unused worktree cleanup requires explicit preparation and cleanup delegation")
	}
	if !validIntegrationPreparationGrant(grant) || !validIntegrationCheckGrant(grant) || (grant.AllowIntegrationAccept && grant.IntegrationTarget == "") || (grant.AllowWorkspaceCapture && !validWorkspaceWriterGrant(grant)) {
		return CoordinatorGrant{}, errors.New("invalid integration preparation target or authority")
	}
	for _, field := range []struct{ name, value string }{{"project", grant.ProjectID}, {"session", grant.SessionID}} {
		if err := validateCoordinatorIdentifier(field.name, field.value); err != nil {
			return CoordinatorGrant{}, err
		}
	}
	if !grant.InitializeMission {
		if err := validateCoordinatorIdentifier("mission", grant.MissionID); err != nil {
			return CoordinatorGrant{}, err
		}
	}
	if expectedVersion < 0 || grant.MaxConcurrency < 1 || grant.MaxConcurrency > instanceConcurrencyLimit {
		return CoordinatorGrant{}, errors.New("coordinator grant requires a nonnegative expected version and a concurrency ceiling from 1 through 4")
	}
	var result CoordinatorGrant
	err := s.WithDispatchLock(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		current, err := readCoordinatorGrant(tx, grant.ProjectID)
		if err != nil {
			return err
		}
		if current.Version != expectedVersion {
			return core.ErrStaleVersion
		}
		if current.Version == math.MaxInt {
			return errors.New("coordinator grant version is exhausted")
		}
		grant.Version, grant.Active = current.Version+1, true
		if grant.InitializeMission {
			grant.MissionID, err = reserveCoordinatorMissionSlot(tx, grant.ProjectID)
			if err != nil {
				return err
			}
		}
		mission, err := readCoordinatorMission(tx, grant)
		if err != nil {
			return err
		}
		if grant.WriterArchiveRecoveryOnly() {
			id, _, err := findRecoverableWriterRetirement(tx, grant, "")
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if id == "" {
				return errors.New("writer archive recovery requires an unfinished archive in the exact delegated runtime")
			}
		} else if !mission.isOpen(grant.InitializeMission) && !(grant.WorkspaceCleanupOnly() && mission.status == core.MissionCompleted) {
			return errors.New("coordinator grant requires an open mission")
		}
		if grant.CodexExecutable != "" {
			if err := nativecontrol.ValidateExecutable(grant.CodexExecutable); err != nil {
				return err
			}
		}
		if grant.NativeSocket != "" {
			if err := nativecontrol.ValidateControlSocket(grant.NativeSocket); err != nil {
				return err
			}
		}
		if grant.ArtifactGitExecutable != "" {
			if err := validateArtifactGitExecutable(grant.ArtifactGitExecutable); err != nil {
				return err
			}
		}
		if err := writeCoordinatorGrant(tx, grant, "COORDINATOR_GRANT_ISSUED", "operator delegation"); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		result = grant
		return nil
	})
	return result, err
}

// RevokeCoordinatorGrant fences already launched control processes. It remains
// available when the grant's session or mission has become ineligible.
func (s *Store) RevokeCoordinatorGrant(projectID string, expectedVersion int) (CoordinatorGrant, error) {
	if err := validateCoordinatorIdentifier("project", projectID); err != nil {
		return CoordinatorGrant{}, err
	}
	var result CoordinatorGrant
	err := s.WithDispatchLock(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		grant, err := readCoordinatorGrant(tx, projectID)
		if err != nil {
			return err
		}
		if grant.Version != expectedVersion {
			return core.ErrStaleVersion
		}
		if !grant.Active {
			result = grant
			return nil
		}
		grant, err = revokeCoordinatorGrant(tx, grant, "operator revocation")
		if err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		result = grant
		return nil
	})
	return result, err
}

func revokeCoordinatorGrant(tx *sql.Tx, grant CoordinatorGrant, reason string) (CoordinatorGrant, error) {
	if grant.Version == math.MaxInt {
		return CoordinatorGrant{}, errors.New("coordinator grant version is exhausted")
	}
	grant.Active = false
	grant.Version++
	if err := writeCoordinatorGrant(tx, grant, "COORDINATOR_GRANT_REVOKED", reason); err != nil {
		return CoordinatorGrant{}, err
	}
	return grant, nil
}

func writeCoordinatorGrant(tx *sql.Tx, grant CoordinatorGrant, kind, reason string) error {
	encoded := Marshal(grant)
	if len(encoded) > coordinatorGrantMaxBytes {
		return errors.New("coordinator grant exceeds the stored policy size limit")
	}
	if _, err := tx.Exec(`INSERT INTO runtime_state(key,value) VALUES(?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, coordinatorGrantKey+grant.ProjectID, encoded); err != nil {
		return err
	}
	return insertMissionEvent(tx, grant.MissionID, kind, map[string]any{
		"project_id": grant.ProjectID, "session_id": grant.SessionID, "grant_version": grant.Version, "max_concurrency": grant.MaxConcurrency,
		"reason": reason, "native_dispatch_enabled": grant.Active && grant.CodexExecutable != "",
		"max_provision_attempts":           nativeWorkerProvisionLimit(grant),
		"mission_initialization_delegated": grant.Active && grant.InitializeMission,
		"objective_amendment_delegated":    grant.Active && grant.AllowObjectiveAmendment,
		"artifact_verification_delegated":  grant.Active && grant.ArtifactGitExecutable != "" && !grant.WorkspaceCleanupOnly(),
		"workspace_cleanup_delegated":      grant.Active && grant.AllowWorkspaceCleanup,
		"snapshot_cleanup_delegated":       grant.Active && grant.AllowSnapshotCleanup,
		"workspace_capture_delegated":      grant.Active && grant.AllowWorkspaceCapture,
		"integration_preparation_target":   grant.IntegrationTarget,
		"integration_acceptance_delegated": grant.Active && grant.AllowIntegrationAccept,
		"integration_recipe_sha256":        grant.IntegrationRecipeSHA256,
		"reviewer_interruption_delegated":  grant.Active && grant.AllowReviewerInterrupt,
		"snapshot_reviewer_delegated":      grant.Active && grant.SnapshotReviewerProfile != "",
		"writable_worker_delegated":        grant.Active && grant.WritableCodexProfile != "" && grant.CodexExecutable != "",
		"writer_interruption_delegated":    grant.Active && grant.AllowWriterInterrupt,
	})
}

// ValidateCoordinatorGrant checks a launch-time grant. A completed mission
// remains discoverable. Every mutation must recheck the grant in its own
// transaction and require an eligible mission state.
func (s *Store) ValidateCoordinatorGrant(grant CoordinatorGrant) error {
	return s.validateCoordinatorGrant(context.Background(), grant)
}

func (s *Store) validateCoordinatorGrant(ctx context.Context, grant CoordinatorGrant) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	mission, err := requireCoordinatorGrantBinding(tx, grant)
	if err != nil {
		return err
	}
	if mission.status != core.MissionCompleted && !mission.isOpen(grant.InitializeMission) {
		return errors.New("coordinator grant mission is unavailable")
	}
	return nil
}

func requireCoordinatorGrant(tx *sql.Tx, grant CoordinatorGrant) (core.Mission, error) {
	mission, err := requireCoordinatorGrantBinding(tx, grant)
	if err != nil {
		return core.Mission{}, err
	}
	if grant.WriterArchiveRecoveryOnly() || grant.WorkspaceCleanupOnly() {
		return core.Mission{}, errors.New("recovery and cleanup grants do not authorize mission mutations")
	}
	if !mission.isOpen(false) {
		return core.Mission{}, errors.New("coordinator operation requires an initialized open mission")
	}
	return mission.Mission, nil
}

func requireCoordinatorGrantBinding(tx *sql.Tx, grant CoordinatorGrant) (coordinatorMissionRecord, error) {
	if err := validateCoordinatorIdentifier("project", grant.ProjectID); err != nil {
		return coordinatorMissionRecord{}, err
	}
	current, err := readCoordinatorGrant(tx, grant.ProjectID)
	if err != nil {
		return coordinatorMissionRecord{}, err
	}
	if current.Version != grant.Version {
		return coordinatorMissionRecord{}, core.ErrStaleVersion
	}
	if !current.Active || current != grant {
		return coordinatorMissionRecord{}, errors.New("active coordinator grant does not match the configured binding")
	}
	return readCoordinatorMission(tx, current)
}

// requireCoordinatorDispatch validates authority in the decision or claim
// transaction. A nonempty task ID must belong to the granted mission.
func requireCoordinatorDispatch(tx *sql.Tx, grant CoordinatorGrant, taskID string) error {
	mission, err := requireCoordinatorGrant(tx, grant)
	if err != nil {
		return err
	}
	if grant.CodexExecutable == "" {
		return errors.New("coordinator grant does not authorize native dispatch")
	}
	if err := nativecontrol.ValidateExecutable(grant.CodexExecutable); err != nil {
		return err
	}
	if taskID == "" {
		return nil
	}
	if err := validateCoordinatorIdentifier("task", taskID); err != nil {
		return err
	}
	var scoped bool
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM tasks t JOIN missions m ON m.id=t.mission_id
		WHERE t.id=? AND m.id=? AND m.project_id=?)`, taskID, mission.MissionID, mission.ProjectID).Scan(&scoped)
	if err != nil {
		return err
	}
	if !scoped {
		return errors.New("coordinator grant does not authorize this task")
	}
	return nil
}

type coordinatorMissionRecord struct {
	core.Mission
	status  string
	version int
}

func (m coordinatorMissionRecord) isOpen(allowPending bool) bool {
	return m.status == core.MissionActive || m.status == core.MissionBlocked || m.status == core.MissionPaused || (allowPending && m.status == missionPendingInitialization)
}

func readCoordinatorMission(tx *sql.Tx, grant CoordinatorGrant) (coordinatorMissionRecord, error) {
	m := coordinatorMissionRecord{Mission: core.Mission{ProjectID: grant.ProjectID, MissionID: grant.MissionID}}
	var objective, authority sql.NullString
	err := tx.QueryRow(`SELECT CASE WHEN length(CAST(m.objective AS BLOB))<=16384 THEN m.objective END,
		CASE WHEN length(CAST(m.authority AS BLOB))<=8192 THEN m.authority END, m.policy_version,m.status,m.version
		FROM missions m JOIN sessions s ON s.project_id=m.project_id
		WHERE m.project_id=? AND m.id=? AND s.id=? AND s.status='ENROLLED' AND s.role='coordinator'`,
		grant.ProjectID, grant.MissionID, grant.SessionID).
		Scan(&objective, &authority, &m.PolicyVersion, &m.status, &m.version)
	if errors.Is(err, sql.ErrNoRows) {
		return coordinatorMissionRecord{}, errors.New("coordinator grant requires an enrolled coordinator and a mission in the project")
	}
	if err != nil {
		return coordinatorMissionRecord{}, err
	}
	if !objective.Valid || !authority.Valid {
		return coordinatorMissionRecord{}, errors.New("coordinator grant requires bounded mission metadata")
	}
	m.Objective, m.Authority = objective.String, authority.String
	return m, nil
}

// CoordinatorAdmitTask admits one task to the grant's mission and records the
// original response for replay. It grants neither assignment ownership nor a
// native dispatch operation.
func (s *Store) CoordinatorAdmitTask(grant CoordinatorGrant, requestID, objective, requiredGate, role string, dependencies []string) (core.Task, error) {
	return s.CoordinatorAdmitTaskInWorkstream(grant, requestID, objective, requiredGate, role, dependencies, "")
}

// CoordinatorAdmitTaskInWorkstream optionally creates immutable membership in
// the granted mission. An empty workstream preserves the ungrouped admission
// and replay contract.
func (s *Store) CoordinatorAdmitTaskInWorkstream(grant CoordinatorGrant, requestID, objective, requiredGate, role string, dependencies []string, workstreamID string) (core.Task, error) {
	return s.CoordinatorAdmitTaskWithProfile(grant, requestID, objective, requiredGate, role, dependencies, workstreamID, nil)
}

// CoordinatorAdmitTaskWithProfile pins a project-local specialist at admission.
// The profile supplies instructions under the existing task and grant policy.
func (s *Store) CoordinatorAdmitTaskWithProfile(grant CoordinatorGrant, requestID, objective, requiredGate, role string, dependencies []string, workstreamID string, profile *AgentDefinitionRef) (core.Task, error) {
	return s.CoordinatorAdmitTaskWithArtifact(grant, requestID, objective, requiredGate, role, dependencies, workstreamID, profile, nil)
}

func (g CoordinatorGrant) FreshGitTaskAdmissionDelegated() bool {
	return g.AllowTeamArtifactAdmission && g.AllowWorkspaceCapture && g.FreshWriterDelegated()
}

// CoordinatorAdmitTaskWithArtifact admits a pinned ordinary task and its
// optional committed Git artifact policy in the same transaction.
func (s *Store) CoordinatorAdmitTaskWithArtifact(grant CoordinatorGrant, requestID, objective, requiredGate, role string, dependencies []string, workstreamID string, profile *AgentDefinitionRef, artifact *TeamStageArtifact) (core.Task, error) {
	if err := validateCoordinatorIdentifier("request", requestID); err != nil {
		return core.Task{}, err
	}
	if err := validateCoordinatorIdentifier("required gate", requiredGate); err != nil {
		return core.Task{}, err
	}
	role, err := core.NormalizeRole(role)
	if err != nil || role == core.RoleCoordinator {
		return core.Task{}, errors.New("coordinator task requires a supported worker role")
	}
	if !utf8.ValidString(objective) || len(dependencies) > 32 {
		return core.Task{}, errors.New("coordinator task requires a valid UTF-8 objective and at most 32 prerequisites")
	}
	ordered := append([]string(nil), dependencies...)
	for _, prerequisite := range ordered {
		if err := validateCoordinatorIdentifier("prerequisite", prerequisite); err != nil {
			return core.Task{}, err
		}
	}
	slices.Sort(ordered)
	task := core.Task{ID: core.NewID(), MissionID: grant.MissionID, Objective: objective, Version: 1, RequiredGate: requiredGate, RequiredRole: role, Dependencies: ordered}
	if err := core.ValidateTask(task); err != nil {
		return core.Task{}, err
	}
	payload := map[string]any{"objective": objective, "required_gate": requiredGate, "role": role, "prerequisites": ordered}
	if profile != nil {
		payload["agent_definition"] = *profile
	}
	if artifact != nil {
		payload["artifact"] = *artifact
	}
	if workstreamID != "" {
		if err := validateCoordinatorIdentifier("workstream", workstreamID); err != nil {
			return core.Task{}, err
		}
		payload["workstream_id"] = workstreamID
	}
	digest := sha256.Sum256([]byte(Marshal(payload)))
	payloadHash := hex.EncodeToString(digest[:])
	tx, err := s.db.Begin()
	if err != nil {
		return core.Task{}, err
	}
	defer tx.Rollback()
	mission, err := requireCoordinatorGrant(tx, grant)
	if err != nil {
		return core.Task{}, err
	}
	// The mission survives coordinator replacement. Authorization above uses
	// the current grant; the replay identity remains stable across generations.
	scope := "coordinator_task_admit/" + Marshal([]string{mission.ProjectID, mission.MissionID})
	var storedHash, response sql.NullString
	err = tx.QueryRow(`SELECT CASE WHEN length(CAST(payload_hash AS BLOB))=64 THEN payload_hash END,
		CASE WHEN length(CAST(response AS BLOB))<=65536 THEN response END
		FROM idempotency WHERE scope=? AND request_id=?`, scope, requestID).
		Scan(&storedHash, &response)
	if err == nil {
		if !storedHash.Valid || !response.Valid {
			return core.Task{}, errors.New("invalid stored coordinator admission response")
		}
		if storedHash.String != payloadHash {
			return core.Task{}, errors.New("idempotency key reused with different payload")
		}
		var replay core.Task
		if json.Unmarshal([]byte(response.String), &replay) != nil || replay.ID == "" || replay.MissionID != mission.MissionID {
			return core.Task{}, errors.New("invalid stored coordinator admission response")
		}
		return replay, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return core.Task{}, err
	}
	if requiredGate == CommittedArtifactGate {
		if artifact == nil {
			return core.Task{}, errCommittedArtifactPolicyRequired
		}
		if profile == nil || role != core.RoleImplementation || !grant.FreshGitTaskAdmissionDelegated() {
			return core.Task{}, errors.New("committed artifact admission requires a pinned implementation profile and fresh Git task delegation")
		}
		if err := artifact.validate(); err != nil {
			return core.Task{}, err
		}
		if err := grant.authorizeOpenEndedGit(artifact); err != nil {
			return core.Task{}, err
		}
	} else if artifact != nil {
		return core.Task{}, errors.New("artifact policy requires the committed artifact gate")
	}
	if profile != nil {
		definition, err := readAgentDefinition(tx, mission.ProjectID, *profile)
		if err != nil {
			return core.Task{}, err
		}
		if definition.Role != role {
			return core.Task{}, errors.New("agent definition is incompatible with the task role")
		}
		if err := definition.validateExecutionGate(requiredGate); err != nil {
			return core.Task{}, err
		}
		task.NativeRequired = artifact != nil || definition.Runtime != (core.ProfileRuntime{})
	}
	if workstreamID != "" {
		var bound bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM workstreams WHERE id=? AND mission_id=?)`,
			workstreamID, mission.MissionID).Scan(&bound); err != nil {
			return core.Task{}, err
		}
		if !bound {
			return core.Task{}, errors.New("workstream is not in the granted mission")
		}
	}
	if err := admitCoordinatorTask(tx, mission, grant, &task, workstreamID); err != nil {
		return core.Task{}, err
	}
	if profile != nil {
		if _, err := tx.Exec(`INSERT INTO task_profile_pins(task_id,project_id,name,version) VALUES(?,?,?,?)`,
			task.ID, mission.ProjectID, profile.Name, profile.Version); err != nil {
			return core.Task{}, err
		}
	}
	if artifact != nil {
		if err := insertCommittedArtifactPolicy(tx, task.ID, committedArtifactPolicy(*artifact)); err != nil {
			return core.Task{}, err
		}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.Exec(`INSERT INTO idempotency(scope,request_id,payload_hash,response,created_at) VALUES(?,?,?,?,?)`,
		scope, requestID, payloadHash, Marshal(task), now); err != nil {
		return core.Task{}, err
	}
	if err := tx.Commit(); err != nil {
		return core.Task{}, err
	}
	return task, nil
}

func admitCoordinatorTask(tx *sql.Tx, mission core.Mission, grant CoordinatorGrant, task *core.Task, workstreamID string) error {
	if err := admitTask(tx, mission, task, task.NativeRequired || requiresDelegatedNativeTask(grant, task.RequiredRole)); err != nil {
		return err
	}
	if workstreamID != "" {
		_, err := tx.Exec(`INSERT INTO task_workstreams(task_id,mission_id,workstream_id) VALUES(?,?,?)`, task.ID, mission.MissionID, workstreamID)
		return err
	}
	return nil
}

func requiresDelegatedNativeTask(grant CoordinatorGrant, role string) bool {
	return grant.NativeSocket != "" && grant.CodexExecutable != "" &&
		(role == core.RoleReviewer || (role == core.RoleImplementation && grant.WritableCodexProfile != ""))
}

func validateCoordinatorIdentifier(name, value string) error {
	if !utf8.ValidString(value) {
		return fmt.Errorf("%s identifier is invalid", name)
	}
	return validateBoundedIdentifier(name, value)
}
