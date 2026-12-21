package mcp

import "strings"

type ProjectNativeInspection struct {
	Mission         string `json:"mission_id"`
	Task            string `json:"task_id,omitempty"`
	Reservation     string `json:"reservation_id,omitempty"`
	State           string `json:"state"`
	Surface         string `json:"surface"`
	Next            string `json:"next_check"`
	ResponseEnabled bool   `json:"response_enabled"`
}

// Current production routing uses only scoped status/readback. It never
// identifies a live native request parameter or offers a response token.
func projectNativeInspections(p ProjectBriefing) []ProjectNativeInspection {
	var routes []ProjectNativeInspection
	for _, d := range p.NativeActions {
		routes = append(routes, ProjectNativeInspection{Mission: d.Mission, Task: d.Item.Task, Reservation: d.Item.Reference, State: "OFFICIAL_CLIENT_INSPECTION_REQUIRED",
			Surface: "Official native Codex client", Next: "Inspect the exact original native request. Refresh current project context after human interaction; confirm disposition and handoff separately."})
	}
	for _, m := range p.Missions {
		for _, r := range m.Recovery {
			if r.NativeState != "WAITING_ON_APPROVAL" && r.NativeState != "WAITING_ON_USER_INPUT" {
				continue
			}
			found := false
			for _, route := range routes {
				if route.Mission == m.ID && route.Reservation == r.Reservation && route.Task == r.Task {
					found = true
					break
				}
			}
			if !found {
				routes = append(routes, ProjectNativeInspection{Mission: m.ID, Task: r.Task, Reservation: r.Reservation, State: "UNCONFIRMED_WAIT",
					Surface: "Existing scoped approval inbox and official native client", Next: "Wait hint alone cannot identify an actionable request. Inspect exact original binding; no response or disposition inferred."})
			}
		}
	}
	return routes
}

type nativeReturnIdentity struct {
	GrantVersion                                              int
	MembershipRevision                                        int
	Epoch                                                     int
	Project, Mission, Task, Assignment, Outbox, Turn, Request string
	Generation                                                int
}
type nativeFixtureReturn struct {
	Identity                 nativeReturnIdentity
	ExactDispositionObserved bool
	Disposition              string
}
type nativeReturnView struct {
	Disposition     string
	Handoff         string
	Acceptance      string
	Next            string
	ResponseEnabled bool
}

// Synthetic authoritative-return comparison for the disposable qualification.
// There is no current production producer for an exact human disposition.
func observeNativeFixtureReturn(p ProjectBriefing, original nativeReturnIdentity, observed *nativeFixtureReturn, historicalDisposed bool) nativeReturnView {
	v := nativeReturnView{Disposition: "UNCONFIRMED", Handoff: "UNCONFIRMED", Acceptance: "UNCONFIRMED", Next: "Refresh the original scoped observation; a human statement alone is not disposition."}
	if historicalDisposed {
		v.Next = "Historical runtime unavailable. A fresh attended trial requires separate authorization."
		return v
	}
	if original.GrantVersion != p.ScopeRevision || original.MembershipRevision != p.MembershipRevision || original.Epoch != p.Epoch || original.Project != p.Project || !visibleProjectMission(p, original.Mission) || original.Task == "" || original.Assignment == "" || original.Generation < 1 || original.Outbox == "" || original.Turn == "" || original.Request == "" {
		return v
	}
	matched := false
	for _, m := range p.Missions {
		if m.ID == original.Mission {
			for _, r := range m.Recovery {
				if r.Task == original.Task && r.Assignment == original.Assignment && r.Generation == original.Generation && r.Outbox == original.Outbox && r.OriginalTurn == original.Turn {
					matched = true
				}
			}
		}
	}
	if !matched {
		return v
	}
	if observed == nil || !observed.ExactDispositionObserved || observed.Identity != original || strings.TrimSpace(observed.Disposition) == "" {
		return v
	}
	v.Disposition = "FIXTURE_CONFIRMED"
	v.Next = "Matching synthetic disposition observed. Inspect original terminal turn and handoff; independent protected acceptance remains separate."
	return v
}
