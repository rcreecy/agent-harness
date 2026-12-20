package mcp

import (
	"strings"
	"testing"

	"agent-harness/internal/store"
)

func TestDirectorAdvisoryChoicesV11(t *testing.T) {
	v := DirectorBriefing{State: "ACTIVE", Decisions: []DirectorItem{{Kind: "NATIVE_INTERACTION", Owner: "NATIVE_OPERATOR", Reference: "review"}}, Resources: &store.WorkspaceReservationCapacity{Limit: 2, Used: 2}}
	v.finish()
	if len(v.Decisions) != 1 || len(v.Proposals) != 1 || v.Proposals[0].Kind != "CUSTODY_INSPECTION" || !strings.Contains(v.Proposals[0].Recommendation, "proof") {
		t.Fatalf("%+v", v)
	}
	g := store.CoordinatorGrant{Version: 3, MaxConcurrency: 3}
	capacity := store.CapacityPlan{Demand: store.CapacityDemand{Provisions: 7, ExecutionSlots: 3}, ExecutionSlots: store.NativeWorkerProvisionBudget{Remaining: 3}, Provisions: store.NativeWorkerProvisionBudget{Remaining: 6}, Shortfalls: []string{"PROVISIONS"}}
	p := projectDirectorPlan(g, store.CoordinatorMissionAvailability{}, directorPlanInput{}, nil, capacity)
	if len(p.Proposals) != 1 || p.Proposals[0].Additional != 1 || p.Proposals[0].Scope != "DRAFT" || !strings.Contains(p.Proposals[0].Recommendation, "independent review") || !strings.Contains(p.Summary, "Staggering") {
		t.Fatalf("%+v", p)
	}
	t.Log(p.Summary)
	capacity.Provisions.Remaining = 8
	capacity.Shortfalls = nil
	p = projectDirectorPlan(g, store.CoordinatorMissionAvailability{}, directorPlanInput{}, nil, capacity)
	if len(p.Proposals) != 0 || len(v.Decisions) != 1 {
		t.Fatalf("%+v", p)
	}
}
