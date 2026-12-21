package mcp

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"agent-harness/internal/store"
)

// Membership is supplied only by a validated binding, never by tool arguments.
// The installed adapter has exactly one member. The opt-in disposable
// adapter reads explicit persisted membership in the same store.
type projectMembership struct {
	GrantVersion   int
	MissionVersion int
}
type projectScope struct {
	Project            string
	Revision           int
	MembershipRevision int
	PrimaryMission     string
	Epoch              int
	Members            map[string]projectMembership
	Complete           bool
}

type ProjectMissionView struct {
	TaskStates       map[string]int       `json:"task_states,omitempty"`
	ID               string               `json:"mission_id"`
	Authority        string               `json:"authority,omitempty"`
	Version          int                  `json:"mission_version"`
	Objective        string               `json:"objective"`
	State            string               `json:"state"`
	ObservedAt       string               `json:"observed_at,omitempty"`
	Accepted         *int                 `json:"accepted_with_evidence"`
	AcceptedPartial  bool                 `json:"accepted_partial"`
	Evidence         []DirectorEvidence   `json:"accepted_evidence,omitempty"`
	Active           *int                 `json:"observed_active"`
	ActiveRole       string               `json:"single_observed_active_role,omitempty"`
	ActivityPartial  bool                 `json:"activity_partial"`
	DecisionCoverage string               `json:"decision_coverage"`
	Outlook          string               `json:"unattended_outlook"`
	NewStarts        string               `json:"new_starts"`
	Recovery         []DirectorRecovery   `json:"recovery,omitempty"`
	Workstreams      []DirectorWorkstream `json:"workstreams,omitempty"`
}

type ProjectAttention struct {
	Mission      string       `json:"mission_id"`
	MissionLabel string       `json:"mission_label"`
	Item         DirectorItem `json:"item"`
	Explanation  string       `json:"explanation"`
}
type ProjectAdvice struct {
	Mission  string           `json:"mission_id"`
	Proposal DirectorProposal `json:"proposal"`
}
type ProjectBriefing struct {
	NativeInspection   []ProjectNativeInspection `json:"native_inspection,omitempty"`
	SchemaVersion      int                       `json:"schema_version"`
	Project            string                    `json:"project_id"`
	ScopeRevision      int                       `json:"scope_revision"`
	MembershipRevision int                       `json:"membership_revision,omitempty"`
	MutationMission    string                    `json:"mutation_grant_mission_id,omitempty"`
	Epoch              int                       `json:"dispatch_epoch"`
	Coverage           string                    `json:"coverage"`
	Partial            bool                      `json:"partial"`
	Missions           []ProjectMissionView      `json:"missions"`
	DirectorDecisions  []ProjectAttention        `json:"director_decisions"`
	NativeActions      []ProjectAttention        `json:"native_actions"`
	Advisory           []ProjectAdvice           `json:"advisory"`
	Attention          []ProjectAttention        `json:"attention"`
	Brief              string                    `json:"brief"`
	Report             string                    `json:"report_markdown"`
}

func composeProjectBriefing(scope projectScope, observations []DirectorBriefing, now time.Time) ProjectBriefing {
	p := ProjectBriefing{SchemaVersion: 1, Project: scope.Project, ScopeRevision: scope.Revision, MembershipRevision: scope.MembershipRevision, MutationMission: scope.PrimaryMission, Epoch: scope.Epoch, Coverage: "CURRENT_GRANT_ONLY", Partial: !scope.Complete, Missions: []ProjectMissionView{}}
	if scope.Complete {
		p.Coverage = "AUTHORIZED_MEMBERSHIP"
	}
	// Reject ambiguous observations instead of choosing a new-looking version.
	groups := map[string]map[string]DirectorBriefing{}
	conflicts := map[string]bool{}
	for _, v := range observations {
		member, ok := scope.Members[v.MissionID]
		if !ok || v.ProjectID != scope.Project {
			continue
		}
		if v.GrantVersion != member.GrantVersion || v.MissionVersion != member.MissionVersion {
			p.Partial = true
			conflicts[v.MissionID] = true
			continue
		}
		if groups[v.MissionID] == nil {
			groups[v.MissionID] = map[string]DirectorBriefing{}
		}
		groups[v.MissionID][store.Marshal(v)] = v
	}
	ids := make([]string, 0, len(scope.Members))
	for id := range scope.Members {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	if len(ids) > 8 {
		ids = ids[:8]
		p.Partial = true
	}
	type ranked struct {
		entry  ProjectAttention
		action bool
	}
	var items []ranked
	for _, id := range ids {
		records := groups[id]
		if len(records) != 1 || conflicts[id] {
			p.Partial = true
			continue
		}
		var v DirectorBriefing
		for _, record := range records {
			v = record
		}
		// Normalize within each mission, then merge only full scoped records.
		v.Decisions = append([]DirectorItem(nil), v.Decisions...)
		v.Blockers = append([]DirectorItem(nil), v.Blockers...)
		v.Limitations = append([]string(nil), v.Limitations...)
		current := v.Decisions[:0]
		for _, d := range v.Decisions {
			if _, ok := directorDeadline(d, now); d.Deadline != "" && !ok {
				v.DecisionCoverage = "PARTIAL"
				v.Blockers = append(v.Blockers, DirectorItem{Kind: "CHOICE_UNCONFIRMED", Reference: d.Reference, Scope: d.Scope, Condition: "Inspect current disposition; expiry does not establish a decision."})
			} else {
				current = append(current, d)
			}
		}
		v.Decisions = current
		rankDirector(&v)
		authority := ""
		var evidence []DirectorEvidence
		if scope.PrimaryMission != "" {
			evidence = v.Evidence
			authority = "READ_ONLY"
			if scope.PrimaryMission == id {
				authority = "CURRENT_MISSION_GRANT"
			}
		}
		p.Missions = append(p.Missions, ProjectMissionView{ID: id, Authority: authority, Version: v.MissionVersion, TaskStates: v.TaskStates, Objective: directorText(v.Objective), State: v.State, ObservedAt: v.ObservedAt, Accepted: v.Accepted, AcceptedPartial: v.AcceptedPartial, Evidence: evidence, Active: v.Active, ActiveRole: directorSingleActiveRole(v), ActivityPartial: v.ActivityPartial, DecisionCoverage: v.DecisionCoverage, Outlook: directorText(v.UnattendedOutlook), NewStarts: v.Outlook.NewStarts, Recovery: v.Recovery, Workstreams: v.Workstreams})
		if v.ActivityPartial || v.AcceptedPartial || v.WorkstreamsPartial || v.EligiblePartial || v.Active == nil || v.DecisionCoverage != "OBSERVED_NATIVE_WAITS_AND_PENDING_REVIEWS" {
			p.Partial = true
		}
		for _, i := range v.Decisions {
			items = append(items, ranked{ProjectAttention{Mission: id, Item: i, Explanation: directorItemExplanation(v, i)}, true})
		}
		for _, i := range v.Blockers {
			items = append(items, ranked{ProjectAttention{Mission: id, Item: i, Explanation: directorItemExplanation(v, i)}, false})
		}
		for _, a := range v.Proposals {
			p.Advisory = append(p.Advisory, ProjectAdvice{id, a})
		}
	}
	sort.Slice(items, func(i, j int) bool {
		a, b := items[i], items[j]
		ar, br := directorRank(a.entry.Item, a.action, now), directorRank(b.entry.Item, b.action, now)
		if ar != br {
			return ar < br
		}
		ad, aok := directorDeadline(a.entry.Item, now)
		bd, bok := directorDeadline(b.entry.Item, now)
		if aok != bok {
			return aok
		}
		if aok && !ad.Equal(bd) {
			return ad.Before(bd)
		}
		as, bs := directorScopeRank(a.entry.Item.Scope), directorScopeRank(b.entry.Item.Scope)
		if as != bs {
			return as < bs
		}
		if a.entry.Mission != b.entry.Mission {
			return a.entry.Mission < b.entry.Mission
		}
		return directorLess(a.entry.Item, b.entry.Item, a.action, b.action, now)
	})
	for _, entry := range items {
		entry.entry.MissionLabel = projectMissionName(p, entry.entry.Mission)
		p.Attention = append(p.Attention, entry.entry)
		if entry.action {
			if entry.entry.Item.Kind == "NATIVE_INTERACTION" {
				p.NativeActions = append(p.NativeActions, entry.entry)
			} else {
				p.DirectorDecisions = append(p.DirectorDecisions, entry.entry)
			}
		}
	}
	p.NativeInspection = projectNativeInspections(p)
	for _, route := range p.NativeInspection {
		if route.State == "UNCONFIRMED_WAIT" {
			p.Partial = true
		}
	}
	p.Brief = projectBriefText(p)
	var report strings.Builder
	report.WriteString("# Project briefing\n\n")
	for _, line := range strings.Split(p.Brief, "\n") {
		report.WriteString("    " + directorText(line) + "\n")
	}
	for _, m := range p.Missions {
		fmt.Fprintf(&report, "\n    %s | %s | %s\n", directorText(m.ID), directorText(m.Objective), directorText(m.Outlook))
	}
	for _, item := range p.Attention {
		fmt.Fprintf(&report, "    %s | %s | %s\n", directorText(item.MissionLabel), directorText(item.Explanation), directorText(item.Item.Surface))
	}
	for _, route := range p.NativeInspection {
		fmt.Fprintf(&report, "    %s | %s | %s\n", directorText(route.Mission), directorText(route.Surface), directorText(route.Next))
	}
	p.Report = report.String()
	return p
}

func projectMissionName(p ProjectBriefing, id string) string {
	for _, m := range p.Missions {
		if m.ID == id {
			name := directorClip(m.Objective, 44)
			if name == "" {
				return "Scoped mission"
			}
			for _, other := range p.Missions {
				if other.ID != id && directorClip(other.Objective, 44) == name {
					return "Mission in scoped details"
				}
			}
			return name
		}
	}
	return "Scoped mission"
}
func projectBriefText(p ProjectBriefing) string {
	top := "No human action confirmed in visible records."
	if p.Partial {
		top = "Coverage is incomplete; inspect current scoped records."
	}
	if len(p.Attention) == 0 && len(p.NativeInspection) > 0 {
		top = "A native wait needs scoped confirmation; inspect the original binding."
	}
	if len(p.Attention) > 0 {
		a := p.Attention[0]
		top = projectMissionName(p, a.Mission) + ": " + a.Explanation
	}
	lines := []string{top}
	for i, m := range p.Missions {
		if i == 2 {
			break
		}
		accepted := "accepted count unknown"
		if m.Accepted != nil {
			prefix := ""
			if m.AcceptedPartial {
				prefix = "at least "
			}
			accepted = fmt.Sprintf("%s%d accepted with evidence", prefix, *m.Accepted)
		}
		active := "activity unknown"
		if m.Active != nil {
			prefix := ""
			if m.ActivityPartial {
				prefix = "at least "
			}
			active = fmt.Sprintf("%s%d active %s", prefix, *m.Active, plural(*m.Active, "turn", "turns"))
			if m.ActiveRole != "" {
				active = "one " + m.ActiveRole + " active"
			}
		}
		label := projectMissionName(p, m.ID)
		if m.Authority == "READ_ONLY" {
			label += " (read only)"
		}
		lines = append(lines, label+" · "+accepted+"; "+active+".")
	}
	if p.Coverage == "CURRENT_GRANT_ONLY" {
		lines = append(lines, "Project coverage limited to the current grant.")
	} else if p.Partial {
		lines = append(lines, "Visible missions; some evidence is incomplete.")
	} else {
		lines = append(lines, "Current authorized mission membership.")
	}
	lines = append(lines, "New unattended starts are unconfirmed. Inspect scoped gates.")
	out := strings.Join(lines, "\n")
	if utf8.RuneCountInString(out) > 640 {
		// Drop secondary mission summaries first, never truncate the lead action.
		if len(lines) > 3 {
			lines = append(lines[:2], lines[len(lines)-2:]...)
		}
		out = strings.Join(lines, "\n")
	}
	return out
}

func (s *Server) readProjectBriefing(grant store.CoordinatorGrant) (ProjectBriefing, error) {
	var membersBefore store.ProjectReadSnapshot
	if s.ProjectReadMembershipEnabled {
		var err error
		membersBefore, err = s.Store.CoordinatorProjectReadSnapshot(grant)
		if err != nil {
			return ProjectBriefing{}, errors.New("project membership unavailable")
		}
	}
	before, err := s.Store.CoordinatorMissionAvailability(grant)
	if err != nil {
		return ProjectBriefing{}, errors.New("project coordinator context unavailable")
	}
	epoch, err := s.Store.CoordinatorApprovalReadState(grant)
	if err != nil {
		return ProjectBriefing{}, errors.New("project coordinator context unavailable")
	}
	v, err := s.readDirectorBriefingWithMetadata(grant, false)
	if err != nil {
		return ProjectBriefing{}, err
	}
	after, err := s.Store.CoordinatorMissionAvailability(grant)
	if err != nil {
		return ProjectBriefing{}, errors.New("project coordinator context unavailable")
	}
	end, err := s.Store.CoordinatorApprovalReadState(grant)
	if err != nil {
		return ProjectBriefing{}, errors.New("project coordinator context unavailable")
	}
	scope := projectScope{Project: grant.ProjectID, Revision: grant.Version, Epoch: end.Generation, Members: map[string]projectMembership{grant.MissionID: {GrantVersion: grant.Version, MissionVersion: after.Version}}}
	observations := []DirectorBriefing{v}
	if s.ProjectReadMembershipEnabled {
		membersAfter, err := s.Store.CoordinatorProjectReadSnapshot(grant)
		if err != nil || store.Marshal(membersBefore.Membership) != store.Marshal(membersAfter.Membership) {
			return ProjectBriefing{}, errors.New("project membership changed during observation")
		}
		if s.ConfirmProjectReadMembership != nil {
			if err := s.ConfirmProjectReadMembership(); err != nil {
				return ProjectBriefing{}, err
			}
		}
		scope.MembershipRevision = membersAfter.Membership.Revision
		if scope.MembershipRevision > 0 {
			scope.PrimaryMission = grant.MissionID
		}
		scope.Complete = len(membersAfter.Missions) > 0
		for _, member := range membersAfter.Missions {
			scope.Members[member.MissionID] = projectMembership{GrantVersion: grant.Version, MissionVersion: member.Availability.Version}
			observations = append(observations, projectReadPeer(grant, member, time.Now()))
		}
	}
	if before != after || epoch != end || v.State == "PARTIAL" {
		return composeProjectBriefing(scope, nil, time.Now()), nil
	}
	return composeProjectBriefing(scope, observations, time.Now()), nil
}

func projectReadPeer(grant store.CoordinatorGrant, member store.ProjectReadMission, now time.Time) DirectorBriefing {
	v := projectDirectorScope(grant.ProjectID, member.MissionID, grant.Version, 0, member.Availability, &member.Progress, nil, nil, nil, now)
	addDirectorDecisions(&v, nil, member.Reviews, !member.ReviewsTruncated)
	v.DecisionCoverage = "DURABLE_READ_ONLY"
	if member.ReviewsTruncated {
		v.DecisionCoverage = "PARTIAL"
	}
	for i := range v.Decisions {
		v.Decisions[i].Surface = "Existing mission-specific protected operator review procedure"
		v.Decisions[i].Recommendation = "Ask the grant owner to route the exact review through the protected procedure."
		v.Decisions[i].Options = []string{"Request scoped review inspection", "Defer"}
	}
	v.WorkstreamsPartial = member.Workstreams.Truncated
	for _, w := range member.Workstreams.Items {
		v.Workstreams = append(v.Workstreams, DirectorWorkstream{ID: w.ID, Name: directorText(w.Name), Held: w.Held, HoldVersion: w.HoldVersion, TaskCounts: w.TaskCounts})
		if w.Held {
			v.Blockers = append(v.Blockers, DirectorItem{Kind: "WORKSTREAM_HOLD", Scope: "WORKSTREAM", Reference: w.ID, Workstream: w.ID, Label: directorText(w.Name), Version: w.HoldVersion})
		}
	}
	for i := range v.Blockers {
		if v.Blockers[i].Kind == "CHOICE_UNCONFIRMED" {
			v.DecisionCoverage = "PARTIAL"
		}
		v.Blockers[i].Owner = "GRANT_OWNER"
		v.Blockers[i].Surface = "Existing mission-specific authority required"
	}
	v.finish()
	return v
}
