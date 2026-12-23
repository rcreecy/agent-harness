package mcp

import (
	"encoding/json"
	"testing"
	"time"

	"agent-harness/internal/store"
)

// Compatible with the v1 baseline; the actual rendering outputs are captured
// in the delivery handoff. This is a scripted projection, never a model turn.
func TestDirectorGeneratedExamplesV11(t *testing.T) {
	one, three := 1, 3
	now := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC).Format(time.RFC3339)
	v := DirectorBriefing{State: "ACTIVE", ObservedAt: now, Objective: "Parser upgrade", Accepted: &three, Active: &one, NextWork: "READY",
		Workstreams: []DirectorWorkstream{{ID: "docs", Name: "Documentation"}, {ID: "review", Name: "Review"}},
		Activity:    []DirectorActivity{{Workstream: "docs", Role: "implementation", Execution: "OBSERVED_ACTIVE"}, {Workstream: "review", Role: "reviewer", Reservation: "review-r", Execution: "WAITING_ON_APPROVAL"}},
		Decisions:   []DirectorItem{{Kind: "NATIVE_INTERACTION", Reference: "review-r", Workstream: "review", Scope: "ASSIGNMENT", Owner: "NATIVE_OPERATOR", Condition: "Inspect original pending request in official Codex client."}},
		Blockers:    []DirectorItem{{Kind: "TASK_DEPENDENCY", Reference: "integration", Scope: "TASK", Condition: "review passes"}}}
	v.finish()
	t.Logf("OVERNIGHT:\n%s", v.Brief)

	repair := 1
	p := projectDirectorPlan(store.CoordinatorGrant{MaxConcurrency: 2}, store.CoordinatorMissionAvailability{}, directorPlanInput{RepairAllowance: &repair}, nil,
		store.CapacityPlan{Demand: store.CapacityDemand{ExecutionSlots: 2, Provisions: 6}, ExecutionSlots: store.NativeWorkerProvisionBudget{Remaining: 2}, Provisions: store.NativeWorkerProvisionBudget{Remaining: 5}, Shortfalls: []string{"PROVISIONS"}})
	var payload map[string]any
	if err := json.Unmarshal([]byte(store.Marshal(p)), &payload); err != nil {
		t.Fatal(err)
	}
	t.Logf("DECISION: recorded choices=%d; separate draft %s; proposals=%v", len(v.Decisions), p.Summary, payload["proposals"])
	t.Logf("PLANNING: %s", p.Summary)
	v = DirectorBriefing{ObservedAt: now, Recovery: []DirectorRecovery{{Task: "review", Reservation: "review-r", Assignment: "a3", Generation: 3, OriginalTurn: "turn", Receipt: "EXACT_RECEIPT_VERIFIED", Handoff: "UNCONFIRMED", LastConfirmed: "Recorded original turn identity", NextCheck: "Inspect exact reservation in coordinator_native_assignments."}}}
	v.finish()
	t.Logf("RECEIPT: %s | %s | %s", v.Recovery[0].Receipt, v.Recovery[0].LastConfirmed, v.Recovery[0].NextCheck)
	t.Logf("RECEIPT REPORT:\n%s", v.Report)
}
