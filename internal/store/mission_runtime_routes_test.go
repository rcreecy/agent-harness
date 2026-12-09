package store

import (
	"strings"
	"testing"

	"agent-harness/internal/core"
)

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
