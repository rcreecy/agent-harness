package store

import (
	"fmt"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestManagedContinuationKeepsIndependentWriterInBoundedProbe(t *testing.T) {
	f, grant := makeDispatchBatchFixture(t)
	f.grant = grant
	reviewer := f.provision(t, "general-reviewer", workerFixtureUUID, core.RoleReviewer)
	for i := range NativeRouteTaskLimit + 1 {
		task := f.admitReview(t, fmt.Sprintf("shared-review-%d", i))
		if _, err := f.db.CoordinatorSetTaskPriority(grant, task.ID, task.Version, 20-i); err != nil {
			t.Fatal(err)
		}
	}
	_, task, err := f.db.AdmitTaskForMission(grant.ProjectID, grant.MissionID, "Independent implementation", "TEST", core.RoleImplementation, nil)
	if err != nil {
		t.Fatal(err)
	}
	w, err := f.db.ReserveWorktree(grant.ProjectID, grant.MissionID, "", "repo", "pool", strings.Repeat("a", 40), "independent-worktree")
	if err != nil {
		t.Fatal(err)
	}
	w, err = f.db.TransitionWorkspace(w, "PROVISIONING", "", "")
	if err != nil {
		t.Fatal(err)
	}
	w, err = f.db.TransitionWorkspace(w, "READY", w.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	const writer = "ac0a93e2-7765-7062-85f5-969c8e486a4b"
	reservation, err := f.db.ReserveWorkspaceWriter(grant, "independent-writer", w.ID, task.ID, task.Version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.FinishNativeWorker(grant, reservation.ID, NativeWorkerObserved, writer); err != nil {
		t.Fatal(err)
	}
	pools, err := f.db.MissionRuntimePools(grant, "bounded-routes")
	if err != nil || len(pools) != 2 || len(pools[0]) != 1 || pools[0][0] != reviewer.NativeSessionID ||
		len(pools[1]) != 1 || pools[1][0] != writer {
		t.Fatalf("shared review backlog crowded out the writer: %v, %v", pools, err)
	}
	decision, err := f.db.ContinueDelegatedNativeMissionWithProbe(grant, "bounded-routes", func(pool []string) (string, string, error) {
		if len(pool) == 1 && pool[0] == writer {
			return writer, "", nil
		}
		return "", "WAITING_ON_APPROVAL", nil
	})
	if err != nil || decision["task_id"] != task.ID || decision["target_session"] != writer ||
		!strings.Contains(Marshal(decision["runtime_waits"]), "WAITING_ON_APPROVAL") {
		t.Fatalf("blocked reviewer prevented independent continuation: %+v, %v", decision, err)
	}
}

func TestRuntimeAwareContinuationSelectsAnIndependentReadyRole(t *testing.T) {
	s, planning, _ := sessionAuthorityFixture(t)
	planning.CodexExecutable = coordinatorExecutableFixture(t)
	grant := issueNativeWorkerFixture(t, s, planning)
	const peer = "12345678-4321-7abc-8abc-123456789abc"
	for _, fixture := range []struct{ role, session string }{
		{core.RoleReviewer, workerFixtureUUID}, {core.RoleImplementation, peer},
	} {
		r, err := s.ReserveNativeWorker(grant, fixture.role, fixture.role)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.FinishNativeWorker(grant, r.ID, NativeWorkerObserved, fixture.session); err != nil {
			t.Fatal(err)
		}
	}
	var first string
	for i := range 11 {
		task, err := s.CoordinatorAdmitTask(grant, "review-"+string(rune('a'+i)), "Check a fixture", "TEST", core.RoleReviewer, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.CoordinatorSetTaskPriority(grant, task.ID, task.Version, 50-i); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = task.ID
		}
	}
	ready, err := s.CoordinatorAdmitTask(grant, "independent", "Independent fixture", "TEST", core.RoleImplementation, nil)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	probe := func(pool []string) (string, string, error) {
		calls++
		if len(pool) != 1 {
			t.Fatalf("invalid worker pool %v", pool)
		}
		switch pool[0] {
		case workerFixtureUUID:
			return "", "WAITING_ON_APPROVAL", nil
		case peer:
			return peer, "", nil
		default:
			t.Fatalf("unexpected worker %s", pool[0])
			return "", "", nil
		}
	}
	result, err := s.ContinueDelegatedNativeMissionWithProbe(grant, "select-peer", probe)
	if err != nil || result["task_id"] != ready.ID || result["target_session"] != peer || calls != 2 ||
		!strings.Contains(Marshal(result["runtime_waits"]), first) || !strings.Contains(Marshal(result["runtime_waits"]), "WAITING_ON_APPROVAL") {
		t.Fatalf("independent route was not selected: %+v, calls=%d, %v", result, calls, err)
	}
	if replay, err := s.ContinueDelegatedNativeMissionWithProbe(grant, "select-peer", probe); err != nil || replay["task_id"] != ready.ID || calls != 2 {
		t.Fatalf("replay re-probed native work: %+v, calls=%d, %v", replay, calls, err)
	}
	if result, err := s.ContinueDelegatedNativeMissionWithProbe(grant, "all-paused", func([]string) (string, string, error) {
		return "", "NATIVE_GOAL_LIMIT_REACHED", nil
	}); err != nil || result["action"] != "WAIT" || strings.Count(Marshal(result["runtime_waits"]), "NATIVE_GOAL_LIMIT_REACHED") != 2 {
		t.Fatalf("all-limited decision = %+v, %v", result, err)
	}
}
