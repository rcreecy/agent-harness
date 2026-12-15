package activation

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

func ValidateSnapshotReviewerRoute(m Manifest, w store.Workspace, profile string) error {
	if w.Strategy != "READ_ONLY_SNAPSHOT" || w.State != "READY" || w.AdminID == "" || w.ProjectID != m.ProjectID ||
		!samePath(m.ProjectRoot, w.Repository) || filepath.Base(w.Directory) != w.ID ||
		containsPath(m.ProjectRoot, w.Directory) || containsPath(w.Directory, m.ProjectRoot) {
		return errors.New("snapshot reviewer requires its exact ready isolated revision snapshot")
	}
	m.ProjectRoot = w.Directory
	if err := ValidateWritableWorkspace(m, profile); err != nil {
		return err
	}
	if !nativecontrol.IsDirectLocalDirectory(w.Directory) {
		return errors.New("snapshot reviewer directory is not direct")
	}
	identity, err := nativecontrol.SnapshotDirectoryIdentity(w.Directory)
	if err != nil || identity != w.AdminID {
		return errors.New("snapshot reviewer directory identity differs from its reservation")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	for path := w.Directory; !samePath(path, home); path = filepath.Dir(path) {
		for _, name := range []string{".codex", ".mcp.json"} {
			if _, err := os.Lstat(filepath.Join(path, name)); !errors.Is(err, os.ErrNotExist) {
				return errors.New("snapshot reviewer workspace ancestry contains unreviewed Codex configuration")
			}
		}
		if filepath.Dir(path) == path {
			break
		}
	}
	return nil
}

func ProvisionDelegatedSnapshotReviewer(binding CoordinatorBinding, grant store.CoordinatorGrant, request, workspaceID, taskID string, version int,
	verify func(store.Workspace) error,
) (store.NativeWorkerReservation, error) {
	if grant.SnapshotReviewerProfile == "" || verify == nil {
		return store.NativeWorkerReservation{}, errors.New("snapshot provisioning requires the explicitly delegated profile and revision verifier")
	}
	db, err := store.Open(binding.Database)
	if err != nil {
		return store.NativeWorkerReservation{}, err
	}
	defer db.Close()
	var worker store.NativeWorkerReservation
	err = db.WithWorkspaceLock(workspaceID, func() error {
		var workspace store.Workspace
		var err error
		worker, err = provisionDelegatedWorker(binding, grant, request, core.RoleReviewer, func(reservation store.NativeWorkerReservation) (nativecontrol.ProvisionResult, error) {
			return nativecontrol.ProvisionSnapshotReviewer(context.Background(), grant.NativeSocket, workspace.Directory, grant.SnapshotReviewerProfile, func(session string) error {
				return db.RecordSnapshotReviewerNativeIdentity(grant, reservation.ID, session)
			}, func(session string) error {
				fresh, err := db.ReserveSnapshotReviewerGoal(grant, reservation.ID, session)
				if err != nil || !fresh {
					return errors.New("snapshot reviewer Goal write was not reserved")
				}
				return nil
			})
		}, func(db *store.Store) (store.NativeWorkerReservation, error) {
			previous, found, err := db.ReplaySnapshotReviewer(grant, request, workspaceID, taskID, version)
			if err != nil || found {
				return previous, err
			}
			workspace, err = db.Workspace(grant.ProjectID, workspaceID)
			if err != nil {
				return store.NativeWorkerReservation{}, err
			}
			if err := ValidateSnapshotReviewerRoute(binding.Manifest, workspace, grant.SnapshotReviewerProfile); err != nil {
				return store.NativeWorkerReservation{}, err
			}
			if err := verify(workspace); err != nil {
				return store.NativeWorkerReservation{}, err
			}
			return db.ReserveSnapshotReviewer(grant, request, workspaceID, taskID, version)
		})
		return err
	})
	return worker, err
}

func ArchiveDelegatedSnapshotReviewer(binding CoordinatorBinding, grant store.CoordinatorGrant, reservation string) (WorkerStatus, error) {
	db, err := store.Open(binding.Database)
	if err != nil {
		return WorkerStatus{}, err
	}
	defer db.Close()
	var result WorkerStatus
	err = db.WithDispatchLock(func() error {
		current, err := BindCoordinator(binding.Manifest.ProjectRoot)
		if err != nil || current.Database != binding.Database || current.Manifest.ProjectID != grant.ProjectID {
			return errors.New("snapshot reviewer archive requires its installed coordinator binding")
		}
		if session, err := current.ApprovedSession(); err != nil || session != grant.SessionID {
			return errors.New("snapshot reviewer archive requires its approved coordinator")
		}
		worker, route, err := db.SnapshotReviewerForArchive(grant, reservation)
		if err != nil {
			return err
		}
		result.Provision = worker
		if !route.Archived {
			if err := ValidateSnapshotReviewerRoute(current.Manifest, route.Workspace, route.Profile); err != nil {
				return err
			}
			var reserveGoal func() (bool, error)
			archiveOnly := route.GoalCheckpoint && worker.State != store.NativeWorkerObserved
			if archiveOnly {
				reserveGoal = func() (bool, error) {
					return db.ReserveSnapshotReviewerGoal(grant, reservation, worker.NativeSessionID)
				}
			}
			var authorizeReload func() error
			if !archiveOnly && !grant.WriterArchiveRecoveryOnly() {
				authorizeReload = func() error {
					return ValidateSnapshotReviewerRoute(current.Manifest, route.Workspace, route.Profile)
				}
			}
			if err := nativecontrol.WithDirectoryIdentity(route.Workspace.Directory, route.Workspace.AdminID, func() error {
				observed, err := nativecontrol.ArchiveSnapshotReviewer(context.Background(), route.Socket, route.Workspace.Directory, route.Profile,
					worker.NativeSessionID, route.ArchiveTurnID, authorizeReload, func(archived bool) (bool, error) {
						return db.ReserveSnapshotReviewerArchive(grant, reservation, archived)
					}, reserveGoal, archiveOnly && route.GoalAttempted)
				if err != nil {
					return err
				}
				result.Observation, result.Execution = &observed, "ARCHIVE_UNCONFIRMED"
				if observed.State != nativecontrol.Observed {
					return nil
				}
				return db.FinishSnapshotReviewerArchive(grant, reservation)
			}); err != nil {
				return err
			}
			if result.Observation.State != nativecontrol.Observed {
				return nil
			}
			result.Provision, route, err = db.SnapshotReviewerForArchive(grant, reservation)
			if err != nil || !route.Archived {
				return errors.New("could not read back the recorded snapshot reviewer archive")
			}
		}
		result.Enrollment, result.Execution = "NOT_ENROLLED", "OBSERVED_ARCHIVED"
		if result.Provision.State == store.NativeWorkerObserved {
			result.Enrollment = core.SessionRetired
		}
		return nil
	})
	return result, err
}
