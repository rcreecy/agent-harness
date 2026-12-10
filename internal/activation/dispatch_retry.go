package activation

import (
	"context"
	"errors"
	"path/filepath"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/nativequeue"
	"agent-harness/internal/store"
)

// RetryDelegatedDirective consumes at most one retry of the original durable
// assignment. The adapter must have established that its first send did not run.
func RetryDelegatedDirective(m Manifest, grant store.CoordinatorGrant, outboxID, requestID string) (map[string]any, error) {
	if grant.NativeSocket == "" || grant.CodexExecutable == "" {
		return nil, errors.New("directive retry requires a bound native dispatch grant")
	}
	if m.ProjectID != grant.ProjectID || m.CoordinatorSession != grant.SessionID || m.DispatchMode != "ACTIVE" ||
		!rollbackAuthorityValid(m.RollbackOwner) || !m.CanaryVerified || !m.TaskCanaryVerified ||
		m.NativeDelivery != "PASS" || m.Scheduler != "PASS" {
		return nil, errors.New("directive retry requires the bound coordinator and verified native activation")
	}
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var result map[string]any
	err = db.WithDispatchLock(func() error {
		target, err := db.ReadDefiniteDirectiveRetryTarget(grant, outboxID, requestID)
		if err != nil {
			return err
		}
		result = map[string]any{"task_id": target.Assignment.TaskID, "outbox_id": outboxID, "state": target.State, "replayed": target.Replayed}
		if target.QueuedMessageID != "" {
			result["queued_message_id"] = target.QueuedMessageID
		}
		if target.Replayed {
			return nil
		}
		role, err := db.SessionRole(grant.ProjectID, target.Assignment.SessionID)
		if err != nil {
			return err
		}
		var observation nativecontrol.Inspection
		if role == core.RoleImplementation && grant.WritableCodexProfile != "" {
			observation, err = inspectWritableDispatchTarget(context.Background(), m, grant, target.Assignment.SessionID)
		} else {
			observation, err = nativecontrol.Inspect(context.Background(), grant.NativeSocket, m.ProjectRoot, target.Assignment.SessionID)
		}
		if err != nil {
			return err
		}
		if reason := unavailableNativeDispatchTarget(observation); reason != "" {
			result["action"], result["reason"] = "WAIT", reason
			result["native_observation"] = observation
			return nil
		}
		reserved, err := db.ReserveDefiniteDirectiveRetry(grant, outboxID, requestID)
		if err != nil {
			return err
		}
		if !reserved.Fresh {
			result["state"], result["replayed"] = reserved.State, true
			if reserved.QueuedMessageID != "" {
				result["queued_message_id"] = reserved.QueuedMessageID
			}
			return nil
		}
		result, err = submitTaskDirective(db, grant.ProjectID, reserved.Assignment, outboxID, reserved.Objective, grant.CodexExecutable,
			func(ctx context.Context, codexPath, threadID, message string) (nativequeue.Result, error) {
				return nativequeue.QueueAtSocket(ctx, codexPath, threadID, message, grant.NativeSocket)
			})
		if err == nil {
			result["replayed"] = false
		}
		return err
	})
	return result, err
}
