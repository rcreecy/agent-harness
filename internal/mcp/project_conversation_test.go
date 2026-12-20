package mcp

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"agent-harness/internal/store"
)

func TestProjectConversationScopedBrief(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	a, _, err := db.AdmitProjectTask("lab", "Parser upgrade", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.AdmitProjectTask("lab", "FOREIGN_94", "TEST"); err != nil {
		t.Fatal(err)
	}
	g, err := db.IssueCoordinatorGrant("lab", a.MissionID, "coordinator", 0, 3)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Store: db, Project: "lab", Coordinator: &g}
	before := directorFixtureRows(t, db)
	v, err := callCoordinatorTaskFixture(t, s, "coordinator_project_briefing", map[string]any{})
	if err != nil || v["coverage"] != "CURRENT_GRANT_ONLY" || strings.Contains(store.Marshal(v), "FOREIGN_94") || !strings.Contains(v["brief"].(string), "current grant") {
		t.Fatalf("%+v %v", v, err)
	}
	if before != directorFixtureRows(t, db) {
		t.Fatal("project read mutated rows")
	}
	if _, err := callCoordinatorTaskFixture(t, &Server{Store: db, Project: "lab"}, "coordinator_project_briefing", map[string]any{}); err == nil {
		t.Fatal("worker gained read")
	}
	if _, err := db.RevokeCoordinatorGrant("lab", g.Version); err != nil {
		t.Fatal(err)
	}
	if v, err := callCoordinatorTaskFixture(t, s, "coordinator_project_briefing", map[string]any{}); err == nil || v != nil {
		t.Fatal("displaced grant exposed project")
	}
}

func TestProjectConversationMembershipAndFocus(t *testing.T) {
	one := 1
	a := DirectorBriefing{ProjectID: "lab", MissionID: "A", MissionVersion: 2, GrantVersion: 4, Objective: "Parser", ObservedAt: directorFixtureClock.Format(time.RFC3339), Active: &one, Accepted: &one, State: "ACTIVE", DecisionCoverage: "OBSERVED_NATIVE_WAITS_AND_PENDING_REVIEWS",
		Decisions: []DirectorItem{{Kind: "NATIVE_INTERACTION", Reference: "q1", Owner: "NATIVE_OPERATOR", Deadline: directorFixtureClock.Add(10 * time.Minute).Format(time.RFC3339), Condition: "inspect"}}}
	a.Decisions = append(a.Decisions, a.Decisions[0])
	b := DirectorBriefing{ProjectID: "lab", MissionID: "B", MissionVersion: 3, GrantVersion: 4, Objective: "Guide", ObservedAt: directorFixtureClock.Format(time.RFC3339), ActivityPartial: true, State: "ACTIVE",
		Decisions: []DirectorItem{{Kind: "PROTECTED_REVIEW", Reference: "q1", Owner: "DIRECTOR"}}, Blockers: []DirectorItem{{Kind: "WORKSTREAM_HOLD", Reference: "ws", Label: "Guide", Scope: "WORKSTREAM"}}}
	hidden := DirectorBriefing{ProjectID: "lab", MissionID: "H", Objective: "FOREIGN_94"}
	other := a
	other.ProjectID = "outside"
	other.Objective = "FOREIGN_94"
	scope := projectScope{Project: "lab", Revision: 4, Epoch: 1, Complete: true, Members: map[string]projectMembership{"A": {4, 2}, "B": {4, 3}}}
	p := composeProjectBriefing(scope, []DirectorBriefing{a, hidden, b, other}, directorFixtureClock)
	if len(p.Missions) != 2 || len(p.NativeActions) != 1 || len(p.DirectorDecisions) != 1 || p.Attention[0].Mission != "A" || !p.Partial || strings.Contains(store.Marshal(p), "FOREIGN_94") || !strings.Contains(p.Brief, "1 active turn") {
		t.Fatalf("%+v", p)
	}
	if utf8.RuneCountInString(p.Brief) > 640 || len(strings.Split(p.Brief, "\n")) > 5 {
		t.Fatal(p.Brief)
	}
	t.Log(p.Brief)
	reversed := composeProjectBriefing(scope, []DirectorBriefing{other, b, hidden, a}, directorFixtureClock)
	if store.Marshal(p) != store.Marshal(reversed) {
		t.Fatal("project ordering changed")
	}
	f := resolveProjectFocus(p, ProjectFocus{}, "guide", true)
	if f.Status != "RESOLVED" || f.Focus.Mission != "B" || resolveProjectFocus(p, f.Focus, "", false).Target != "B" {
		t.Fatal(f)
	}
	named := resolveProjectFocus(p, f.Focus, "parser", false)
	if named.Target != "A" || named.Focus.Mission != "B" || named.Focus.TopicRevision == f.Focus.TopicRevision {
		t.Fatal(named)
	}
	if r := resolveProjectFocus(p, ProjectFocus{}, "", false); r.Status != "AMBIGUOUS" || len(r.Candidates) != 2 {
		t.Fatal(r)
	}
	delete(scope.Members, "B")
	scope.Revision++
	replaced := composeProjectBriefing(scope, []DirectorBriefing{a, b, hidden}, directorFixtureClock)
	if len(replaced.Missions) != 1 || strings.Contains(store.Marshal(replaced), "Guide") || revalidateProjectFocus(replaced, f.Focus).Mission != "" {
		t.Fatal("revoked mission retained")
	}
}

func TestProjectConversationDisplayCorrection(t *testing.T) {
	for _, raw := range []string{`src/guide.md CI/CD "C:\Users\Example User\Private Work\notes.md"`, `CI/CD "\\server\Unicode 名称\私有 文件.md"`} {
		v := projectDirector(store.CoordinatorGrant{}, store.CoordinatorMissionAvailability{Objective: raw}, nil, nil, nil, nil, directorFixtureClock)
		for _, output := range []string{v.Objective, v.Brief, v.Report, store.Marshal(v)} {
			if !strings.Contains(output, "CI/CD") || strings.Contains(output, "Private Work") || strings.Contains(output, "notes.md") || strings.Contains(output, "私有 文件") {
				t.Fatal("quoted path escaped redaction")
			}
		}
	}
}

func TestProjectConversationResolveRoundtrip(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	m, _, err := db.AdmitProjectTask("lab", "Guide", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	g, err := db.IssueCoordinatorGrant("lab", m.MissionID, "coordinator", 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Store: db, Project: "lab", Coordinator: &g}
	v, err := callCoordinatorTaskFixture(t, s, "coordinator_project_resolve", map[string]any{"reference": "guide", "set_focus": true})
	if err != nil || v["status"] != "RESOLVED" {
		t.Fatalf("%+v %v", v, err)
	}
	f := v["focus"].(map[string]any)
	args := map[string]any{"focus_mission_id": f["mission_id"], "topic_mission_id": f["topic_mission_id"], "prior_project_id": f["project_id"], "prior_scope_revision": f["scope_revision"], "prior_epoch": f["dispatch_epoch"], "topic_revision": f["topic_revision"]}
	v, err = callCoordinatorTaskFixture(t, s, "coordinator_project_resolve", args)
	if err != nil || store.Marshal(v["focus"]) != store.Marshal(f) {
		t.Fatalf("roundtrip %+v %v", v, err)
	}
	next, err := db.IssueCoordinatorGrant("lab", m.MissionID, "coordinator", g.Version, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := callCoordinatorTaskFixture(t, s, "coordinator_project_resolve", args); err == nil {
		t.Fatal("old grant retained access")
	}
	v, err = callCoordinatorTaskFixture(t, &Server{Store: db, Project: "lab", Coordinator: &next}, "coordinator_project_resolve", args)
	if err != nil || v["focus"].(map[string]any)["topic_revision"] != f["topic_revision"].(float64)+1 {
		t.Fatalf("replacement %+v %v", v, err)
	}
}
