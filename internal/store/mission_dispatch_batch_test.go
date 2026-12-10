package store

import (
	"path/filepath"
	"testing"

	"agent-harness/internal/core"
)

func makeDispatchBatchFixture(t *testing.T) (*workerHoldFixture, CoordinatorGrant) {
	t.Helper()
	f := newWorkerHoldFixture(t)
	g := f.grant
	g.WorkspaceWriters = true
	g.WritableCodexProfile = filepath.Join(t.TempDir(), "profile")
	g.ArtifactGitExecutable = g.CodexExecutable
	return f, issueNativeWorkerFixture(t, f.db, g)
}

func TestDispatchBatchRecoversTerminalCompletionAfterReopen(t *testing.T) {
	f, g := makeDispatchBatchFixture(t)
	b, err := f.db.ReserveDispatchBatch(g, "fill", 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ReserveDispatchBatch(g, "fill", 1); err == nil {
		t.Fatal("same batch accepted a changed limit")
	}
	if owned, err := f.db.OwnsDispatchBatchSlot(g.ProjectID, g.MissionID, b.NextSlot()); err != nil || !owned {
		t.Fatalf("slot ownership not confirmed: %v, %v", owned, err)
	}
	if owned, err := f.db.OwnsDispatchBatchSlot(g.ProjectID, g.MissionID, "capacity-slot/older-standalone"); err != nil || owned {
		t.Fatalf("standalone request reserved as a slot: %v, %v", owned, err)
	}
	if _, err := f.db.db.Exec(`UPDATE tasks SET state='ACCEPTED' WHERE mission_id=?`, g.MissionID); err != nil {
		t.Fatal(err)
	}
	decision, err := f.db.ContinueDelegatedNativeMission(g, b.NextSlot())
	if err != nil || decision["action"] != "COMPLETE" {
		t.Fatalf("terminal slot did not record completion: %+v, %v", decision, err)
	}
	// Model a crash after the slot committed but before the outer batch.
	f.reopen(t)
	b, err = f.db.ReserveDispatchBatch(g, "fill", 2)
	if err != nil {
		t.Fatal(err)
	}
	outcome, stopped, err := f.db.ResolveStoppedDispatchBatchSlot(g, b)
	if err != nil || !stopped || Marshal(outcome["decision"]) != Marshal(decision) {
		t.Fatalf("terminal slot replay changed: %+v, %t, %v", outcome, stopped, err)
	}
	b, err = f.db.RecordDispatchBatchSlot(g, b, outcome, "MISSION_DECISION")
	if err != nil || b.StopReason != "MISSION_DECISION" || len(b.Results) != 1 {
		t.Fatalf("recovered batch did not terminate: %+v, %v", b, err)
	}
}

func TestDispatchBatchDisposesUnlinkedDecisionAfterPause(t *testing.T) {
	f, g := makeDispatchBatchFixture(t)
	f.grant = g
	task := f.admitReview(t, "review")
	worker := f.provision(t, "reviewer", "cdf1d9bf-8c0d-701a-b73e-1a5491ef8ea0", core.RoleReviewer)
	b, err := f.db.ReserveDispatchBatch(g, "fill", 2)
	if err != nil {
		t.Fatal(err)
	}
	decision, err := f.db.ContinueDelegatedNativeMissionWithProbe(g, b.NextSlot(), func(_ []string) (string, string, error) {
		return worker.NativeSessionID, "", nil
	})
	if err != nil || decision["action"] != "DISPATCH" || decision["task_id"] != task.ID {
		t.Fatalf("fixture expected an unlinked slot decision: %+v, %v", decision, err)
	}
	if _, err := f.db.db.Exec(`UPDATE missions SET dispatch_epoch=dispatch_epoch+2 WHERE id=?`, g.MissionID); err != nil {
		t.Fatal(err)
	}
	outcome, stopped, err := f.db.ResolveStoppedDispatchBatchSlot(g, b)
	got, _ := outcome["decision"].(map[string]any)
	if err != nil || !stopped || got["action"] != "WAIT" || got["dispatch"] != nil {
		t.Fatalf("stale unlinked decision was not resolved safely: %+v, %t, %v", got, stopped, err)
	}
	if state, err := f.db.StatusForProject(task.ID, g.ProjectID); err != nil || state["state"] != core.Ready {
		t.Fatalf("stale decision changed task state: %+v, %v", state, err)
	}
}
