package mcp

import "strings"

// Conversation-local preference. It conveys no delegation and may be
// reconstructed only from current visible membership.
type ProjectFocus struct {
	Project            string `json:"project_id"`
	Mission            string `json:"mission_id,omitempty"`
	Topic              string `json:"topic_mission_id,omitempty"`
	ScopeRevision      int    `json:"scope_revision"`
	MembershipRevision int    `json:"membership_revision,omitempty"`
	Epoch              int    `json:"dispatch_epoch"`
	TopicRevision      int    `json:"topic_revision"`
}
type ProjectResolution struct {
	Status     string               `json:"status"`
	Target     string               `json:"target,omitempty"`
	Candidates []ProjectMissionView `json:"candidates,omitempty"`
	Focus      ProjectFocus         `json:"focus"`
}

func visibleProjectMission(p ProjectBriefing, id string) bool {
	for _, m := range p.Missions {
		if m.ID == id {
			return true
		}
	}
	return false
}
func revalidateProjectFocus(p ProjectBriefing, f ProjectFocus) ProjectFocus {
	if f.Project != p.Project {
		return ProjectFocus{Project: p.Project, ScopeRevision: p.ScopeRevision, MembershipRevision: p.MembershipRevision, Epoch: p.Epoch}
	}
	changed := f.ScopeRevision != p.ScopeRevision || f.MembershipRevision != p.MembershipRevision || f.Epoch != p.Epoch
	if !visibleProjectMission(p, f.Mission) {
		changed = changed || f.Mission != ""
		f.Mission = ""
	}
	if !visibleProjectMission(p, f.Topic) {
		changed = changed || f.Topic != ""
		f.Topic = ""
	}
	if changed {
		f.TopicRevision++
	}
	f.ScopeRevision = p.ScopeRevision
	f.MembershipRevision = p.MembershipRevision
	f.Epoch = p.Epoch
	return f
}

// Reference is a preference, not a credential. Only visible mission labels are
// matched. Explicit ambiguity never falls back to the most recent target.
func resolveProjectFocus(p ProjectBriefing, f ProjectFocus, reference string, changeFocus bool) ProjectResolution {
	f = revalidateProjectFocus(p, f)
	r := ProjectResolution{Status: "UNAVAILABLE", Focus: f}
	var matches []ProjectMissionView
	ref := strings.ToLower(strings.TrimSpace(reference))
	if ref == "" {
		target := f.Topic
		if target == "" {
			target = f.Mission
		}
		for _, m := range p.Missions {
			if m.ID == target || target == "" {
				matches = append(matches, m)
			}
		}
	} else {
		for _, m := range p.Missions {
			if strings.Contains(strings.ToLower(m.Objective), ref) {
				matches = append(matches, m)
			}
		}
	}
	if len(matches) != 1 {
		// Explicit unresolved references must invalidate assent to the old topic.
		if ref != "" {
			r.Focus.Topic = ""
			r.Focus.TopicRevision++
		}
		if len(matches) > 1 {
			r.Status = "AMBIGUOUS"
			r.Candidates = matches
		}
		return r
	}
	m := matches[0]
	r.Status = "RESOLVED"
	r.Target = m.ID
	if f.Topic != m.ID || changeFocus && f.Mission != m.ID {
		f.TopicRevision++
	}
	f.Topic = m.ID
	if changeFocus {
		f.Mission = m.ID
	}
	r.Focus = f
	return r
}
