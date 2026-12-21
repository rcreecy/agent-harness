package activation

import (
	"encoding/json"
	"strings"
	"testing"

	"agent-harness/internal/store"
)

func TestApprovalInboxStatusOnlyAndUncorrelated(t *testing.T) {
	base := store.NativeAssignmentInventoryItem{TaskID: "task", ReservationID: "reservation", Role: "implementation", ExecutionSlot: "HELD", Profile: store.AgentDefinitionRef{Name: "implementation-engineer", Version: 1}}
	inventory := NativeAssignmentInventory{Assignments: []NativeAssignmentStatus{
		{NativeAssignmentInventoryItem: base, Execution: "WAITING_ON_APPROVAL", NativeInteraction: "NATIVE_CLIENT_REQUIRED", TurnStatus: "inProgress", TurnID: "turn", NativeSessionID: "worker", CheckedAt: "2026-12-17T12:00:00Z"},
		{NativeAssignmentInventoryItem: base, Execution: "NATIVE_WAIT_UNCORRELATED", TurnID: "unverified", NativeSessionID: "unverified"},
		{NativeAssignmentInventoryItem: base, Execution: "OBSERVED_ACTIVE"},
		{NativeAssignmentInventoryItem: base, Execution: "RUNTIME_UNAVAILABLE"},
		{NativeAssignmentInventoryItem: base, Execution: "BINDING_MISMATCH"},
	}, Truncated: true}
	view := ProjectApprovalInbox(store.CoordinatorGrant{ProjectID: "project", MissionID: "mission", Version: 4}, inventory, store.ApprovalAudit{})
	if view.ResponseEnabled || !view.Truncated || len(view.Waits) != 4 || view.Waits[2].Status != "UNKNOWN" || view.Waits[3].Status != "UNKNOWN" || view.Waits[0].Status != "NATIVE_CLIENT_REQUIRED" || view.Waits[0].ExecutionSlot != "HELD" || view.Waits[0].WaitingDuration != "UNKNOWN" || view.Waits[1].Status != "UNKNOWN" || view.Waits[1].TurnID != "" || view.Waits[1].NativeSessionID != "" {
		t.Fatalf("unsafe inbox projection: %+v", view)
	}
	data, _ := json.Marshal(view)
	if strings.Contains(string(data), "unverified") {
		t.Fatal("uncorrelated identity exposed")
	}
}
