package activation

import (
	"context"
	"errors"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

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
