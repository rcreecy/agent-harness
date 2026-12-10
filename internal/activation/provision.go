package activation

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

// ProvisionDelegatedReviewer prepares one read-only worker through the
// operator-approved local runtime. The worker starts idle with a paused Goal.
func ProvisionDelegatedReviewer(binding CoordinatorBinding, grant store.CoordinatorGrant, requestID string) (store.NativeWorkerReservation, error) {
	return provisionDelegatedWorker(binding, grant, requestID, core.RoleReviewer, func(store.NativeWorkerReservation) (nativecontrol.ProvisionResult, error) {
		return nativecontrol.ProvisionPaused(context.Background(), grant.NativeSocket, binding.Manifest.ProjectRoot)
	}, nil)
}

// ValidateWritableWorkspace checks the installed boundaries independently of
// the native policy returned by the selected App Server.
func ValidateWritableWorkspace(m Manifest, profile string) error {
	if !filepath.IsAbs(profile) || requireDirectCoordinatorPath(profile) != nil {
		return errors.New("writable worker requires a direct private Codex profile")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return errors.New("could not establish the ordinary Codex profile path")
	}
	ordinary := filepath.Join(home, ".codex")
	if containsPath(ordinary, profile) || containsPath(profile, ordinary) {
		return errors.New("writable worker requires a Codex profile separate from the ordinary profile")
	}
	for _, path := range []string{m.StateRoot, m.ArtifactRoot, profile} {
		if containsPath(m.ProjectRoot, path) || containsPath(path, m.ProjectRoot) {
			return errors.New("writable worker workspace must be separate from the native profile, Harness state and artifacts")
		}
	}
	return nil
}

func inspectWritableDispatchTarget(ctx context.Context, m Manifest, grant store.CoordinatorGrant, session string) (nativecontrol.Inspection, error) {
	if err := ValidateWritableWorkspace(m, grant.WritableCodexProfile); err != nil {
		return nativecontrol.Inspection{}, err
	}
	return nativecontrol.CheckWritableWorker(ctx, grant.NativeSocket, m.ProjectRoot, grant.WritableCodexProfile, session)
}

func inspectDelegatedDispatchTarget(ctx context.Context, db *store.Store, m Manifest, grant store.CoordinatorGrant, session string, verifySnapshot func(store.Workspace) error) (nativecontrol.Inspection, error) {
	role, err := db.SessionRole(grant.ProjectID, session)
	if err != nil {
		return nativecontrol.Inspection{}, err
	}
	if role == core.RoleReviewer && grant.SnapshotReviewerProfile != "" {
		snapshot, found, err := db.NativeReviewerWorkspace(grant, session)
		if err != nil {
			return nativecontrol.Inspection{}, err
		}
		if found {
			if snapshot.Archived || snapshot.Socket != grant.NativeSocket || snapshot.Profile != grant.SnapshotReviewerProfile ||
				ValidateSnapshotReviewerRoute(m, snapshot.Workspace, snapshot.Profile) != nil {
				return nativecontrol.Inspection{State: nativecontrol.Mismatch, Reason: "snapshot_reviewer_binding_unconfirmed"}, nil
			}
			if verifySnapshot == nil || verifySnapshot(snapshot.Workspace) != nil || ctx.Err() != nil {
				return nativecontrol.Inspection{State: nativecontrol.Mismatch, Reason: "snapshot_reviewer_revision_unconfirmed"}, nil
			}
			return nativecontrol.CheckSnapshotReviewer(ctx, snapshot.Socket, snapshot.Workspace.Directory, snapshot.Profile, session)
		}
	}
	if role != core.RoleImplementation || grant.WritableCodexProfile == "" {
		return nativecontrol.Inspect(ctx, grant.NativeSocket, m.ProjectRoot, session)
	}
	if !grant.WorkspaceWriters {
		return inspectWritableDispatchTarget(ctx, m, grant, session)
	}
	writer, bound, err := db.NativeWriterWorkspace(grant, session)
	if err != nil || !bound {
		return nativecontrol.Inspection{}, errors.New("native writer has no current worktree binding")
	}
	if err := ValidateWritableWorktree(m, writer.Workspace, grant.WritableCodexProfile); err != nil {
		return nativecontrol.Inspection{State: nativecontrol.Mismatch, Reason: "workspace_identity_unconfirmed"}, nil
	}
	return nativecontrol.CheckManagedWorkspaceWriter(ctx, grant.NativeSocket, writer.Workspace.Directory, grant.WritableCodexProfile, session)
}

func ProvisionDelegatedImplementation(binding CoordinatorBinding, grant store.CoordinatorGrant, requestID string) (store.NativeWorkerReservation, error) {
	if grant.WorkspaceWriters || grant.WritableCodexProfile == "" || grant.MaxConcurrency != 1 || grant.CodexExecutable == "" {
		return store.NativeWorkerReservation{}, errors.New("coordinator grant does not authorize an isolated writable worker")
	}
	if err := ValidateWritableWorkspace(binding.Manifest, grant.WritableCodexProfile); err != nil {
		return store.NativeWorkerReservation{}, err
	}
	return provisionDelegatedWorker(binding, grant, requestID, core.RoleImplementation, func(store.NativeWorkerReservation) (nativecontrol.ProvisionResult, error) {
		return nativecontrol.ProvisionPausedWritable(context.Background(), grant.NativeSocket, binding.Manifest.ProjectRoot, grant.WritableCodexProfile)
	}, nil)
}

func ProvisionDelegatedWorkspaceWriter(binding CoordinatorBinding, grant store.CoordinatorGrant, request, workspaceID, taskID string, version int,
	check func(store.Workspace) error,
) (store.NativeWorkerReservation, error) {
	var workspace store.Workspace
	return provisionDelegatedWorker(binding, grant, request, core.RoleImplementation, func(store.NativeWorkerReservation) (nativecontrol.ProvisionResult, error) {
		return nativecontrol.ProvisionPausedWritable(context.Background(), grant.NativeSocket, workspace.Directory, grant.WritableCodexProfile)
	}, func(db *store.Store) (store.NativeWorkerReservation, error) {
		// Read a persisted identity before inspecting mutable workspace
		// contents. A replay never launches or reconfigures a thread.
		if previous, found, err := db.ReplayWorkspaceWriter(grant, request, workspaceID, taskID, version); err != nil || found {
			return previous, err
		}
		var err error
		workspace, err = db.Workspace(grant.ProjectID, workspaceID)
		if err != nil {
			return store.NativeWorkerReservation{}, err
		}
		if err := ValidateWritableWorktree(binding.Manifest, workspace, grant.WritableCodexProfile); err != nil {
			return store.NativeWorkerReservation{}, err
		}
		if err := check(workspace); err != nil {
			return store.NativeWorkerReservation{}, err
		}
		return db.ReserveWorkspaceWriter(grant, request, workspaceID, taskID, version)
	})
}

func AdoptUnassignedWorkspaceWriter(binding CoordinatorBinding, grant store.CoordinatorGrant, reservation string) (store.NativeWorkerReservation, error) {
	db, err := store.Open(binding.Database)
	if err != nil {
		return store.NativeWorkerReservation{}, err
	}
	defer db.Close()
	var result store.NativeWorkerReservation
	err = db.WithDispatchLock(func() error {
		current, err := BindCoordinator(binding.Manifest.ProjectRoot)
		if err != nil || current.Database != binding.Database || current.Manifest.ProjectID != grant.ProjectID ||
			current.Manifest.DispatchMode != "ACTIVE" || !current.Manifest.CanaryVerified || !current.Manifest.TaskCanaryVerified ||
			current.Manifest.NativeDelivery != "PASS" || current.Manifest.Scheduler != "PASS" {
			return errors.New("writer recovery requires the current verified native activation")
		}
		if session, err := current.ApprovedSession(); err != nil || session != grant.SessionID {
			return errors.New("writer recovery requires the installed coordinator enrollment")
		}
		if replay, _ := db.CoordinatorAdoptedWriter(grant, reservation); replay.ID != "" {
			result = replay
			return nil
		}
		worker, route, err := db.CoordinatorUnassignedWriterForRecovery(grant, reservation)
		if err != nil {
			return err
		}
		if worker.GrantVersion == grant.Version {
			result = worker
			return nil
		}
		if err := ValidateWritableWorktree(current.Manifest, route.Workspace, grant.WritableCodexProfile); err != nil {
			return err
		}
		observed, err := nativecontrol.CheckUnassignedManagedWorkspaceWriter(context.Background(), grant.NativeSocket, route.Workspace.Directory,
			grant.WritableCodexProfile, worker.NativeSessionID)
		if err != nil || observed.State != nativecontrol.Observed || observed.Turn != nil || observed.TurnUnavailable ||
			observed.Thread == nil || len(observed.Thread.ActiveFlags) != 0 {
			return errors.New("writer recovery requires a verified idle managed session with no turns or pending activity")
		}
		result, err = db.AdoptUnassignedWriterWithLockHeld(grant, worker, route)
		return err
	})
	return result, err
}

func ValidateWritableWorktree(m Manifest, workspace store.Workspace, profile string) error {
	if err := ValidateWritableWorktreeRoute(m, workspace, profile); err != nil {
		return err
	}
	admin := filepath.Join(m.ProjectRoot, ".git", "worktrees", workspace.ID)
	dotGit := filepath.Join(workspace.Directory, ".git")
	for path, expected := range map[string]string{
		dotGit: "gitdir: " + filepath.ToSlash(admin), filepath.Join(admin, "gitdir"): filepath.ToSlash(dotGit),
		filepath.Join(admin, "commondir"): "../..", filepath.Join(admin, "HEAD"): workspace.BaseRevision,
		filepath.Join(admin, "locked"):              "AgentHarness workspace " + workspace.ID,
		filepath.Join(admin, "agent-harness-owner"): "AgentHarness workspace " + workspace.ID,
	} {
		if !workspaceWriterMetadataMatches(path, expected) {
			return errors.New("native writer worktree registration differs from its pinned identity")
		}
	}
	// Dispatch may resume the session and load its local configuration.
	// Interrupt only reads the already active thread and does not resume it.
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	for root := workspace.Directory; !samePath(root, home); root = filepath.Dir(root) {
		for _, name := range []string{".codex", ".mcp.json"} {
			if _, err := os.Lstat(filepath.Join(root, name)); !errors.Is(err, os.ErrNotExist) {
				return errors.New("native writer requires no unreviewed local Codex configuration in its workspace ancestry")
			}
		}
		if filepath.Dir(root) == root {
			break
		}
	}
	return nil
}

// ValidateWritableWorktreeRoute checks the recorded directory for observing or
// stopping an existing turn. Starting work also requires valid Git metadata.
func ValidateWritableWorktreeRoute(m Manifest, workspace store.Workspace, profile string) error {
	if workspace.ProjectID != m.ProjectID || !samePath(workspace.Repository, m.ProjectRoot) ||
		workspace.Strategy != "GIT_WORKTREE" || workspace.State != "READY" || workspace.AdminID != workspace.ID ||
		!nativecontrol.IsDirectLocalDirectory(workspace.Directory) ||
		containsPath(m.ProjectRoot, workspace.Directory) || containsPath(workspace.Directory, m.ProjectRoot) {
		return errors.New("native writer requires a direct isolated managed worktree")
	}
	if workspace.ID != filepath.Base(workspace.Directory) {
		return errors.New("native writer workspace directory does not match its identity")
	}
	m.ProjectRoot = workspace.Directory
	return ValidateWritableWorkspace(m, profile)
}

func workspaceWriterMetadataMatches(path, expected string) bool {
	if requireDirectCoordinatorPath(path) != nil {
		return false
	}
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() || before.Size() < 1 || before.Size() > 4096 {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	current, err := file.Stat()
	if err != nil || !os.SameFile(before, current) {
		return false
	}
	content, err := io.ReadAll(io.LimitReader(file, 4097))
	actual := strings.TrimSuffix(strings.TrimSuffix(string(content), "\n"), "\r")
	return err == nil && len(content) <= 4096 && filepath.ToSlash(actual) == expected
}

func provisionDelegatedWorker(binding CoordinatorBinding, grant store.CoordinatorGrant, requestID, role string,
	provision func(store.NativeWorkerReservation) (nativecontrol.ProvisionResult, error),
	reserve func(*store.Store) (store.NativeWorkerReservation, error),
) (store.NativeWorkerReservation, error) {
	session, err := binding.ApprovedSession()
	if err != nil {
		return store.NativeWorkerReservation{}, err
	}
	if binding.Manifest.ProjectID != grant.ProjectID || session != grant.SessionID || grant.NativeSocket == "" {
		return store.NativeWorkerReservation{}, errors.New("worker provisioning requires the bound coordinator and delegated local runtime")
	}
	db, err := store.Open(binding.Database)
	if err != nil {
		return store.NativeWorkerReservation{}, err
	}
	defer db.Close()
	var outcome store.NativeWorkerReservation
	err = db.WithDispatchLock(func() error {
		if role == core.RoleImplementation {
			current, err := BindCoordinator(binding.Manifest.ProjectRoot)
			if err != nil || current.Database != binding.Database || current.Manifest.ProjectID != grant.ProjectID ||
				current.Manifest.CoordinatorSession != grant.SessionID || current.Manifest.DispatchMode != "ACTIVE" ||
				!current.Manifest.CanaryVerified || !current.Manifest.TaskCanaryVerified ||
				current.Manifest.NativeDelivery != "PASS" || current.Manifest.Scheduler != "PASS" {
				return errors.New("writable worker allocation requires current verified ACTIVE native activation")
			}
		}
		var reservation store.NativeWorkerReservation
		var err error
		if reserve == nil {
			reservation, err = db.ReserveNativeWorker(grant, requestID, role)
		} else {
			reservation, err = reserve(db)
		}
		if err != nil {
			return err
		}
		if !reservation.Fresh {
			outcome = reservation
			return nil
		}
		observation, err := provision(reservation)
		state := "UNKNOWN"
		switch {
		case err != nil || !observation.Attempted:
			state = "FAILED_DEFINITE"
		case observation.State == nativecontrol.Observed:
			state = "OBSERVED"
		}
		outcome, err = db.FinishNativeWorker(grant, reservation.ID, state, observation.ThreadID)
		return err
	})
	return outcome, err
}
