package mcp

import (
	"fmt"
	"sort"
	"strings"
)

type DirectorStreamOutlook struct {
	Workstream     string `json:"workstream_id"`
	Name           string `json:"name,omitempty"`
	ObservedActive int    `json:"observed_active"`
	HumanWaits     int    `json:"human_waits"`
	Eligible       int    `json:"observed_eligible"`
	Held           bool   `json:"held"`
	Partial        bool   `json:"partial"`
}

type DirectorOutlook struct {
	EligiblePartial   bool                    `json:"eligible_partial"`
	ObservedActive    *int                    `json:"observed_active"`
	Eligible          *int                    `json:"observed_eligible"`
	NewStarts         string                  `json:"new_starts"`
	Coverage          string                  `json:"coverage"`
	Streams           []DirectorStreamOutlook `json:"workstreams"`
	Stops             []string                `json:"stop_conditions"`
	SchedulerEvidence string                  `json:"scheduler_evidence"`
}

func directorResourceBlockers(v *DirectorBriefing) {
	if v.State != "ACTIVE" {
		return
	}
	if v.Provisions != nil && v.Provisions.Remaining == 0 {
		v.Blockers = append(v.Blockers, DirectorItem{Kind: "RESOURCE_SHORTFALL", Reference: "provisions", Scope: "MISSION", Owner: "COORDINATOR", Condition: "No additional provisions remain under the current allowance."})
	}
	if v.FreeSlots != nil && *v.FreeSlots == 0 {
		v.Blockers = append(v.Blockers, DirectorItem{Kind: "RESOURCE_SHORTFALL", Reference: "execution_slots", Scope: "MISSION", Owner: "COORDINATOR", Condition: "New concurrent starts must wait for a slot."})
	}
}

func projectDirectorOutlook(v *DirectorBriefing) {
	o := DirectorOutlook{ObservedActive: v.Active, EligiblePartial: v.EligiblePartial, NewStarts: "UNCONFIRMED", Coverage: "observed inventory", SchedulerEvidence: "Registered wake metadata alone cannot establish a current start."}
	partial := v.ActivityPartial || v.WorkstreamsPartial || v.Active == nil || v.EligiblePartial || v.DecisionCoverage != "OBSERVED_NATIVE_WAITS_AND_PENDING_REVIEWS"
	for _, d := range v.Decisions {
		if d.Workstream == "" {
			partial = true
		}
	}
	for _, a := range v.Activity {
		if a.Workstream == "" {
			partial = true
		}
	}
	for _, e := range v.Eligible {
		if e.Workstream == "" {
			partial = true
		}
	}
	if partial {
		o.Coverage = "partial or unknown inventory"
	}
	if len(v.Eligible) > 0 || v.NextWork == "NONE" && !v.EligiblePartial {
		n := len(v.Eligible)
		o.Eligible = &n
	}
	streams := map[string]*DirectorStreamOutlook{}
	stream := func(id string) *DirectorStreamOutlook {
		if streams[id] == nil {
			streams[id] = &DirectorStreamOutlook{Workstream: id, Partial: partial}
		}
		return streams[id]
	}
	for _, w := range v.Workstreams {
		s := stream(w.ID)
		s.Name = w.Name
		s.Held = w.Held
	}
	for _, a := range v.Activity {
		if a.Execution == "OBSERVED_ACTIVE" {
			stream(a.Workstream).ObservedActive++
		}
	}
	for _, d := range v.Decisions {
		stream(d.Workstream).HumanWaits++
	}
	for _, e := range v.Eligible {
		stream(e.Workstream).Eligible++
	}
	for _, s := range streams {
		o.Streams = append(o.Streams, *s)
	}
	sort.Slice(o.Streams, func(i, j int) bool { return o.Streams[i].Workstream < o.Streams[j].Workstream })
	var text []string
	for _, s := range o.Streams {
		if s.Name != "" && s.ObservedActive > 0 {
			text = append(text, s.Name+" was active and may continue.")
		}
	}
	if len(text) == 0 {
		if v.Active == nil {
			text = append(text, "Current activity is unknown.")
		}
		if v.Active != nil && *v.Active > 0 {
			prefix := ""
			if v.ActivityPartial {
				prefix = "at least "
			}
			subject := fmt.Sprintf("Observed %s%d active %s", prefix, *v.Active, plural(*v.Active, "turn", "turns"))
			if role := directorSingleActiveRole(*v); role != "" {
				subject = "Observed one active " + role
			}
			text = append(text, subject+"; work may continue.")
		}
	}
	for _, d := range v.Decisions {
		if d.Kind == "NATIVE_INTERACTION" {
			o.Stops = append(o.Stops, "Affected assignment needs native human interaction.")
		} else {
			o.Stops = append(o.Stops, "Affected work awaits protected review.")
		}
	}
	for _, b := range v.Blockers {
		if b.Kind == "TASK_DEPENDENCY" || b.Kind == "WORKSTREAM_HOLD" || b.Kind == "MISSION_HOLD" {
			o.Stops = append(o.Stops, directorText(b.Condition))
		}
	}
	switch {
	case v.State == "COMPLETED":
		o.NewStarts = "MISSION_COMPLETE"
		text = []string{"No further mission delivery expected. Cleanup eligibility unknown."}
	case v.Health.ApprovalReadState == "RESTORE_PENDING":
		o.NewStarts = "RESTORE_FENCED"
		text = append(text, "Restore reconciliation must release the recorded dispatch fence before any new start.")
	case v.State == "PAUSED" || v.NextWork == "MISSION_PAUSED" || v.NextWork == "DISPATCH_DISABLED" || v.Health.DispatchMode == "PAUSED":
		o.NewStarts = "DISPATCH_HELD"
		text = append(text, "New dispatch is held. Existing turns are not necessarily stopped.")
	case v.NextWork == "PROVISION_RECONCILIATION_REQUIRED":
		o.NewStarts = "RECONCILIATION_REQUIRED"
		text = append(text, "Original provisions require reconciliation before new starts.")
	case v.Provisions != nil && v.Provisions.Remaining == 0:
		o.NewStarts = "BLOCKED_PROVISIONS"
		text = append(text, "No new provisions under the current allowance.")
	case v.FreeSlots != nil && *v.FreeSlots == 0:
		o.NewStarts = "BLOCKED_SLOTS"
		text = append(text, "New concurrent starts must wait for a slot.")
	case v.NextWork == "NONE" && len(v.Eligible) == 0 && !v.EligiblePartial:
		o.NewStarts = "NO_OBSERVED_ELIGIBLE_WORK"
		text = append(text, "No observed eligible fresh work to use another slot.")
	default:
		if o.Eligible != nil && *o.Eligible > 0 {
			prefix := ""
			if o.EligiblePartial {
				prefix = "At least "
			}
			text = append(text, fmt.Sprintf("%s%d eligible fresh task choices observed.", prefix, *o.Eligible))
		}
		text = append(text, "New starts are unconfirmed.")
	}
	if v.State != "COMPLETED" && len(v.Decisions) > 0 {
		text = append(text, "Human interaction holds affected work.")
	}
	if v.ActivityPartial {
		text = append(text, "Activity coverage is incomplete.")
	}
	if v.Health.HookEvent == "Stop" {
		o.Stops = append(o.Stops, "Stop is a turn observation; it does not prove mission completion.")
	}
	v.Outlook = o
	v.UnattendedOutlook = strings.Join(text, " ")
}
