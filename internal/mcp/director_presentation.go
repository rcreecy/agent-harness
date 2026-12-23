package mcp

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

func plural(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}

func directorSingleActiveRole(v DirectorBriefing) string {
	if v.ActivityPartial || v.Active == nil || *v.Active != 1 {
		return ""
	}
	role := ""
	for _, a := range v.Activity {
		if a.Execution != "OBSERVED_ACTIVE" {
			continue
		}
		if role != "" {
			return ""
		}
		switch a.Role {
		case "implementation":
			role = "writer"
		case "reviewer":
			role = "reviewer"
		default:
			return ""
		}
	}
	return role
}

func directorItemLabel(v DirectorBriefing, i DirectorItem) string {
	if i.Label != "" {
		return directorClip(directorText(i.Label), 48)
	}
	for _, w := range v.Workstreams {
		if i.Workstream != "" && i.Workstream == w.ID && w.Name != "" {
			return directorClip(directorText(w.Name), 48)
		}
	}
	for _, a := range v.Activity {
		if i.Reference == a.Reservation && a.Role == "reviewer" {
			return "The reviewer"
		}
		if i.Reference == a.Reservation && a.Role == "implementation" {
			return "The writer"
		}
	}
	if i.Kind == "NATIVE_INTERACTION" || i.Kind == "PROTECTED_REVIEW" {
		return "Affected review or assignment"
	}
	return "Affected work"
}

func directorItemExplanation(v DirectorBriefing, i DirectorItem) string {
	label := directorItemLabel(v, i)
	condition := directorClip(directorText(i.Condition), 92)
	var message string
	switch i.Kind {
	case "NATIVE_INTERACTION":
		message = label + " needs human input in the official Codex client. Inspect the scoped request."
	case "PROTECTED_REVIEW":
		message = label + " awaits a protected review decision. Inspect exact independent evidence."
	case "UNCERTAIN_DELIVERY", "ALLOCATION_UNRESOLVED":
		message = "Original delivery or allocation is unconfirmed. Inspect its recorded identity before retrying; retain custody."
	case "CHOICE_UNCONFIRMED":
		message = "A choice is ambiguous or stale. Refresh the scoped record before acting."
	case "MISSING_HANDOFF":
		message = "Original handoff is missing. Inspect the recorded turn and retain custody."
	case "TASK_DEPENDENCY":
		if condition == "" {
			message = label + " is waiting; release condition unknown. Inspect scoped details."
		} else {
			message = label + " waits until " + strings.TrimSuffix(condition, ".") + "."
		}
	case "WORKSTREAM_HOLD":
		message = label + " has a hold on new dispatch. Other work may continue if eligible."
	case "MISSION_HOLD":
		message = "New mission dispatch is held. Inspect the authorized release condition."
	case "MISSION_CLOSEOUT":
		message = "Mission closeout is blocked. " + condition
	case "RESOURCE_SHORTFALL":
		message = condition
	case "BLOCKING_FINDING":
		message = label + " has a blocking finding. Independent verification remains required."
	case "FRESH_WORK_BLOCKED":
		message = label + " cannot start under the recorded prerequisites. " + condition
	default:
		message = "Inspect the scoped record. " + condition
	}
	now, _ := time.Parse(time.RFC3339Nano, v.ObservedAt)
	if t, ok := directorDeadline(i, now); ok {
		message += " Deadline " + t.UTC().Format("2006-01-02 15:04 UTC") + "."
	}
	return message
}

// Five lines also satisfy the ordinary eight-line budget. The action and
// uncertainty have fixed space; only the objective and secondary detail clip.
func directorBriefText(v DirectorBriefing) string {
	top := "No blocker confirmed in visible sources."
	if v.Lead != nil {
		top = "Attention: " + directorItemExplanation(v, *v.Lead)
	}
	if v.State == "PENDING_INITIALIZATION" {
		top = "Provide an objective for planning."
	}
	if v.State == "PARTIAL" {
		top = "Context changed. Refresh before interpreting mission status."
	}
	progress := "Accepted with evidence: unknown."
	if v.Accepted != nil {
		prefix := ""
		if v.AcceptedPartial {
			prefix = "at least "
		}
		progress = fmt.Sprintf("Accepted with evidence: %s%d.", prefix, *v.Accepted)
	}
	objective := directorClip(v.Objective, 120)
	if objective == "" {
		objective = "unknown"
	}
	activity := "Current activity: unknown."
	if v.Active != nil {
		prefix := ""
		if v.ActivityPartial {
			prefix = "at least "
		}
		activity = fmt.Sprintf("Observed %s%d active %s.", prefix, *v.Active, plural(*v.Active, "turn", "turns"))
		if role := directorSingleActiveRole(v); role != "" {
			activity = "One " + role + " is active."
		}
		for _, s := range v.Outlook.Streams {
			if s.ObservedActive > 0 && s.Name != "" {
				activity += " " + directorClip(s.Name, 36) + " may continue."
				break
			}
		}
	}
	next := "Inspect current eligible work and obligations."
	for _, i := range v.Attention {
		if i.Kind == "TASK_DEPENDENCY" {
			next = directorItemExplanation(v, i)
			break
		}
	}
	if len(v.Eligible) > 0 && next == "Inspect current eligible work and obligations." {
		label := directorClip(v.Eligible[0].Objective, 52)
		if label == "" {
			label = "Fresh task"
		}
		next = label + " is an observed eligible choice."
	}
	if v.State == "COMPLETED" {
		next = "Inspect retained evidence and cleanup eligibility."
	} else if v.Lead != nil && next == "Inspect current eligible work and obligations." {
		next = directorItemExplanation(v, *v.Lead)
	}
	start := "New starts are unconfirmed."
	switch v.Outlook.NewStarts {
	case "MISSION_COMPLETE":
		start = "Mission delivery complete; cleanup eligibility unknown."
	case "BLOCKED_PROVISIONS":
		start = "No additional provisions under the current allowance."
	case "BLOCKED_SLOTS":
		start = "New concurrent starts must wait for a slot."
	case "DISPATCH_HELD":
		start = "New dispatch is held; existing turns may continue."
	case "RESTORE_FENCED":
		start = "New starts wait for restore reconciliation."
	case "RECONCILIATION_REQUIRED":
		start = "New starts wait for original provision reconciliation."
	case "NO_OBSERVED_ELIGIBLE_WORK":
		start = "No observed eligible fresh work to use another slot."
	}
	if v.ActivityPartial || v.AcceptedPartial || v.WorkstreamsPartial || v.EligiblePartial || v.DecisionCoverage == "PARTIAL" {
		start += " Evidence is incomplete."
	}
	if utf8.RuneCountInString(next) > 100 {
		next = "Inspect the scoped next dependency and release condition."
	}
	lines := []string{top, "Objective:  · " + progress, activity, "Next: " + next, start}
	room := 640 - utf8.RuneCountInString(strings.Join(lines, "\n"))
	lines[1] = "Objective: " + directorClip(objective, max(1, room)) + " · " + progress
	return strings.Join(lines, "\n")
}
