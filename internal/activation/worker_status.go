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
	Provision    store.NativeWorkerReservation `json:"provision"`
	Enrollment   string                        `json:"enrollment"`
	Execution    string                        `json:"execution"`
	CheckedAt    string                        `json:"checked_at,omitempty"`
	Observation  *nativecontrol.Inspection     `json:"native_observation,omitempty"`
	DispatchWait string                        `json:"native_dispatch_wait,omitempty"`
}

// InspectDelegatedWorker reads the exact current worker without accepting a
// caller-supplied native UUID, endpoint, workspace, or transcript request.
func InspectDelegatedWorker(binding CoordinatorBinding, grant store.CoordinatorGrant, reservationID string) (WorkerStatus, error) {
	return inspectDelegatedWorker(binding, grant, reservationID, nativecontrol.InspectWithTurn)
}

func inspectDelegatedWorker(binding CoordinatorBinding, grant store.CoordinatorGrant, reservationID string,
	inspect func(context.Context, string, string, string) (nativecontrol.Inspection, error),
) (WorkerStatus, error) {
	return inspectDelegatedWorkerWithContext(context.Background(), binding, grant, reservationID, inspect)
}

func inspectDelegatedWorkerWithContext(ctx context.Context, binding CoordinatorBinding, grant store.CoordinatorGrant, reservationID string,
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
	item, enrollment, err := db.CoordinatorNativeWorkerWithContext(ctx, grant, reservationID)
	if err != nil {
		return WorkerStatus{}, err
	}
	status := WorkerStatus{Provision: item, Enrollment: enrollment, Execution: "UNCONFIRMED"}
	if enrollment != core.SessionEnrolled {
		return status, nil
	}
	workspace := binding.Manifest.ProjectRoot
	if item.WorkspaceID != "" && item.Role == core.RoleReviewer {
		snapshot, bound, err := db.NativeReviewerWorkspace(grant, item.NativeSessionID)
		if err != nil || !bound || snapshot.Workspace.ID != item.WorkspaceID ||
			ValidateSnapshotReviewerRoute(binding.Manifest, snapshot.Workspace, snapshot.Profile) != nil {
			return WorkerStatus{}, errors.New("native reviewer snapshot binding could not be read")
		}
		workspace = snapshot.Workspace.Directory
	} else if item.WorkspaceID != "" {
		writer, bound, err := db.NativeWriterWorkspace(grant, item.NativeSessionID)
		if err != nil || !bound || writer.Workspace.ID != item.WorkspaceID {
			return WorkerStatus{}, errors.New("native worker workspace binding could not be read")
		}
		workspace = writer.Workspace.Directory
	}
	inspection, err := inspect(ctx, grant.NativeSocket, workspace, item.NativeSessionID)
	if err != nil {
		return WorkerStatus{}, err
	}
	current, currentEnrollment, err := db.CoordinatorNativeWorkerWithContext(ctx, grant, reservationID)
	if err != nil || current != item || currentEnrollment != enrollment {
		return WorkerStatus{}, errors.New("worker authorization changed during native inspection")
	}
	status.Observation = &inspection
	status.CheckedAt = time.Now().UTC().Format(time.RFC3339Nano)
	status.Execution = classifyNativeExecution(inspection)
	status.DispatchWait = unavailableNativeDispatchTarget(inspection)
	return status, nil
}

func classifyNativeExecution(inspection nativecontrol.Inspection) string {
	if inspection.State == nativecontrol.Mismatch {
		return "BINDING_MISMATCH"
	}
	if inspection.Thread == nil {
		if runtimeSocketUnavailable(inspection) {
			return "RUNTIME_UNAVAILABLE"
		}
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

func unavailableNativeDispatchTarget(inspection nativecontrol.Inspection) string {
	if runtimeSocketUnavailable(inspection) {
		return "NATIVE_RUNTIME_UNAVAILABLE"
	}
	if inspection.State == nativecontrol.Mismatch && inspection.Reason == "workspace_write_resume_policy_mismatch" {
		return "NATIVE_WORKSPACE_WRITE_POLICY_MISMATCH"
	}
	if inspection.State != nativecontrol.Observed || inspection.Thread == nil {
		return "NATIVE_TARGET_UNCONFIRMED"
	}
	if inspection.Thread.Ephemeral {
		return "NATIVE_TARGET_NOT_PERSISTENT"
	}
	if inspection.Thread.Status != "idle" && inspection.Thread.Status != "notLoaded" {
		return classifyNativeExecution(inspection)
	}
	if inspection.Goal != nil {
		if inspection.Goal.TokenBudget != nil && inspection.Goal.TokensUsed >= *inspection.Goal.TokenBudget {
			return "NATIVE_GOAL_LIMIT_REACHED"
		}
		switch inspection.Goal.Status {
		case "active":
			return "NATIVE_GOAL_ALREADY_ACTIVE"
		case "usageLimited", "budgetLimited":
			return "NATIVE_GOAL_LIMIT_REACHED"
		case "blocked":
			return "NATIVE_GOAL_BLOCKED"
		}
	}
	return ""
}

func runtimeSocketUnavailable(inspection nativecontrol.Inspection) bool {
	if inspection.State != nativecontrol.Unknown {
		return false
	}
	switch inspection.Reason {
	case "control_socket_directory_unavailable", "control_socket_unavailable", "control_socket_upgrade_unavailable":
		return true
	default:
		return false
	}
}

type nativeDispatchTargetCheck struct {
	SessionID   string
	Reason      string
	Observation *nativecontrol.Inspection
}

func selectNativeDispatchTarget(socketPath, workspace string, pool []string,
	inspect func(context.Context, string, string, string) (nativecontrol.Inspection, error),
) (nativeDispatchTargetCheck, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	checked := nativeDispatchTargetCheck{Reason: "NO_BOUND_NATIVE_WORKER_AVAILABLE"}
	for _, session := range pool {
		if ctx.Err() != nil {
			checked.Reason = "NATIVE_INSPECTION_BUDGET_EXHAUSTED"
			break
		}
		observation, err := inspect(ctx, socketPath, workspace, session)
		if err != nil {
			return nativeDispatchTargetCheck{}, err
		}
		checked.Reason = unavailableNativeDispatchTarget(observation)
		checked.Observation = &observation
		if checked.Reason == "" {
			checked.SessionID = session
			return checked, nil
		}
	}
	return checked, nil
}
