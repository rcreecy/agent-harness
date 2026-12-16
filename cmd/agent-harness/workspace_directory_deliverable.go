package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"agent-harness/internal/activation"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

func inspectDirectoryDeliverable(w store.Workspace, allowRemove bool, operation func([]byte, func() error) error) error {
	return nativecontrol.WithDirectoryIdentity(w.Directory, w.AdminID, func() error {
		if !nativecontrol.IsDirectLocalDirectory(w.Directory) {
			return errors.New("artifact directory is indirect")
		}
		if named, err := hasNamedWorkspaceStream(w.Directory); err != nil || named {
			return errors.New("artifact directory streams were not confirmed empty")
		}
		dir, err := os.Open(w.Directory)
		if err != nil {
			return err
		}
		defer dir.Close()
		names, err := dir.Readdirnames(2)
		if (err != nil && !errors.Is(err, io.EOF)) || len(names) != 1 || names[0] != store.DirectoryDeliverableName {
			return errors.New("artifact directory must contain only the fixed deliverable")
		}
		path := filepath.Join(w.Directory, store.DirectoryDeliverableName)
		return nativecontrol.WithDirectoryDeliverable(path, store.MaxDirectoryDeliverableBytes, allowRemove, func(body []byte, remove func() error) error {
			if named, err := hasNamedWorkspaceStream(path); err != nil || named {
				return errors.New("artifact file streams were not confirmed empty")
			}
			return operation(body, remove)
		})
	})
}

func measureWorkerDeliverable(database, project string, w store.Workspace) (store.DirectoryDeliverableMeasurement, error) {
	root, err := activation.ObservedWorkerProjectRoot(database, project)
	if err != nil || !sameArtifactPath(w.Repository, root) || filepath.Base(w.Directory) != w.ID ||
		pathContains(root, w.Directory) || pathContains(w.Directory, root) {
		return store.DirectoryDeliverableMeasurement{}, errors.New("deliverable measurement requires an isolated workspace in the installed project")
	}
	var measured store.DirectoryDeliverableMeasurement
	err = inspectDirectoryDeliverable(w, false, func(body []byte, _ func() error) error {
		measured = store.DirectoryDeliverableMeasurement{SHA256: fmt.Sprintf("%x", sha256.Sum256(body)), Size: len(body)}
		return nil
	})
	return measured, err
}

func captureDirectoryDeliverable(db *store.Store, binding activation.CoordinatorBinding, grant store.CoordinatorGrant, id, digest string, version int) (store.DirectoryDeliverable, error) {
	if !grant.AllowArtifactWorkspace || !workspaceIDPattern.MatchString(id) || version < 1 {
		return store.DirectoryDeliverable{}, errors.New("artifact capture requires the exact delegated workspace and version")
	}
	var result store.DirectoryDeliverable
	err := db.WithWorkspaceLock(id, func() error {
		return db.WithDispatchLock(func() error {
			if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
				return err
			}
			w, err := db.Workspace(grant.ProjectID, id)
			pool := filepath.Dir(w.Directory)
			if err != nil || w.Strategy != "ARTIFACT_DIRECTORY" || w.MissionID != grant.MissionID || w.Version != version ||
				w.Directory != filepath.Join(grant.WorkspacePrepareRoot, id) || !sameArtifactPath(w.Repository, binding.Manifest.ProjectRoot) ||
				checkCoordinatorWorktreePool(binding.Manifest, pool, grant.WritableCodexProfile, grant.NativeSocket) != nil {
				return errors.New("artifact capture requires the exact delegated pool and workspace")
			}
			return inspectDirectoryDeliverable(w, false, func(body []byte, _ func() error) error {
				worker, err := db.DirectoryDeliverableWriter(grant, w.ID)
				if err != nil {
					return err
				}
				readback, err := nativecontrol.InspectQuiescentManagedWorker(context.Background(), grant.NativeSocket, w.Directory, grant.WritableCodexProfile, worker.SessionID)
				if err != nil || readback.State != nativecontrol.Observed {
					return fmt.Errorf("artifact capture requires a confirmed quiescent native writer (%s)", readback.Reason)
				}
				if worker.TurnID != "" && (readback.Turn == nil || readback.Turn.ID != worker.TurnID || readback.Goal != nil) {
					return errors.New("artifact capture requires the exact terminal fresh turn without a Goal")
				}
				result, err = db.PreserveDirectoryDeliverable(grant, w, digest, body, worker)
				return err
			})
		})
	})
	return result, err
}
