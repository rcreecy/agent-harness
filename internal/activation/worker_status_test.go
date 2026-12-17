package activation

import (
	"context"
	"testing"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

func TestNativeAssignmentApprovalNeedsInProgressTurn(t *testing.T) {
	const turn = "1a111111-1111-4111-8111-111111111111"
	const workerID = "2b222222-2222-4222-8222-222222222222"
	for _, tc := range []struct {
		name        string
		observation *nativecontrol.Inspection
		priorGrant  bool
		action      bool
	}{
		{"missing turn", &nativecontrol.Inspection{State: nativecontrol.Observed, TurnUnavailable: true}, false, false},
		{"terminal turn", &nativecontrol.Inspection{State: nativecontrol.Observed, Turn: &nativecontrol.TurnState{ID: turn, Status: "completed"}}, false, false},
		{"unconfirmed active turn", &nativecontrol.Inspection{State: nativecontrol.Observed, Turn: &nativecontrol.TurnState{ID: turn, Status: "inProgress"}}, false, false},
		{"confirmed active turn", &nativecontrol.Inspection{State: nativecontrol.Observed, WaitConfirmed: true, Turn: &nativecontrol.TurnState{ID: turn, Status: "inProgress"}}, false, true},
		{"prior grant", &nativecontrol.Inspection{State: nativecontrol.Observed, WaitConfirmed: true, Turn: &nativecontrol.TurnState{ID: turn, Status: "inProgress"}}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := NativeAssignmentStatus{NativeAssignmentInventoryItem: store.NativeAssignmentInventoryItem{ReservationID: "fixture", CurrentGrant: !tc.priorGrant}}
			status.applyObservation(WorkerStatus{Provision: store.NativeWorkerReservation{ID: "fixture", NativeSessionID: workerID},
				Enrollment: core.SessionEnrolled, Execution: "WAITING_ON_APPROVAL", Observation: tc.observation})
			if tc.action {
				if status.OperatorAction == "" || status.Execution != "WAITING_ON_APPROVAL" || status.TurnID != turn ||
					status.NativeSessionID != workerID || status.NativeInteraction != "NATIVE_CLIENT_REQUIRED" {
					t.Fatalf("actionable wait missing: %+v", status)
				}
			} else if status.OperatorAction != "" || status.Execution != "NATIVE_WAIT_UNCORRELATED" || status.TurnID != "" || status.NativeSessionID != "" || status.NativeInteraction != "" {
				t.Fatalf("unconfirmed wait exposed an operator action: %+v", status)
			}
		})
	}
}

func TestFreshAssignmentApprovalRequiresRecordedTurn(t *testing.T) {
	const turn = "1a111111-1111-4111-8111-111111111111"
	worker := WorkerStatus{
		Provision:  store.NativeWorkerReservation{ID: "fixture", NativeSessionID: "2b222222-2222-4222-8222-222222222222"},
		Enrollment: core.SessionEnrolled, Execution: "WAITING_ON_APPROVAL",
		Observation: &nativecontrol.Inspection{State: nativecontrol.Observed, WaitConfirmed: true,
			Turn: &nativecontrol.TurnState{ID: turn, Status: "inProgress"}},
	}
	for _, started := range []string{"", "3c333333-3333-4333-8333-333333333333", turn} {
		status := NativeAssignmentStatus{NativeAssignmentInventoryItem: store.NativeAssignmentInventoryItem{
			FreshExecution: true, StartedTurnID: started, CurrentGrant: true, ReservationID: "fixture",
		}}
		status.applyObservation(worker)
		if started == turn {
			if status.Execution != "WAITING_ON_APPROVAL" || status.OperatorAction == "" {
				t.Fatalf("recorded fresh turn approval was not surfaced: %+v", status)
			}
		} else if status.Execution != "FRESH_TURN_UNCORRELATED" || status.OperatorAction != "" || status.TurnID != "" {
			t.Fatalf("uncorrelated fresh turn was presented as the task's approval: %+v", status)
		}
	}
}

func TestFreshAssignmentUsesExactTurnWhenThreadStatusLags(t *testing.T) {
	const turn = "1a111111-1111-4111-8111-111111111111"
	for _, tc := range []struct {
		name, recorded, observed, slot, want string
		fresh                                bool
	}{
		{"exact active turn", turn, "inProgress", "HELD", "OBSERVED_ACTIVE", true},
		{"different turn", "3c333333-3333-4333-8333-333333333333", "inProgress", "HELD", "FRESH_TURN_UNCORRELATED", true},
		{"terminal turn", turn, "completed", "HELD", "OBSERVED_IDLE", true},
		{"settled slot", turn, "inProgress", "RELEASED", "OBSERVED_IDLE", true},
		{"legacy assignment", "", "inProgress", "HELD", "OBSERVED_IDLE", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := NativeAssignmentStatus{NativeAssignmentInventoryItem: store.NativeAssignmentInventoryItem{
				FreshExecution: tc.fresh, StartedTurnID: tc.recorded, ExecutionSlot: tc.slot, ReservationID: "fixture",
			}}
			status.applyObservation(WorkerStatus{Provision: store.NativeWorkerReservation{ID: "fixture"},
				Enrollment: core.SessionEnrolled, Execution: "OBSERVED_IDLE",
				Observation: &nativecontrol.Inspection{State: nativecontrol.Observed,
					Turn: &nativecontrol.TurnState{ID: turn, Status: tc.observed}}})
			if status.Execution != tc.want {
				t.Fatalf("assignment execution = %q, want %q", status.Execution, tc.want)
			}
		})
	}
}

func TestCompletedArtifactWriterRequiresExactObservedUnhandedTurn(t *testing.T) {
	const turn = "1a111111-1111-4111-8111-111111111111"
	const workerID = "2b222222-2222-4222-8222-222222222222"
	for _, tc := range []struct {
		name, recorded, turnStatus           string
		missing, current, prior, unavailable bool
		goal                                 *nativecontrol.GoalState
		want                                 bool
	}{
		{name: "completed without handoff", recorded: turn, turnStatus: "completed", missing: true, current: true, want: true},
		{name: "matching prior route", recorded: turn, turnStatus: "completed", missing: true, prior: true, want: true},
		{name: "handoff recorded", recorded: turn, turnStatus: "completed", current: true},
		{name: "active", recorded: turn, turnStatus: "inProgress", missing: true, current: true},
		{name: "different turn", recorded: workerID, turnStatus: "completed", missing: true, current: true},
		{name: "unavailable", recorded: turn, turnStatus: "completed", missing: true, current: true, unavailable: true},
		{name: "unconfirmed route", recorded: turn, turnStatus: "completed", missing: true},
		{name: "goal present", recorded: turn, turnStatus: "completed", missing: true, current: true, goal: &nativecontrol.GoalState{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := NativeAssignmentStatus{NativeAssignmentInventoryItem: store.NativeAssignmentInventoryItem{
				ReservationID: "fixture", FreshExecution: true, StartedTurnID: tc.recorded, ExecutionSlot: "HELD",
				ArtifactHandoffMissing: tc.missing, CurrentGrant: tc.current,
			}}
			if tc.prior {
				status.PriorNativeSession = workerID
			}
			status.applyObservation(WorkerStatus{Provision: store.NativeWorkerReservation{ID: "fixture", NativeSessionID: workerID},
				Enrollment: core.SessionEnrolled, Execution: "OBSERVED_IDLE", Observation: &nativecontrol.Inspection{
					State: nativecontrol.Observed, TurnUnavailable: tc.unavailable, Goal: tc.goal,
					Turn: &nativecontrol.TurnState{ID: turn, Status: tc.turnStatus},
				}})
			if (status.Execution == "COMPLETED_WITHOUT_HANDOFF") != tc.want || (status.OperatorAction != "") != tc.want {
				t.Fatalf("completed handoff recovery status: %+v", status)
			}
		})
	}
}

func TestNativeAssignmentGoalResourcesPreserveUnobservedAndAbsentStates(t *testing.T) {
	budget := int64(100)
	goal := &nativecontrol.GoalState{Status: "paused", TokenBudget: &budget}
	var status NativeAssignmentStatus
	for _, tc := range []struct {
		observation *nativecontrol.Inspection
		state       string
		resources   *nativecontrol.GoalState
	}{
		{&nativecontrol.Inspection{State: nativecontrol.Observed, Goal: goal}, "OBSERVED", goal},
		{&nativecontrol.Inspection{State: nativecontrol.Unknown, Goal: goal}, "UNCONFIRMED", nil},
		{&nativecontrol.Inspection{State: nativecontrol.Observed}, "ABSENT", nil},
		{nil, "UNCONFIRMED", nil},
	} {
		status.applyObservation(WorkerStatus{Observation: tc.observation})
		if status.NativeGoalStatus != tc.state || status.NativeGoal != tc.resources {
			t.Fatalf("goal resource state = %q, %+v, want %q, %+v", status.NativeGoalStatus, status.NativeGoal, tc.state, tc.resources)
		}
	}
}

func TestRuntimePoolDeadlinePreservesAnIndependentObservation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	observed, err := inspectMissionRuntimePools(ctx, [][]string{{"stalled"}, {"ready"}, {"ready"}}, func(ctx context.Context, id string) string {
		if id == "stalled" {
			<-ctx.Done()
			return "NATIVE_TARGET_UNCONFIRMED"
		}
		return ""
	})
	if err != nil || len(observed) != 2 || observed["ready"] != "" || observed["stalled"] != "NATIVE_TARGET_UNCONFIRMED" {
		t.Fatalf("independent observation was lost after deadline: %+v, %v", observed, err)
	}
}

func TestRuntimePoolInspectsAdoptedWritersAndNewReviewer(t *testing.T) {
	pools := [][]string{{"writer-1"}, {"writer-2"}, {"writer-3"}, {"writer-4"}, {"fresh-reviewer"}, {"fresh-reviewer"}}
	observed, err := inspectMissionRuntimePools(context.Background(), pools, func(_ context.Context, id string) string {
		if id == "fresh-reviewer" {
			return ""
		}
		return "NATIVE_GOAL_BLOCKED"
	})
	if ready, detected := observed["fresh-reviewer"]; err != nil || len(observed) != 5 || !detected || ready != "" ||
		observed["writer-4"] != "NATIVE_GOAL_BLOCKED" {
		t.Fatalf("adopted writers prevented an independent reviewer observation: %+v, %v", observed, err)
	}
	extra := append(pools, []string{"excess-route"})
	if _, err := inspectMissionRuntimePools(context.Background(), extra, func(context.Context, string) string {
		t.Error("oversized route list triggered inspection")
		return ""
	}); err == nil {
		t.Fatal("oversized route list was accepted")
	}
	oversized := [][]string{{"valid"}, {"extra-1", "extra-2", "extra-3", "extra-4", "extra-5"}}
	if _, err := inspectMissionRuntimePools(context.Background(), oversized, func(context.Context, string) string {
		t.Error("oversized worker list triggered inspection")
		return ""
	}); err == nil {
		t.Fatal("oversized worker list was accepted")
	}
}

func TestWorkerExecutionClassificationUsesThreadActivity(t *testing.T) {
	for _, test := range []struct {
		name       string
		inspection nativecontrol.Inspection
		want       string
	}{
		{"unavailable", nativecontrol.Inspection{State: nativecontrol.Unknown}, "RUNTIME_UNCONFIRMED"},
		{"socket unavailable", nativecontrol.Inspection{State: nativecontrol.Unknown, Reason: "control_socket_unavailable"}, "RUNTIME_UNAVAILABLE"},
		{"scope mismatch", nativecontrol.Inspection{State: nativecontrol.Mismatch}, "BINDING_MISMATCH"},
		{"approval with no Goal read", nativecontrol.Inspection{State: nativecontrol.Unknown,
			Thread: &nativecontrol.ThreadState{Status: "active", ActiveFlags: []string{"waitingOnApproval"}}}, "WAITING_ON_APPROVAL"},
		{"input", nativecontrol.Inspection{State: nativecontrol.Observed,
			Thread: &nativecontrol.ThreadState{Status: "active", ActiveFlags: []string{"waitingOnUserInput"}}}, "WAITING_ON_USER_INPUT"},
		{"idle despite active Goal", nativecontrol.Inspection{State: nativecontrol.Observed,
			Thread: &nativecontrol.ThreadState{Status: "idle"}, Goal: &nativecontrol.GoalState{Status: "active"}}, "OBSERVED_IDLE"},
		{"active despite paused Goal", nativecontrol.Inspection{State: nativecontrol.Observed,
			Thread: &nativecontrol.ThreadState{Status: "active"}, Goal: &nativecontrol.GoalState{Status: "paused"}}, "OBSERVED_ACTIVE"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := classifyNativeExecution(test.inspection); got != test.want {
				t.Fatalf("execution = %q; want %q", got, test.want)
			}
		})
	}
}

func TestNativeDispatchRequiresConfirmedEligibleRuntime(t *testing.T) {
	mismatch := nativecontrol.Inspection{State: nativecontrol.Mismatch, Reason: "workspace_write_resume_policy_mismatch"}
	if got := unavailableNativeDispatchTarget(mismatch); got != "NATIVE_WORKSPACE_WRITE_POLICY_MISMATCH" {
		t.Fatalf("workspace sandbox mismatch was not actionable: %s", got)
	}
	for _, test := range []struct{ state, thread, goal, want string }{
		{"UNKNOWN", "idle", "paused", "NATIVE_TARGET_UNCONFIRMED"},
		{"OBSERVED", "active", "paused", "OBSERVED_ACTIVE"},
		{"OBSERVED", "idle", "active", "NATIVE_GOAL_ALREADY_ACTIVE"},
		{"OBSERVED", "idle", "budgetLimited", "NATIVE_GOAL_LIMIT_REACHED"},
		{"OBSERVED", "idle", "usageLimited", "NATIVE_GOAL_LIMIT_REACHED"},
		{"OBSERVED", "idle", "blocked", "NATIVE_GOAL_BLOCKED"},
		{"OBSERVED", "notLoaded", "paused", ""},
		{"OBSERVED", "idle", "paused", ""},
	} {
		inspection := nativecontrol.Inspection{State: nativecontrol.State(test.state),
			Thread: &nativecontrol.ThreadState{Status: test.thread}, Goal: &nativecontrol.GoalState{Status: test.goal}}
		if got := unavailableNativeDispatchTarget(inspection); got != test.want {
			t.Fatalf("dispatch decision for %+v = %q; want %q", test, got, test.want)
		}
	}
	budget := int64(10)
	exhausted := nativecontrol.Inspection{State: nativecontrol.Observed,
		Thread: &nativecontrol.ThreadState{Status: "idle"},
		Goal:   &nativecontrol.GoalState{Status: "paused", TokensUsed: budget, TokenBudget: &budget}}
	if got := unavailableNativeDispatchTarget(exhausted); got != "NATIVE_GOAL_LIMIT_REACHED" {
		t.Fatalf("reported exhausted budget retained dispatch eligibility: %s", got)
	}
}

func TestNativeDispatchSkipsUnavailableWorkerForEligiblePeer(t *testing.T) {
	checked, err := selectNativeDispatchTarget("fixture-socket", "fixture-workspace", []string{"limited", "eligible"},
		func(_ context.Context, _, _, sessionID string) (nativecontrol.Inspection, error) {
			goal := "paused"
			if sessionID == "limited" {
				goal = "budgetLimited"
			}
			return nativecontrol.Inspection{State: nativecontrol.Observed,
				Thread: &nativecontrol.ThreadState{Status: "idle"}, Goal: &nativecontrol.GoalState{Status: goal}}, nil
		})
	if err != nil || checked.SessionID != "eligible" {
		t.Fatalf("unavailable worker prevented unrelated eligible work: %+v, %v", checked, err)
	}
}
