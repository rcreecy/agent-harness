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
