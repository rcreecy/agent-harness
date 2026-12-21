package mcp

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/store"
)

func fixtureIntentContext(t *testing.T, db *store.Store, g store.CoordinatorGrant, topic int) projectIntentContext {
	t.Helper()
	m, err := db.CoordinatorMissionAvailability(g)
	if err != nil {
		t.Fatal(err)
	}
	epoch, err := db.CoordinatorApprovalReadState(g)
	if err != nil {
		t.Fatal(err)
	}
	cap, err := db.ProjectConcurrency(g.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	workstreams, err := db.CoordinatorWorkstreams(g)
	if err != nil {
		t.Fatal(err)
	}
	var visible []DirectorWorkstream
	for _, w := range workstreams.Items {
		visible = append(visible, DirectorWorkstream{ID: w.ID, Name: w.Name, Held: w.Held, HoldVersion: w.HoldVersion})
	}
	return projectIntentContext{Workstreams: visible, Grant: g, Mission: m, Epoch: epoch, Focus: ProjectFocus{Project: g.ProjectID, Mission: g.MissionID, Topic: g.MissionID, ScopeRevision: g.Version, Epoch: epoch.Generation, TopicRevision: topic}, ConcurrencyLimit: cap["limit"], ConcurrencyVersion: cap["version"]}
}
func fixtureIntent(c projectIntentContext, operation, request string) projectIntent {
	return projectIntent{Project: c.Grant.ProjectID, Mission: c.Grant.MissionID, GrantVersion: c.Grant.Version, MembershipRevision: c.Focus.MembershipRevision, MissionVersion: c.Mission.Version, PolicyVersion: c.Mission.PolicyVersion, Epoch: c.Epoch.Generation, TopicRevision: c.Focus.TopicRevision, ExpectedVersion: c.Mission.Version, Operation: operation, Request: request}
}

func TestProjectIdeaAndDraft(t *testing.T) {
	for _, tc := range []struct {
		explore         bool
		outcome, choice string
		existing        bool
		want            string
	}{
		{true, "ARM64", "new", true, "DISCUSSING"}, {false, "ARM64", "new", true, "NEW_MISSION_DRAFT"},
		{false, "Add guide", "", true, "CLARIFY_SCOPE"}, {false, "", "new", true, "CLARIFY_OUTCOME"},
		{false, "Scope revision", "amend", true, "AMENDMENT_DRAFT"}, {false, "Scope revision", "amend", false, "AMENDMENT_UNAVAILABLE"},
	} {
		if got := projectDraftKind(tc.explore, tc.outcome, tc.choice, tc.existing); got != tc.want {
			t.Fatalf("got %s want %s", got, tc.want)
		}
	}
}

func TestProjectVersionedAmendmentPreview(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	m, _ := projectFixtureTask(t, db, "Parser", "worker")
	if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	g, err := db.IssueCoordinatorObjectiveGrant("lab", m.MissionID, "coordinator", 0, 3, "", "")
	if err != nil {
		t.Fatal(err)
	}
	c := fixtureIntentContext(t, db, g, 1)
	p := fixtureIntent(c, "AMEND_OBJECTIVE", "amend")
	p.Objective = "Parser ARM64"
	before := directorFixtureRows(t, db)
	v := previewProjectIntent(p, c)
	if v.Status != "READY_FOR_EXISTING_AUTHORITY_CHECK" || v.Before != "Parser" || v.After != "Parser ARM64" || v.Fingerprint == "" {
		t.Fatalf("%+v", v)
	}
	if before != directorFixtureRows(t, db) {
		t.Fatal("preview changed rows")
	}
	// Topic switch silently invalidates bare assent.
	incomplete := c
	incomplete.Mission.Objective = "Password=FAKE_VALUE_72"
	if previewProjectIntent(p, incomplete).Status != "REFRESH_REQUIRED" {
		t.Fatal("redacted before objective treated as exact")
	}
	changed := c
	changed.Focus.TopicRevision++
	if confirmProjectIntent([]projectIntent{p}, v.Fingerprint, changed).Status != "REFRESH_REQUIRED" {
		t.Fatal("stale topic accepted")
	}
	visible := ProjectBriefing{Project: g.ProjectID, ScopeRevision: g.Version, Epoch: c.Epoch.Generation, Missions: []ProjectMissionView{{ID: g.MissionID, Objective: "Parser", Version: c.Mission.Version}, {ID: "synthetic-guide", Objective: "Guide", Version: 4}}}
	changed.Focus = resolveProjectFocus(visible, c.Focus, "guide", false).Focus
	changed.Focus = resolveProjectFocus(visible, changed.Focus, "parser", false).Focus
	if confirmProjectIntent([]projectIntent{p}, v.Fingerprint, changed).Status != "REFRESH_REQUIRED" {
		t.Fatal("X03: returning to old topic reactivated prior assent")
	}
	changed.Focus = resolveProjectFocus(visible, c.Focus, "unavailable topic", false).Focus
	if confirmProjectIntent([]projectIntent{p}, v.Fingerprint, changed).Status != "REFRESH_REQUIRED" {
		t.Fatal("unresolved topic accepted prior assent")
	}
	if confirmProjectIntent([]projectIntent{p, p}, v.Fingerprint, c).Status != "REFRESH_REQUIRED" {
		t.Fatal("ambiguous proposal accepted")
	}
	altered := p
	altered.Objective = "Other scope"
	if confirmProjectIntent([]projectIntent{altered}, v.Fingerprint, c).Status != "REFRESH_REQUIRED" {
		t.Fatal("altered terms accepted")
	}
	// Real delegated handler, only on disposable fixture under test consent.
	if confirmProjectIntent([]projectIntent{p}, v.Fingerprint, c).Status != "READY_FOR_EXISTING_AUTHORITY_CHECK" {
		t.Fatal("exact preview denied")
	}
	if _, err := db.CoordinatorAmendObjective(g, p.Request, p.ExpectedVersion, p.Objective); err != nil {
		t.Fatal(err)
	}
	current := fixtureIntentContext(t, db, g, 1)
	after := directorFixtureRows(t, db)
	if result := confirmProjectIntent([]projectIntent{p}, v.Fingerprint, current); result.Status != "REFRESH_REQUIRED" || !strings.Contains(result.Reason, "version changed from") {
		t.Fatal("stale mission proposal accepted")
	}
	if _, err := db.CoordinatorAmendObjective(g, "different-request", p.ExpectedVersion, p.Objective); err == nil {
		t.Fatal("stale actual amendment accepted")
	}
	if after != directorFixtureRows(t, db) {
		t.Fatal("stale proposal changed rows")
	}
	limit := fixtureIntent(current, "SET_CONCURRENCY", "increase")
	limit.Concurrency = 4
	limit.ExpectedVersion = current.ConcurrencyVersion
	if v := previewProjectIntent(limit, current); v.Status != "AWAITING_AUTHORITY" || !strings.Contains(v.After, "4") {
		t.Fatal(v)
	}
	if _, err := db.CoordinatorSetConcurrency(g, current.ConcurrencyVersion, 4); err == nil {
		t.Fatal("ceiling widened")
	}
	if after != directorFixtureRows(t, db) {
		t.Fatal("denied cap change wrote rows")
	}
}

func TestProjectPreferenceAndScopedHold(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	m, _ := projectFixtureTask(t, db, "Guide", "writer")
	if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	g, err := db.IssueCoordinatorGrant("lab", m.MissionID, "coordinator", 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	c := fixtureIntentContext(t, db, g, 1)
	amend := fixtureIntent(c, "AMEND_OBJECTIVE", "usual")
	amend.Objective = "Usual policy expands scope"
	before := directorFixtureRows(t, db)
	if previewProjectIntent(amend, c).Status != "AWAITING_AUTHORITY" {
		t.Fatal("preference created authority")
	}
	if _, err := db.CoordinatorAmendObjective(g, amend.Request, amend.ExpectedVersion, amend.Objective); err == nil {
		t.Fatal("unauthorized amendment")
	}
	if before != directorFixtureRows(t, db) {
		t.Fatal("denied preference changed store")
	}
	ws, err := db.CoordinatorCreateWorkstream(g, "guide", "Guide", "Guide work")
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.CoordinatorAdmitTaskInWorkstream(g, "task", "Write guide", "TEST", core.RoleImplementation, nil, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	a, err := db.ClaimIdempotentForProject(task.ID, "lab", "writer", task.Version, "writer-original")
	if err != nil {
		t.Fatal(err)
	}
	c = fixtureIntentContext(t, db, g, 1)
	hold := fixtureIntent(c, "HOLD_WORKSTREAM", "hold")
	hold.Workstream = ws.ID
	hold.ExpectedVersion = 0
	hold.Held = true
	v := previewProjectIntent(hold, c)
	if !strings.Contains(v.Before, "Guide: new dispatch held=false") || !strings.Contains(v.After, "Guide: new dispatch held=true") {
		t.Fatal(v)
	}
	invalid := hold
	invalid.Workstream = "foreign"
	if previewProjectIntent(invalid, c).Status == "READY_FOR_EXISTING_AUTHORITY_CHECK" {
		t.Fatal("foreign workstream preview")
	}
	invalid = hold
	invalid.ExpectedVersion++
	if previewProjectIntent(invalid, c).Status != "REFRESH_REQUIRED" {
		t.Fatal("stale hold preview")
	}
	if confirmProjectIntent([]projectIntent{hold}, v.Fingerprint, c).Status != "READY_FOR_EXISTING_AUTHORITY_CHECK" {
		t.Fatal(v)
	}
	result, err := db.CoordinatorSetWorkstreamHold(g, hold.Workstream, hold.ExpectedVersion, hold.Held)
	if err != nil || !result.Held || result.Version != 1 {
		t.Fatalf("%+v %v", result, err)
	}
	if state, err := db.AssignmentTaskState("lab", a); err != nil || state != core.Assigned {
		t.Fatal("hold interrupted worker")
	}
}

func TestProjectCandidateSkillStatic(t *testing.T) {
	s, err := os.ReadFile("../../docs/candidates/project-conversation/harness/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	r, err := os.ReadFile("../../docs/candidates/project-conversation/harness/references/fixture-boundaries.md")
	if err != nil {
		t.Fatal(err)
	}
	body := string(s) + string(r)
	for _, word := range []string{"name: harness", "uninstalled", "Do not use any mutation tool", "current grant", "topic or authority change", "peak", "cumulative provisions", "independent review", "same harness entry point", "all-or-nothing", "historical disposed runtime unavailable", "Zero admission", "separate objective"} {
		if !strings.Contains(strings.ToLower(body), strings.ToLower(word)) {
			t.Errorf("missing routing %q", word)
		}
	}
	for _, name := range regexp.MustCompile("coordinator_[a-z_]+").FindAllString(body, -1) {
		allowed := []string{"coordinator_context", "coordinator_project_briefing", "coordinator_project_resolve", "coordinator_project_history", "coordinator_governance", "coordinator_director_briefing", "coordinator_director_plan", "coordinator_capacity_plan", "coordinator_teams", "coordinator_team_definition", "coordinator_agent_definitions", "coordinator_agent_definition", "coordinator_native_assignments", "coordinator_approval_inbox", "coordinator_task_neighborhood", "coordinator_integration_candidates"}
		if !slices.Contains(allowed, name) {
			t.Fatalf("candidate skill names non-read tool %s", name)
		}
	}
}
