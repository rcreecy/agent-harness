package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	expired, err := f.db.AwaitFreshDirectiveReceipt(grant.ProjectID, assignment, outbox, 150*time.Millisecond)
	if err != nil || expired["receipt_wait"] != "EXPIRED" || expired["state"] != "PENDING" || expired["queued_message_id"] != nil {
		t.Fatalf("pending writer receipt wait changed the original delivery: %+v, %v", expired, err)
	}
	if _, err := f.db.AwaitFreshDirectiveReceipt(grant.ProjectID, assignment, outbox, MaxFreshReceiptWait+time.Second); err == nil {
		t.Fatal("unbounded fresh receipt wait permitted")
	}
	waiting := make(chan error, 1)
	go func() {
		_, err := f.db.AwaitFreshDirectiveReceipt(grant.ProjectID, assignment, outbox, 3*time.Second)
		waiting <- err
	}()
	select {
	case err := <-waiting:
		t.Fatalf("writer receipt wait ended before restore fence: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if _, err := f.db.db.Exec(`INSERT INTO runtime_state(key,value) VALUES('restore_pending','1')`); err != nil {
		t.Fatal(err)
	}
	if err := <-waiting; err == nil || !strings.Contains(err.Error(), "restore custody") {
		t.Fatalf("pending fresh receipt wait bypassed new restore fence: %v", err)
	}
	if _, err := f.db.db.Exec(`DELETE FROM runtime_state WHERE key='restore_pending'`); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RecordFreshExecutionStart(observed.ID, outbox, fixtureInterruptTurn); err != nil {
		t.Fatal(err)
	}
	delivery, err := f.db.AwaitFreshDirectiveReceipt(grant.ProjectID, assignment, outbox, 150*time.Millisecond)
	if err != nil || delivery["receipt_wait"] != "OBSERVED" || delivery["native_turn_id"] != fixtureInterruptTurn || delivery["receipt_digest"] == nil {
		t.Fatalf("fresh writer wait lost its exact receipt: %+v, %v", delivery, err)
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

func TestFreshWriterCrossMissionRotationPreservesSharedCapacity(t *testing.T) {
	t.Run("shared slots", func(t *testing.T) { testFreshWriterManagedRotation(t, 4, false) })
	t.Run("aggregate attempts", func(t *testing.T) { testFreshWriterManagedRotation(t, 3, false) })
	t.Run("unknown legacy scope", func(t *testing.T) { testFreshWriterManagedRotation(t, 4, true) })
}

func testFreshWriterManagedRotation(t *testing.T, total int, legacyFirst bool) {
	f := newWorkerHoldFixture(t)
	grant := f.grant
	grant.WorkspaceWriters, grant.AllowWorkspaceCapture, grant.AllowTeamArtifactAdmission = true, true, true
	grant.WritableCodexProfile = filepath.Join(t.TempDir(), "private-profile")
	grant.ArtifactGitExecutable = grant.CodexExecutable
	grant.SnapshotReviewerProfile = grant.WritableCodexProfile
	grant.WorkspacePrepareRoot = t.TempDir()
	grant.WorkspacePrepareBase = strings.Repeat("a", 40)
	grant.MaxProvisionAttempts = 3
	grant.IntegrationTarget = "refs/heads/agent-harness/first"
	grant = issueNativeWorkerFixture(t, f.db, grant)
	if _, err := f.db.SetProjectConcurrency(grant.ProjectID, 1, 2); err != nil {
		t.Fatal(err)
	}
	profile, err := f.db.CoordinatorPublishAgentDefinition(grant, "concurrent-fixture", 0,
		AgentDefinitionInput{Role: core.RoleImplementation, Description: "Implement fixture", Instructions: "Write scoped fixture."})
	if err != nil {
		t.Fatal(err)
	}
	prepare := func(g CoordinatorGrant, request string) (Workspace, core.Task) {
		t.Helper()
		task, err := f.db.CoordinatorAdmitTaskWithArtifact(g, request, "Implement scoped fixture", CommittedArtifactGate, core.RoleImplementation, nil, "", &profile.AgentDefinitionRef,
			&TeamStageArtifact{Path: request + ".go", ExpectedSHA256: strings.Repeat("a", 64)})
		if err != nil {
			t.Fatal(err)
		}
		w, err := f.db.ReserveWorktree(g.ProjectID, g.MissionID, "", "repo", g.WorkspacePrepareRoot, strings.Repeat("a", 40), request)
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
		return w, task
	}
	launchPrepared := func(g CoordinatorGrant, request, session, turn string, w Workspace, task core.Task) (NativeWorkerReservation, core.Assignment, string) {
		t.Helper()
		reservation, err := f.db.ReserveFreshWriter(g, request, w.ID, task.ID, task.Version)
		if err != nil {
			t.Fatal(err)
		}
		reservation, err = f.db.FinishNativeWorker(g, reservation.ID, NativeWorkerObserved, session)
		if err != nil {
			t.Fatal(err)
		}
		a, outbox, _, err := f.db.ClaimFreshExecution(g, reservation, task.ID, task.Version, func(core.Assignment, string, string, bool) string { return "fixture directive" })
		if err != nil {
			t.Fatal(err)
		}
		if err := f.db.RecordFreshExecutionStart(reservation.ID, outbox, turn); err != nil {
			t.Fatal(err)
		}
		return reservation, a, outbox
	}
	start := func(g CoordinatorGrant, request, session, turn string) (NativeWorkerReservation, core.Assignment, string) {
		t.Helper()
		w, task := prepare(g, request)
		return launchPrepared(g, request, session, turn, w, task)
	}
	peer, _, err := f.db.AdmitProjectTask(grant.ProjectID, "Independent peer", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	member, err := f.db.SetCoordinatorProjectReadMembership(grant, 0, []string{peer.MissionID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.RotateMission(grant, peer.MissionID, "unapproved", member.Revision); err == nil {
		t.Fatal("unapproved rotation")
	}
	if err := f.db.AuthorizeMissionRotation(grant, member.Revision, []RotationMission{{MissionID: grant.MissionID, IntegrationTarget: grant.IntegrationTarget}, {MissionID: peer.MissionID, IntegrationTarget: "refs/heads/agent-harness/FIRST"}}, 3); err == nil {
		t.Fatal("aliased target authorized")
	}
	if err := f.db.AuthorizeMissionRotation(grant, member.Revision, []RotationMission{{MissionID: grant.MissionID, IntegrationTarget: grant.IntegrationTarget}, {MissionID: peer.MissionID, IntegrationTarget: "refs/heads/agent-harness/second"}}, total); err != nil {
		t.Fatal(err)
	}
	rotate := func(g CoordinatorGrant, mission, request string) CoordinatorGrant {
		t.Helper()
		receipt, err := f.db.RotateMission(g, mission, request, 1)
		if err != nil {
			t.Fatal(err)
		}
		next, err := f.db.CoordinatorGrant(g.ProjectID)
		if err != nil || next.Version != receipt.GrantVersion {
			t.Fatal("rotation not current", err)
		}
		replay, err := f.db.RotateMission(next, mission, request, 1)
		if err != nil || replay != receipt {
			t.Fatal("receipt not recoverable", err)
		}
		return next
	}
	failedWorkspace, failedTask := prepare(grant, "failed")
	failed, err := f.db.ReserveFreshWriter(grant, "failed", failedWorkspace.ID, failedTask.ID, failedTask.Version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.db.FinishNativeWorker(grant, failed.ID, NativeWorkerFailedDefinite, ""); err != nil {
		t.Fatal(err)
	}
	if legacyFirst {
		w, _ := prepare(grant, "legacy-first")
		legacy, err := f.db.CoordinatorAdmitTask(grant, "legacy-task", "Legacy unbounded edit", "TEST", core.RoleImplementation, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.ReserveWorkspaceWriter(grant, "legacy-first", w.ID, legacy.ID, legacy.Version); err != nil {
			t.Fatal(err)
		}
		next := rotate(grant, peer.MissionID, "legacy-peer")
		w, task := prepare(next, "peer-bounded")
		work, err := f.db.CoordinatorFreshWork(next, true, false)
		if err != nil || len(work.Tasks) != 0 || len(work.Blocked) != 1 || work.Blocked[0].Cause != "SHARED_GIT_SCOPE_UNCONFIRMED" {
			t.Fatalf("legacy scope not fenced: %+v %v", work, err)
		}
		if _, err := f.db.ReserveFreshWriter(next, "peer-bounded", w.ID, task.ID, task.Version); !errors.Is(err, errSharedGitScopeUnconfirmed) {
			t.Fatalf("legacy scope bypass: %v", err)
		}
		return
	}
	firstWorker, first, firstOutbox := start(grant, "first", workerFixtureUUID, fixtureInterruptTurn)
	if _, err := f.db.db.Exec(`CREATE TRIGGER fail_rotation BEFORE INSERT ON events WHEN NEW.kind='COORDINATOR_PROJECT_READ_MEMBERSHIP_CHANGED' BEGIN SELECT RAISE(ABORT,'fixture rollback'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.RotateMission(grant, peer.MissionID, "rotate-peer", 1); err == nil {
		t.Fatal("rotation bypassed atomic write")
	}
	if current, err := f.db.CoordinatorGrant(grant.ProjectID); err != nil || current != grant {
		t.Fatal("failed rotation changed authority", err)
	}
	if _, err := f.db.db.Exec(`DROP TRIGGER fail_rotation`); err != nil {
		t.Fatal(err)
	}
	next := rotate(grant, peer.MissionID, "rotate-peer")
	if _, err := f.db.FreshRecoveryTarget(next, firstWorker.ID); err == nil {
		t.Fatal("peer grant acquired original recovery authority")
	}
	if err := f.db.ValidateCoordinatorGrant(grant); err == nil {
		t.Fatal("old grant remained current")
	}
	const peerSession = "b0000000-0000-4000-8000-000000000001"
	const peerTurn = "b0000000-0000-4000-8000-000000000002"
	conflict, err := f.db.CoordinatorAdmitTaskWithArtifact(next, "overlap", "Competing path", CommittedArtifactGate, core.RoleImplementation, nil, "", &profile.AgentDefinitionRef,
		&TeamStageArtifact{Path: "FIRST.go", ExpectedSHA256: strings.Repeat("b", 64)})
	if err != nil {
		t.Fatal(err)
	}
	prefixConflict, err := f.db.CoordinatorAdmitTaskWithArtifact(next, "prefix-overlap", "Competing directory path", CommittedArtifactGate, core.RoleImplementation, nil, "", &profile.AgentDefinitionRef,
		&TeamStageArtifact{Path: "first.go/child.go", ExpectedSHA256: strings.Repeat("c", 64)})
	if err != nil {
		t.Fatal(err)
	}
	peerWorkspace, peerTask := prepare(next, "second")
	work, err := f.db.CoordinatorFreshWork(next, true, false)
	if err != nil || work.State != "READY" || len(work.Tasks) != 1 || work.Tasks[0].TaskID != peerTask.ID || len(work.Blocked) != 2 {
		t.Fatalf("shared path fence did not preserve independent work: %+v %v", work, err)
	}
	blockedPaths := map[string]string{}
	for _, block := range work.Blocked {
		if block.Cause != "SHARED_GIT_PATH_HELD" {
			t.Fatalf("unexpected conflict cause: %+v", block)
		}
		blockedPaths[block.TaskID] = block.ConflictPath
	}
	if blockedPaths[conflict.ID] != "FIRST.go" || blockedPaths[prefixConflict.ID] != "first.go/child.go" {
		t.Fatalf("conflict projection failed to report exact current paths: %+v", blockedPaths)
	}
	legacy, err := f.db.CoordinatorAdmitTask(next, "legacy-peer-task", "Legacy unbounded edit", "TEST", core.RoleImplementation, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ReserveWorkspaceWriter(next, "legacy-peer", peerWorkspace.ID, legacy.ID, legacy.Version); !errors.Is(err, errSharedGitScopeUnconfirmed) {
		t.Fatalf("legacy candidate bypass: %v", err)
	}
	beforeConflict, err := f.db.CoordinatorNativeWorkerProvisionBudget(next)
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range []core.Task{conflict, prefixConflict} {
		if _, err := f.db.ReserveFreshWriter(next, "denied-"+task.ID, peerWorkspace.ID, task.ID, task.Version); err == nil || !strings.Contains(err.Error(), "shared Git path") {
			t.Fatalf("overlapping cross-mission reservation was permitted: %v", err)
		}
	}
	if after, err := f.db.CoordinatorNativeWorkerProvisionBudget(next); err != nil || after != beforeConflict {
		t.Fatalf("refused conflict changed provisioning budget: %+v -> %+v, %v", beforeConflict, after, err)
	}
	peerWorker, _, _ := launchPrepared(next, "second", peerSession, peerTurn, peerWorkspace, peerTask)
	view, err := f.db.ProjectSnapshot(grant.ProjectID)
	if err != nil || view.AssignmentCapacity["live_assignments"] != 2 {
		t.Fatal("cross-mission live capacity was not shared", err)
	}
	w, task := prepare(next, "third")
	_, err = f.db.ReserveFreshWriter(next, "third", w.ID, task.ID, task.Version)
	if total == 4 && !errors.Is(err, errAssignmentCapacity) || total == 3 && (err == nil || !strings.Contains(err.Error(), "provisioning attempt budget exhausted")) {
		t.Fatal("third reservation bypassed shared limit", err)
	}
	back := rotate(next, grant.MissionID, "rotate-back")
	f.reopen(t)
	if budget, err := f.db.CoordinatorNativeWorkerProvisionBudget(back); err != nil || budget.Used != 2 || budget.Remaining != total-3 {
		t.Fatal("rotation refunded provision", budget, err)
	}
	if view, err := f.db.MissionRotationView(back); err != nil || view.TotalBudget.Used != 3 || view.TotalBudget.Remaining != total-3 {
		t.Fatal("shared budget lost", view, err)
	}
	if _, err := f.db.RotateMission(back, peer.MissionID, "rotate-peer", 1); err == nil {
		t.Fatal("displaced receipt could replay")
	}
	if _, err := f.db.FreshRecoveryTarget(back, peerWorker.ID); err == nil {
		t.Fatal("rotated grant acquired peer recovery authority")
	}
	target, err := f.db.FreshRecoveryTarget(back, firstWorker.ID)
	if err != nil || target.Assignment.ID != first.ID || target.OutboxID != firstOutbox || target.StartedTurnID != fixtureInterruptTurn {
		t.Fatal("original receipt was not recoverable after rotation", err)
	}
	view, err = f.db.ProjectSnapshot(grant.ProjectID)
	if err != nil || view.AssignmentCapacity["live_assignments"] != 2 {
		t.Fatal("rotation changed occupied slots", err)
	}
	root := t.TempDir()
	backup, restored := filepath.Join(root, "backup.db"), filepath.Join(root, "restored.db")
	if err := f.db.Backup(backup); err != nil {
		t.Fatal(err)
	}
	if err := Restore(backup, restored); err != nil {
		t.Fatal(err)
	}
	restoredStore, err := Open(restored)
	if err != nil {
		t.Fatal(err)
	}
	defer restoredStore.Close()
	if _, err := restoredStore.RotateMission(back, peer.MissionID, "restored", 1); err == nil {
		t.Fatal("restore-pending grant rotated")
	}
	if total == 4 {
		// A settled native turn with a still-unaccepted capture must keep the
		// peer conflict fenced until exact acceptance closes that obligation.
		if _, err := f.db.CompleteNativeHandoff(NativeHandoff{ProjectID: back.ProjectID, Assignment: first, OutboxID: firstOutbox,
			QueueID: fixtureInterruptTurn, Payload: "fixture completed", Kind: CommittedArtifactGate, Outcome: "PASS", Digest: "sha256:" + strings.Repeat("a", 64)}); err != nil {
			t.Fatal(err)
		}
		target, err := f.db.CommittedArtifactTarget(back.ProjectID, first.TaskID)
		if err != nil {
			t.Fatal(err)
		}
		source, err := f.db.CoordinatorWorkspaceCaptureSource(back, firstWorker.WorkspaceID, first.TaskID, target.Version)
		if err != nil {
			t.Fatal(err)
		}
		capture, err := f.db.ReserveCoordinatorWorkspaceArtifactCapture(back, source, strings.Repeat("b", 40))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.db.ConfirmCoordinatorWorkspaceArtifactCapture(back, source.Workspace, capture, &WorkspaceCaptureObservation{Worker: source.Worker, TurnID: fixtureInterruptTurn}); err != nil {
			t.Fatal(err)
		}
		next = rotate(back, peer.MissionID, "observe-unaccepted-scope")
		work, err := f.db.CoordinatorFreshWork(next, true, false)
		held := map[string]bool{}
		for _, block := range work.Blocked {
			if block.Cause == "SHARED_GIT_PATH_HELD" {
				held[block.TaskID] = true
			}
		}
		if err != nil || !held[conflict.ID] || len(held) != 2 {
			t.Fatalf("unaccepted capture released peer Git scope: %+v %v", work, err)
		}
		back = rotate(next, firstWorker.MissionID, "accept-first")
		observation := CommittedArtifactObservation{Revision: capture.Revision, Path: capture.Path, SHA256: capture.SHA256, Size: 1}
		if _, err := f.db.CoordinatorAcceptCommittedArtifact(back, target, observation, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
		next = rotate(back, peer.MissionID, "observe-released-scope")
		work, err = f.db.CoordinatorFreshWork(next, true, false)
		released := false
		for _, item := range work.Tasks {
			released = released || item.TaskID == conflict.ID
		}
		if err != nil || !released {
			t.Fatalf("accepted settled capture did not release peer scope: %+v %v", work, err)
		}
		for _, block := range work.Blocked {
			if block.Cause == "SHARED_GIT_PATH_HELD" {
				t.Fatalf("settled and accepted prior scope remained held: %+v", block)
			}
		}
		back = rotate(next, firstWorker.MissionID, "finish-scope-fixture")
	}
	if _, err := f.db.SetCoordinatorProjectReadMembership(back, 1, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.RotateMission(back, peer.MissionID, "revoked", 2); err == nil {
		t.Fatal("revoked membership allowed rotation")
	}
	if budget, err := f.db.CoordinatorNativeWorkerProvisionBudget(back); err != nil || budget.Used != 2 || budget.Remaining != total-3 {
		t.Fatal("membership revocation refunded budget", budget, err)
	}
	if _, err := f.db.IssueCoordinatorGrant(back.ProjectID, peer.MissionID, back.SessionID, back.Version, 2); err != nil {
		t.Fatal(err)
	}
	replacement, err := f.db.CoordinatorGrant(back.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if view, err := f.db.MissionRotationView(replacement); err != nil || view != nil {
		t.Fatal("ordinary replacement inherited rotation", view, err)
	}

}
