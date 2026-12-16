package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"agent-harness/internal/activation"
	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

func checkDirectoryWriterProvisioningSource(m activation.Manifest, grant store.CoordinatorGrant, w store.Workspace) error {
	if filepath.Dir(w.Directory) != grant.WorkspacePrepareRoot ||
		checkCoordinatorWorktreePool(m, grant.WorkspacePrepareRoot, grant.WritableCodexProfile, grant.NativeSocket) != nil {
		return errors.New("directory writer requires the current approved workspace pool")
	}
	root, err := os.OpenRoot(grant.WorkspacePrepareRoot)
	if err != nil {
		return err
	}
	defer root.Close()
	if state, err := inspectScratchDirectory(w, root); err != nil || state != "ELIGIBLE" {
		return errors.New("directory writer provisioning requires its empty owned directory")
	}
	return nil
}

func inspectScratchDirectory(w store.Workspace, root *os.Root) (string, error) {
	if _, err := root.Lstat(w.ID); errors.Is(err, os.ErrNotExist) {
		return "ABSENT_CONFIRMED", nil
	} else if err != nil {
		return "", err
	}
	if !nativecontrol.IsDirectLocalDirectory(w.Directory) {
		return "SCRATCH_DIRECTORY_INDIRECT", nil
	}
	identity, err := nativecontrol.SnapshotDirectoryIdentity(w.Directory)
	if err != nil {
		return "", err
	}
	if w.AdminID == "" || identity != w.AdminID {
		return "SCRATCH_DIRECTORY_IDENTITY_UNCONFIRMED", nil
	}
	dir, err := root.Open(w.ID)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	if _, err := dir.Readdirnames(1); err == nil {
		return "UNPRESERVED_FILES", nil
	} else if !errors.Is(err, io.EOF) {
		return "", err
	}
	if named, err := hasNamedWorkspaceStream(w.Directory); err != nil {
		return "", err
	} else if named {
		return "UNPRESERVED_FILES", nil
	}
	return "ELIGIBLE", nil
}

func previewDirectoryWorkspace(db *store.Store, w store.Workspace) (string, error) {
	if w.State == "PROVISIONING" {
		return "RECONCILE_PROVISIONING", nil
	}
	if w.State == "QUARANTINED" {
		return "QUARANTINED", nil
	}
	root, err := os.OpenRoot(filepath.Dir(w.Directory))
	if err != nil {
		return "", err
	}
	defer root.Close()
	return inspectDirectoryForCleanup(db, w, root, false)
}

func manageScratchDirectory(db *store.Store, m activation.Manifest, w store.Workspace, operation string, authorized bool) (store.Workspace, error) {
	if operation != "prepare-scratch" && operation != "retire" && operation != "reconcile" {
		return w, errors.New("operation is unavailable for a scratch directory")
	}
	pool := filepath.Dir(w.Directory)
	err := withReadOnlyFileCustody([]string{pool}, func() error {
		if !workspaceIDPattern.MatchString(w.ID) || w.Directory != filepath.Join(pool, w.ID) || !store.IsDirectoryWorkspace(w.Strategy) ||
			w.BaseRevision != "" || !sameArtifactPath(w.Repository, m.ProjectRoot) || !safeWorkspaceParent(m, pool) {
			return errors.New("scratch directory is outside its exact project or pool")
		}
		root, err := os.OpenRoot(pool)
		if err != nil {
			return err
		}
		defer root.Close()
		if operation == "prepare-scratch" && w.State == "RESERVED" {
			w, err = db.TransitionWorkspace(w, "PROVISIONING", "", "")
			if err != nil {
				return err
			}
			if err := root.Mkdir(w.ID, 0700); err != nil {
				w, err = db.TransitionWorkspace(w, "QUARANTINED", "", "scratch directory creation could not be confirmed")
				return err
			}
			return withReadOnlyFileCustody([]string{w.Directory}, func() error {
				identity, err := nativecontrol.SnapshotDirectoryIdentity(w.Directory)
				if err != nil {
					return err
				}
				w, err = db.RecordWorkspaceDirectory(w, identity)
				if err != nil {
					return err
				}
				w, err = finishScratchProvision(db, w, root)
				return err
			})
		}
		if w.State == "PROVISIONING" && operation != "retire" {
			w, err = finishScratchProvision(db, w, root)
			return err
		}
		if operation == "retire" || operation == "reconcile" && (w.State == "CLEANUP_PENDING" || w.State == "CLEANUP_RETRY") {
			w, err = retireScratchDirectory(db, w, root, authorized)
		}
		return err
	})
	return w, err
}

func finishScratchProvision(db *store.Store, w store.Workspace, root *os.Root) (store.Workspace, error) {
	disposition, err := inspectScratchDirectory(w, root)
	if err != nil {
		return w, err
	}
	if disposition != "ELIGIBLE" {
		return db.TransitionWorkspace(w, "QUARANTINED", w.AdminID, disposition)
	}
	return db.TransitionWorkspace(w, "READY", w.AdminID, "")
}

func retireScratchDirectory(db *store.Store, w store.Workspace, root *os.Root, authorized bool) (store.Workspace, error) {
	if obligation, err := db.WorkspaceCleanupObligation(w); err != nil || obligation != "" {
		return w, errors.Join(err, errors.New("scratch directory has an unresolved cleanup obligation"))
	}
	_, pathErr := root.Lstat(w.ID)
	absent := errors.Is(pathErr, os.ErrNotExist)
	switch w.State {
	case "REMOVED":
		if !absent {
			return w, errors.New("removed scratch directory path reused or unavailable")
		}
		return w, nil
	case "RESERVED", "QUARANTINED":
		if absent && authorized {
			return db.TransitionWorkspace(w, "REMOVED", w.AdminID, "exact scratch directory is absent")
		}
		if authorized && w.State == "RESERVED" {
			return db.TransitionWorkspace(w, "QUARANTINED", w.AdminID, "unused scratch reservation path is occupied or unavailable")
		}
		return w, nil
	case "CLEANUP_PENDING", "CLEANUP_RETRY":
		if absent && w.Attempts > 0 {
			return db.TransitionWorkspace(w, "REMOVED", w.AdminID, "exact scratch directory is absent")
		}
	case "READY":
	default:
		return w, errors.New("scratch directory provisioning requires reconciliation")
	}
	if !authorized {
		return w, nil
	}
	if due, err := time.Parse(time.RFC3339Nano, w.RetryAt); w.RetryAt != "" && (err != nil || time.Now().Before(due)) {
		return w, nil
	}
	if w.Attempts >= 3 {
		return db.TransitionWorkspace(w, "QUARANTINED", w.AdminID, "scratch cleanup retry budget exhausted")
	}
	disposition, err := inspectDirectoryForCleanup(db, w, root, false)
	if err != nil {
		return w, err
	}
	if disposition != "ELIGIBLE" {
		return db.TransitionWorkspace(w, "QUARANTINED", w.AdminID, disposition)
	}
	w, err = db.TransitionWorkspace(w, "CLEANUP_PENDING", w.AdminID, "")
	if err != nil {
		return w, err
	}
	disposition, err = inspectDirectoryForCleanup(db, w, root, true)
	if err != nil {
		return db.TransitionWorkspace(w, "CLEANUP_RETRY", w.AdminID, "scratch directory could not be inspected before removal")
	}
	if disposition == "ABSENT_CONFIRMED" {
		return db.TransitionWorkspace(w, "REMOVED", w.AdminID, "exact scratch directory is absent")
	}
	if disposition != "ELIGIBLE" {
		return db.TransitionWorkspace(w, "QUARANTINED", w.AdminID, disposition)
	}
	// Bind the empty-directory effect to the inspected identity. The native
	// operation cannot remove a replacement, a file, or a populated directory.
	if err := nativecontrol.RemoveEmptyDirectory(w.Directory, w.AdminID, func() error {
		named, err := hasNamedWorkspaceStream(w.Directory)
		if err != nil {
			return err
		}
		if named {
			return errors.New("scratch directory has an unpreserved named stream")
		}
		return nil
	}); err != nil {
		return db.TransitionWorkspace(w, "CLEANUP_RETRY", w.AdminID, "scratch directory removal could not be confirmed")
	}
	if _, err := root.Lstat(w.ID); !errors.Is(err, os.ErrNotExist) {
		return db.TransitionWorkspace(w, "CLEANUP_RETRY", w.AdminID, "scratch directory absence could not be confirmed")
	}
	return db.TransitionWorkspace(w, "REMOVED", w.AdminID, "exact scratch directory is absent")
}

func inspectDirectoryForCleanup(db *store.Store, w store.Workspace, root *os.Root, removeFile bool) (string, error) {
	disposition, err := inspectScratchDirectory(w, root)
	if w.Strategy != "ARTIFACT_DIRECTORY" || disposition != "UNPRESERVED_FILES" || err != nil {
		return disposition, err
	}
	retained, err := db.DirectoryDeliverable(w)
	if err != nil {
		return "UNPRESERVED_FILES", nil
	}
	err = inspectDirectoryDeliverable(w, true, func(bytes []byte, remove func() error) error {
		if fmt.Sprintf("%x", sha256.Sum256(bytes)) != retained.SHA256 {
			return errors.New("artifact directory file differs from the preserved deliverable")
		}
		if removeFile {
			return remove()
		}
		return nil
	})
	if err != nil {
		return "UNPRESERVED_FILES", nil
	}
	if removeFile {
		return inspectScratchDirectory(w, root)
	}
	return "ELIGIBLE", nil
}

// The caller holds the workspace lock. Only the first READY attempt may
// remove a directory under standing cleanup delegation.
func cleanupCoordinatorScratch(db *store.Store, binding activation.CoordinatorBinding, grant store.CoordinatorGrant, w store.Workspace, version int) (store.Workspace, error) {
	err := db.WithDispatchLock(func() error {
		m := binding.Manifest
		current, err := activation.BindCoordinator(m.ProjectRoot)
		if err != nil || current.Manifest.ProjectRoot != m.ProjectRoot || current.Manifest.StateRoot != m.StateRoot || current.Manifest.ArtifactRoot != m.ArtifactRoot {
			return errors.New("scratch cleanup installation roots changed")
		}
		if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
			return err
		}
		if w.State != "REMOVED" && w.Version != version {
			return core.ErrStaleVersion
		}
		if err := db.CoordinatorScratchCleanup(grant, w); err != nil {
			return err
		}
		if err := checkCoordinatorWorktreePool(m, filepath.Dir(w.Directory), grant.WritableCodexProfile, grant.NativeSocket); err != nil {
			return err
		}
		w, err = manageScratchDirectory(db, m, w, "retire", w.State == "READY" || w.State == "RESERVED")
		return err
	})
	return w, err
}
