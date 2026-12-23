package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"agent-harness/internal/activation"
	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

// The caller holds the workspace lock. Keep removal and its custody checks
// under the dispatch fence. After the first attempt, only the empty root of
// that exact snapshot may be removed by an explicit cleanup call.
func cleanupCoordinatorSnapshot(db *store.Store, binding activation.CoordinatorBinding, grant store.CoordinatorGrant,
	w store.Workspace, version int, allowEmptyCompletion bool,
) (store.Workspace, error) {
	m := binding.Manifest
	pool := filepath.Dir(w.Directory)
	if !snapshotCleanupInPool(m, grant, w) {
		return w, errors.New("snapshot cleanup requires its approved pool and installed repository")
	}
	g := committedArtifactGit{executable: grant.ArtifactGitExecutable, root: m.ProjectRoot}
	err := db.WithDispatchLock(func() error {
		installed, err := activation.BindCoordinator(m.ProjectRoot)
		if err != nil || installed.Manifest.ProjectRoot != m.ProjectRoot || installed.Manifest.StateRoot != m.StateRoot || installed.Manifest.ArtifactRoot != m.ArtifactRoot {
			return errors.New("snapshot cleanup installation roots changed")
		}
		if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
			return err
		}
		current, err := db.Workspace(grant.ProjectID, w.ID)
		if err != nil || current != w || (w.State != "REMOVED" && w.Version != version) {
			return core.ErrStaleVersion
		}
		proof, err := db.CoordinatorSnapshotCleanupSource(grant, w)
		if err != nil {
			return err
		}
		if err := checkCoordinatorWorktreePool(m, pool, proof.Profile, proof.Socket); err != nil {
			return err
		}
		return withReadOnlyFileCustody([]string{pool}, func() error {
			if !safeWorkspaceParent(m, pool) {
				return errors.New("snapshot cleanup pool changed during custody check")
			}
			root, err := os.OpenRoot(pool)
			if err != nil {
				return err
			}
			defer root.Close()
			withPreservedSource := func(action func(func() error) error) error {
				return withIntegrationGitConfig(g, func() error {
					if proof.BaseRevision != "" {
						return withRetainedSnapshotBase(g, proof.BaseRevision, action)
					}
					refs, err := verifyCaptureSnapshotSource(g, proof.CaptureSnapshotSource)
					if err != nil {
						return err
					}
					return holdGitRefExpectations(g, refs, action)
				})
			}
			switch w.State {
			case "REMOVED":
				if _, err := root.Lstat(w.ID); !errors.Is(err, os.ErrNotExist) {
					return errors.New("removed snapshot path has reappeared or cannot be observed")
				}
				return nil
			case "CLEANUP_PENDING", "CLEANUP_RETRY", "QUARANTINED":
				if w.State != "QUARANTINED" && w.Attempts < 1 {
					return errors.New("snapshot has no recorded cleanup attempt")
				}
				info, err := root.Lstat(w.ID)
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
				if err == nil && (!allowEmptyCompletion || w.State == "QUARANTINED" || !info.IsDir() || w.AdminID == "") {
					return nil
				}
				return withPreservedSource(func(stillHeld func() error) error {
					if err := stillHeld(); err != nil {
						return err
					}
					if info != nil {
						dir, err := root.Open(w.ID)
						if err != nil {
							return err
						}
						_, readErr := dir.Readdirnames(1)
						closeErr := dir.Close()
						if readErr == nil && closeErr == nil {
							return nil
						}
						if !errors.Is(readErr, io.EOF) || closeErr != nil {
							return errors.Join(readErr, closeErr)
						}
						if err := nativecontrol.RemoveEmptyDirectory(w.Directory, w.AdminID, func() error {
							named, err := hasNamedWorkspaceStream(w.Directory)
							if err != nil || named {
								return errors.New("snapshot directory has unconfirmed streams")
							}
							return stillHeld()
						}); err != nil {
							return err
						}
					}
					if _, err := root.Lstat(w.ID); !errors.Is(err, os.ErrNotExist) {
						return errors.New("snapshot path reappeared or absence could not be confirmed")
					}
					if err := stillHeld(); err != nil {
						return err
					}
					w, err = db.TransitionWorkspace(w, "REMOVED", w.AdminID, "exact snapshot directory is absent and source is preserved")
					return err
				})
			case "READY":
				if w.Attempts != 0 || w.AdminID == "" {
					return errors.New("snapshot cleanup requires its first authorized attempt")
				}
				return withPreservedSource(func(stillHeld func() error) error {
					var err error
					w, err = retireRevisionSnapshot(db, g, w, root, true, stillHeld)
					return err
				})
			default:
				return errors.New("snapshot cleanup awaits a ready or previously attempted workspace")
			}
		})
	})
	return w, err
}

func withRetainedSnapshotBase(g committedArtifactGit, base string, action func(func() error) error) error {
	if err := verifyWorkspaceBase(g, base); err != nil {
		return err
	}
	if _, err := os.Lstat(filepath.Join(g.root, ".git", "info", "grafts")); !errors.Is(err, os.ErrNotExist) {
		return errors.New("base snapshot cleanup requires unmodified Git ancestry")
	}
	list, err := g.workspaceGit(4096, "for-each-ref", "--contains="+base, "--count=1", "--format=%(refname) %(objectname) %(symref)", "refs/heads/")
	fields := strings.Fields(string(list))
	if err != nil || len(fields) != 2 || !strings.HasPrefix(fields[0], "refs/heads/") || !artifactGitOID.MatchString(fields[1]) {
		return errors.New("base snapshot cleanup requires its revision to remain reachable from a local branch")
	}
	ref, tip := fields[0], fields[1]
	if _, err := g.workspaceGit(0, "check-ref-format", ref); err != nil {
		return errors.New("base snapshot cleanup could not confirm the retaining branch")
	}
	return holdGitRefExpectations(g, []gitRefExpectation{{ref: ref, revision: tip}}, action)
}

func snapshotCleanupInPool(m activation.Manifest, grant store.CoordinatorGrant, w store.Workspace) bool {
	pool := filepath.Dir(w.Directory)
	return grant.AllowSnapshotCleanup && sameArtifactPath(w.Repository, m.ProjectRoot) && workspaceIDPattern.MatchString(w.ID) &&
		w.Directory == filepath.Join(pool, w.ID) && (grant.WorkspaceCleanupOnly() || pool == grant.WorkspacePrepareRoot)
}

func prepareCoordinatorCaptureSnapshot(db *store.Store, binding activation.CoordinatorBinding, grant store.CoordinatorGrant,
	request, sourceID, taskID string,
) (store.Workspace, error) {
	if !workspaceIDPattern.MatchString(sourceID) || !workspaceIDPattern.MatchString(taskID) {
		return store.Workspace{}, errors.New("capture snapshot requires exact source workspace and review task UUIDs")
	}
	m := binding.Manifest
	g := committedArtifactGit{executable: grant.ArtifactGitExecutable, root: m.ProjectRoot}
	pool := grant.WorkspacePrepareRoot
	check := func() error {
		if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
			return err
		}
		return checkCoordinatorWorktreePool(m, pool, grant.SnapshotReviewerProfile, grant.NativeSocket)
	}
	var w store.Workspace
	err := db.WithDispatchLock(func() error {
		if err := check(); err != nil {
			return err
		}
		var err error
		w, err = db.CoordinatorReserveCaptureSnapshot(grant, request, sourceID, taskID)
		return err
	})
	if err != nil {
		return w, err
	}
	err = db.WithWorkspaceLock(w.ID, func() error {
		return db.WithDispatchLock(func() error {
			if err := check(); err != nil {
				return err
			}
			current, err := db.CoordinatorReserveCaptureSnapshot(grant, request, sourceID, taskID)
			if err != nil {
				return err
			}
			if current.ID != w.ID || !workspaceIDPattern.MatchString(w.ID) || !sameArtifactPath(current.Repository, m.ProjectRoot) ||
				current.Directory != filepath.Join(pool, w.ID) {
				return errors.New("capture snapshot changed its installed repository or approved directory")
			}
			w = current
			if w.State != "RESERVED" && w.State != "PROVISIONING" && w.State != "READY" {
				return nil
			}
			proof, err := db.CoordinatorCaptureSnapshotSource(grant, w, sourceID, taskID)
			if err != nil || !sameArtifactPath(proof.Workspace.Repository, m.ProjectRoot) {
				return errors.New("capture snapshot source or revision changed")
			}
			return withIntegrationGitConfig(g, func() error {
				return withReadOnlyFileCustody([]string{pool}, func() error {
					if err := check(); err != nil {
						return err
					}
					if _, err := verifyCaptureSnapshotSource(g, proof); err != nil {
						return err
					}
					if w.State == "READY" {
						return snapshotRevisionVerifier(m.ProjectRoot, grant.ArtifactGitExecutable)(w)
					}
					w, err = manageRevisionSnapshot(db, g, w, "prepare-snapshot", true)
					return err
				})
			})
		})
	})
	return w, err
}

func verifyCaptureSnapshotSource(g committedArtifactGit, proof store.CaptureSnapshotSource) ([]gitRefExpectation, error) {
	if err := verifyPreservedCleanupArtifact(g, proof.Workspace, proof.Capture); err != nil {
		return nil, err
	}
	refs := []gitRefExpectation{{ref: proof.Capture.Ref, revision: proof.Capture.Revision}}
	if proof.IntegrationID == "" {
		return refs, nil
	}
	if !workspaceIDPattern.MatchString(proof.IntegrationID) || !artifactGitOID.MatchString(proof.Revision) {
		return nil, errors.New("capture snapshot requires a valid accepted integration ref and revision")
	}
	ref := (store.IntegrationCandidate{ID: proof.IntegrationID}).Ref()
	observed, err := workspaceCandidateRef(g, ref)
	if err != nil || observed != proof.Revision {
		return nil, errors.New("capture snapshot requires the exact accepted integration ref")
	}
	artifact, err := g.observeIntegratedCapture(proof.Revision, proof.Capture)
	if err != nil || artifact.SHA256 != proof.Capture.SHA256 {
		return nil, errors.New("accepted integration revision no longer verifies the preserved artifact")
	}
	return append(refs, gitRefExpectation{ref: ref, revision: proof.Revision}), nil
}

func snapshotRevisionVerifier(root, git string) func(store.Workspace) error {
	return func(w store.Workspace) error {
		g := committedArtifactGit{executable: git, root: root}
		disposition, err := inspectRevisionSnapshot(g, w)
		if err != nil || disposition != "ELIGIBLE" {
			return errors.New("snapshot files could not be verified against their exact Git revision")
		}
		return nil
	}
}

func inspectRevisionSnapshot(g committedArtifactGit, w store.Workspace) (string, error) {
	if _, err := os.Lstat(w.Directory); errors.Is(err, os.ErrNotExist) {
		if w.State == "CLEANUP_PENDING" || w.State == "CLEANUP_RETRY" || w.State == "REMOVED" {
			return "ABSENT_CONFIRMED", nil
		}
		return "SNAPSHOT_DIRECTORY_MISSING", nil
	} else if err != nil {
		return "", err
	}
	if !nativecontrol.IsDirectLocalDirectory(w.Directory) {
		return "SNAPSHOT_DIRECTORY_INDIRECT", nil
	}
	identity, err := nativecontrol.SnapshotDirectoryIdentity(w.Directory)
	if err != nil {
		return "", err
	}
	if w.AdminID == "" || w.AdminID != identity {
		return "SNAPSHOT_DIRECTORY_IDENTITY_UNCONFIRMED", nil
	}
	if err := verifyWorkspaceBase(g, w.BaseRevision); err != nil {
		return "SNAPSHOT_BASE_UNAVAILABLE", nil
	}
	disposition, err := compareWorkspaceFiles(g, w, w.BaseRevision, true)
	if err != nil || disposition != "ELIGIBLE" {
		return "SNAPSHOT_CONTENTS_UNCONFIRMED", nil
	}
	if _, err := os.Lstat(filepath.Join(w.Directory, ".git")); !errors.Is(err, os.ErrNotExist) {
		return "SNAPSHOT_CONTENTS_UNCONFIRMED", nil
	}
	return "ELIGIBLE", nil
}

func previewRevisionSnapshot(g committedArtifactGit, w store.Workspace) (string, error) {
	switch w.State {
	case "PROVISIONING":
		return "RECONCILE_PROVISIONING", nil
	case "QUARANTINED":
		if _, err := os.Lstat(w.Directory); errors.Is(err, os.ErrNotExist) {
			return "OPERATOR_ABSENCE_CONFIRMATION", nil
		}
		return "QUARANTINED", nil
	}
	disposition, err := inspectRevisionSnapshot(g, w)
	if err != nil || disposition != "SNAPSHOT_CONTENTS_UNCONFIRMED" || w.Attempts < 1 ||
		(w.State != "CLEANUP_PENDING" && w.State != "CLEANUP_RETRY") {
		return disposition, err
	}
	// A prior cleanup may have removed every file before a Windows handle
	// blocked final directory removal. Report the empty root without
	// granting custody or changing the requirements of the cleanup call.
	empty := false
	err = nativecontrol.WithDirectoryIdentity(w.Directory, w.AdminID, func() error {
		dir, err := os.Open(w.Directory)
		if err != nil {
			return err
		}
		_, readErr := dir.Readdirnames(1)
		closeErr := dir.Close()
		if errors.Is(readErr, io.EOF) && closeErr == nil {
			named, err := hasNamedWorkspaceStream(w.Directory)
			empty = err == nil && !named
			return err
		}
		return errors.Join(readErr, closeErr)
	})
	if err == nil && empty {
		return "EMPTY_SNAPSHOT_AFTER_CLEANUP", nil
	}
	return disposition, nil
}

func manageRevisionSnapshot(db *store.Store, g committedArtifactGit, w store.Workspace, operation string, confirm bool) (store.Workspace, error) {
	if operation != "prepare-snapshot" && operation != "reconcile" && operation != "retire" {
		return w, errors.New("operation is unavailable for a revision snapshot")
	}
	if w.State == "REMOVED" {
		return w, nil
	}
	root, err := os.OpenRoot(filepath.Dir(w.Directory))
	if err != nil {
		return w, err
	}
	defer root.Close()
	if operation == "retire" || w.State == "CLEANUP_PENDING" || w.State == "CLEANUP_RETRY" {
		obligation, err := db.WorkspaceCleanupObligation(w)
		if err != nil {
			return w, err
		}
		if obligation != "" {
			return w, errors.New("snapshot has a retention or ownership obligation")
		}
		if captured, err := db.SnapshotHasCapturedReview(w); err != nil {
			return w, err
		} else if captured {
			return w, errors.New("captured review snapshot requires scoped coordinator cleanup with verified source preservation")
		}
	}
	switch {
	case w.State == "QUARANTINED":
		if operation == "retire" {
			if _, err := root.Lstat(w.ID); errors.Is(err, os.ErrNotExist) {
				return db.TransitionWorkspace(w, "REMOVED", w.AdminID, "operator confirmed custody and snapshot path is absent")
			}
		}
		return w, nil
	case operation == "prepare-snapshot" && w.State == "RESERVED":
		return provisionRevisionSnapshot(db, g, w, root)
	case w.State == "RESERVED" && operation == "retire":
		if _, err := root.Lstat(w.ID); !errors.Is(err, os.ErrNotExist) {
			return db.TransitionWorkspace(w, "QUARANTINED", "", "unused snapshot reservation has an unconfirmed path")
		}
		return db.TransitionWorkspace(w, "REMOVED", "", "unused snapshot reservation has no directory")
	case w.State == "PROVISIONING":
		if operation == "retire" {
			return w, errors.New("reconcile the interrupted snapshot provisioning before retirement")
		}
		if w.AdminID == "" {
			return db.TransitionWorkspace(w, "QUARANTINED", "", "snapshot creation was interrupted before directory ownership was recorded")
		}
		disposition, err := inspectRevisionSnapshot(g, w)
		if err != nil {
			return w, err
		}
		if disposition != "ELIGIBLE" {
			return db.TransitionWorkspace(w, "QUARANTINED", w.AdminID, disposition)
		}
		return db.TransitionWorkspace(w, "READY", w.AdminID, "")
	case operation == "retire" || operation == "reconcile" && (w.State == "CLEANUP_PENDING" || w.State == "CLEANUP_RETRY"):
		return retireRevisionSnapshot(db, g, w, root, confirm, nil)
	}
	return w, nil
}

func provisionRevisionSnapshot(db *store.Store, g committedArtifactGit, w store.Workspace, root *os.Root) (store.Workspace, error) {
	w, err := db.TransitionWorkspace(w, "PROVISIONING", "", "")
	if err != nil {
		return w, err
	}
	if err := root.Mkdir(w.ID, 0700); err != nil {
		return db.TransitionWorkspace(w, "QUARANTINED", "", "snapshot directory creation could not be confirmed")
	}
	err = withReadOnlyFileCustody([]string{w.Directory}, func() error {
		if !nativecontrol.IsDirectLocalDirectory(w.Directory) {
			w, err = db.TransitionWorkspace(w, "QUARANTINED", "", "snapshot directory is indirect")
			return err
		}
		identity, err := nativecontrol.SnapshotDirectoryIdentity(w.Directory)
		if err != nil {
			return err
		}
		recorded, err := db.RecordRevisionSnapshotDirectory(w, identity)
		if err != nil {
			return err
		}
		w = recorded
		if err := materializeIntegrationSnapshot(g, w.Directory, w.BaseRevision); err != nil {
			w, err = db.TransitionWorkspace(w, "QUARANTINED", identity, "snapshot materialization could not be verified")
			return err
		}
		current, err := nativecontrol.SnapshotDirectoryIdentity(w.Directory)
		if err != nil || current != identity {
			w, err = db.TransitionWorkspace(w, "QUARANTINED", identity, "snapshot identity changed during materialization")
			return err
		}
		w, err = db.TransitionWorkspace(w, "READY", identity, "")
		return err
	})
	return w, err
}

func retireRevisionSnapshot(db *store.Store, g committedArtifactGit, w store.Workspace, root *os.Root, authorized bool, confirmPreservation func() error) (store.Workspace, error) {
	disposition, err := inspectRevisionSnapshot(g, w)
	if err != nil {
		return w, err
	}
	if disposition == "ABSENT_CONFIRMED" {
		return db.TransitionWorkspace(w, "REMOVED", w.AdminID, "exact snapshot directory is absent")
	}
	if !authorized {
		return w, nil
	}
	if disposition != "ELIGIBLE" {
		return db.TransitionWorkspace(w, "QUARANTINED", w.AdminID, disposition)
	}
	if due, err := time.Parse(time.RFC3339Nano, w.RetryAt); w.RetryAt != "" && (err != nil || time.Now().Before(due)) {
		return w, nil
	}
	if w.Attempts >= 3 {
		return db.TransitionWorkspace(w, "QUARANTINED", w.AdminID, "snapshot cleanup retry budget exhausted")
	}
	w, err = db.TransitionWorkspace(w, "CLEANUP_PENDING", w.AdminID, "")
	if err != nil {
		return w, err
	}
	disposition, err = inspectRevisionSnapshot(g, w)
	if err != nil {
		return db.TransitionWorkspace(w, "CLEANUP_RETRY", w.AdminID, "snapshot could not be inspected immediately before removal")
	}
	if disposition == "ABSENT_CONFIRMED" {
		return db.TransitionWorkspace(w, "REMOVED", w.AdminID, "exact snapshot directory is absent")
	}
	if disposition != "ELIGIBLE" {
		return db.TransitionWorkspace(w, "QUARANTINED", w.AdminID, disposition)
	}
	if confirmPreservation != nil {
		if err := confirmPreservation(); err != nil {
			return db.TransitionWorkspace(w, "CLEANUP_RETRY", w.AdminID, "snapshot preservation fence could not be confirmed")
		}
	}
	if err := removeRevisionSnapshot(g, w, confirmPreservation); err != nil {
		return db.TransitionWorkspace(w, "CLEANUP_RETRY", w.AdminID, "snapshot removal could not be confirmed")
	}
	if _, err := root.Lstat(w.ID); !errors.Is(err, os.ErrNotExist) {
		return db.TransitionWorkspace(w, "CLEANUP_RETRY", w.AdminID, "snapshot directory absence could not be confirmed")
	}
	if confirmPreservation != nil {
		if err := confirmPreservation(); err != nil {
			return db.TransitionWorkspace(w, "CLEANUP_RETRY", w.AdminID, "snapshot preservation fence could not confirm final removal")
		}
	}
	return db.TransitionWorkspace(w, "REMOVED", w.AdminID, "exact snapshot directory is absent")
}

func removeRevisionSnapshot(g committedArtifactGit, w store.Workspace, confirmPreservation func() error) error {
	if confirmPreservation == nil {
		confirmPreservation = func() error { return nil }
	}
	if err := nativecontrol.WithDirectoryIdentity(w.Directory, w.AdminID, func() error {
		disposition, err := inspectRevisionSnapshot(g, w)
		if err != nil || disposition != "ELIGIBLE" {
			return errors.New("snapshot contents could not be confirmed under directory custody")
		}
		child, err := os.OpenRoot(w.Directory)
		if err != nil {
			return err
		}
		defer child.Close()
		entries, _, err := integrationSnapshotTree(g, w.BaseRevision)
		if err != nil {
			return err
		}
		parents := map[string]bool{".": true}
		var directories []string
		var total int64
		for _, entry := range entries {
			for dir := filepath.Dir(entry.path); !parents[dir]; dir = filepath.Dir(dir) {
				parents[dir] = true
				directories = append(directories, dir)
			}
			if named, err := hasNamedWorkspaceStream(filepath.Join(w.Directory, entry.path)); err != nil || named {
				return errors.New("snapshot file has unconfirmed streams")
			}
			if err := compareWorkspaceBlob(child, entry.path, entry.mode, entry.oid, &total); err != nil {
				return err
			}
			if err := confirmPreservation(); err != nil {
				return err
			}
			if err := child.Remove(entry.path); err != nil {
				return err
			}
		}
		sort.Slice(directories, func(i, j int) bool { return len(directories[i]) > len(directories[j]) })
		for _, dir := range directories {
			if err := confirmPreservation(); err != nil {
				return err
			}
			if err := child.Remove(dir); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	return nativecontrol.RemoveEmptyDirectory(w.Directory, w.AdminID, confirmPreservation)
}
