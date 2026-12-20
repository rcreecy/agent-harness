package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestFreshWriterReservationTransfersCapacityAndPinsContext(t *testing.T) {
	f := newWorkerHoldFixture(t)
	grant := f.grant
	grant.WorkspaceWriters, grant.AllowWorkspaceCapture, grant.AllowTeamArtifactAdmission = true, true, true
	grant.WritableCodexProfile = filepath.Join(t.TempDir(), "private-profile")
	grant.ArtifactGitExecutable = grant.CodexExecutable
	grant = issueNativeWorkerFixture(t, f.db, grant)
	if _, err := f.db.SetProjectConcurrency(grant.ProjectID, 1, 1); err != nil {
		t.Fatal(err)
	}
	input := AgentDefinitionInput{Role: core.RoleImplementation, Description: "Implement the fixture", Instructions: "Use the original task instructions."}
	profile, err := f.db.CoordinatorPublishAgentDefinition(grant, "fresh-fixture", 0, input)
	if err != nil {
		t.Fatal(err)
	}
	workflow, err := f.db.CoordinatorPublishTeamDefinition(grant, "fresh-flow", 0, []TeamStage{{
		ID: "implement", Role: core.RoleImplementation, Objective: "Implement the fixture", Gate: CommittedArtifactGate,
		AgentDefinition: &profile.AgentDefinitionRef, Artifact: &TeamStageArtifact{Path: "calculator.go", ExpectedSHA256: strings.Repeat("a", 64)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	prepare := func(request string) (Workspace, TeamStageTask) {
		t.Helper()
		team, err := f.db.CoordinatorInstantiateTeam(grant, request, TeamInstanceInput{Name: request, DefinitionName: workflow.Name,
			DefinitionVersion: workflow.Version, Objective: "Verify the fresh execution reservation"})
		if err != nil {
			t.Fatal(err)
		}
		w, err := f.db.ReserveWorktree(grant.ProjectID, grant.MissionID, "", "repo", "pool", strings.Repeat("a", 40), request)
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
		return w, team.Stages[0]
	}
	workspace, task := prepare("first")
	peerWorkspace, peer := prepare("peer")
	if _, err := f.db.ReserveFreshWriter(grant, "stale", workspace.ID, task.TaskID, task.Version+1); err == nil {
		t.Fatal("a stale task version could reserve a native effect")
	}
	type reserveResult struct {
		worker NativeWorkerReservation
		err    error
	}
	results := make(chan reserveResult, 2)
	start := make(chan struct{})
	for range 2 {
		go func() {
			<-start
			var worker NativeWorkerReservation
			err := f.db.WithDispatchLock(func() error {
				var err error
				worker, err = f.db.ReserveFreshWriter(grant, "fresh", workspace.ID, task.TaskID, task.Version)
				return err
			})
			results <- reserveResult{worker: worker, err: err}
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first.err != nil || second.err != nil || first.worker.ID == "" || first.worker.ID != second.worker.ID || first.worker.Fresh == second.worker.Fresh {
		t.Fatalf("concurrent requests did not share one fresh reservation: %+v, %+v", first, second)
	}
	pending := first.worker
	f.reopen(t)
	if _, err := f.db.ReserveFreshWriter(grant, "peer", peerWorkspace.ID, peer.TaskID, peer.Version); !errors.Is(err, errAssignmentCapacity) {
		t.Fatalf("pending fresh writer did not persistently occupy capacity: %v", err)
	}
	if _, _, err := f.db.ReplayWorkspaceWriter(grant, "fresh", workspace.ID, task.TaskID, task.Version); err == nil {
		t.Fatal("fresh reservation replay accepted through legacy provisioning")
	}
	replay, found, err := f.db.ReplayFreshWriter(grant, "fresh", workspace.ID, task.TaskID, task.Version)
	if err != nil || !found || replay.ID != pending.ID || replay.Fresh {
		t.Fatalf("unexpected replay: %+v, %v, %v", replay, found, err)
	}
	input.Instructions = "Use changed instructions."
	if _, err := f.db.CoordinatorPublishAgentDefinition(grant, profile.Name, 1, input); err != nil {
		t.Fatal(err)
	}
	observed, err := f.db.FinishNativeWorker(grant, pending.ID, NativeWorkerObserved, workerFixtureUUID)
	if err != nil {
		t.Fatal(err)
	}
	if pool, err := f.db.UnassignedBoundNativeWorkersForTask(grant, core.RoleImplementation, task.TaskID); err != nil || len(pool) != 0 {
		t.Fatalf("fresh worker entered legacy pool: %v, %v", pool, err)
	}
	if _, _, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(grant, task.TaskID, workerFixtureUUID, task.Version, "legacy"); err == nil {
		t.Fatal("legacy dispatch could claim a fresh-only worker")
	}
	if _, err := f.db.db.Exec(`CREATE TRIGGER fresh_intent_fault BEFORE UPDATE OF start_directive_digest ON fresh_writer_contexts
		BEGIN SELECT RAISE(ABORT,'fixture start intent failure'); END`); err != nil {
		t.Fatal(err)
	}
	render := func(core.Assignment, string, string, bool) string { return "fixture first directive" }
	if _, _, _, err := f.db.ClaimFreshExecution(grant, observed, task.TaskID, task.Version, render); err == nil {
		t.Fatal("claim committed without the first-send intent")
	}
	if unclaimed, err := f.db.FreshAllocationUnclaimed(grant, observed); err != nil || !unclaimed {
		t.Fatalf("failed claim did not preserve the original allocation: %t, %v", unclaimed, err)
	}
	if _, err := f.db.db.Exec(`DROP TRIGGER fresh_intent_fault`); err != nil {
		t.Fatal(err)
	}
	assignment, outbox, directive, err := f.db.ClaimFreshExecution(grant, observed, task.TaskID, task.Version, render)
	if err != nil || assignment.Generation != 1 {
		t.Fatalf("claim could not transfer its own prelaunch capacity: %+v, %v", assignment, err)
	}
	if target, err := f.db.FreshRecoveryTarget(grant, observed.ID); err != nil || target.Assignment.ID != assignment.ID ||
		target.OutboxID != outbox || target.Digest != freshExecutionDigest([]byte(directive)) || target.DeliveryState != "PENDING" {
		t.Fatalf("claim did not atomically bind the exact first-send intent: %+v, %v", target, err)
	}
	status, err := f.db.DirectiveStatusForWorker(grant.ProjectID, assignment, outbox)
	pinned, ok := status["task_context"].(DirectiveTaskContext)
	if err != nil || !ok || pinned.AgentDefinition == nil || *pinned.AgentDefinition != profile ||
		pinned.Execution == nil || pinned.Execution.Workflow != workflow.Name || pinned.Execution.BaseRevision != workspace.BaseRevision {
		t.Fatalf("worker lost its frozen profile, workflow or base: %+v, %v", status, err)
	}
	checkInventory := func(profileStatus, slot string, want AgentDefinitionRef) {
		t.Helper()
		items, more, err := f.db.CoordinatorNativeAssignmentInventory(context.Background(), grant)
		if err != nil || more || len(items) != 1 || items[0].AssignmentID != assignment.ID ||
			items[0].Profile != want || items[0].ProfileStatus != profileStatus || items[0].ExecutionSlot != slot {
			t.Fatalf("inventory lost fresh custody, profile or slot disposition: %+v, %v", items, err)
		}
	}
	checkInventory("PINNED", "HELD", profile.AgentDefinitionRef)
	var originalDigest string
	if err := f.db.db.QueryRow(`SELECT digest FROM fresh_writer_contexts WHERE reservation_id=?`, pending.ID).Scan(&originalDigest); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.db.Exec(`UPDATE fresh_writer_contexts SET digest=? WHERE reservation_id=?`, "sha256:"+strings.Repeat("0", 64), pending.ID); err != nil {
		t.Fatal(err)
	}
	checkInventory("UNCONFIRMED", "HELD", AgentDefinitionRef{})
	if _, err := f.db.db.Exec(`UPDATE fresh_writer_contexts SET digest=? WHERE reservation_id=?`, originalDigest, pending.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ReserveFreshWriter(grant, "peer", peerWorkspace.ID, peer.TaskID, peer.Version); !errors.Is(err, errAssignmentCapacity) {
		t.Fatalf("binding the fresh assignment released live capacity early: %v", err)
	}
	if _, err := f.db.db.Exec(`UPDATE fresh_writer_contexts SET generation=2 WHERE reservation_id=?`, pending.ID); err != nil {
		t.Fatal(err)
	}
	status, err = f.db.DirectiveStatusForWorker(grant.ProjectID, assignment, outbox)
	if err != nil || status["task_context_status"] != "UNAVAILABLE" || status["task_context"] != nil {
		t.Fatalf("invalid fresh manifest fell back to mutable context: %+v, %v", status, err)
	}
	if _, err := f.db.db.Exec(`UPDATE fresh_writer_contexts SET generation=1 WHERE reservation_id=?`, pending.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RecordFreshExecutionStart(observed.ID, outbox, fixtureInterruptTurn); err != nil {
		t.Fatal(err)
	}
	checkApprovalFixtureAudit(t, f, grant, observed.ID, workerFixtureUUID, fixtureInterruptTurn)
	if _, err := f.db.CompleteNativeHandoff(NativeHandoff{
		ProjectID: grant.ProjectID, Assignment: assignment, OutboxID: outbox, QueueID: fixtureInterruptTurn,
		Payload: "Fixture handoff", Kind: CommittedArtifactGate, Outcome: "PASS", Digest: "sha256:" + strings.Repeat("a", 64),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ReserveFreshWriter(grant, "peer", peerWorkspace.ID, peer.TaskID, peer.Version); !errors.Is(err, errAssignmentCapacity) {
		t.Fatalf("a handoff claim alone released live capacity: %v", err)
	}
	target, err := f.db.CommittedArtifactTarget(grant.ProjectID, task.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	source, err := f.db.CoordinatorWorkspaceCaptureSource(grant, workspace.ID, task.TaskID, target.Version)
	if err != nil {
		t.Fatal(err)
	}
	capture, err := f.db.ReserveCoordinatorWorkspaceArtifactCapture(grant, source, strings.Repeat("b", 40))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.ConfirmCoordinatorWorkspaceArtifactCapture(grant, workspace, capture, nil); err == nil {
		t.Fatal("fresh capture finalized without its native turn")
	}
	observation := CommittedArtifactObservation{Revision: capture.Revision, Path: capture.Path, SHA256: capture.SHA256, Size: 1}
	if _, err := f.db.CoordinatorAcceptCommittedArtifact(grant, target, observation, func() error { return nil }); err == nil {
		t.Fatal("fresh artifact accepted before capture settlement")
	}
	if _, err := f.db.ReserveFreshWriter(grant, "peer", peerWorkspace.ID, peer.TaskID, peer.Version); !errors.Is(err, errAssignmentCapacity) {
		t.Fatalf("preserved ref without native quiescence released live capacity: %v", err)
	}
	if err := f.db.ConfirmCoordinatorWorkspaceArtifactCapture(grant, workspace, capture, &WorkspaceCaptureObservation{
		Worker: source.Worker, TurnID: workerFixtureUUID,
	}); err == nil {
		t.Fatal("a different observed turn settled the writer slot")
	}
	if err := f.db.ConfirmCoordinatorWorkspaceArtifactCapture(grant, workspace, capture, &WorkspaceCaptureObservation{
		Worker: source.Worker, TurnID: fixtureInterruptTurn,
	}); err != nil {
		t.Fatal(err)
	}
	if binding, err := f.db.CommittedArtifactTarget(grant.ProjectID, task.TaskID); err != nil || binding.Assignment.ID != assignment.ID {
		t.Fatalf("execution settlement released custody or accepted the task: %+v, %v", binding, err)
	}
	checkInventory("PINNED", "RELEASED", profile.AgentDefinitionRef)
	next, err := f.db.ReserveFreshWriter(grant, "peer", peerWorkspace.ID, peer.TaskID, peer.Version)
	if err != nil || !next.Fresh {
		t.Fatalf("a preserved, quiescent writer could not free a slot: %+v, %v", next, err)
	}
	if _, err := f.db.FinishNativeWorker(grant, next.ID, NativeWorkerUnknown, ""); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	replay, found, err = f.db.ReplayFreshWriter(grant, "peer", peerWorkspace.ID, peer.TaskID, peer.Version)
	if err != nil || !found || replay.State != NativeWorkerUnknown || replay.Fresh || replay.ID != next.ID {
		t.Fatalf("unknown launch was lost on restart: %+v, %v", replay, err)
	}
	if _, err := f.db.ReserveFreshWriter(grant, "new-request", peerWorkspace.ID, peer.TaskID, peer.Version); err == nil {
		t.Fatal("unknown launch allowed a second writer reservation")
	}
	if _, err := f.db.CoordinatorAcceptCommittedArtifact(grant, target, observation, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if audit, err := f.db.CoordinatorApprovalAudit(grant); err != nil || len(audit.Entries) != 6 {
		t.Fatalf("accepted task lost approval fixture history: %+v %v", audit, err)
	}
	if recorded, found, err := f.db.CoordinatorWorkspaceCaptureRecord(grant, workspace.ID, task.TaskID, assignment.ID, assignment.Generation); err != nil || !found || recorded.State != "PRESERVED" || recorded.Revision != capture.Revision {
		t.Fatalf("accepted capture record: %+v %v %v", recorded, found, err)
	}
	if _, found, err := f.db.CoordinatorWorkspaceCaptureRecord(grant, workspace.ID, task.TaskID, assignment.ID, assignment.Generation+1); err == nil || found {
		t.Fatal("wrong generation exposed capture")
	}
	if _, found, err := f.db.CoordinatorWorkspaceCaptureRecord(grant, workspace.ID, task.TaskID, "foreign-assignment", assignment.Generation); err == nil || found {
		t.Fatal("wrong assignment exposed capture")
	}
	foreign := grant
	foreign.ProjectID = "foreign"
	if _, found, err := f.db.CoordinatorWorkspaceCaptureRecord(foreign, workspace.ID, task.TaskID, assignment.ID, assignment.Generation); err == nil || found {
		t.Fatal("foreign grant exposed capture")
	}
	// Simulate an accepted capture preserved by the historical replay path.
	if _, err := f.db.db.Exec(`UPDATE fresh_writer_contexts SET settled_turn_id=NULL WHERE reservation_id=?`, pending.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.db.Exec(`UPDATE workspace_candidates SET state='PENDING',verified_at=NULL WHERE workspace_id=?`, workspace.ID); err != nil {
		t.Fatal(err)
	}
	if pending, err := f.db.FreshWriterSettlementPending(grant, capture); err != nil || pending {
		t.Fatalf("historical acceptance requires native observation on replay: %v, %v", pending, err)
	}
	if err := f.db.ConfirmCoordinatorWorkspaceArtifactCapture(grant, workspace, capture, nil); err != nil {
		t.Fatal(err)
	}
	var unsettled bool
	if err := f.db.db.QueryRow(`SELECT settled_turn_id IS NULL FROM fresh_writer_contexts WHERE reservation_id=?`, pending.ID).Scan(&unsettled); err != nil || !unsettled {
		t.Fatalf("historical replay fabricated settlement: %v, %v", unsettled, err)
	}
	if _, recorded, found, err := f.db.CoordinatorWorkspaceCaptureReplay(grant, workspace.ID, task.TaskID, target.Version); err != nil || !found || recorded.State != "PRESERVED" {
		t.Fatalf("historical accepted capture replay: %+v, %v, %v", recorded, found, err)
	}
}
