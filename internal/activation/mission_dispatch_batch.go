package activation

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"

	"agent-harness/internal/nativequeue"
	"agent-harness/internal/store"
)

// FillDelegatedCapacity applies the existing durable single-dispatch protocol
// in bounded slots. Pause and policy changes can take effect between slots.
func FillDelegatedCapacity(binding CoordinatorBinding, grant store.CoordinatorGrant, request string, limit int, verifySnapshot func(store.Workspace) error) (store.MissionDispatchBatch, error) {
	return runDelegatedCapacity(binding, grant, request, func(db *store.Store) (store.MissionDispatchBatch, error) {
		return db.ReserveDispatchBatch(grant, request, limit)
	}, func(ctx context.Context, path, thread, message string) (nativequeue.Result, error) {
		return nativequeue.QueueAtSocket(ctx, path, thread, message, grant.NativeSocket)
	}, verifySnapshot)
}

func fillDelegatedCapacity(binding CoordinatorBinding, grant store.CoordinatorGrant, request string, limit int,
	queue func(context.Context, string, string, string) (nativequeue.Result, error),
) (store.MissionDispatchBatch, error) {
	return runDelegatedCapacity(binding, grant, request, func(db *store.Store) (store.MissionDispatchBatch, error) {
		return db.ReserveDispatchBatch(grant, request, limit)
	}, queue, nil)
}

func FillAcceptedArtifactCapacity(binding CoordinatorBinding, grant store.CoordinatorGrant, evidenceID string, limit int, verifySnapshot func(store.Workspace) error) (store.MissionDispatchBatch, error) {
	return runDelegatedCapacity(binding, grant, store.ArtifactCapacityRequestID(evidenceID), func(db *store.Store) (store.MissionDispatchBatch, error) {
		return db.ReserveArtifactDispatchBatch(grant, evidenceID, limit)
	},
		func(ctx context.Context, path, thread, message string) (nativequeue.Result, error) {
			return nativequeue.QueueAtSocket(ctx, path, thread, message, grant.NativeSocket)
		}, verifySnapshot)
}

func FillApprovedReviewCapacity(binding CoordinatorBinding, grant store.CoordinatorGrant, evidenceID string, verifySnapshot func(store.Workspace) error) (store.MissionDispatchBatch, error) {
	return runDelegatedCapacity(binding, grant, store.ReviewCapacityRequestID(evidenceID), func(db *store.Store) (store.MissionDispatchBatch, error) {
		return db.ReserveReviewDispatchBatch(grant, evidenceID)
	}, func(ctx context.Context, path, thread, message string) (nativequeue.Result, error) {
		return nativequeue.QueueAtSocket(ctx, path, thread, message, grant.NativeSocket)
	}, verifySnapshot)
}

func runDelegatedCapacity(binding CoordinatorBinding, grant store.CoordinatorGrant, request string,
	reserve func(*store.Store) (store.MissionDispatchBatch, error),
	queue func(context.Context, string, string, string) (nativequeue.Result, error),
	verifySnapshot func(store.Workspace) error,
) (store.MissionDispatchBatch, error) {
	if !grant.WorkspaceWriters || grant.NativeSocket == "" || grant.CodexExecutable == "" ||
		binding.Manifest.ProjectID != grant.ProjectID || binding.Manifest.CoordinatorSession != grant.SessionID {
		return store.MissionDispatchBatch{}, errors.New("capacity fill requires a bound managed-workspace coordinator")
	}
	db, err := store.Open(binding.Database)
	if err != nil {
		return store.MissionDispatchBatch{}, err
	}
	defer db.Close()
	var batch store.MissionDispatchBatch
	err = db.WithDispatchBatchLock(grant, request, func() error {
		var err error
		batch, err = reserve(db)
		if err != nil {
			return err
		}
		for batch.StopReason == "" {
			outcome, completed, err := db.ResolveStoppedDispatchBatchSlot(grant, batch)
			if err != nil {
				return err
			}
			if completed {
				batch, err = db.RecordDispatchBatchSlot(grant, batch, outcome, "MISSION_DECISION")
				return err
			}
			current, err := BindCoordinator(binding.Manifest.ProjectRoot)
			if err != nil || current.Database != binding.Database ||
				filepath.Clean(current.Manifest.StateRoot) != filepath.Clean(binding.Manifest.StateRoot) {
				return errors.New("capacity fill lost its installed project binding")
			}
			outcome, err = continueDelegatedMissionWithSlot(current.Manifest, grant, batch.NextSlot(), queue, true, verifySnapshot)
			if err != nil {
				terminal, completed, recoveryErr := db.ResolveStoppedDispatchBatchSlot(grant, batch)
				if recoveryErr != nil || !completed {
					return errors.Join(err, recoveryErr)
				}
				batch, err = db.RecordDispatchBatchSlot(grant, batch, terminal, "MISSION_DECISION")
				return err
			}
			stop, err := dispatchBatchStop(outcome)
			if err != nil {
				return err
			}
			batch, err = db.RecordDispatchBatchSlot(grant, batch, outcome, stop)
			if err != nil {
				return err
			}
		}
		return nil
	})
	return batch, err
}

func dispatchBatchStop(outcome map[string]any) (string, error) {
	decision, ok := outcome["decision"].(map[string]any)
	if !ok {
		return "", errors.New("capacity slot returned no mission decision")
	}
	switch decision["action"] {
	case "WAIT", "COMPLETE", "NO_ACTION", "BLOCKED":
		return "MISSION_DECISION", nil
	case "DISPATCH":
		dispatch, ok := decision["dispatch"].(map[string]any)
		if !ok {
			return "", errors.New("capacity slot returned no dispatch disposition")
		}
		var results []struct {
			State  string `json:"state"`
			Reason string `json:"reason"`
		}
		encoded, err := json.Marshal(dispatch["results"])
		if err != nil || json.Unmarshal(encoded, &results) != nil || len(results) != 1 {
			return "", errors.New("capacity slot returned an invalid bounded dispatch")
		}
		switch results[0].State {
		case "SKIPPED":
			if results[0].Reason == "TEAM_HOLD" || results[0].Reason == "WORKSTREAM_HOLD" {
				return "", nil
			}
			return "DISPATCH_WAIT", nil
		case "SUBMITTED_UNKNOWN", "DELIVERED_UNKNOWN", "DELIVERED", "FAILED_DEFINITE", "RECONCILED_UNKNOWN", "UNKNOWN", "PENDING":
			// Each effected slot has its own durable assignment and outbox.
			// Subsequent slots can select independent, still eligible workers.
			return "", nil
		default:
			return "DISPATCH_WAIT", nil
		}
	default:
		return "MISSION_DECISION", nil
	}
}
