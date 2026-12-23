package mcp

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"agent-harness/internal/activation"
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
		Decisions: []DirectorItem{{Kind: "NATIVE_INTERACTION", Reference: "q1", Owner: "NATIVE_OPERATOR", Surface: "Official native Codex client", Deadline: directorFixtureClock.Add(10 * time.Minute).Format(time.RFC3339), Condition: "inspect"}}}
	a.Decisions = append(a.Decisions, a.Decisions[0])
	b := DirectorBriefing{ProjectID: "lab", MissionID: "B", MissionVersion: 3, GrantVersion: 4, Objective: "Guide", ObservedAt: directorFixtureClock.Format(time.RFC3339), ActivityPartial: true, State: "ACTIVE",
		Decisions: []DirectorItem{{Kind: "PROTECTED_REVIEW", Reference: "q1", Owner: "DIRECTOR", Surface: "protected operator review procedure"}}, Blockers: []DirectorItem{{Kind: "WORKSTREAM_HOLD", Reference: "ws", Label: "Guide", Scope: "WORKSTREAM"}}}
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
	if p.NativeActions[0].MissionLabel != "Parser" || p.DirectorDecisions[0].MissionLabel != "Guide" ||
		p.NativeActions[0].Item.Surface != "Official native Codex client" || p.DirectorDecisions[0].Item.Surface != "protected operator review procedure" ||
		p.NativeActions[0].Item.Reference != p.DirectorDecisions[0].Item.Reference {
		t.Fatal("X02: colliding decision identifiers lost mission labels or routes")
	}
	t.Log(p.Brief)
	t.Logf("Mixed inbox: %s | %s; %s | %s.", p.NativeActions[0].MissionLabel, p.NativeActions[0].Item.Surface, p.DirectorDecisions[0].MissionLabel, p.DirectorDecisions[0].Item.Surface)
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

func TestProjectPrivatePathSupplemental(t *testing.T) {
	raw := `Update src/guide.md under "C:\Users\Example User\Private Ω\FAKE_PATH_71.txt"; Review "\\example-host\Shared Files\Private Ω\FAKE_PATH_72.txt" for CI/CD`
	v := projectDirector(store.CoordinatorGrant{}, store.CoordinatorMissionAvailability{Objective: raw}, nil, nil, nil, nil, directorFixtureClock)
	for _, output := range []string{v.Objective, v.Brief, v.Report, store.Marshal(v)} {
		if !strings.Contains(output, "src/guide.md") || !strings.Contains(output, "CI/CD") ||
			strings.Contains(output, "FAKE_PATH_") || strings.Contains(output, "Private Ω") || strings.Contains(output, "Shared Files") || strings.Contains(output, "Example User") {
			t.Fatal("X11: relative context missing or private path escaped redaction")
		}
	}
}

func TestProjectMobileNamedHoldAndActivity(t *testing.T) {
	one := 1
	v := DirectorBriefing{Objective: "Project upgrade", State: "ACTIVE", Active: &one, Activity: []DirectorActivity{{Role: "implementation", Execution: "OBSERVED_ACTIVE"}},
		Workstreams:     []DirectorWorkstream{{ID: "guide", Name: "Guide", Held: true}},
		Blockers:        []DirectorItem{{Kind: "WORKSTREAM_HOLD", Workstream: "guide", Scope: "WORKSTREAM"}, {Kind: "TASK_DEPENDENCY", Workstream: "guide", Scope: "TASK", Condition: "peer tests pass"}},
		EligiblePartial: true, ObservedAt: directorFixtureClock.Format(time.RFC3339)}
	v.finish()
	if !strings.Contains(v.Brief, "Guide") || !strings.Contains(v.Brief, "One writer is active") || !strings.Contains(v.Brief, "peer tests pass") ||
		!strings.Contains(v.Brief, "Evidence is incomplete") || strings.Contains(v.Brief, "comparison") ||
		strings.Contains(v.Brief, "WORKSTREAM_HOLD") || len(strings.Split(v.Brief, "\n")) > 5 || utf8.RuneCountInString(v.Brief) > 640 {
		t.Fatal("X12: named hold, activity or dependency missing from brief")
	}
	if !strings.Contains(v.UnattendedOutlook, "Observed one active writer") || strings.Contains(v.Report, "1 active turns") {
		t.Fatal("X12: expanded output lost singular activity grammar")
	}
	t.Log(v.Brief)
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

func TestProjectScopeRevokedDuringRead(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	m, _, err := db.AdmitProjectTask("lab", "Guide FAKE_REVOKED_71", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	g, err := db.IssueCoordinatorGrant("lab", m.MissionID, "coordinator", 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	s := &Server{Store: db, Project: "lab", Coordinator: &g, InspectNativeAssignments: func(context.Context) (activation.NativeAssignmentInventory, error) {
		calls++
		if _, err := db.RevokeCoordinatorGrant("lab", g.Version); err != nil {
			t.Fatal(err)
		}
		return activation.NativeAssignmentInventory{}, nil
	}}
	v, err := callCoordinatorTaskFixture(t, s, "coordinator_project_resolve", map[string]any{"reference": "guide", "set_focus": true})
	if err == nil || v != nil || calls != 1 || strings.Contains(err.Error(), "FAKE_REVOKED_71") {
		t.Fatal("X01: revoked read was not discarded")
	}
}

func TestProjectVisibleCollisionAndUnresolvedTopic(t *testing.T) {
	a := DirectorBriefing{ProjectID: "lab", MissionID: "A", Objective: "Parser", GrantVersion: 4, MissionVersion: 4}
	b := DirectorBriefing{ProjectID: "lab", MissionID: "B", Objective: "Guide", GrantVersion: 4, MissionVersion: 4}
	hidden := b
	hidden.MissionID = "C"
	hidden.Recovery = []DirectorRecovery{{Task: "FAKE_HIDDEN_73"}}
	scope := projectScope{Project: "lab", Revision: 4, Epoch: 1, Complete: true, Members: map[string]projectMembership{"A": {4, 4}, "B": {4, 4}}}
	p := composeProjectBriefing(scope, []DirectorBriefing{a, hidden, b}, directorFixtureClock)
	f := resolveProjectFocus(p, ProjectFocus{}, "parser", true).Focus
	if v := resolveProjectFocus(p, f, "guide", false); v.Target != "B" || v.Focus.Mission != "A" || strings.Contains(store.Marshal(v), "FAKE_HIDDEN_73") {
		t.Fatal("X01: unauthorized collision or focus retarget")
	}
	unknown := resolveProjectFocus(p, f, "other topic", false)
	if unknown.Status != "UNAVAILABLE" || unknown.Focus.Topic != "" || unknown.Focus.TopicRevision <= f.TopicRevision {
		t.Fatal("G2: unresolved explicit topic leaves stale proposal valid")
	}
	delete(scope.Members, "B")
	scope.Revision++
	p = composeProjectBriefing(scope, []DirectorBriefing{a, hidden, b}, directorFixtureClock)
	if v := resolveProjectFocus(p, f, "guide", false); v.Status != "UNAVAILABLE" || len(p.Missions) != 1 || strings.Contains(store.Marshal(p), "Guide") {
		t.Fatal("X01: revoked membership leaked")
	}
}
