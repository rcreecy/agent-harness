package activation

import (
	"context"
	"errors"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

// RecoverFreshExecution observes the original native input under the current
// delegation. It never invokes a native submission or resumes a thread.
func RecoverFreshExecution(binding CoordinatorBinding, grant store.CoordinatorGrant, reservationID string) (map[string]any, error) {
	db, err := store.Open(binding.Database)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var result map[string]any
	err = db.WithDispatchLock(func() error {
		current, err := checkFreshCoordinatorBinding(binding, grant)
		if err != nil {
			return err
		}
		target, err := db.FreshRecoveryTarget(grant, reservationID)
		if err != nil {
			return err
		}
		result = map[string]any{"reservation_id": reservationID, "assignment_id": target.Assignment.ID,
			"task_id": target.Assignment.TaskID, "generation": target.Assignment.Generation,
			"outbox_id": target.OutboxID, "delivery_state": target.DeliveryState}
		if target.StartedTurnID != "" {
			result["recovery"], result["started_turn_id"] = "ALREADY_RECORDED", target.StartedTurnID
			return nil
		}
		if target.Role == core.RoleReviewer {
			err = ValidateSnapshotReviewerRoute(current.Manifest, target.Workspace, target.Profile)
		} else {
			err = ValidateManagedWriterRoute(current.Manifest, target.Workspace, target.Profile)
		}
		if err != nil {
			return err
		}
		observeAndRecord := func() error {
			turn, err := nativecontrol.InspectFreshSubmission(context.Background(), grant.NativeSocket, target.Workspace.Directory,
				target.Profile, target.Assignment.SessionID, target.OutboxID, target.Digest)
			if err != nil {
				result["recovery"], result["reason"] = "UNCONFIRMED", err.Error()
				return nil
			}
			if _, err := checkFreshCoordinatorBinding(binding, grant); err != nil {
				return err
			}
			if err := db.RecordRecoveredFreshStart(grant, target, turn.ID); err != nil {
				return err
			}
			result["recovery"], result["started_turn_id"] = "OBSERVED", turn.ID
			result["delivery_state"], result["turn_status"] = "SUBMITTED_UNKNOWN", turn.Status
			return nil
		}
		if target.Workspace.Strategy == "GIT_WORKTREE" {
			return observeAndRecord()
		}
		var observationStarted bool
		err = nativecontrol.WithDirectoryIdentity(target.Workspace.Directory, target.Workspace.AdminID, func() error {
			observationStarted = true
			return observeAndRecord()
		})
		if err != nil && !observationStarted {
			result["recovery"], result["reason"] = "UNCONFIRMED", err.Error()
			return nil
		}
		return err
	})
	return result, err
}

func checkFreshCoordinatorBinding(binding CoordinatorBinding, grant store.CoordinatorGrant) (CoordinatorBinding, error) {
	current, err := BindCoordinator(binding.Manifest.ProjectRoot)
	if err != nil || current.Database != binding.Database || current.Manifest.ProjectID != grant.ProjectID {
		return current, errors.New("coordinator database binding changed")
	}
	if err := current.CheckWorkspace(grant.Version); err != nil {
		return current, err
	}
	if session, err := current.ApprovedSession(); err != nil || session != grant.SessionID {
		return current, errors.New("fresh execution requires the current installed coordinator")
	}
	return current, nil
}

func SettleCaptureReview(binding CoordinatorBinding, grant store.CoordinatorGrant, reservation, evidence string, failedOnly bool) (map[string]any, error) {
	db, err := store.Open(binding.Database)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var result map[string]any
	err = db.WithDispatchLock(func() error {
		current, err := checkFreshCoordinatorBinding(binding, grant)
		if err != nil {
			return err
		}
		target, err := db.CaptureReviewSettlementTarget(grant, reservation, evidence, failedOnly)
		if err != nil {
			return err
		}
		result = map[string]any{"reservation_id": reservation, "assignment_id": target.Assignment.ID,
			"evidence_id": evidence, "reviewed_revision": target.Workspace.BaseRevision, "started_turn_id": target.StartedTurnID}
		if target.SettledTurnID != "" {
			result["settlement"], result["settled_turn_id"] = "ALREADY_RECORDED", target.SettledTurnID
			return nil
		}
		if err := ValidateSnapshotReviewerRoute(current.Manifest, target.Workspace, target.Profile); err != nil {
			return err
		}
		return nativecontrol.WithDirectoryIdentity(target.Workspace.Directory, target.Workspace.AdminID, func() error {
			authorizeReload := func() error {
				installed, err := checkFreshCoordinatorBinding(binding, grant)
				if err != nil {
					return err
				}
				recheck, err := db.CaptureReviewSettlementTarget(grant, reservation, evidence, failedOnly)
				if err != nil || recheck != target {
					return errors.New("capture review settlement binding changed before terminal reload")
				}
				return ValidateSnapshotReviewerRoute(installed.Manifest, target.Workspace, target.Profile)
			}
			observed, err := nativecontrol.RecheckTerminalManagedWorker(context.Background(), grant.NativeSocket,
				target.Workspace.Directory, target.Profile, target.Assignment.SessionID, target.StartedTurnID, authorizeReload)
			if err != nil {
				return err
			}
			if observed.State != nativecontrol.Observed || observed.Goal != nil || observed.Turn == nil ||
				observed.Turn.Status == "inProgress" || observed.Turn.ID != target.StartedTurnID {
				return errors.New("capture review settlement requires quiescence on the original goal-free turn")
			}
			if _, err := checkFreshCoordinatorBinding(binding, grant); err != nil {
				return err
			}
			if err := db.RecordCaptureReviewSettlement(grant, target, observed.Turn.ID); err != nil {
				return err
			}
			result["settlement"], result["settled_turn_id"] = "OBSERVED", observed.Turn.ID
			return nil
		})
	})
	return result, err
}
