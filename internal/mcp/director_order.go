package mcp

import (
	"sort"
	"time"

	"agent-harness/internal/store"
)

func addDirectorLimit(v *DirectorBriefing, message string) {
	for _, s := range v.Limitations {
		if s == message {
			return
		}
	}
	v.Limitations = append(v.Limitations, message)
}

func directorDeadline(i DirectorItem, now time.Time) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339Nano, i.Deadline)
	return t, err == nil && !now.IsZero() && t.After(now)
}

func directorRank(i DirectorItem, action bool, now time.Time) int {
	if _, ok := directorDeadline(i, now); action && ok {
		return 1
	}
	switch i.Kind {
	case "UNCERTAIN_DELIVERY", "ALLOCATION_UNRESOLVED", "MISSING_HANDOFF", "CHOICE_UNCONFIRMED":
		return 2
	}
	if (action || i.Kind == "MISSION_HOLD") && i.Scope == "MISSION" {
		return 3
	}
	if action || i.Kind == "WORKSTREAM_HOLD" {
		return 4
	}
	if i.Kind == "RESOURCE_SHORTFALL" {
		return 5
	}
	switch i.Kind {
	case "TASK_DEPENDENCY", "BLOCKING_FINDING", "MISSION_CLOSEOUT", "FRESH_WORK_BLOCKED":
		return 6
	}
	return 7
}

func directorScopeRank(scope string) int {
	switch scope {
	case "MISSION":
		return 0
	case "WORKSTREAM":
		return 1
	default:
		return 2
	}
}

func directorLess(a, b DirectorItem, actionA, actionB bool, now time.Time) bool {
	ar, br := directorRank(a, actionA, now), directorRank(b, actionB, now)
	if ar != br {
		return ar < br
	}
	ad, aok := directorDeadline(a, now)
	bd, bok := directorDeadline(b, now)
	if aok != bok {
		return aok
	}
	if aok && !ad.Equal(bd) {
		return ad.Before(bd)
	}
	if as, bs := directorScopeRank(a.Scope), directorScopeRank(b.Scope); as != bs {
		return as < bs
	}
	if a.Kind != b.Kind {
		return a.Kind < b.Kind
	}
	if a.Reference != b.Reference {
		return a.Reference < b.Reference
	}
	if a.Version != b.Version {
		return a.Version < b.Version
	}
	return store.Marshal(a) < store.Marshal(b)
}

// Suppress conflicting or expired choices. A stale deadline is not disposition.
func normalizeDirectorDecisions(v *DirectorBriefing) {
	now, _ := time.Parse(time.RFC3339Nano, v.ObservedAt)
	type key struct{ kind, ref string }
	groups := map[key]map[string]DirectorItem{}
	for _, i := range v.Decisions {
		k := key{i.Kind, i.Reference}
		if groups[k] == nil {
			groups[k] = map[string]DirectorItem{}
		}
		groups[k][store.Marshal(i)] = i
	}
	out := make([]DirectorItem, 0, len(groups))
	for k, records := range groups {
		if len(records) != 1 {
			v.DecisionCoverage = "PARTIAL"
			addDirectorLimit(v, "Competing decision records require a refreshed scoped read.")
			scope := ""
			for _, item := range records {
				if scope == "" {
					scope = item.Scope
				} else if scope != item.Scope {
					scope = "UNKNOWN"
					break
				}
			}
			v.Blockers = append(v.Blockers, DirectorItem{Kind: "CHOICE_UNCONFIRMED", Reference: k.ref, Scope: scope, Owner: "COORDINATOR", Condition: "Refresh the scoped choice before acting."})
			continue
		}
		for _, i := range records {
			if _, ok := directorDeadline(i, now); i.Deadline != "" && !ok {
				v.DecisionCoverage = "PARTIAL"
				addDirectorLimit(v, "An expired or unverified deadline requires inspection; disposition remains unknown.")
				v.Blockers = append(v.Blockers, DirectorItem{Kind: "CHOICE_UNCONFIRMED", Reference: i.Reference, Scope: i.Scope, Owner: "COORDINATOR", Condition: "Inspect current request and disposition before acting."})
				continue
			}
			out = append(out, i)
		}
	}
	sort.Slice(out, func(i, j int) bool { return directorLess(out[i], out[j], true, true, now) })
	v.Decisions = out
}

func rankDirector(v *DirectorBriefing) {
	normalizeDirectorDecisions(v)
	now, _ := time.Parse(time.RFC3339Nano, v.ObservedAt)
	sort.Slice(v.Blockers, func(i, j int) bool { return directorLess(v.Blockers[i], v.Blockers[j], false, false, now) })
	unique := v.Blockers[:0]
	for _, i := range v.Blockers {
		if len(unique) == 0 || store.Marshal(unique[len(unique)-1]) != store.Marshal(i) {
			unique = append(unique, i)
		}
	}
	v.Blockers = unique
	type ranked struct {
		item   DirectorItem
		action bool
	}
	items := make([]ranked, 0, len(v.Blockers)+len(v.Decisions))
	for _, i := range v.Blockers {
		items = append(items, ranked{i, false})
	}
	for _, i := range v.Decisions {
		items = append(items, ranked{i, true})
	}
	sort.Slice(items, func(i, j int) bool {
		return directorLess(items[i].item, items[j].item, items[i].action, items[j].action, now)
	})
	v.Attention = nil
	v.Lead = nil
	for _, i := range items {
		v.Attention = append(v.Attention, i.item)
	}
	sort.Strings(v.Limitations)
	if len(v.Attention) > 0 {
		v.Lead = &v.Attention[0]
	}
}
