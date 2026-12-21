package mcp

import (
	"fmt"

	"agent-harness/internal/store"
)

// A proposal is a recomputed advisory view. It has no approval identity or
// operation token and does not alter the recorded decisions collection.
type DirectorProposal struct {
	Kind           string   `json:"kind"`
	Scope          string   `json:"scope"`
	Trigger        string   `json:"trigger"`
	Impact         string   `json:"impact"`
	Additional     int      `json:"additional,omitempty"`
	Options        []string `json:"options"`
	Recommendation string   `json:"recommendation"`
	Actor          string   `json:"actor"`
	Surface        string   `json:"resolution_surface"`
}

func custodyProposal(scope string) DirectorProposal {
	return DirectorProposal{Kind: "CUSTODY_INSPECTION", Scope: scope, Trigger: "Ordinary workspace reservations are at their limit or below forecast demand.",
		Impact:         "New workspace preparation may wait; existing retained resources remain under custody.",
		Options:        []string{"Inspect current-mission custody and release proof", "Review a smaller forecast using already eligible resources", "Ask the operator about a separately scoped retention disposition"},
		Recommendation: "Inspect custody and release proof first; preserve retention until the existing protected disposition is established.", Actor: "COORDINATOR_AND_OPERATOR", Surface: "Existing workspace inspection and protected retention procedure"}
}

func provisionProposal(scope string, additional int) DirectorProposal {
	return DirectorProposal{Kind: "PROVISION_SHORTFALL", Scope: scope, Additional: additional,
		Trigger:        fmt.Sprintf("%d additional provisions would be required under the stated counts.", additional),
		Impact:         "Staggering changes peak concurrent slots only; it cannot reduce these cumulative attempts.",
		Options:        []string{"Reforecast reduced scope with the same required acceptance gates", "Request the additional allowance through the grant owner"},
		Recommendation: "Preserve independent review and repair verification; reduce scope or seek the additional allowance.", Actor: "GRANT_OWNER", Surface: "Existing protected delegation procedure; no grant change or launch performed"}
}

func planProposals(capacity store.CapacityPlan) []DirectorProposal {
	var p []DirectorProposal
	if short := capacity.Demand.Provisions - capacity.Provisions.Remaining; short > 0 {
		p = append(p, provisionProposal("DRAFT", short))
	}
	if capacity.Demand.OrdinaryWorkspaces+capacity.Demand.RepairWorkspaces > capacity.Ordinary.Remaining {
		p = append(p, custodyProposal("DRAFT"))
	}
	if short := capacity.Demand.ExecutionSlots - capacity.ExecutionSlots.Remaining; short > 0 {
		p = append(p, DirectorProposal{Kind: "PEAK_SLOT_SHORTFALL", Scope: "DRAFT", Additional: short,
			Trigger: "Draft peak slot demand exceeds currently available slots.", Impact: "Some independent work would require later waves.",
			Options:        []string{"Reforecast waves within available slots; keep total provisions unchanged", "Ask the grant owner about a ceiling change if needed"},
			Recommendation: "Check dependencies and retained workspace/snapshot demand before accepting a wave forecast.", Actor: "COORDINATOR_AND_GRANT_OWNER", Surface: "Existing capacity forecast and protected delegation procedure"})
	}
	if short := capacity.Demand.CaptureSnapshots - capacity.CaptureSnapshots.Remaining; short > 0 {
		p = append(p, DirectorProposal{Kind: "CAPTURE_SNAPSHOT_SHORTFALL", Scope: "DRAFT", Additional: short, Trigger: "Draft requires additional snapshot capacity.",
			Impact: "Independent review preparation may wait for capture or snapshot capacity.", Options: []string{"Reforecast peak retained snapshots without dropping review", "Inspect current snapshot custody and authorized cleanup proof"},
			Recommendation: "Keep required exact-revision reviews; verify any reuse or release before reducing demand.", Actor: "COORDINATOR", Surface: "Existing capacity forecast and scoped workspace inspection"})
	}
	return p
}

func briefingProposals(v DirectorBriefing) []DirectorProposal {
	var p []DirectorProposal
	if v.State == "ACTIVE" && v.Resources != nil && v.Resources.Remaining == 0 {
		p = append(p, custodyProposal("CURRENT_MISSION"))
	}
	// No current proposal assumes a particular needed provision count. Only
	// the draft checker knows the incremental forecast.
	return p
}
