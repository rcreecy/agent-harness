package activation

import (
	"context"
	"errors"
	"time"

	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

func continueWithNativeRoutes(db *store.Store, m Manifest, grant store.CoordinatorGrant, requestID string) (map[string]any, error) {
	pools, err := db.MissionRuntimePools(grant, requestID)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	observations, err := inspectMissionRuntimePools(ctx, pools, func(ctx context.Context, session string) string {
		workspace := m.ProjectRoot
		managed := false
		if grant.WorkspaceWriters {
			writer, bound, err := db.NativeWriterWorkspace(grant, session)
			if err != nil {
				return "NATIVE_TARGET_UNCONFIRMED"
			}
			if bound {
				managed = true
				workspace = writer.Workspace.Directory
				if err := ValidateWritableWorktree(m, writer.Workspace, grant.WritableCodexProfile); err != nil {
					return "NATIVE_WORKSPACE_BINDING_UNCONFIRMED"
				}
			}
		}
		var observed nativecontrol.Inspection
		var err error
		if managed {
			observed, err = nativecontrol.CheckManagedWorkspaceWriter(ctx, grant.NativeSocket, workspace, grant.WritableCodexProfile, session)
		} else {
			observed, err = nativecontrol.Inspect(ctx, grant.NativeSocket, workspace, session)
		}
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
	// Provisioning limits a current grant to four worker allocations.
	results := make(chan observation, 4)
	started := 0
	for _, pool := range pools {
		for _, session := range pool {
			if _, exists := observations[session]; exists {
				continue
			}
			if started == cap(results) {
				return nil, errors.New("native worker inspection exceeded the grant's allocation limit")
			}
			observations[session] = "NATIVE_TARGET_UNCONFIRMED"
			started++
			go func() {
				results <- observation{session, inspect(ctx, session)}
			}()
		}
	}
collect:
	for range started {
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
