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

// ProvisionDelegatedReviewer prepares one read-only worker through the
// operator-approved local runtime. The worker starts idle with a paused Goal.
func ProvisionDelegatedReviewer(binding CoordinatorBinding, grant store.CoordinatorGrant, requestID string) (store.NativeWorkerReservation, error) {
	return provisionDelegatedWorker(binding, grant, requestID, core.RoleReviewer, func() (nativecontrol.ProvisionResult, error) {
		return nativecontrol.ProvisionPaused(context.Background(), grant.NativeSocket, binding.Manifest.ProjectRoot)
	})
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

func ProvisionDelegatedImplementation(binding CoordinatorBinding, grant store.CoordinatorGrant, requestID string) (store.NativeWorkerReservation, error) {
	if grant.WritableCodexProfile == "" || grant.MaxConcurrency != 1 || grant.CodexExecutable == "" {
		return store.NativeWorkerReservation{}, errors.New("coordinator grant does not authorize an isolated writable worker")
	}
	if err := ValidateWritableWorkspace(binding.Manifest, grant.WritableCodexProfile); err != nil {
		return store.NativeWorkerReservation{}, err
	}
	return provisionDelegatedWorker(binding, grant, requestID, core.RoleImplementation, func() (nativecontrol.ProvisionResult, error) {
		return nativecontrol.ProvisionPausedWritable(context.Background(), grant.NativeSocket, binding.Manifest.ProjectRoot, grant.WritableCodexProfile)
	})
}

func provisionDelegatedWorker(binding CoordinatorBinding, grant store.CoordinatorGrant, requestID, role string,
	provision func() (nativecontrol.ProvisionResult, error),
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
		reservation, err := db.ReserveNativeWorker(grant, requestID, role)
		if err != nil {
			return err
		}
		if !reservation.Fresh {
			outcome = reservation
			return nil
		}
		observation, err := provision()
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
