package activation

import (
	"context"
	"errors"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

// RetireUnusedWritableWorker releases the checkout after an observed native
// archive of a worker that never received an assignment or started a turn.
func RetireUnusedWritableWorker(binding CoordinatorBinding, grant store.CoordinatorGrant, reservationID string) (WorkerStatus, error) {
	if grant.WritableCodexProfile == "" {
		return WorkerStatus{}, errors.New("unused writer retirement requires the current writable grant")
	}
	db, err := store.Open(binding.Database)
	if err != nil {
		return WorkerStatus{}, err
	}
	defer db.Close()
	var result WorkerStatus
	err = db.WithDispatchLock(func() error {
		current, err := BindCoordinator(binding.Manifest.ProjectRoot)
		if err != nil || current.Database != binding.Database || current.Manifest.ProjectID != grant.ProjectID {
			return errors.New("writer retirement requires the current installed project binding")
		}
		session, err := current.ApprovedSession()
		if err != nil || session != grant.SessionID {
			return errors.New("writer retirement requires the approved coordinator")
		}
		var worker store.NativeWorkerReservation
		var enrollment string
		var currentErr error
		if !grant.WriterArchiveRecoveryOnly() {
			worker, enrollment, currentErr = db.CoordinatorNativeWorker(grant, reservationID)
		}
		recovery := worker.ID == ""
		if recovery {
			prior, finished, recoveryErr := db.CoordinatorRecoverableWriterRetirement(grant, reservationID)
			if recoveryErr != nil {
				return recoveryErr
			}
			if prior.ID == "" {
				if currentErr != nil {
					return currentErr
				}
				return errors.New("no archive recovery matches this reservation and runtime")
			}
			worker, enrollment = prior, core.SessionEnrolled
			if worker.WorkspaceID != "" {
				return errors.New("this reservation requires the managed writer archive operation")
			}
			if finished {
				result = WorkerStatus{Provision: worker, Enrollment: core.SessionRetired, Execution: "ARCHIVE_RECORDED"}
				return nil
			}
		}
		if worker.Role != core.RoleImplementation || worker.State != store.NativeWorkerObserved {
			return errors.New("retirement requires an observed implementation worker")
		}
		result = WorkerStatus{Provision: worker, Enrollment: enrollment, Execution: "UNCONFIRMED"}
		if enrollment == core.SessionRetired {
			archived, err := db.CompletedWritableRetirement(grant.ProjectID, worker.ID)
			if err == nil && archived {
				result.Execution = "ARCHIVE_RECORDED"
				return nil
			}
			return errors.New("retired enrollment has no verified native archive")
		}
		observed, err := nativecontrol.ArchiveUnusedWritableWorker(context.Background(), grant.NativeSocket,
			current.Manifest.ProjectRoot, grant.WritableCodexProfile, worker.NativeSessionID, func() (bool, error) {
				if recovery {
					return false, nil
				}
				return db.ReserveUnusedWriterRetirementWithLockHeld(grant, worker)
			})
		if err != nil {
			return err
		}
		result.Observation = &observed
		if observed.State != nativecontrol.Observed {
			return nil
		}
		if recovery {
			err = db.FinishRecoveredWriterRetirementWithLockHeld(grant, worker)
		} else {
			err = db.FinishUnusedWriterRetirementWithLockHeld(grant, worker)
		}
		if err != nil {
			return err
		}
		result.Enrollment, result.Execution = core.SessionRetired, "OBSERVED_ARCHIVED"
		return nil
	})
	return result, err
}

// RetireCompletedManagedWriter archives a terminal writer while retaining its
// worktree for independent deliverable and cleanup disposition.
func RetireCompletedManagedWriter(binding CoordinatorBinding, grant store.CoordinatorGrant, reservationID string) (WorkerStatus, error) {
	if (!grant.AllowManagedRetirement || !grant.WorkspaceWriters) && !grant.WriterArchiveRecoveryOnly() {
		return WorkerStatus{}, errors.New("completed writer retirement requires a managed workspace grant")
	}
	db, err := store.Open(binding.Database)
	if err != nil {
		return WorkerStatus{}, err
	}
	defer db.Close()
	var result WorkerStatus
	err = db.WithDispatchLock(func() error {
		current, err := BindCoordinator(binding.Manifest.ProjectRoot)
		if err != nil || current.Database != binding.Database || current.Manifest.ProjectID != grant.ProjectID {
			return errors.New("managed writer retirement requires the current installed project binding")
		}
		if session, err := current.ApprovedSession(); err != nil || session != grant.SessionID {
			return errors.New("managed writer retirement requires the approved coordinator")
		}
		worker, enrollment, currentErr := db.CoordinatorNativeWorker(grant, reservationID)
		recovery := currentErr != nil || grant.WriterArchiveRecoveryOnly()
		if recovery && !grant.WriterArchiveRecoveryOnly() {
			if prior, err := db.PriorManagedWriterForArchive(grant, reservationID); err == nil {
				worker, enrollment, recovery = prior, core.SessionEnrolled, false
			}
		}
		if recovery {
			prior, finished, err := db.CoordinatorRecoverableWriterRetirement(grant, reservationID)
			if err != nil {
				return err
			}
			if prior.ID == "" || prior.WorkspaceID == "" {
				return errors.New("no managed archive matches the exact retained reservation and runtime")
			}
			worker, enrollment = prior, core.SessionEnrolled
			if finished {
				result = WorkerStatus{Provision: worker, Enrollment: core.SessionRetired, Execution: "ARCHIVE_RECORDED"}
				return nil
			}
		}
		if worker.WorkspaceID == "" || worker.Role != core.RoleImplementation || worker.State != store.NativeWorkerObserved {
			return errors.New("retirement requires an observed managed writer")
		}
		result = WorkerStatus{Provision: worker, Enrollment: enrollment, Execution: "UNCONFIRMED"}
		if enrollment == core.SessionRetired {
			archived, err := db.CompletedWritableRetirement(grant.ProjectID, worker.ID)
			if err != nil || !archived {
				return errors.New("retired writer has no recorded native archive")
			}
			result.Execution = "ARCHIVE_RECORDED"
			return nil
		}
		if enrollment != core.SessionEnrolled {
			return errors.New("retirement requires the current enrolled managed writer")
		}
		workspace, settledTurn, err := db.CoordinatorWorkspaceForWriterArchive(grant, worker)
		if err != nil || ValidateManagedWriterRoute(current.Manifest, workspace, grant.WritableCodexProfile) != nil {
			return errors.New("retirement requires the exact managed worktree route")
		}
		var authorizeReload func() error
		if !recovery {
			authorizeReload = func() error {
				return ValidateManagedWriterReload(current.Manifest, workspace, grant.WritableCodexProfile)
			}
		}
		observed, err := nativecontrol.ArchiveCompletedManagedWriter(context.Background(), grant.NativeSocket,
			workspace.Directory, grant.WritableCodexProfile, worker.NativeSessionID, settledTurn, authorizeReload, func(alreadyArchived bool) (bool, error) {
				if recovery {
					return false, nil
				}
				return db.ReserveManagedWriterRetirementWithLockHeld(grant, worker, alreadyArchived)
			})
		if err != nil {
			return err
		}
		result.Observation = &observed
		if observed.State != nativecontrol.Observed {
			return nil
		}
		if err := db.FinishManagedWriterRetirementWithLockHeld(grant, worker, recovery); err != nil {
			return err
		}
		result.Enrollment, result.Execution = core.SessionRetired, "OBSERVED_ARCHIVED"
		return nil
	})
	return result, err
}

// ArchiveManagedWriterForRepair is an operator recovery action. It observes
// and archives one stopped writer under exclusive custody, retaining its
// workspace. It neither settles delivery nor authorizes the replacement.
func ArchiveManagedWriterForRepair(binding CoordinatorBinding, outbox, turn, abandonAttempt string, terminalUnhanded bool) (WorkerStatus, error) {
	db, err := store.Open(binding.Database)
	if err != nil {
		return WorkerStatus{}, err
	}
	defer db.Close()
	var result WorkerStatus
	err = db.WithDispatchLock(func() error {
		current, err := BindCoordinator(binding.Manifest.ProjectRoot)
		if err != nil || current.Database != binding.Database || current.Manifest.ProjectID != binding.Manifest.ProjectID {
			return errors.New("managed repair archive requires the current installed project binding")
		}
		target, err := db.ManagedWriterRepairForArchive(current.Manifest.ProjectID, outbox, turn, terminalUnhanded)
		if err != nil {
			return err
		}
		worker := target.Worker
		if abandonAttempt != "" && (target.Attempt != abandonAttempt || target.Attempt == "") {
			return errors.New("abandonment does not match the current repair archive attempt")
		}
		result = WorkerStatus{Provision: worker, Enrollment: core.SessionEnrolled, Execution: "UNCONFIRMED"}
		if target.Archived {
			result.Enrollment, result.Execution = core.SessionRetired, "ARCHIVE_RECORDED"
			return nil
		}
		if !terminalUnhanded && target.Workspace.Strategy != "GIT_WORKTREE" {
			return errors.New("interrupted managed repair archive requires a worktree")
		}
		if err := ValidateManagedWriterRoute(current.Manifest, target.Workspace, target.Profile); err != nil {
			return err
		}
		abandoned := false
		var authorizeReload func() error
		if abandonAttempt == "" && target.Attempt == "" {
			authorizeReload = func() error {
				return ValidateManagedWriterReload(current.Manifest, target.Workspace, target.Profile)
			}
		}
		reserve := func(alreadyArchived bool) (bool, error) {
			if abandonAttempt != "" && !alreadyArchived {
				if err := db.AbandonManagedWriterRepairArchiveWithLockHeld(target); err != nil {
					return false, err
				}
				abandoned = true
				return false, nil
			}
			attempt, err := db.ReserveManagedWriterRepairArchiveWithLockHeld(target, alreadyArchived)
			if attempt != "" {
				target.Attempt = attempt
			}
			return attempt != "", err
		}
		var observed nativecontrol.Inspection
		if terminalUnhanded {
			identity := target.Workspace.AdminID
			if target.Workspace.Strategy == "GIT_WORKTREE" {
				identity, err = nativecontrol.SnapshotDirectoryIdentity(target.Workspace.Directory)
				if err != nil {
					return err
				}
			}
			err = nativecontrol.WithDirectoryIdentity(target.Workspace.Directory, identity, func() error {
				if target.Workspace.Strategy == "GIT_WORKTREE" {
					if err := ValidateManagedWriterReload(current.Manifest, target.Workspace, target.Profile); err != nil {
						return err
					}
				}
				var archiveErr error
				observed, archiveErr = nativecontrol.ArchiveUnhandedArtifactWriter(context.Background(), target.Socket,
					target.Workspace.Directory, target.Profile, worker.NativeSessionID, turn, authorizeReload, reserve)
				return archiveErr
			})
		} else {
			observed, err = nativecontrol.ArchiveInterruptedManagedWriter(context.Background(), target.Socket,
				target.Workspace.Directory, target.Profile, worker.NativeSessionID, turn, authorizeReload, reserve)
		}
		if err != nil {
			return err
		}
		if abandoned {
			result.Execution = "ARCHIVE_ABANDONED"
			return nil
		}
		result.Observation = &observed
		if observed.State != nativecontrol.Observed {
			return nil
		}
		if err := db.FinishManagedWriterRepairArchiveWithLockHeld(target); err != nil {
			return err
		}
		result.Enrollment, result.Execution = core.SessionRetired, "OBSERVED_ARCHIVED"
		return nil
	})
	return result, err
}

// RetireDelegatedReviewer removes the idle reviewer from Harness routing.
// It neither interrupts nor archives the native thread.
func RetireDelegatedReviewer(binding CoordinatorBinding, grant store.CoordinatorGrant, reservationID string) (WorkerStatus, error) {
	return retireDelegatedReviewer(binding, grant, reservationID, nativecontrol.InspectWithTurn)
}

func retireDelegatedReviewer(binding CoordinatorBinding, grant store.CoordinatorGrant, reservationID string,
	inspect func(context.Context, string, string, string) (nativecontrol.Inspection, error),
) (WorkerStatus, error) {
	session, err := binding.ApprovedSession()
	if err != nil {
		return WorkerStatus{}, err
	}
	if binding.Manifest.ProjectID != grant.ProjectID || session != grant.SessionID {
		return WorkerStatus{}, errors.New("reviewer retirement requires the bound coordinator")
	}
	db, err := store.Open(binding.Database)
	if err != nil {
		return WorkerStatus{}, err
	}
	defer db.Close()
	var result WorkerStatus
	err = db.WithDispatchLock(func() error {
		current, err := inspectDelegatedWorker(binding, grant, reservationID, inspect)
		if err != nil {
			return err
		}
		if current.Provision.Role != core.RoleReviewer {
			return errors.New("retirement is available only for a delegated reviewer")
		}
		if current.Provision.WorkspaceID != "" {
			return errors.New("snapshot reviewer requires exact native archive before retirement")
		}
		if current.Enrollment == core.SessionRetired {
			result = current
			return nil
		}
		observed := current.Observation
		if current.Enrollment != core.SessionEnrolled || observed == nil || observed.State != nativecontrol.Observed || observed.Thread == nil ||
			current.Execution != "OBSERVED_IDLE" || observed.Thread.Ephemeral || observed.TurnUnavailable ||
			(observed.Turn != nil && observed.Turn.Status == "inProgress") || (observed.Goal != nil && observed.Goal.Status != "paused") {
			return errors.New("reviewer retirement requires an observed idle persistent thread with a paused or absent Goal")
		}
		if err := db.RetireDelegatedReviewerWithLockHeld(grant, current.Provision); err != nil {
			return err
		}
		current.Enrollment = core.SessionRetired
		result = current
		return nil
	})
	return result, err
}
