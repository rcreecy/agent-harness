package mcp

import (
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/store"
)

func TestProjectContinuityOriginalReceipt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fixture.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	m, _ := projectFixtureTask(t, db, "Parser", "worker")
	if err := db.EnrollSessionForProject("old", "lab"); err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProject("replacement", "lab"); err != nil {
		t.Fatal(err)
	}
	g, err := db.IssueCoordinatorGrant("lab", m.MissionID, "old", 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	// Real operation-specific durable admission receipt; not a new mission
	// grant or production replay path.
	task, err := db.CoordinatorAdmitTask(g, "r7", "Bounded parser work", "TEST", core.RoleImplementation, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, outbox, _, err := db.ClaimAndQueueTaskDirective(task.ID, "worker", "lab", task.Version, "original-turn-request")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetOutboxSubmittedUnknown(outbox, "fixture-original-queue"); err != nil {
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
	next, err := db.IssueCoordinatorGrant("lab", m.MissionID, "replacement", g.Version, 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ValidateCoordinatorGrant(g); err == nil {
		t.Fatal("displaced grant accepted")
	}
	before := directorFixtureRows(t, db)
	if _, err := db.CoordinatorAdmitTask(g, "r7", "Bounded parser work", "TEST", core.RoleImplementation, nil); err == nil {
		t.Fatal("displaced admission replay accepted")
	}
	for range 2 {
		receipt, err := db.CoordinatorAdmitTask(next, "r7", "Bounded parser work", "TEST", core.RoleImplementation, nil)
		if err != nil || receipt.ID != task.ID {
			t.Fatalf("%+v %v", receipt, err)
		}
	}
	// A late duplicate observation cannot replace an already recorded receipt.
	for _, receipt := range []string{"fixture-original-queue", "fixture-unrelated-queue"} {
		if err := db.SetOutboxSubmittedUnknown(outbox, receipt); err == nil {
			t.Fatal("X06: duplicate submission record was accepted")
		}
	}
	// Exact original operator/worker-bound read from the disposable fixture,
	// never a generic project coordinator read of a foreign assignment.
	status, err := db.DirectiveStatus("lab", a, outbox)
	if err != nil || status["queued_message_id"] != "fixture-original-queue" || status["state"] != "SUBMITTED_UNKNOWN" {
		t.Fatalf("%+v %v", status, err)
	}
	state, err := db.AssignmentTaskState("lab", a)
	if err != nil || state != core.Assigned {
		t.Fatal("receipt inferred completion")
	}
	if before != directorFixtureRows(t, db) {
		t.Fatal("replacement replays changed original rows")
	}
	t.Logf("replacement grant %d; original request r7, same admitted task, queue receipt recorded, delivery %s, handoff unconfirmed; no second effect", next.Version, status["state"])
}

func TestProjectContinuityFocusAndUnknown(t *testing.T) {
	p := ProjectBriefing{Project: "lab", ScopeRevision: 5, Epoch: 2, Missions: []ProjectMissionView{{ID: "B", Objective: "Guide", Recovery: []DirectorRecovery{{Request: "r7", Delivery: "UNKNOWN", Receipt: "UNCONFIRMED", NextCheck: "Inspect original request; retain custody."}}}}}
	f := revalidateProjectFocus(p, ProjectFocus{Project: "lab", ScopeRevision: 4, Epoch: 1, Mission: "B", Topic: "B", TopicRevision: 7})
	if f.Mission != "B" || f.TopicRevision != 8 || !strings.Contains(p.Missions[0].Recovery[0].NextCheck, "original") {
		t.Fatal(f)
	}
	stale := ProjectFocus{Project: "lab", ScopeRevision: 4, Epoch: 1, Mission: "A", Topic: "A", TopicRevision: 7}
	f = revalidateProjectFocus(p, stale)
	if f.Mission != "" || f.Topic != "" || f.TopicRevision != 8 {
		t.Fatal("revoked focus survived")
	}
}
