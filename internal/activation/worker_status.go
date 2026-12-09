package activation

import (
	"context"
	"errors"
	"slices"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

type WorkerStatus struct {
	Provision   store.NativeWorkerReservation `json:"provision"`
	Enrollment  string                        `json:"enrollment"`
	Execution   string                        `json:"execution"`
	CheckedAt   string                        `json:"checked_at,omitempty"`
	Observation *nativecontrol.Inspection     `json:"native_observation,omitempty"`
}

// InspectDelegatedWorker reads the exact current worker without accepting a
// caller-supplied native UUID, endpoint, workspace, or transcript request.
func InspectDelegatedWorker(binding CoordinatorBinding, grant store.CoordinatorGrant, reservationID string) (WorkerStatus, error) {
	return inspectDelegatedWorker(binding, grant, reservationID, nativecontrol.Inspect)
}

func inspectDelegatedWorker(binding CoordinatorBinding, grant store.CoordinatorGrant, reservationID string,
	inspect func(context.Context, string, string, string) (nativecontrol.Inspection, error),
) (WorkerStatus, error) {
	session, err := binding.ApprovedSession()
	if err != nil {
		return WorkerStatus{}, err
	}
	if binding.Manifest.ProjectID != grant.ProjectID || session != grant.SessionID {
		return WorkerStatus{}, errors.New("worker status requires the bound coordinator")
	}
	db, err := store.OpenReadOnly(binding.Database)
	if err != nil {
		return WorkerStatus{}, err
	}
	defer db.Close()
	item, enrollment, err := db.CoordinatorNativeWorker(grant, reservationID)
	if err != nil {
		return WorkerStatus{}, err
	}
	status := WorkerStatus{Provision: item, Enrollment: enrollment, Execution: "UNCONFIRMED"}
	if enrollment != core.SessionEnrolled {
		return status, nil
	}
	inspection, err := inspect(context.Background(), grant.NativeSocket, binding.Manifest.ProjectRoot, item.NativeSessionID)
	if err != nil {
		return WorkerStatus{}, err
	}
	current, currentEnrollment, err := db.CoordinatorNativeWorker(grant, reservationID)
	if err != nil || current != item || currentEnrollment != enrollment {
		return WorkerStatus{}, errors.New("worker authorization changed during native inspection")
	}
	status.Observation = &inspection
	status.CheckedAt = time.Now().UTC().Format(time.RFC3339Nano)
	status.Execution = classifyNativeExecution(inspection)
	return status, nil
}

func classifyNativeExecution(inspection nativecontrol.Inspection) string {
	if inspection.State == nativecontrol.Mismatch {
		return "BINDING_MISMATCH"
	}
	if inspection.Thread == nil {
		return "RUNTIME_UNCONFIRMED"
	}
	switch inspection.Thread.Status {
	case "idle":
		return "OBSERVED_IDLE"
	case "notLoaded":
		return "SESSION_NOT_LOADED"
	case "systemError":
		return "NATIVE_SYSTEM_ERROR"
	case "active":
		if slices.Contains(inspection.Thread.ActiveFlags, "waitingOnApproval") {
			return "WAITING_ON_APPROVAL"
		}
		if slices.Contains(inspection.Thread.ActiveFlags, "waitingOnUserInput") {
			return "WAITING_ON_USER_INPUT"
		}
		return "OBSERVED_ACTIVE"
	default:
		return "RUNTIME_UNCONFIRMED"
	}
}
