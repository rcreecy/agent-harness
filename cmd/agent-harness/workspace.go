package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"agent-harness/internal/activation"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

var workspaceIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func runWorkspace(operation string, args []string, output io.Writer) error {
	f := flag.NewFlagSet("workspace "+operation, flag.ContinueOnError)
	root := f.String("project-root", "", "installed project root")
	git := f.String("git", "", "approved absolute local Git executable")
	parent := f.String("workspace-root", "", "existing dedicated directory outside checkout and Harness state")
	mission := f.String("mission", "", "current mission")
	workstream := f.String("workstream", "", "optional workstream in the mission")
	base := f.String("base", "", "exact local base commit")
	revision := f.String("revision", "", "exact detached candidate commit")
	id := f.String("id", "", "durable workspace identity")
	request := f.String("request-id", "", "stable operator request for repeatable preparation")
	confirm := f.Bool("confirm", false, "authorize the exact workspace operation")
	unhandedOutbox := f.String("archived-unhanded-outbox", "", "exact archived unhanded Git directive for protected clean-worktree release")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || *root == "" {
		return errors.New("workspace operation requires the installed project root")
	}
	if *unhandedOutbox != "" && (operation != "retire" && operation != "reconcile" && operation != "preview") {
		return errors.New("archived unhanded worktree release requires preview, retire, or reconcile")
	}
	binding, err := activation.BindCoordinator(*root)
	if err != nil {
		return err
	}
	var db *store.Store
	if operation == "preview" || operation == "list" {
		db, err = store.OpenReadOnly(binding.Database)
	} else {
		db, err = store.Open(binding.Database)
	}
	if err != nil {
		return err
	}
	defer db.Close()
	m := binding.Manifest
	if operation == "list" {
		items, truncated, err := db.Workspaces(m.ProjectID)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(output, store.Marshal(map[string]any{"workspaces": items, "truncated": truncated}))
		return err
	}
	g := committedArtifactGit{executable: *git, root: m.ProjectRoot}
	var w store.Workspace
	if operation == "prepare" || operation == "prepare-snapshot" || operation == "prepare-scratch" {
		if !*confirm || *id != "" || *request == "" || *mission == "" || !safeWorkspaceParent(m, *parent) {
			return errors.New("workspace preparation requires confirmation, a request ID, active mission and direct, separate workspace root")
		}
		if operation == "prepare-scratch" {
			if *base != "" {
				return errors.New("scratch workspace preparation takes no base revision")
			}
			w, err = db.ReserveScratchDirectory(m.ProjectID, *mission, *workstream, m.ProjectRoot, *parent, *request)
		} else {
			if err := verifyWorkspaceBase(g, *base); err != nil {
				return err
			}
			reserve := db.ReserveWorktree
			if operation == "prepare-snapshot" {
				reserve = db.ReserveRevisionSnapshot
			}
			w, err = reserve(m.ProjectID, *mission, *workstream, m.ProjectRoot, *parent, *base, *request)
		}
		*id = w.ID
	} else if operation != "preview" && operation != "reconcile" && operation != "retire" && operation != "preserve-candidate" {
		return errors.New("unknown workspace operation")
	} else if operation == "retire" && !*confirm {
		return errors.New("workspace retirement requires confirmation that the exact workspace is in exclusive Harness custody")
	} else if operation == "preserve-candidate" && (!*confirm || !artifactGitOID.MatchString(*revision)) {
		return errors.New("candidate preservation requires exclusive Harness custody confirmation and an exact revision")
	}
	if err != nil {
		return err
	}
	if !workspaceIDPattern.MatchString(*id) {
		return errors.New("workspace requires its exact recorded UUID")
	}
	read := func() error {
		w, err = db.Workspace(m.ProjectID, *id)
		if err != nil {
			return err
		}
		if (w.Strategy != "GIT_WORKTREE" && w.Strategy != "READ_ONLY_SNAPSHOT" && !store.IsDirectoryWorkspace(w.Strategy)) ||
			w.ID != filepath.Base(w.Directory) || !sameArtifactPath(m.ProjectRoot, w.Repository) ||
			(operation != "preserve-candidate" && !safeWorkspaceParent(m, filepath.Dir(w.Directory))) {
			return errors.New("workspace is outside its installed project or approved directory boundary")
		}
		return nil
	}
	if operation == "preview" {
		if err := read(); err != nil {
			return err
		}
		var disposition string
		if *unhandedOutbox != "" {
			if err := db.ArchivedUnhandedWorkspaceCleanup(w, *unhandedOutbox); err != nil {
				return err
			}
			disposition, err = inspectWorkspaceCleanup(g, w)
		} else {
			disposition, err = previewWorkspaceCleanup(db, g, w)
		}
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(output, store.Marshal(map[string]any{"workspace": w, "cleanup": disposition}))
		return err
	}
	var candidate store.WorkspaceCandidate
	err = db.WithWorkspaceLock(*id, func() error {
		if *unhandedOutbox != "" {
			return db.WithDispatchLock(func() error {
				if err := read(); err != nil {
					return err
				}
				if err := db.ArchivedUnhandedWorkspaceCleanup(w, *unhandedOutbox); err != nil {
					return err
				}
				w, err = retireWorktree(db, g, w, operation == "retire" && *confirm, nil, *unhandedOutbox)
				return err
			})
		}
		if err := read(); err != nil {
			return err
		}
		if w.Strategy == "READ_ONLY_SNAPSHOT" {
			w, err = manageRevisionSnapshot(db, g, w, operation, *confirm)
			return err
		}
		if store.IsDirectoryWorkspace(w.Strategy) {
			w, err = manageScratchDirectory(db, m, w, operation, *confirm)
			return err
		}
		switch {
		case operation == "preserve-candidate":
			candidate, err = preserveWorkspaceCandidate(db, g, m, w, *revision)
		case operation == "prepare" && w.State == "RESERVED":
			w, err = provisionWorktree(db, g, w)
		case (operation == "reconcile" || operation == "prepare") && w.State == "PROVISIONING":
			w, err = reconcileWorktreeProvision(db, g, w)
		case operation == "retire" || operation == "reconcile" && (w.State == "CLEANUP_PENDING" || w.State == "CLEANUP_RETRY"):
			w, err = retireWorktree(db, g, w, *confirm, nil, "")
		}
		return err
	})
	if err != nil {
		return err
	}
	if operation == "preserve-candidate" {
		_, err = fmt.Fprintln(output, store.Marshal(candidate))
		return err
	}
	_, err = fmt.Fprintln(output, store.Marshal(w))
	return err
}

func previewWorkspaceCleanup(db *store.Store, git committedArtifactGit, w store.Workspace) (string, error) {
	blocked, err := db.WorkspaceCleanupObligation(w)
	if err != nil {
		return blocked, err
	}
	if blocked == "RETAINED_USED_WRITER_WORKSPACE" {
		capture, err := db.PreservedWorkspaceCleanup(w)
		if err != nil {
			return blocked, nil
		}
		return inspectPreservedWorkspaceCleanup(git, w, capture)
	}
	if blocked != "" {
		return blocked, nil
	}
	if w.Strategy == "READ_ONLY_SNAPSHOT" {
		return previewRevisionSnapshot(git, w)
	}
	if store.IsDirectoryWorkspace(w.Strategy) {
		return previewDirectoryWorkspace(db, w)
	}
	return inspectWorkspaceCleanup(git, w)
}

func safeWorkspaceParent(m activation.Manifest, parent string) bool {
	if runtime.GOOS != "windows" || !nativecontrol.IsDirectLocalDirectory(parent) ||
		!nativecontrol.IsDirectLocalDirectory(m.ProjectRoot) || filepath.Clean(parent) != parent ||
		len(parent) > 180 || strings.Contains(parent[len(filepath.VolumeName(parent)):], ":") {
		return false
	}
	if info, err := os.Stat(parent); err != nil || !info.IsDir() {
		return false
	}
	for _, protected := range []string{m.ProjectRoot, m.StateRoot, m.ArtifactRoot} {
		if protected != "" && (pathContains(protected, parent) || pathContains(parent, protected)) {
			return false
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	for _, profile := range []string{filepath.Join(home, ".codex"), os.Getenv("CODEX_HOME")} {
		if profile != "" && (pathContains(profile, parent) || pathContains(parent, profile)) {
			return false
		}
	}
	return true
}

func pathContains(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(rel)
}

func checkCoordinatorWorktreePool(m activation.Manifest, pool, profile, socket string) error {
	if !safeWorkspaceParent(m, pool) {
		return errors.New("delegated worktrees require a direct local pool outside the checkout and protected directories")
	}
	for _, path := range []string{profile, filepath.Dir(socket)} {
		if pathContains(pool, path) || pathContains(path, pool) {
			return errors.New("delegated worktree pool overlaps its private runtime")
		}
	}
	return nil
}

func prepareCoordinatorWorkspace(db *store.Store, binding activation.CoordinatorBinding, grant store.CoordinatorGrant, request, workstream, strategy string) (store.Workspace, error) {
	m := binding.Manifest
	base := grant.WorkspacePrepareBase
	snapshot := strategy == "READ_ONLY_SNAPSHOT"
	if store.IsDirectoryWorkspace(strategy) {
		base = ""
	}
	var w store.Workspace
	authorize := func() error {
		current, err := activation.BindCoordinator(m.ProjectRoot)
		if err != nil || current.Database != binding.Database || current.Manifest.ProjectID != grant.ProjectID ||
			current.Manifest.ProjectRoot != m.ProjectRoot || current.Manifest.StateRoot != m.StateRoot || current.Manifest.ArtifactRoot != m.ArtifactRoot {
			return errors.New("worktree preparation binding changed")
		}
		if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
			return err
		}
		availability, err := db.CoordinatorMissionAvailability(grant)
		if err != nil {
			return err
		}
		if !availability.MutationsAvailable || availability.State != "ACTIVE" {
			return errors.New("worktree preparation requires an active mission")
		}
		if err := checkCoordinatorWorktreePool(m, grant.WorkspacePrepareRoot, grant.WritableCodexProfile, grant.NativeSocket); err != nil {
			return err
		}
		if snapshot && grant.SnapshotReviewerProfile != grant.WritableCodexProfile {
			return checkCoordinatorWorktreePool(m, grant.WorkspacePrepareRoot, grant.SnapshotReviewerProfile, grant.NativeSocket)
		}
		return nil
	}
	err := db.WithDispatchLock(func() error {
		if err := authorize(); err != nil {
			return err
		}
		var err error
		w, err = db.CoordinatorReserveWorkspace(grant, workstream, m.ProjectRoot, request, strategy)
		return err
	})
	if err != nil {
		return w, err
	}
	g := committedArtifactGit{executable: grant.ArtifactGitExecutable, root: m.ProjectRoot}
	err = db.WithWorkspaceLock(w.ID, func() error {
		return db.WithDispatchLock(func() error {
			if err := authorize(); err != nil {
				return err
			}
			var err error
			w, err = db.Workspace(grant.ProjectID, w.ID)
			if err != nil || w.State != "RESERVED" && w.State != "PROVISIONING" && !(snapshot && w.State == "READY") {
				return err
			}
			if w.Repository != m.ProjectRoot || w.Directory != filepath.Join(grant.WorkspacePrepareRoot, w.ID) ||
				w.BaseRevision != base || w.MissionID != grant.MissionID || w.WorkstreamID != workstream ||
				w.Strategy != strategy || !workspaceIDPattern.MatchString(w.ID) {
				return errors.New("workspace preparation does not match the durable reservation")
			}
			if store.IsDirectoryWorkspace(strategy) {
				w, err = manageScratchDirectory(db, m, w, "prepare-scratch", true)
				return err
			}
			if snapshot {
				return withIntegrationGitConfig(g, func() error {
					return withReadOnlyFileCustody([]string{grant.WorkspacePrepareRoot}, func() error {
						if err := authorize(); err != nil {
							return err
						}
						if err := verifyWorkspaceBase(g, w.BaseRevision); err != nil {
							return err
						}
						prepare := func() error {
							if w.State == "READY" {
								return snapshotRevisionVerifier(g.root, g.executable)(w)
							}
							w, err = manageRevisionSnapshot(db, g, w, "prepare-snapshot", true)
							return err
						}
						if w.AdminID != "" {
							return nativecontrol.WithDirectoryIdentity(w.Directory, w.AdminID, prepare)
						}
						return prepare()
					})
				})
			}
			return withWorktreePreparationCustody(g, grant.WorkspacePrepareRoot, func() error {
				if err := authorize(); err != nil {
					return err
				}
				if w.State == "PROVISIONING" {
					w, err = reconcileWorktreeProvision(db, g, w)
					return err
				}
				if err := verifyWorkspaceBase(g, w.BaseRevision); err != nil {
					return err
				}
				w, err = provisionWorktreeWithCustody(db, g, w)
				return err
			})
		})
	})
	return w, err
}

func provisionWorktree(db *store.Store, g committedArtifactGit, w store.Workspace) (store.Workspace, error) {
	if _, err := os.Lstat(w.Directory); !errors.Is(err, os.ErrNotExist) {
		return db.TransitionWorkspace(w, "QUARANTINED", w.AdminID, "reserved path is already occupied or unavailable")
	}
	w, err := db.TransitionWorkspace(w, "PROVISIONING", "", "")
	if err != nil {
		return w, err
	}
	return addReservedWorktree(db, g, w)
}

func provisionWorktreeWithCustody(db *store.Store, g committedArtifactGit, w store.Workspace) (store.Workspace, error) {
	w, err := db.TransitionWorkspace(w, "PROVISIONING", "", "")
	if err != nil {
		return w, err
	}
	if err := os.Mkdir(w.Directory, 0700); err != nil {
		return db.TransitionWorkspace(w, "QUARANTINED", "", "reserved path is already occupied or unavailable")
	}
	err = withReadOnlyFileCustody([]string{w.Directory}, func() error {
		if !nativecontrol.IsDirectLocalDirectory(w.Directory) {
			return errors.New("reserved worktree path is not a direct local directory")
		}
		var err error
		w, err = addReservedWorktree(db, g, w)
		return err
	})
	return w, err
}

func addReservedWorktree(db *store.Store, g committedArtifactGit, w store.Workspace) (store.Workspace, error) {
	// The lock reason ties the observed registration to the durable intent.
	// A lost response is reconciled by readback without a second Git add.
	if _, err := g.workspaceGit(4096, "worktree", "add", "--detach", "--lock", "--reason", workspaceLock(w),
		"--no-relative-paths", "--", w.Directory, w.BaseRevision); err != nil {
		return w, fmt.Errorf("workspace %s provisioning outcome requires reconciliation: %w", w.ID, err)
	}
	return reconcileWorktreeProvision(db, g, w)
}

func workspaceLock(w store.Workspace) string { return "AgentHarness workspace " + w.ID }

func reconcileWorktreeProvision(db *store.Store, g committedArtifactGit, w store.Workspace) (store.Workspace, error) {
	reg, found, err := g.workspaceRegistration(w.Directory)
	if err != nil {
		return w, err
	}
	admin, verifyErr := verifiedWorkspaceAdmin(g, w)
	if !found || !reg.Detached || reg.Head != w.BaseRevision || reg.Lock != workspaceLock(w) || verifyErr != nil {
		return db.TransitionWorkspace(w, "QUARANTINED", "", "provisioning footprint is incomplete or cannot be identified")
	}
	if w.State == "RESERVED" {
		return db.TransitionWorkspace(w, "QUARANTINED", "", "registration appeared before the recorded provisioning attempt")
	}
	marker := filepath.Join(g.root, ".git", "worktrees", admin, "agent-harness-owner")
	file, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err == nil {
		_, writeErr := file.WriteString(workspaceLock(w) + "\n")
		err = errors.Join(writeErr, file.Sync(), file.Close())
	} else if errors.Is(err, os.ErrExist) {
		owner, readErr := directGitPointer(marker)
		if readErr == nil && owner == workspaceLock(w) {
			err = nil
		}
	}
	if err != nil {
		return db.TransitionWorkspace(w, "QUARANTINED", "", "workspace ownership marker could not be confirmed")
	}
	return db.TransitionWorkspace(w, "READY", admin, "")
}

func inspectWorkspaceCleanup(g committedArtifactGit, w store.Workspace) (string, error) {
	return inspectWorkspaceCleanupAgainst(g, w, "")
}

func inspectWorkspaceCleanupAgainst(g committedArtifactGit, w store.Workspace, preservedRevision string) (string, error) {
	if w.State == "REMOVED" || w.State == "QUARANTINED" {
		return w.State, nil
	}
	if w.State != "READY" && w.State != "CLEANUP_PENDING" && w.State != "CLEANUP_RETRY" {
		return "RECONCILE_PROVISIONING", nil
	}
	reg, found, err := g.workspaceRegistration(w.Directory)
	if err != nil {
		return "", err
	}
	_, directoryErr := os.Lstat(w.Directory)
	_, adminErr := os.Lstat(filepath.Join(g.root, ".git", "worktrees", w.AdminID))
	if (w.State == "CLEANUP_PENDING" || w.State == "CLEANUP_RETRY") && !found && errors.Is(directoryErr, os.ErrNotExist) && errors.Is(adminErr, os.ErrNotExist) {
		return "ABSENT_CONFIRMED", nil
	}
	if directoryErr != nil || !found || !reg.Detached || (reg.Head != w.BaseRevision && (preservedRevision == "" || reg.Head != preservedRevision)) ||
		(reg.Lock != workspaceLock(w) && (w.State == "READY" || reg.Lock != "")) {
		return "REGISTRATION_MISSING_OR_CHANGED", nil
	}
	admin, err := verifiedWorkspaceAdmin(g, w)
	if err != nil {
		return "ADMINISTRATIVE_IDENTITY_CHANGED", nil
	}
	owner, err := directGitPointer(filepath.Join(g.root, ".git", "worktrees", admin, "agent-harness-owner"))
	if err != nil || owner != workspaceLock(w) {
		return "OWNERSHIP_MARKER_MISSING_OR_CHANGED", nil
	}
	if err := g.verifyWorkspaceCleanupAdmin(filepath.Join(g.root, ".git", "worktrees", admin), w.BaseRevision, reg.Head); err != nil {
		return "UNPRESERVED_ADMINISTRATIVE_STATE", nil
	}
	// Inspect the index without asking Git to enter a nested worktree. The
	// raw inventory below classifies tracked, untracked and ignored bytes.
	staged, err := g.scopedGit(w.Directory, "", admin, nil, 1<<20, "diff-index", "--cached", "--raw", "-z",
		"--no-ext-diff", "--no-textconv", "--ignore-submodules=none", reg.Head, "--")
	if err != nil {
		return "", err
	}
	if len(staged) != 0 {
		return "UNPRESERVED_FILES", nil
	}
	if preservedRevision != "" {
		result, err := compareWorkspaceFiles(g, w, preservedRevision, true)
		// The preserved candidate changes exactly one file. Extra or indirect
		// paths cannot become part of the original base tree.
		if err != nil || result != "TRACKED_CONTENT_DIFFERS_FROM_BASE" {
			return result, err
		}
	}
	return compareWorkspaceFiles(g, w, w.BaseRevision, true)
}

func retireWorktree(db *store.Store, g committedArtifactGit, w store.Workspace, destructiveAuthorized bool, withEffect func(store.Workspace, func() error) error, unhandedOutbox string) (store.Workspace, error) {
	if w.State == "REMOVED" || w.State == "QUARANTINED" {
		return w, nil
	}
	var capture store.WorkspaceArtifactCapture
	obligation, err := db.WorkspaceCleanupObligation(w)
	if err != nil {
		return w, err
	}
	switch obligation {
	case "RETENTION_PINNED":
		return w, errors.New("workspace is pinned for retention")
	case "NATIVE_WRITER_RETIREMENT_REQUIRED":
		return w, errors.New("settle the native workspace writer before retirement")
	case "RETAINED_USED_WRITER_WORKSPACE":
		if unhandedOutbox != "" {
			err = db.ArchivedUnhandedWorkspaceCleanup(w, unhandedOutbox)
		} else {
			capture, err = db.PreservedWorkspaceCleanup(w)
		}
		if err != nil {
			return w, err
		}
	case "RETAINED_ARTIFACT_WORKSPACE":
		if withEffect != nil && !destructiveAuthorized {
			return w, errors.New("captured workspace requires exact managed writer archive")
		}
		return db.TransitionWorkspace(w, "QUARANTINED", w.AdminID, "captured workspace requires exact managed writer archive")
	}
	inspect := func() (string, error) {
		return inspectPreservedWorkspaceCleanup(g, w, capture)
	}
	perform := func(action func() error) error {
		if unhandedOutbox != "" {
			if err := db.ArchivedUnhandedWorkspaceCleanup(w, unhandedOutbox); err != nil {
				return err
			}
		}
		if withEffect != nil {
			return withEffect(w, action)
		}
		return action()
	}
	withPreservedRef := func(action func() error) error {
		if capture.Revision == "" {
			return action()
		}
		return holdVerifiedGitRefs(g, []string{capture.Ref}, capture.Revision, func(check func() error) error {
			if err := check(); err != nil {
				return err
			}
			return action()
		})
	}
	transition := func(state, reason string) (store.Workspace, error) {
		result := w
		err := perform(func() error {
			var err error
			if unhandedOutbox != "" {
				result, err = db.TransitionArchivedUnhandedWorkspaceCleanup(w, state, reason, unhandedOutbox)
				return err
			}
			if state == "REMOVED" && capture.Revision != "" {
				return withPreservedRef(func() error {
					result, err = db.TransitionPreservedWorkspaceCleanup(w, state, reason, capture)
					return err
				})
			}
			if capture.Revision != "" && state == "CLEANUP_PENDING" {
				result, err = db.TransitionPreservedWorkspaceCleanup(w, state, reason, capture)
			} else {
				result, err = db.TransitionWorkspace(w, state, w.AdminID, reason)
			}
			return err
		})
		return result, err
	}
	gitEffect := func(preserveRef bool, args ...string) (attempted bool, err error) {
		err = perform(func() error {
			action := func() error {
				attempted = true
				_, err := g.workspaceGit(4096, args...)
				return err
			}
			if preserveRef {
				return withPreservedRef(action)
			}
			return action()
		})
		return attempted, err
	}
	disposition, err := inspect()
	if err != nil {
		return w, err
	}
	switch disposition {
	case "ABSENT_CONFIRMED":
		return transition("REMOVED", "filesystem and Git registration absent")
	case "PRESERVED_ARTIFACT_UNCONFIRMED":
		return w, errors.New("could not verify the preserved artifact before workspace cleanup")
	case "RECONCILE_PROVISIONING":
		return w, errors.New("reconcile provisioning before retirement")
	case "ELIGIBLE":
	default:
		if unhandedOutbox != "" {
			return w, errors.New("unhanded worktree release requires unchanged base: " + disposition)
		}
		if withEffect != nil && !destructiveAuthorized {
			return w, nil
		}
		return transition("QUARANTINED", disposition)
	}
	if !destructiveAuthorized {
		return w, nil
	}
	if w.RetryAt != "" {
		next, err := time.Parse(time.RFC3339Nano, w.RetryAt)
		if err != nil || time.Now().Before(next) {
			return w, nil
		}
	}
	if w.Attempts >= 3 {
		return transition("QUARANTINED", "workspace cleanup retry budget exhausted")
	}
	w, err = transition("CLEANUP_PENDING", "")
	if err != nil {
		return w, err
	}
	reg, found, err := g.workspaceRegistration(w.Directory)
	if err != nil || !found {
		return w, errors.New("could not confirm registration before exact removal")
	}
	if reg.Lock == workspaceLock(w) {
		if attempted, err := gitEffect(false, "worktree", "unlock", "--", w.Directory); err != nil {
			if !attempted {
				return w, err
			}
			return transition("CLEANUP_RETRY", "Git unlock could not be confirmed")
		}
	} else if reg.Lock != "" {
		return transition("QUARANTINED", "foreign worktree lock")
	}
	disposition, err = inspect()
	if err != nil || disposition != "ELIGIBLE" {
		if err != nil {
			return transition("CLEANUP_RETRY", "workspace could not be inspected before removal")
		}
		if disposition == "PRESERVED_ARTIFACT_UNCONFIRMED" {
			return transition("CLEANUP_RETRY", "preserved artifact could not be verified before removal")
		}
		return transition("QUARANTINED", disposition)
	}
	remove := []string{"worktree", "remove"}
	if capture.Revision != "" {
		// Only the exact archived writer's worktree reached this point. The
		// inventory just proved every file against the base or preserved tree.
		remove = append(remove, "--force")
	}
	if attempted, err := gitEffect(true, append(remove, "--", w.Directory)...); err != nil {
		if !attempted {
			return w, err
		}
		return transition("CLEANUP_RETRY", "Git removal could not be confirmed")
	}
	disposition, err = inspect()
	if err != nil || disposition != "ABSENT_CONFIRMED" {
		return w, errors.New("workspace removal has not converged")
	}
	return transition("REMOVED", "filesystem and Git registration absent")
}

func inspectPreservedWorkspaceCleanup(g committedArtifactGit, w store.Workspace, capture store.WorkspaceArtifactCapture) (string, error) {
	if capture.Revision != "" {
		if err := verifyPreservedCleanupArtifact(g, w, capture); err != nil {
			return "PRESERVED_ARTIFACT_UNCONFIRMED", nil
		}
	}
	return inspectWorkspaceCleanupAgainst(g, w, capture.Revision)
}

func verifyPreservedCleanupArtifact(g committedArtifactGit, w store.Workspace, capture store.WorkspaceArtifactCapture) error {
	if capture.Ref != "refs/agent-harness/candidates/"+w.ID {
		return errors.New("cleanup capture reference differs from the workspace")
	}
	ref, err := workspaceCandidateRef(g, capture.Ref)
	if err != nil || ref != capture.Revision {
		return errors.New("cleanup requires the exact preserved candidate reference")
	}
	return g.verifyCapturedWorkspaceCandidate(w.BaseRevision, capture)
}
