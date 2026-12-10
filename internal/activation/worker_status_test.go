package activation

import (
	"context"
	"testing"
	"time"

	"agent-harness/internal/nativecontrol"
)

func TestNativeAssignmentApprovalNeedsInProgressTurn(t *testing.T) {
	for _, tc := range []struct {
		name        string
		observation *nativecontrol.Inspection
		action      bool
	}{
		{"missing turn", &nativecontrol.Inspection{State: nativecontrol.Observed, TurnUnavailable: true}, false},
		{"terminal turn", &nativecontrol.Inspection{State: nativecontrol.Observed, Turn: &nativecontrol.TurnState{ID: "fixture", Status: "completed"}}, false},
		{"observed active turn", &nativecontrol.Inspection{State: nativecontrol.Observed, Turn: &nativecontrol.TurnState{ID: "fixture", Status: "inProgress"}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var status NativeAssignmentStatus
			status.applyObservation(WorkerStatus{Execution: "WAITING_ON_APPROVAL", Observation: tc.observation})
			if tc.action {
				if status.OperatorAction == "" || status.Execution != "WAITING_ON_APPROVAL" || status.TurnID != "fixture" {
					t.Fatalf("actionable wait missing: %+v", status)
				}
			} else if status.OperatorAction != "" || status.Execution != "NATIVE_WAIT_UNCORRELATED" || status.TurnID != "" {
				t.Fatalf("unconfirmed wait exposed an operator action: %+v", status)
			}
		})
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
