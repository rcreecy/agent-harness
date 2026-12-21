package mcp

import (
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/store"
)

func TestProjectExactMissionInitialization(t *testing.T) {
	path := filepath.Join(t.TempDir(), "init.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	g, err := db.IssueCoordinatorInitializationGrant("lab", "coordinator", 0, 3)
	if err != nil {
		t.Fatal(err)
	}
	c := fixtureIntentContext(t, db, g, 1)
	p := fixtureIntent(c, "INITIALIZE_MISSION", "original-plan")
	p.Objective = "Deliver ARM64 parser with independent review"
	v := previewProjectIntent(p, c)
	if confirmProjectIntent([]projectIntent{p}, v.Fingerprint, c).Status != "READY_FOR_EXISTING_AUTHORITY_CHECK" {
		t.Fatal(v)
	}
	// The existing initialized-slot operation is the only effect. Simulate
	// loss of its acknowledgement by reopening without carrying its result.
	if _, err := db.CoordinatorInitializeMission(g, p.Request, p.Objective); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	before := directorFixtureRows(t, db)
	for range 2 {
		r, err := db.CoordinatorInitializeMission(g, p.Request, p.Objective)
		if err != nil || r["mission_id"] != g.MissionID {
			t.Fatalf("%+v %v", r, err)
		}
	}
	if _, err := db.CoordinatorInitializeMission(g, p.Request, "Changed scope"); err == nil {
		t.Fatal("changed arguments reused durable ID")
	}
	if before != directorFixtureRows(t, db) {
		t.Fatal("replay or conflict changed rows")
	}
	snap, err := db.ProjectSnapshot("lab")
	if err != nil || len(snap.Missions.Items) != 1 || len(snap.Tasks.Items) != 0 {
		t.Fatal("unexpected extra mission or work")
	}
	t.Log("One preauthorized empty slot initialized; exact original receipt recovered twice after reopen; changed scope rejected; no worker start.")
}

func TestProjectProtectedBatchRouting(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	a, _ := projectFixtureTask(t, db, "A", "a")
	b, _ := projectFixtureTask(t, db, "B", "b")
	if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	gb, err := db.IssueCoordinatorGrant("lab", b.MissionID, "coordinator", 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	wb, err := db.CoordinatorCreateWorkstream(gb, "b-ws", "B", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	ga, err := db.IssueCoordinatorGrant("lab", a.MissionID, "coordinator", gb.Version, 2)
	if err != nil {
		t.Fatal(err)
	}
	wa, err := db.CoordinatorCreateWorkstream(ga, "a-ws", "A", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	c := fixtureIntentContext(t, db, ga, 1)
	pa := fixtureIntent(c, "HOLD_WORKSTREAM", "hold-a")
	pa.Workstream = wa.ID
	pa.Held = true
	pa.ExpectedVersion = 0
	pb := pa
	pb.Mission = b.MissionID
	pb.Workstream = wb.ID
	pb.Request = "hold-b"
	before := directorFixtureRows(t, db)
	if previewProjectBatch([]projectIntent{pa, pb}, c, true).Status != "ATOMIC_BATCH_UNAVAILABLE" {
		t.Fatal("fictional batch atomicity")
	}
	if before != directorFixtureRows(t, db) {
		t.Fatal("atomic refusal wrote rows")
	}
	batch := previewProjectBatch([]projectIntent{pa, pb}, c, false)
	if batch.Entries[0].Status != "READY_FOR_EXISTING_AUTHORITY_CHECK" || batch.Entries[1].Status != "AWAITING_AUTHORITY" {
		t.Fatal(batch)
	}
	if store.Marshal(batch.Entries[1]) != store.Marshal(projectIntentPreview{Status: "AWAITING_AUTHORITY", Reason: "Target or current delegation is unavailable.", Route: "Existing protected operator procedure"}) {
		t.Fatal("denial leaked target")
	}
	v := batch.Entries[0]
	if confirmProjectIntent([]projectIntent{pa}, v.Fingerprint, c).Status != "READY_FOR_EXISTING_AUTHORITY_CHECK" {
		t.Fatal(v)
	}
	hold, err := db.CoordinatorSetWorkstreamHold(ga, wa.ID, 0, true)
	if err != nil || !hold.Held {
		t.Fatalf("%+v %v", hold, err)
	}
	after := directorFixtureRows(t, db)
	if _, err := db.CoordinatorSetWorkstreamHold(ga, wb.ID, 0, true); err == nil {
		t.Fatal("foreign hold succeeded")
	}
	if after != directorFixtureRows(t, db) {
		t.Fatal("denied second hold changed rows")
	}
	native := fixtureIntent(c, "NATIVE_APPROVAL", "native")
	review := fixtureIntent(c, "PROTECTED_REVIEW", "review")
	mixed := previewProjectBatch([]projectIntent{native, review}, c, false)
	if mixed.Entries[0].Route != "Official native Codex client" || mixed.Entries[1].Route != "Existing protected review authority" ||
		mixed.Entries[0].Status != "AWAITING_AUTHORITY" || mixed.Entries[1].Status != "AWAITING_AUTHORITY" {
		t.Fatal(mixed)
	}
	if after != directorFixtureRows(t, db) {
		t.Fatal("protected routes mutated rows")
	}
	t.Log("Independent fixture hold A confirmed. Second requested hold untouched (scope denied). Native and protected review route separately; zero decision effects.")
}

func TestProjectNativeReturnContinuity(t *testing.T) {
	p := ProjectBriefing{Project: "lab", ScopeRevision: 4, Epoch: 1, Missions: []ProjectMissionView{{ID: "A", Recovery: []DirectorRecovery{{Task: "review", Reservation: "r", Assignment: "a", Generation: 2, Outbox: "o", OriginalTurn: "t", NativeState: "WAITING_ON_APPROVAL"}}}}}
	routes := projectNativeInspections(p)
	if len(routes) != 1 || routes[0].State != "UNCONFIRMED_WAIT" || routes[0].ResponseEnabled {
		t.Fatal(routes)
	}
	original := nativeReturnIdentity{Project: "lab", GrantVersion: 4, Epoch: 1, Mission: "A", Task: "review", Assignment: "a", Outbox: "o", Turn: "t", Request: "synthetic-request", Generation: 2}
	v := observeNativeFixtureReturn(p, original, nil, false)
	if v.Disposition != "UNCONFIRMED" || !strings.Contains(v.Next, "human statement") {
		t.Fatal(v)
	}
	wrong := original
	wrong.Generation++
	if v := observeNativeFixtureReturn(p, original, &nativeFixtureReturn{Identity: wrong, ExactDispositionObserved: true, Disposition: "resolved"}, false); v.Disposition != "UNCONFIRMED" {
		t.Fatal(v)
	}
	v = observeNativeFixtureReturn(p, original, &nativeFixtureReturn{Identity: original, ExactDispositionObserved: true, Disposition: "resolved"}, false)
	if v.Disposition != "FIXTURE_CONFIRMED" || v.Handoff != "UNCONFIRMED" || v.Acceptance != "UNCONFIRMED" || v.ResponseEnabled {
		t.Fatal(v)
	}
	changed := p
	changed.MembershipRevision++
	if v := observeNativeFixtureReturn(changed, original, &nativeFixtureReturn{Identity: original, ExactDispositionObserved: true, Disposition: "resolved"}, false); v.Disposition != "UNCONFIRMED" || v.ResponseEnabled {
		t.Fatal("changed project membership carried a prior fixture disposition")
	}
	if v := observeNativeFixtureReturn(p, original, nil, true); v.Disposition != "UNCONFIRMED" || !strings.Contains(v.Next, "separate authorization") {
		t.Fatal(v)
	}
	t.Log("Status-only hint; no response token. Verbal confirmation unresolved. Exact synthetic return still has unconfirmed handoff and acceptance.")
}
