package activation

import (
	"context"
	"errors"
	"time"

	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

func continueWithNativeRoutes(db *store.Store, m Manifest, grant store.CoordinatorGrant, requestID string, verifySnapshot func(store.Workspace) error) (map[string]any, error) {
	pools, err := db.MissionRuntimePools(grant, requestID)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	observations, err := inspectMissionRuntimePools(ctx, pools, func(ctx context.Context, session string) string {
		if !grant.WorkspaceWriters && grant.SnapshotReviewerProfile == "" {
			observed, err := nativecontrol.Inspect(ctx, grant.NativeSocket, m.ProjectRoot, session)
			if err != nil {
				return "NATIVE_TARGET_UNCONFIRMED"
			}
			return unavailableNativeDispatchTarget(observed)
		}
		observed, err := inspectDelegatedDispatchTarget(ctx, db, m, grant, session, verifySnapshot)
		if err != nil {
			return "NATIVE_TARGET_UNCONFIRMED"
		}
		return unavailableNativeDispatchTarget(observed)
	})
	if err != nil {
		return nil, err
	}
	return db.ContinueDelegatedNativeMissionWithProbe(grant, requestID, func(pool []string) (string, string, error) {
		reason := "NO_BOUND_NATIVE_WORKER_AVAILABLE"
		for _, session := range pool {
			observed, ok := observations[session]
			if ok && observed == "" {
				return session, "", nil
			}
			if ok {
				reason = observed
			} else {
				reason = "NATIVE_TARGET_UNCONFIRMED"
			}
		}
		return "", reason, nil
	})
}

func inspectMissionRuntimePools(ctx context.Context, pools [][]string, inspect func(context.Context, string) string) (map[string]string, error) {
	observations := make(map[string]string)
	type observation struct{ session, reason string }
	// Each bounded task route can contain several workers. Idle writers
	// adopted from earlier grants do not spend this grant's allocation budget.
	if len(pools) > store.NativeRouteTaskLimit {
		return nil, errors.New("native worker inspection exceeded the bounded task route count")
	}
	var sessions []string
	for _, pool := range pools {
		if len(pool) > store.NativeRouteWorkerLimit {
			return nil, errors.New("native worker inspection exceeded the workers per route")
		}
		for _, session := range pool {
			if _, exists := observations[session]; exists {
				continue
			}
			observations[session] = "NATIVE_TARGET_UNCONFIRMED"
			sessions = append(sessions, session)
		}
	}
	results := make(chan observation, len(sessions))
	for _, session := range sessions {
		go func() {
			results <- observation{session, inspect(ctx, session)}
		}()
	}
collect:
	for range sessions {
		select {
		case result := <-results:
			observations[result.session] = result.reason
		case <-ctx.Done():
			for len(results) > 0 {
				result := <-results
				observations[result.session] = result.reason
			}
			break collect
		}
	}
	return observations, nil
}
