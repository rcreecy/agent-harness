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
	if err != nil || completed != "MISSION_DECISION" || !strings.Contains(Marshal(outcome), `"action":"COMPLETE"`) {
		t.Fatalf("batch did not read back completion without a send: %+v, %v", outcome, err)
	}
	if _, err := s.RecordDispatchBatchSlot(grant, b, outcome, "MISSION_DECISION"); err != nil {
		t.Fatal(err)
	}
	if pending, _, err := s.CoordinatorPendingArtifactContinuations(grant); err != nil || len(pending) != 0 {
		t.Fatalf("terminal capacity result remained pending: %+v, %v", pending, err)
	}
}

func TestUnstartedArtifactCapacityRecoversAfterReplacement(t *testing.T) {
	s := openCoordinatorFixture(t)
	const project, coordinator, successor = "lab", "coordinator", "successor"
	for _, session := range []string{coordinator, successor} {
		if err := s.EnrollSessionForProject(session, project); err != nil {
			t.Fatal(err)
		}
	}
	target, observation := coordinatorArtifactHandoff(t, s, project, "writer")
	executable := artifactExecutableFixture(t)
	grant, err := s.IssueCoordinatorArtifactGrant(project, target.MissionID, coordinator, 0, 3, executable, "", executable, false)
	if err != nil {
		t.Fatal(err)
	}
	grant.WorkspaceWriters = true
	grant.WritableCodexProfile = t.TempDir()
	grant = issueNativeWorkerFixture(t, s, grant)
	evidence, err := s.CoordinatorAcceptArtifactForContinuation(grant, target, observation, func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	replacement := grant
	replacement.SessionID = successor
	replacement.MaxConcurrency = 2
	replacement = issueNativeWorkerFixture(t, s, replacement)
	checkFenced := func(grant CoordinatorGrant, reason string) {
		t.Helper()
		if pending, _, err := s.CoordinatorPendingArtifactContinuations(grant); err != nil || len(pending) != 0 {
			t.Fatalf("%s appeared recoverable in inventory: %+v, %v", reason, pending, err)
		}
		if _, err := s.CoordinatorAcceptedArtifact(grant, target.TaskID, target.Version, observation.Revision); err == nil {
			t.Fatalf("%s reached exact acceptance replay", reason)
		}
		if _, err := s.ReserveArtifactDispatchBatch(grant, evidence, grant.MaxConcurrency); err == nil {
			t.Fatalf("%s acquired a dispatch batch", reason)
		}
	}
	checkFenced(replacement, "mismatched capacity")
	replacement.MaxConcurrency = grant.MaxConcurrency
	replacement = issueNativeWorkerFixture(t, s, replacement)
	if _, err := s.ReserveArtifactDispatchBatch(grant, evidence, grant.MaxConcurrency); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("displaced grant reached its intent: %v", err)
	}
	want := PendingArtifactContinuation{TaskID: target.TaskID, Version: target.Version, Revision: observation.Revision,
		EvidenceID: evidence, CapacityLimit: grant.MaxConcurrency, UnstartedPriorGrant: true}
	if pending, more, err := s.CoordinatorPendingArtifactContinuations(replacement); err != nil || more || len(pending) != 1 || pending[0] != want {
		t.Fatalf("replacement could not discover exact prior intent: %+v, %t, %v", pending, more, err)
	}
	if got, err := s.CoordinatorAcceptedArtifact(replacement, target.TaskID, target.Version, observation.Revision); err != nil || got["evidence_id"] != evidence {
		t.Fatalf("replacement could not read the recorded acceptance: %+v, %v", got, err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER fixture_refuse_artifact_batch BEFORE INSERT ON mission_dispatch_batches
		BEGIN SELECT RAISE(ABORT,'fixture refused artifact batch'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReserveArtifactDispatchBatch(replacement, evidence, grant.MaxConcurrency); err == nil {
		t.Fatal("fixture did not interrupt the replacement reservation")
	}
	checkBinding := func(grant CoordinatorGrant, expectedEvents int) {
		t.Helper()
		var owner string
		var version, events int
		err := s.db.QueryRow(`SELECT coordinator_session_id,grant_version FROM committed_artifact_continuations WHERE evidence_id=?`, evidence).Scan(&owner, &version)
		if err != nil || owner != grant.SessionID || version != grant.Version {
			t.Fatalf("durable owner = %s/%d, want %s/%d: %v", owner, version, grant.SessionID, grant.Version, err)
		}
		err = s.db.QueryRow(`SELECT count(*) FROM events WHERE kind='ARTIFACT_CONTINUATION_REBOUND' AND task_id=?`, target.TaskID).Scan(&events)
		if err != nil || events != expectedEvents {
			t.Fatalf("rebind audit records = %d, want %d: %v", events, expectedEvents, err)
		}
	}
	checkBinding(grant, 0)
	if _, err := s.db.Exec(`DROP TRIGGER fixture_refuse_artifact_batch`); err != nil {
		t.Fatal(err)
	}
	batch, err := s.ReserveArtifactDispatchBatch(replacement, evidence, grant.MaxConcurrency)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := s.ReserveArtifactDispatchBatch(replacement, evidence, grant.MaxConcurrency)
	if err != nil || replay.NextSlot() != batch.NextSlot() {
		t.Fatalf("retry changed the original batch slot: %+v, %v", replay, err)
	}
	checkBinding(replacement, 1)
	next := issueNativeWorkerFixture(t, s, replacement)
	checkFenced(next, "previous reservation with zero recorded slots")
	checkBinding(replacement, 1)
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
	if err != nil || stopped != "MISSION_DECISION" || Marshal(outcome["decision"]) != Marshal(decision) {
		t.Fatalf("terminal slot replay changed: %+v, %s, %v", outcome, stopped, err)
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
	if err != nil || stopped != "MISSION_DECISION" || got["action"] != "WAIT" || got["dispatch"] != nil {
		t.Fatalf("stale unlinked decision was not resolved safely: %+v, %s, %v", got, stopped, err)
	}
	if state, err := f.db.StatusForProject(task.ID, g.ProjectID); err != nil || state["state"] != core.Ready {
		t.Fatalf("stale decision changed task state: %+v, %v", state, err)
	}
}

func TestUnlinkedSelectionCannotCrossTeamPauseAndResume(t *testing.T) {
	f, grant := makeDispatchBatchFixture(t)
	f.grant = grant
	worker := f.provision(t, "reviewer", workerFixtureUUID, core.RoleReviewer)
	if _, err := f.db.CoordinatorPublishTeamDefinition(grant, "dispatch-fixture", 0, []TeamStage{{
		ID: "review", Objective: "Review the fixture", Role: core.RoleReviewer, Gate: IndependentReviewGate,
	}}); err != nil {
		t.Fatal(err)
	}
	team, err := f.db.CoordinatorInstantiateTeam(grant, "team", TeamInstanceInput{
		Name: "team", DefinitionName: "dispatch-fixture", DefinitionVersion: 1, Objective: "Verify team steering",
	})
	if err != nil {
		t.Fatal(err)
	}
	task := team.Stages[0]
	batch, err := f.db.ReserveDispatchBatch(grant, "team-capacity", 2)
	if err != nil {
		t.Fatal(err)
	}
	slot := batch.NextSlot()
	probe := func(_ []string) (string, string, error) { return worker.NativeSessionID, "", nil }
	if decision, err := f.db.ContinueDelegatedNativeMissionWithProbe(grant, slot, probe); err != nil || decision["task_id"] != task.TaskID {
		t.Fatalf("team task selection was unconfirmed: %+v, %v", decision, err)
	}
	const legacy = "legacy-unlinked-selection"
	if _, err := f.db.db.Exec(`INSERT INTO idempotency(scope,request_id,payload_hash,response,created_at)
		SELECT scope,?,payload_hash,json_remove(response,'$.dispatch_policy_versions'),created_at
		FROM idempotency WHERE scope=? AND request_id=?`, legacy, "mission_continue/"+grant.MissionID, slot); err != nil {
		t.Fatal(err)
	}
	for version, state := range []string{core.MissionPaused, core.MissionActive} {
		if _, err := f.db.CoordinatorSetTeamState(grant, team.ID, version, state); err != nil {
			t.Fatal(err)
		}
	}
	for _, request := range []string{slot, legacy} {
		if _, _, _, err := f.db.ClaimAndQueueMissionDispatch(grant.ProjectID, task.TaskID, worker.NativeSessionID, task.Version, "obsolete",
			&grant, MissionDispatch{MissionID: grant.MissionID, RequestID: request, Coordinator: grant.SessionID}); err == nil ||
			!strings.Contains(err.Error(), "dispatch policy changed") {
			t.Fatalf("obsolete decision %s reached the resumed task: %v", request, err)
		}
	}
	outcome, stop, err := f.db.ResolveStoppedDispatchBatchSlot(grant, batch)
	if err != nil || stop != "" || !strings.Contains(Marshal(outcome), "TASK_DISPATCH_POLICY_CHANGED") {
		t.Fatalf("could not recover unlinked team slot: %+v, %q, %v", outcome, stop, err)
	}
	batch, err = f.db.RecordDispatchBatchSlot(grant, batch, outcome, stop)
	if err != nil || batch.StopReason != "" {
		t.Fatalf("obsolete selection stopped all work: %+v, %v", batch, err)
	}
	slot = batch.NextSlot()
	if decision, err := f.db.ContinueDelegatedNativeMissionWithProbe(grant, slot, probe); err != nil || decision["task_id"] != task.TaskID {
		t.Fatalf("team task did not become eligible in the next slot: %+v, %v", decision, err)
	}
	if _, _, _, err := f.db.ClaimAndQueueMissionDispatch(grant.ProjectID, task.TaskID, worker.NativeSessionID, task.Version, "current",
		&grant, MissionDispatch{MissionID: grant.MissionID, RequestID: slot, Coordinator: grant.SessionID}); err != nil {
		t.Fatalf("current decision could not claim the resumed task: %v", err)
	}
}
