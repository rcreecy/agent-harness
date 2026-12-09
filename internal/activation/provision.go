package activation

import (
	"context"
	"errors"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

// ProvisionDelegatedReviewer prepares one read-only worker through the
// operator-approved local runtime. The worker starts idle with a paused Goal.
func ProvisionDelegatedReviewer(binding CoordinatorBinding, grant store.CoordinatorGrant, requestID string) (store.NativeWorkerReservation, error) {
	session, err := binding.ApprovedSession()
	if err != nil {
		return store.NativeWorkerReservation{}, err
	}
	if binding.Manifest.ProjectID != grant.ProjectID || session != grant.SessionID || grant.NativeSocket == "" {
		return store.NativeWorkerReservation{}, errors.New("reviewer provisioning requires the bound coordinator and delegated local runtime")
	}
	db, err := store.Open(binding.Database)
	if err != nil {
		return store.NativeWorkerReservation{}, err
	}
	defer db.Close()
	var outcome store.NativeWorkerReservation
	err = db.WithDispatchLock(func() error {
		reservation, err := db.ReserveNativeWorker(grant, requestID, core.RoleReviewer)
		if err != nil {
			return err
		}
		if !reservation.Fresh {
			outcome = reservation
			return nil
		}
		observation, err := nativecontrol.ProvisionPaused(context.Background(), grant.NativeSocket, binding.Manifest.ProjectRoot)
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
