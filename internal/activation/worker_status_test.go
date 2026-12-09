package activation

import (
	"testing"

	"agent-harness/internal/nativecontrol"
)

func TestWorkerExecutionClassificationUsesThreadActivity(t *testing.T) {
	for _, test := range []struct {
		name       string
		inspection nativecontrol.Inspection
		want       string
	}{
		{"unavailable", nativecontrol.Inspection{State: nativecontrol.Unknown}, "RUNTIME_UNCONFIRMED"},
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
