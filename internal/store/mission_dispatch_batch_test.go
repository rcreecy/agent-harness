package store

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestAcceptedArtifactCapacityIntentSurvivesCompletionBeforeBatch(t *testing.T) {
	s := openCoordinatorFixture(t)
	const project, coordinator = "lab", "coordinator"
	if err := s.EnrollSessionForProject(coordinator, project); err != nil {
		t.Fatal(err)
	}
	target, observation := coordinatorArtifactHandoff(t, s, project, "writer")
	executable := artifactExecutableFixture(t)
	grant, err := s.IssueCoordinatorArtifactGrant(project, target.MissionID, coordinator, 0, 3, executable, "", executable, false)
	if err != nil {
		t.Fatal(err)
	}
	grant.WorkspaceWriters = true
	grant.WritableCodexProfile = filepath.Join(t.TempDir(), "private-profile")
	grant = issueNativeWorkerFixture(t, s, grant)
	if _, err := s.ReserveDispatchBatch(grant, ArtifactCapacityRequestID("absent"), 3); err == nil {
		t.Fatal("reserved capacity namespace accepted a request without acceptance")
	}
	drift := errors.New("fixture HEAD changed")
	if _, err := s.CoordinatorAcceptArtifactForContinuation(grant, target, observation, func() error { return drift }); !errors.Is(err, drift) {
		t.Fatalf("could not exercise acceptance rollback: %v", err)
	}
	if pending, _, err := s.CoordinatorPendingArtifactContinuations(grant); err != nil || len(pending) != 0 {
		t.Fatalf("rolled-back acceptance retained a capacity intent: %+v, %v", pending, err)
	}
	evidence, err := s.CoordinatorAcceptArtifactForContinuation(grant, target, observation, func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	request := ArtifactCapacityRequestID(evidence)
	if _, err := s.ReserveArtifactDispatchBatch(grant, evidence, 2); err == nil {
		t.Fatal("accepted capacity request permitted a different limit")
	}
	if _, err := s.db.Exec(`UPDATE missions SET status=? WHERE id=?`, core.MissionCompleted, grant.MissionID); err != nil {
		t.Fatal(err)
	}
	pending, more, err := s.CoordinatorPendingArtifactContinuations(grant)
	if err != nil || more || len(pending) != 1 || pending[0].EvidenceID != evidence || pending[0].CapacityLimit != 3 {
		t.Fatalf("completed mission lost its unstarted accepted batch: %+v, %v", pending, err)
	}
	b, err := s.ReserveArtifactDispatchBatch(grant, evidence, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReserveDispatchBatch(grant, request, 3); err == nil {
		t.Fatal("generic replay entered an accepted artifact batch")
	}
	outcome, completed, err := s.ResolveStoppedDispatchBatchSlot(grant, b)
	if err != nil || !completed || !strings.Contains(Marshal(outcome), `"action":"COMPLETE"`) {
		t.Fatalf("batch did not read back completion without a send: %+v, %v", outcome, err)
	}
	if _, err := s.RecordDispatchBatchSlot(grant, b, outcome, "MISSION_DECISION"); err != nil {
		t.Fatal(err)
	}
	if pending, _, err := s.CoordinatorPendingArtifactContinuations(grant); err != nil || len(pending) != 0 {
		t.Fatalf("terminal capacity result remained pending: %+v, %v", pending, err)
	}
}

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

func TestDispatchBatchKeepsLegacyStandalonePrefixReplay(t *testing.T) {
	f, grant := makeDispatchBatchFixture(t)
	batch, err := f.db.ReserveDispatchBatch(grant, "legacy", 1)
	if err != nil {
		t.Fatal(err)
	}
	request := ArtifactCapacityRequestID("legacy-before-prefix-reservation")
	if _, err := f.db.db.Exec(`UPDATE mission_dispatch_batches SET request_id=? WHERE project_id=? AND mission_id=? AND request_id=?`,
		request, grant.ProjectID, grant.MissionID, batch.RequestID); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	replay, err := f.db.ReserveDispatchBatch(grant, request, 1)
	if err != nil || replay.nonce != batch.nonce || replay.artifactEvidence != "" {
		t.Fatalf("legacy request lost its standalone replay: %+v, %v", replay, err)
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
