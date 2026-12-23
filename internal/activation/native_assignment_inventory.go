package activation

import (
	"context"
	"errors"
	"slices"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/nativequeue"
	"agent-harness/internal/store"
)

type NativeAssignmentStatus struct {
	store.NativeAssignmentInventoryItem
	Execution         string                   `json:"execution"`
	CheckedAt         string                   `json:"checked_at,omitempty"`
	TurnID            string                   `json:"turn_id,omitempty"`
	TurnStatus        string                   `json:"turn_status,omitempty"`
	NativeSessionID   string                   `json:"native_session_id,omitempty"`
	NativeInteraction string                   `json:"native_interaction,omitempty"`
	OperatorAction    string                   `json:"operator_action,omitempty"`
	NativeGoal        *nativecontrol.GoalState `json:"native_goal,omitempty"`
	NativeGoalStatus  string                   `json:"native_goal_observation"`
}

type NativeAssignmentInventory struct {
	Assignments []NativeAssignmentStatus `json:"assignments"`
	Truncated   bool                     `json:"truncated"`
}

func InspectNativeAssignmentInventory(ctx context.Context, binding CoordinatorBinding, grant store.CoordinatorGrant) (NativeAssignmentInventory, error) {
	return inspectNativeAssignmentInventory(ctx, binding, grant, nativecontrol.InspectWithTurn)
}

func inspectNativeAssignmentInventory(parent context.Context, binding CoordinatorBinding, grant store.CoordinatorGrant,
	inspect func(context.Context, string, string, string) (nativecontrol.Inspection, error),
) (NativeAssignmentInventory, error) {
	session, err := binding.ApprovedSession()
	if err != nil || session != grant.SessionID || binding.Manifest.ProjectID != grant.ProjectID {
		return NativeAssignmentInventory{}, errors.New("native assignment status requires the installed coordinator")
	}
	db, err := store.OpenReadOnly(binding.Database)
	if err != nil {
		return NativeAssignmentInventory{}, err
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	items, more, err := db.CoordinatorNativeAssignmentInventory(ctx, grant)
	if err != nil {
		return NativeAssignmentInventory{}, err
	}
	result := NativeAssignmentInventory{Assignments: make([]NativeAssignmentStatus, 0, len(items)), Truncated: more}
	type observation struct {
		index  int
		worker WorkerStatus
		err    error
	}
	observations := make(chan observation, len(items))
	started := 0
	for index, item := range items {
		status := NativeAssignmentStatus{NativeAssignmentInventoryItem: item, Execution: "PRIOR_GRANT_UNOBSERVED", NativeGoalStatus: "UNCONFIRMED"}
		if item.CurrentGrant && item.Enrollment != core.SessionEnrolled {
			status.Execution = "ENROLLMENT_UNCONFIRMED"
		}
		if item.Enrollment == core.SessionEnrolled && (item.CurrentGrant || item.PriorNativeSession != "") {
			status.Execution = "OBSERVATION_BUDGET_EXHAUSTED"
			if ctx.Err() == nil {
				started++
				go func() {
					var worker WorkerStatus
					var err error
					if item.PriorNativeSession != "" {
						worker, err = inspectPriorAssignmentWorker(ctx, db, binding, grant, item)
					} else {
						worker, err = inspectDelegatedWorkerWithContext(ctx, binding, grant, item.ReservationID, inspect)
					}
					observations <- observation{index, worker, err}
				}()
			}
		}
		result.Assignments = append(result.Assignments, status)
	}
	record := func(obs observation) {
		status := &result.Assignments[obs.index]
		if obs.err == nil {
			status.applyObservation(obs.worker)
		} else if ctx.Err() == nil {
			status.Execution = "RUNTIME_UNCONFIRMED"
		}
	}
collect:
	for range started {
		select {
		case obs := <-observations:
			record(obs)
		case <-ctx.Done():
			for len(observations) > 0 {
				record(<-observations)
			}
			break collect
		}
	}
	if err := parent.Err(); err != nil {
		return NativeAssignmentInventory{}, err
	}
	validateCtx, cancelValidation := context.WithTimeout(parent, 2*time.Second)
	defer cancelValidation()
	current, truncated, err := db.CoordinatorNativeAssignmentInventory(validateCtx, grant)
	if err != nil || truncated != more || !slices.Equal(current, items) {
		return NativeAssignmentInventory{}, errors.New("native assignment inventory changed during observation; refresh status")
	}
	installed, err := BindCoordinator(binding.Manifest.ProjectRoot)
	if err != nil || installed.Database != binding.Database || installed.Manifest.ProjectID != grant.ProjectID {
		return NativeAssignmentInventory{}, errors.New("native assignment inventory lost its installed project binding")
	}
	if session, err := installed.ApprovedSession(); err != nil || session != grant.SessionID {
		return NativeAssignmentInventory{}, errors.New("native assignment inventory lost its installed coordinator enrollment")
	}
	return result, nil
}

func inspectPriorAssignmentWorker(ctx context.Context, db *store.Store, binding CoordinatorBinding, grant store.CoordinatorGrant,
	item store.NativeAssignmentInventoryItem,
) (WorkerStatus, error) {
	w, err := db.Workspace(grant.ProjectID, item.WorkspaceID)
	if err != nil || w.MissionID != grant.MissionID || w.Version != item.PriorWorkspaceVersion ||
		!nativequeue.ValidThreadID(item.PriorNativeSession) {
		return WorkerStatus{}, errors.New("prior worker workspace cannot be verified")
	}
	var seen nativecontrol.Inspection
	read := func() error {
		var err error
		profile := grant.WritableCodexProfile
		if item.Role == core.RoleReviewer {
			profile = grant.SnapshotReviewerProfile
			err = ValidateSnapshotReviewerRoute(binding.Manifest, w, profile)
		} else {
			err = ValidateManagedWriterRoute(binding.Manifest, w, profile)
		}
		if err != nil {
			return err
		}
		seen, err = nativecontrol.InspectProfileTurn(ctx, grant.NativeSocket, w.Directory, profile, item.PriorNativeSession)
		return err
	}
	if w.Strategy == "GIT_WORKTREE" {
		err = read()
	} else {
		err = nativecontrol.WithDirectoryIdentity(w.Directory, w.AdminID, read)
	}
	if err != nil {
		return WorkerStatus{}, err
	}
	return WorkerStatus{Provision: store.NativeWorkerReservation{ID: item.ReservationID, NativeSessionID: item.PriorNativeSession},
		Enrollment: item.Enrollment, Execution: classifyNativeExecution(seen), Observation: &seen, CheckedAt: time.Now().UTC().Format(time.RFC3339Nano)}, nil
}

func (status *NativeAssignmentStatus) applyObservation(worker WorkerStatus) {
	status.Execution, status.CheckedAt = worker.Execution, worker.CheckedAt
	status.NativeGoal, status.NativeGoalStatus = nil, "UNCONFIRMED"
	if worker.Observation != nil && worker.Observation.State == nativecontrol.Observed {
		status.NativeGoal = worker.Observation.Goal
		status.NativeGoalStatus = "ABSENT"
		if status.NativeGoal != nil {
			status.NativeGoalStatus = "OBSERVED"
		}
	}
	if worker.Observation != nil && worker.Observation.Turn != nil {
		if status.FreshExecution && status.StartedTurnID != worker.Observation.Turn.ID {
			status.Execution = "FRESH_TURN_UNCORRELATED"
			return
		}
		status.TurnID, status.TurnStatus = worker.Observation.Turn.ID, worker.Observation.Turn.Status
		// Thread-level idle can lag the first turn. An exact fresh receipt
		// and observed in-progress turn establish this assignment's activity.
		if status.Execution == "OBSERVED_IDLE" && status.FreshExecution && status.ExecutionSlot == "HELD" &&
			status.TurnStatus == "inProgress" && nativequeue.ValidThreadID(status.TurnID) &&
			worker.Observation.State == nativecontrol.Observed && !worker.Observation.TurnUnavailable &&
			status.ReservationID == worker.Provision.ID && worker.Enrollment == core.SessionEnrolled {
			status.Execution = "OBSERVED_ACTIVE"
		}
		if status.Execution == "OBSERVED_IDLE" && status.FreshExecution && status.ArtifactHandoffMissing && status.ExecutionSlot == "HELD" &&
			status.TurnStatus == "completed" && nativequeue.ValidThreadID(status.TurnID) && worker.Observation.State == nativecontrol.Observed &&
			!worker.Observation.TurnUnavailable && worker.Observation.Goal == nil && status.ReservationID == worker.Provision.ID &&
			worker.Enrollment == core.SessionEnrolled && nativequeue.ValidThreadID(worker.Provision.NativeSessionID) &&
			(status.CurrentGrant || status.PriorNativeSession == worker.Provision.NativeSessionID) {
			status.Execution = "COMPLETED_WITHOUT_HANDOFF"
			status.OperatorAction = "Retain the workspace and request the protected disposition of this completed artifact writer before replacement."
		}
	}
	if status.Execution != "WAITING_ON_APPROVAL" && status.Execution != "WAITING_ON_USER_INPUT" {
		return
	}
	if worker.Observation == nil || worker.Observation.State != nativecontrol.Observed || worker.Observation.TurnUnavailable ||
		!worker.Observation.WaitConfirmed || !nativequeue.ValidThreadID(status.TurnID) || status.TurnStatus != "inProgress" ||
		(!status.CurrentGrant && (status.PriorNativeSession == "" || status.PriorNativeSession != worker.Provision.NativeSessionID)) ||
		status.ReservationID != worker.Provision.ID || worker.Enrollment != core.SessionEnrolled ||
		!nativequeue.ValidThreadID(worker.Provision.NativeSessionID) {
		status.Execution = "NATIVE_WAIT_UNCORRELATED"
		status.TurnID, status.TurnStatus = "", ""
		return
	}
	status.NativeSessionID = worker.Provision.NativeSessionID
	status.NativeInteraction = "NATIVE_CLIENT_REQUIRED"
	status.OperatorAction = "Review the waiting worker's prompt using the native Codex client connected to its runtime."
}
