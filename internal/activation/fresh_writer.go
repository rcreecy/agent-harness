package activation

import (
	"context"
	"errors"

	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/nativequeue"
	"agent-harness/internal/store"
)

// LaunchFreshWriter holds the workspace and dispatch fences through
// reservation, policy readback and one exact directive submission.
func LaunchFreshWriter(binding CoordinatorBinding, grant store.CoordinatorGrant, request, workspaceID, taskID string, version int,
	check func(Manifest, store.Workspace) error,
) (map[string]any, error) {
	db, err := store.Open(binding.Database)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var result map[string]any
	err = db.WithWorkspaceLock(workspaceID, func() error {
		return db.WithDispatchLock(func() error {
			current, err := BindCoordinator(binding.Manifest.ProjectRoot)
			if err != nil || current.Database != binding.Database || current.Manifest.ProjectID != grant.ProjectID {
				return errors.New("coordinator database binding changed")
			}
			if err := current.CheckWorkspace(grant.Version); err != nil {
				return err
			}
			session, err := current.ApprovedSession()
			if err != nil || session != grant.SessionID || !grant.WorkspaceWriters || !grant.AllowWorkspaceCapture || grant.NativeSocket == "" {
				return errors.New("fresh writer requires the bound coordinator and managed native workspace delegation")
			}
			reservation, replay, err := db.ReplayFreshWriter(grant, request, workspaceID, taskID, version)
			if err != nil {
				return err
			}
			if replay {
				result, err = db.FreshWriterReadback(grant, reservation)
				return err
			}
			m := current.Manifest
			if m.DispatchMode != "ACTIVE" || !m.CanaryVerified || !m.TaskCanaryVerified || m.NativeDelivery != "PASS" ||
				m.Scheduler != "PASS" || !rollbackAuthorityValid(m.RollbackOwner) {
				return errors.New("fresh writer requires current verified ACTIVE native activation")
			}
			result, err = launchFreshWriterLocked(db, m, grant, request, workspaceID, taskID, version, check)
			return err
		})
	})
	return result, err
}

func launchFreshWriterLocked(db *store.Store, m Manifest, grant store.CoordinatorGrant, request, workspaceID, taskID string, version int,
	check func(Manifest, store.Workspace) error,
) (map[string]any, error) {
	workspace, err := db.Workspace(grant.ProjectID, workspaceID)
	if err != nil {
		return nil, err
	}
	if workspace.Strategy != "GIT_WORKTREE" {
		return nil, errors.New("fresh writer requires a prepared Git worktree")
	}
	if err := ValidateManagedWriterWorkspace(m, workspace, grant.WritableCodexProfile); err != nil {
		return nil, err
	}
	if err := check(m, workspace); err != nil {
		return nil, err
	}
	reservation, err := db.ReserveFreshWriter(grant, request, workspaceID, taskID, version)
	if err != nil {
		return nil, err
	}
	if !reservation.Fresh {
		return db.FreshWriterReadback(grant, reservation)
	}
	observation, provisionErr := nativecontrol.PrepareFreshWriter(context.Background(), grant.NativeSocket, workspace.Directory, grant.WritableCodexProfile)
	state := store.NativeWorkerUnknown
	switch {
	case !observation.Attempted:
		state = store.NativeWorkerFailedDefinite
	case observation.State == nativecontrol.Observed:
		state = store.NativeWorkerObserved
	}
	reservation, err = db.FinishNativeWorker(grant, reservation.ID, state, observation.ThreadID)
	if err != nil {
		return nil, err
	}
	if state != store.NativeWorkerObserved {
		result, err := db.FreshWriterReadback(grant, reservation)
		if err == nil {
			result["native_observation"] = observation
			if provisionErr != nil {
				result["reason"] = provisionErr.Error()
			}
		}
		return result, err
	}
	assignment, outbox, objective, err := db.ClaimFreshWriter(grant, reservation, taskID, version)
	if err != nil {
		result, readErr := db.FreshWriterReadback(grant, reservation)
		if readErr != nil {
			return nil, errors.Join(err, readErr)
		}
		result["reason"] = err.Error()
		return result, nil
	}
	submission, err := submitTaskDirective(db, grant.ProjectID, assignment, outbox, objective, grant.CodexExecutable,
		func(ctx context.Context, exe, thread, directive string) (nativequeue.Result, error) {
			return nativequeue.QueueAtSocket(ctx, exe, thread, directive, grant.NativeSocket)
		})
	if err != nil {
		return nil, err
	}
	result, err := db.FreshWriterReadback(grant, reservation)
	if reason, ok := submission["error"]; err == nil && ok {
		result["reason"] = reason
	}
	return result, err
}
