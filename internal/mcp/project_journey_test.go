package mcp

import (
	"strings"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/store"
)

// One logical disposable project; mutation grants remain sequenced while the
// disposable read membership can span explicitly authorized missions.
func TestProjectJourneyJ01(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	const project = "lab"
	if err := db.EnrollSessionForProject("coordinator", project); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDispatchModeWithManifest("ACTIVE", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetProjectConcurrency(project, 1, 3); err != nil {
		t.Fatal(err)
	}
	for _, w := range []struct{ name, role string }{{"researcher", core.RoleReviewer}, {"engineer", core.RoleImplementation}, {"writer", core.RoleImplementation}} {
		if err := db.EnrollSessionForProjectRole(w.name, project, w.role); err != nil {
			t.Fatal(err)
		}
	}
	before := directorFixtureRows(t, db)
	if projectDraftKind(true, "ARM64 support", "", false) != "DISCUSSING" || before != directorFixtureRows(t, db) {
		t.Fatal("idea wrote store")
	}
	t.Log("01 DISCUSSING; no admission.")
	researchGrant, err := db.IssueCoordinatorInitializationGrant(project, "coordinator", 0, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CoordinatorInitializeMission(researchGrant, "research-objective", "Read-only feasibility review of two options"); err != nil {
		t.Fatal(err)
	}
	researchGrant, err = db.IssueCoordinatorGrant(project, researchGrant.MissionID, "coordinator", researchGrant.Version, 3)
	if err != nil {
		t.Fatal(err)
	}
	research, err := db.CoordinatorAdmitTask(researchGrant, "research-task", "Compare two fixture options", "TEST", core.RoleReviewer, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := db.ClaimIdempotentForProject(research.ID, project, "researcher", research.Version, "research-original")
	if err != nil {
		t.Fatal(err)
	}
	t.Log("02 Operator fixture initialized research slot; one already-enrolled cooperative reviewer claim.")
	if _, err := db.Checkpoint(r, "Fixture report: option one wider compatibility, option two smaller scope; runtime assumptions remain."); err != nil {
		t.Fatal(err)
	}
	e, err := db.SubmitEvidence(r, "TEST", "OBSERVED", "sha256:fixture-report")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Accept(r, e); err != nil {
		t.Fatal(err)
	}
	t.Log("03 Research fixture report accepted under TEST gate; options compared in recorded synthetic claim. No protected native attestation.")
	plan, err := callCoordinatorTaskFixture(t, &Server{Store: db, Project: project, Coordinator: &researchGrant}, "coordinator_director_plan", map[string]any{
		"outcome": "Option two ARM64 delivery", "exclusions": "No remote release", "deliverables": "Implementation and guide", "success_criteria": "Independent verification", "ordinary_workspaces": 2, "repair_workspaces": 0, "repair_allowance": 0, "capture_snapshots": 1, "execution_slots": 3, "provisions": 3})
	if err != nil || plan["fit"] != "FITS_STATED_COUNTS" {
		t.Fatalf("%+v %v", plan, err)
	}
	c := fixtureIntentContext(t, db, researchGrant, 1)
	newIntent := fixtureIntent(c, "NEW_MISSION", "engineering-plan")
	if previewProjectIntent(newIntent, c).Status != "AWAITING_AUTHORITY" {
		t.Fatal("implicit new mission authority")
	}
	t.Log("04 Option two draft checked; three peak slots and three provisions; independent review remains.")
	// Separate fixture operator authority, not conversational approval of a new grant.
	engineering, err := db.IssueCoordinatorInitializationGrant(project, "coordinator", researchGrant.Version, 3)
	if err != nil {
		t.Fatal(err)
	}
	first, err := db.CoordinatorInitializeMission(engineering, "engineering-plan", "Option two ARM64 delivery")
	if err != nil {
		t.Fatal(err)
	}
	replay, err := db.CoordinatorInitializeMission(engineering, "engineering-plan", "Option two ARM64 delivery")
	if err != nil || store.Marshal(first) != store.Marshal(replay) {
		t.Fatal("engineering receipt duplicated")
	}
	engineering, err = db.IssueCoordinatorGrant(project, engineering.MissionID, "coordinator", engineering.Version, 3)
	if err != nil {
		t.Fatal(err)
	}
	et, err := db.CoordinatorAdmitTask(engineering, "engineering-task", "Implement option two", "TEST", core.RoleImplementation, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Log("05 One explicitly preauthorized engineering slot initialized; duplicate receipt unchanged.")
	dm, dt, err := db.AdmitProjectTaskForRole(project, "Guide update", "TEST", core.RoleImplementation)
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.ClaimIdempotentForProject(dt.ID, project, "writer", dt.Version, "docs-original")
	if err != nil {
		t.Fatal(err)
	}
	ea, outbox, _, err := db.ClaimAndQueueTaskDirective(et.ID, "engineer", project, et.Version, "engineering-original")
	if err != nil {
		t.Fatal(err)
	}
	t.Log("06 Operator fixture supplied independent guide task; two actual cooperative assignments under shared capacity. Project coordinator has only engineering grant.")
	server := &Server{Store: db, Project: project, Coordinator: &engineering}
	before = directorFixtureRows(t, db)
	p, err := callCoordinatorTaskFixture(t, server, "coordinator_project_briefing", map[string]any{})
	if err != nil || p["coverage"] != "CURRENT_GRANT_ONLY" || before != directorFixtureRows(t, db) {
		t.Fatal("discussion changed work or widened scope")
	}
	t.Log("07 Scoped status returned while original directive pending. Governance discussion only; barrier qualification is a separate fixture.")
	readMembership, err := db.SetCoordinatorProjectReadMembership(engineering, 0, []string{dm.MissionID, researchGrant.MissionID})
	if err != nil {
		t.Fatal(err)
	}
	server.ProjectReadMembershipEnabled = true
	persisted, err := server.readProjectBriefing(engineering)
	if err != nil || len(persisted.Missions) != 3 || persisted.MembershipRevision != readMembership.Revision {
		t.Fatal("explicit durable membership unavailable", err)
	}
	scope := projectScope{Project: project, Revision: engineering.Version, Epoch: 1, Complete: true, Members: map[string]projectMembership{engineering.MissionID: {engineering.Version, 1}, dm.MissionID: {engineering.Version, 1}}}
	one := 1
	observations := []DirectorBriefing{
		{ProjectID: project, MissionID: engineering.MissionID, GrantVersion: engineering.Version, MissionVersion: 1, Objective: "Engineering", State: "ACTIVE", Decisions: []DirectorItem{{Kind: "NATIVE_INTERACTION", Reference: "review-fixture", Owner: "NATIVE_OPERATOR", Task: et.ID}}, Recovery: []DirectorRecovery{{Task: et.ID, Assignment: ea.ID, Outbox: outbox, OriginalTurn: "fixture-turn", Generation: ea.Generation}}},
		{ProjectID: project, MissionID: dm.MissionID, GrantVersion: engineering.Version, MissionVersion: 1, Objective: "Guide", State: "ACTIVE", Active: &one, DecisionCoverage: "PARTIAL"},
	}
	view := composeProjectBriefing(scope, observations, directorFixtureClock)
	if len(view.NativeActions) != 1 || len(view.Missions) != 2 || !strings.Contains(view.Brief, "unconfirmed") {
		t.Fatal(view)
	}
	t.Log("08 Durable read membership shows engineering, guide and accepted research. Separate synthetic native wait identifies official interaction; unattended starts unknown.")
	before = directorFixtureRows(t, db)
	if _, err := db.CoordinatorSetTaskPriority(engineering, dt.ID, dt.Version, 5); err == nil || before != directorFixtureRows(t, db) {
		t.Fatal("foreign mission control permitted")
	}
	t.Log("09 BLOCKED foreign guide task priority change under current coordinator scope; no work or occupied slot changed.")
	if err := db.SetOutboxSubmittedUnknown(outbox, "fixture-engineering-queue"); err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProject("replacement", project); err != nil {
		t.Fatal(err)
	}
	old := engineering
	engineering, err = db.IssueCoordinatorGrant(project, old.MissionID, "replacement", old.Version, 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ValidateCoordinatorGrant(old); err == nil {
		t.Fatal("displaced authority retained")
	}
	server = &Server{Store: db, Project: project, Coordinator: &engineering, ProjectReadMembershipEnabled: true}
	persisted, err = server.readProjectBriefing(engineering)
	if err != nil || len(persisted.Missions) != 1 {
		t.Fatal("replacement inherited read membership", err)
	}
	if _, err := db.SetCoordinatorProjectReadMembership(engineering, 0, []string{dm.MissionID, researchGrant.MissionID}); err != nil {
		t.Fatal(err)
	}
	persisted, err = server.readProjectBriefing(engineering)
	if err != nil || len(persisted.Missions) != 3 {
		t.Fatal("replacement failed explicit read membership", err)
	}
	status, err := db.DirectiveStatus(project, ea, outbox)
	if err != nil || status["state"] != "SUBMITTED_UNKNOWN" {
		t.Fatal("original receipt not retained")
	}
	t.Log("10 Replacement grant verified; old membership fenced, explicit reissue recovered all three visible missions. Original manufactured queue receipt remains SUBMITTED_UNKNOWN, no resend.")
	scope.Revision = engineering.Version
	scope.Members[engineering.MissionID] = projectMembership{engineering.Version, 1}
	observations[0].GrantVersion = engineering.Version
	view = composeProjectBriefing(scope, observations, directorFixtureClock)
	// Synthetic return match only, not an actual native result.
	identity := nativeReturnIdentity{Project: project, Mission: engineering.MissionID, Task: et.ID, Assignment: ea.ID, Outbox: outbox, Turn: "fixture-turn", Request: "fixture-review-request", Generation: ea.Generation, GrantVersion: view.ScopeRevision, Epoch: view.Epoch}
	if v := observeNativeFixtureReturn(view, identity, nil, false); v.Disposition != "UNCONFIRMED" {
		t.Fatal(v)
	}
	if v := observeNativeFixtureReturn(view, identity, &nativeFixtureReturn{Identity: identity, ExactDispositionObserved: true, Disposition: "resolved"}, false); v.Disposition != "FIXTURE_CONFIRMED" || v.Handoff != "UNCONFIRMED" {
		t.Fatal(v)
	}
	t.Log("11 Statement alone unresolved; exact synthetic disposition fixture separate from unconfirmed handoff.")
	before = directorFixtureRows(t, db)
	// No current protected capture, exact attestation or simultaneous guide
	// control path is available in this cooperative scenario.
	if state, err := db.AssignmentTaskState(project, ea); err != nil || state != core.Assigned {
		t.Fatal("receipt inferred delivery")
	}
	t.Log("12 BLOCKED protected exact capture/checks; assigned work cannot be treated as accepted.")
	t.Log("13 BLOCKED protected closure and cross-mission guide resume. No acceptance, cleanup or publication performed.")
	if before != directorFixtureRows(t, db) {
		t.Fatal("unsupported steps mutated state")
	}
	if st, err := db.StatusForProject(research.ID, project); err != nil || st["state"] != core.Accepted {
		t.Fatal("research fixture acceptance lost")
	}
	if state, err := db.AssignmentTaskState(project, d); err != nil || state != core.Assigned {
		t.Fatal("guide custody lost")
	}
	if projectDraftKind(false, "", "new", true) != "CLARIFY_OUTCOME" {
		t.Fatal("next objective inferred")
	}
	persisted, err = server.readProjectBriefing(engineering)
	if err != nil || len(persisted.Missions) != 3 {
		t.Fatal("next objective lost scoped project history", err)
	}
	for _, member := range persisted.Missions {
		if member.ID == researchGrant.MissionID && (member.Accepted == nil || *member.Accepted != 1 || len(member.Evidence) != 1) {
			t.Fatal("prior accepted research absent from project read")
		}
		if member.ID == dm.MissionID && member.TaskStates[core.Assigned] != 1 {
			t.Fatal("guide assignment absent from project read")
		}
	}
	t.Log("14 Same read membership, accepted research evidence and guide ownership visible; next objective requires draft. No new admission.")
}
