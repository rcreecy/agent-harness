package mcp

import (
	"os"
	"strings"
	"testing"

	"agent-harness/internal/store"
)

func TestDirectorAdvisoryChoicesV11(t *testing.T) {
	v := DirectorBriefing{State: "ACTIVE", Active: func() *int { n := 1; return &n }(), Workstreams: []DirectorWorkstream{{ID: "docs", Name: "Documentation"}}, Activity: []DirectorActivity{{Workstream: "docs", Execution: "OBSERVED_ACTIVE"}}, Decisions: []DirectorItem{{Kind: "NATIVE_INTERACTION", Owner: "NATIVE_OPERATOR", Reference: "review"}}, Resources: &store.WorkspaceReservationCapacity{Limit: 2, Used: 2}}
	v.finish()
	if !strings.Contains(v.UnattendedOutlook, "Documentation") || len(v.Decisions) != 1 || len(v.Proposals) != 1 || v.Proposals[0].Kind != "CUSTODY_INSPECTION" || !strings.Contains(v.Proposals[0].Recommendation, "proof") {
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

func TestDirectorPlanContingencyV11(t *testing.T) {
	one := 1
	p := projectDirectorPlan(store.CoordinatorGrant{MaxConcurrency: 2}, store.CoordinatorMissionAvailability{}, directorPlanInput{RepairAllowance: &one}, nil,
		store.CapacityPlan{Demand: store.CapacityDemand{ExecutionSlots: 2, Provisions: 6}, ExecutionSlots: store.NativeWorkerProvisionBudget{Remaining: 2}, Provisions: store.NativeWorkerProvisionBudget{Remaining: 5}, Shortfalls: []string{"PROVISIONS"}})
	if p.ProvisionEstimate.Base == nil || *p.ProvisionEstimate.Base != 4 || p.ProvisionEstimate.Contingent != 2 || !strings.Contains(p.Summary, "4 base plus 2 contingent") || p.Fit != "CONSTRAINED" {
		t.Fatalf("%+v", p)
	}
	t.Log(p.Summary)
}

func TestDirectorPlanWorkflowStaticV11(t *testing.T) {
	skill, e := os.ReadFile("../../docs/skills/harness/SKILL.md")
	if e != nil {
		t.Fatal(e)
	}
	refs, e := os.ReadFile("../../docs/skills/harness/references/inspection.md")
	if e != nil {
		t.Fatal(e)
	}
	for _, term := range []string{"source, target and success criteria", "paused or unavailable", "unvalidated draft", "Never substitute zero", "independent review", "total provisions", "No retry occurred"} {
		if !strings.Contains(string(skill), term) {
			t.Errorf("missing static routing requirement %q", term)
		}
	}
	for _, term := range []string{"ARM64", "Four base plus two contingent", "Paused release team", "Migration without criteria", "Missing snapshot", "three and one", "No grant change", "no operator authority"} {
		if !strings.Contains(string(refs), term) {
			t.Errorf("missing static walkthrough %q", term)
		}
	}
}
