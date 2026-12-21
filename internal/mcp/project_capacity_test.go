package mcp

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/store"
)

func projectFixtureTask(t *testing.T, db *store.Store, objective, worker string) (core.Mission, core.Task) {
	t.Helper()
	if err := db.EnrollSessionForProjectRole(worker, "lab", core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	m, task, err := db.AdmitProjectTaskForRole("lab", objective, "TEST", core.RoleImplementation)
	if err != nil {
		t.Fatal(err)
	}
	return m, task
}

// Cooperative claims exercise the existing shared capacity mechanism on
// enrolled disposable workers. This does not supply multi-mission coordinator
// delegation or activate a production scheduler.
func TestProjectConcurrentCapacity(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	if _, err := db.SetProjectConcurrency("lab", 1, 1); err != nil {
		t.Fatal(err)
	}
	_, a := projectFixtureTask(t, db, "Parser", "a")
	_, b := projectFixtureTask(t, db, "Guide", "b")
	start := make(chan struct{})
	type result struct {
		a   core.Assignment
		err error
	}
	results := make(chan result, 2)
	var wg sync.WaitGroup
	for _, x := range []struct {
		task   core.Task
		worker string
	}{{a, "a"}, {b, "b"}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			assignment, err := db.ClaimIdempotentForProject(x.task.ID, "lab", x.worker, x.task.Version, "claim-"+x.worker)
			results <- result{assignment, err}
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	wins := 0
	for r := range results {
		if r.err == nil {
			wins++
		} else if !strings.Contains(r.err.Error(), "capacity") {
			t.Fatal(r.err)
		}
	}
	s, err := db.ProjectSnapshot("lab")
	if err != nil || wins != 1 || s.AssignmentCapacity["live_assignments"] != 1 || s.TaskStates[core.Ready] != 1 {
		t.Fatalf("shared capacity %+v %d %v", s.AssignmentCapacity, wins, err)
	}
	t.Logf("one shared slot; %d original assignment, %d ready; usage %d", wins, s.TaskStates[core.Ready], s.AssignmentCapacity["live_assignments"])
}

func TestProjectIndependentMissionWaitAndFence(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	a, ta := projectFixtureTask(t, db, "Parser", "a")
	_, tb := projectFixtureTask(t, db, "Guide", "b")
	assignment, outbox, _, err := db.ClaimAndQueueTaskDirective(ta.ID, "a", "lab", ta.Version, "original-a")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetOutboxState(outbox, "UNKNOWN"); err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(t.TempDir(), "inert-codex.exe")
	if err := os.WriteFile(exe, []byte("not executable; fixture path only"), 0600); err != nil {
		t.Fatal(err)
	}
	grant, err := db.IssueCoordinatorDispatchGrant("lab", a.MissionID, "coordinator", 0, 2, exe)
	if err != nil {
		t.Fatal(err)
	}
	// A local dispatch hold retains the original assignment/outbox. B's
	// already-enrolled cooperative worker can claim within shared capacity.
	if _, err := db.CoordinatorSetMissionPaused(grant, 1, true); err != nil {
		t.Fatal(err)
	}
	peer, err := db.ClaimIdempotentForProject(tb.ID, "lab", "b", tb.Version, "original-b")
	if err != nil || peer.TaskID != tb.ID {
		t.Fatalf("peer %+v %v", peer, err)
	}
	if state, err := db.AssignmentTaskState("lab", assignment); err != nil || state != core.Assigned {
		t.Fatalf("original custody %s %v", state, err)
	}
	unknown, err := db.UnknownOutbox()
	if err != nil || len(unknown) != 1 || unknown[0]["outbox_id"] != outbox {
		t.Fatalf("outbox %+v %v", unknown, err)
	}
	s, err := db.ProjectSnapshot("lab")
	if err != nil || s.AssignmentCapacity["live_assignments"] != 2 {
		t.Fatal("pause freed a slot")
	}
	t.Log("Original A assignment/outbox remains uncertain; independent B acquired the other slot.")
}

func TestProjectCapacityForecastLimit(t *testing.T) {
	p := projectDirectorPlan(store.CoordinatorGrant{MaxConcurrency: 3}, store.CoordinatorMissionAvailability{}, directorPlanInput{}, nil,
		store.CapacityPlan{Demand: store.CapacityDemand{ExecutionSlots: 1, Provisions: 1}, ExecutionSlots: store.NativeWorkerProvisionBudget{Remaining: 2}, Provisions: store.NativeWorkerProvisionBudget{Remaining: 0}, Shortfalls: []string{"PROVISIONS"}})
	if p.Fit != "CONSTRAINED" || len(p.Proposals) != 1 || p.Proposals[0].Kind != "PROVISION_SHORTFALL" ||
		!strings.Contains(p.Summary, "1 execution slot requested") || !strings.Contains(p.Summary, "1 provision estimated") {
		t.Fatalf("%+v", p)
	}
	t.Log(p.Summary)
}

func TestProjectRestoreFence(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	_, a := projectFixtureTask(t, db, "Parser", "a")
	_, b := projectFixtureTask(t, db, "Guide", "b")
	root := t.TempDir()
	backup := filepath.Join(root, "backup.db")
	dest := filepath.Join(root, "restored.db")
	if err := db.Backup(backup); err != nil {
		t.Fatal(err)
	}
	if err := store.Restore(backup, dest); err != nil {
		t.Fatal(err)
	}
	copy, err := store.Open(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer copy.Close()
	before := directorFixtureRows(t, copy)
	for _, c := range []struct {
		task   core.Task
		worker string
	}{{a, "a"}, {b, "b"}} {
		if _, err := copy.ClaimIdempotentForProject(c.task.ID, "lab", c.worker, c.task.Version, "attempt-"+c.worker); err == nil {
			t.Fatal("restored dispatch accepted new claim")
		}
	}
	if before != directorFixtureRows(t, copy) {
		t.Fatal("restore denial changed logical rows")
	}
}

func TestProjectEqualPriorityReleaseOrder(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	if _, err := db.SetProjectConcurrency("lab", 1, 1); err != nil {
		t.Fatal(err)
	}
	_, a := projectFixtureTask(t, db, "Parser", "a")
	_, b := projectFixtureTask(t, db, "Guide", "b")
	_, c := projectFixtureTask(t, db, "Research", "c")
	workers := map[string]string{a.ID: "a", b.ID: "b", c.ID: "c"}
	initial, err := db.ReadyTasks("lab", 10)
	if err != nil || len(initial) != 3 {
		t.Fatal(err)
	}
	var trace []string
	for _, expected := range initial {
		ready, err := db.ReadyTasks("lab", 10)
		if err != nil || len(ready) == 0 || ready[0].ID != expected.ID {
			t.Fatalf("tie order %+v %v", ready, err)
		}
		ass, err := db.ClaimIdempotentForProject(expected.ID, "lab", workers[expected.ID], expected.Version, "release-"+workers[expected.ID])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Checkpoint(ass, "fixture handoff"); err != nil {
			t.Fatal(err)
		}
		e, err := db.SubmitEvidence(ass, "TEST", "OBSERVED", "sha256:fixture")
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Accept(ass, e); err != nil {
			t.Fatal(err)
		}
		trace = append(trace, expected.Objective)
	}
	t.Logf("Existing ready order across three fixture releases: %v. No sustained fairness guarantee.", trace)
}

func TestProjectHoldDoesNotReleaseSlot(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	if _, err := db.SetProjectConcurrency("lab", 1, 1); err != nil {
		t.Fatal(err)
	}
	guide, _ := projectFixtureTask(t, db, "Guide", "guide-worker")
	_, tests := projectFixtureTask(t, db, "Tests", "tests-worker")
	if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	g, err := db.IssueCoordinatorGrant("lab", guide.MissionID, "coordinator", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := db.CoordinatorCreateWorkstream(g, "guide-ws", "Guide", "Update guide")
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.CoordinatorAdmitTaskInWorkstream(g, "guide-task", "Write guide", "TEST", core.RoleImplementation, nil, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	a, err := db.ClaimIdempotentForProject(task.ID, "lab", "guide-worker", task.Version, "guide-original")
	if err != nil {
		t.Fatal(err)
	}
	hold, err := db.CoordinatorSetWorkstreamHold(g, ws.ID, 0, true)
	if err != nil || !hold.Held || hold.Version != 1 {
		t.Fatalf("hold %+v %v", hold, err)
	}
	if _, err := db.ClaimIdempotentForProject(tests.ID, "lab", "tests-worker", tests.Version, "tests-start"); err == nil || !strings.Contains(err.Error(), "capacity") {
		t.Fatalf("guide hold released capacity: %v", err)
	}
	if state, err := db.AssignmentTaskState("lab", a); err != nil || state != core.Assigned {
		t.Fatal("hold altered active guide")
	}
}

func TestProjectUnverifiedSharedEditFallback(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	a, ta := projectFixtureTask(t, db, "Edit shared.go on unknown base", "a")
	_, tb := projectFixtureTask(t, db, "Edit shared.go on unknown base", "b")
	if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	g, err := db.IssueCoordinatorGrant("lab", a.MissionID, "coordinator", 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	before := directorFixtureRows(t, db)
	// No authorized atomic two-mission write admission exists. Even the
	// non-executing task mutation is rejected outside the exact current grant.
	if _, err := db.CoordinatorSetTaskPriority(g, tb.ID, tb.Version, 5); err == nil {
		t.Fatal("foreign mission mutation admitted")
	}
	if before != directorFixtureRows(t, db) {
		t.Fatal("failed multi-mission preparation changed rows")
	}
	if state, err := db.StatusForProject(ta.ID, "lab"); err != nil || state["state"] != core.Ready {
		t.Fatal("first edit was silently launched")
	}
}
