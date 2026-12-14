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
		current, err := BindCoordinator(binding.Manifest.ProjectRoot)
		if err != nil || current.Database != binding.Database || current.Manifest.ProjectID != grant.ProjectID {
			return errors.New("coordinator database binding changed")
		}
		if err := current.CheckWorkspace(grant.Version); err != nil {
			return err
		}
		if session, err := current.ApprovedSession(); err != nil || session != grant.SessionID {
			return errors.New("fresh recovery requires the current installed coordinator")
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
		turn, err := nativecontrol.InspectFreshSubmission(context.Background(), grant.NativeSocket, target.Workspace.Directory,
			target.Profile, target.Assignment.SessionID, target.OutboxID, target.Digest)
		if err != nil {
			result["recovery"], result["reason"] = "UNCONFIRMED", err.Error()
			return nil
		}
		if err := db.RecordRecoveredFreshStart(grant, target, turn.ID); err != nil {
			return err
		}
		result["recovery"], result["started_turn_id"] = "OBSERVED", turn.ID
		result["delivery_state"], result["turn_status"] = "SUBMITTED_UNKNOWN", turn.Status
		return nil
	})
	return result, err
}
