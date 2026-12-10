package store

import (
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
)

func TestScratchWriterRequiresCurrentPoolAfterGrantRotation(t *testing.T) {
	f, grant := makeDispatchBatchFixture(t)
	db := f.db
	grant.WorkspacePrepareRoot = t.TempDir()
	grant.WorkspacePrepareBase = strings.Repeat("a", 40)
	grant.AllowScratchWorkspace = true
	grant = issueNativeWorkerFixture(t, db, grant)
	_, task, err := db.AdmitTaskForMission(grant.ProjectID, grant.MissionID, "Draft in approved scratch workspace",
		IndependentReviewGate, core.RoleImplementation, nil)
	if err != nil {
		t.Fatal(err)
	}
	w, err := db.CoordinatorReserveWorkspace(grant, "", "repo", "prepare-scratch", "SCRATCH_DIRECTORY")
	if err != nil {
		t.Fatal(err)
	}
	w, err = db.TransitionWorkspace(w, "PROVISIONING", "", "")
	if err != nil {
		t.Fatal(err)
	}
	w, err = db.RecordWorkspaceDirectory(w, "scratch-identity")
	if err != nil {
		t.Fatal(err)
	}
	w, err = db.TransitionWorkspace(w, "READY", w.AdminID, "")
	if err != nil {
		t.Fatal(err)
	}
	worker, err := db.ReserveWorkspaceWriter(grant, "scratch-worker", w.ID, task.ID, task.Version)
	if err != nil {
		t.Fatal(err)
	}
	const session = "ac0a93e2-7765-7062-85f5-969c8e486a4b"
	if _, err := db.FinishNativeWorker(grant, worker.ID, NativeWorkerObserved, session); err != nil {
		t.Fatal(err)
	}
	rotate := func(next CoordinatorGrant) CoordinatorGrant {
		t.Helper()
		next.Version++
		tx, err := db.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := writeCoordinatorGrant(tx, next, "COORDINATOR_GRANT_ISSUED", "fixture replacement on the same socket"); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		return next
	}
	replacement := grant
	replacement.AllowScratchWorkspace = false
	replacement = rotate(replacement)
	if _, _, err := db.CoordinatorUnassignedWriterForRecovery(replacement, worker.ID); err == nil {
		t.Fatal("replacement without scratch delegation adopted the worker")
	}
	replacement.AllowScratchWorkspace = true
	replacement.WorkspacePrepareRoot = t.TempDir()
	replacement = rotate(replacement)
	if _, _, err := db.CoordinatorUnassignedWriterForRecovery(replacement, worker.ID); err == nil {
		t.Fatal("replacement with a different pool adopted the worker")
	}
	replacement.WorkspacePrepareRoot = grant.WorkspacePrepareRoot
	replacement = rotate(replacement)
	prior, route, err := db.CoordinatorUnassignedWriterForRecovery(replacement, worker.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.AdoptUnassignedWriterWithLockHeld(replacement, prior, route); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := db.ClaimAndQueueDelegatedTaskDirective(replacement, task.ID, session, task.Version, "scratch-dispatch"); err != nil {
		t.Fatal(err)
	}
}

func TestPendingWorkspaceWriterRoutesOnlyAfterLastPrerequisite(t *testing.T) {
	f, grant := makeDispatchBatchFixture(t)
	db := f.db
	prerequisites := make([]core.Task, 2)
	for i := range prerequisites {
		_, task, err := db.AdmitTaskForMission(grant.ProjectID, grant.MissionID, "Prerequisite", "TEST", core.RoleCoordinator, nil)
		if err != nil {
			t.Fatal(err)
		}
		prerequisites[i] = task
	}
	_, next, err := db.AdmitTaskForMission(grant.ProjectID, grant.MissionID, "Write after both prerequisites", "TEST", core.RoleImplementation,
		[]string{prerequisites[0].ID, prerequisites[1].ID})
	if err != nil || next.State != core.Pending {
		t.Fatalf("dependent admission: %+v, %v", next, err)
	}
	w, err := db.ReserveWorktree(grant.ProjectID, grant.MissionID, "", "repo", "pool", strings.Repeat("a", 40), "prepare-next")
	if err != nil {
		t.Fatal(err)
	}
	w, err = db.TransitionWorkspace(w, "PROVISIONING", "", "")
	if err != nil {
		t.Fatal(err)
	}
	w, err = db.TransitionWorkspace(w, "READY", w.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReserveWorkspaceWriter(grant, "stale", w.ID, next.ID, next.Version+1); err == nil {
		t.Fatal("pending reservation accepted a stale task version")
	}
	reserved, err := db.ReserveWorkspaceWriter(grant, "next-writer", w.ID, next.ID, next.Version)
	if err != nil {
		t.Fatal(err)
	}
	const session = "ac0a93e2-7765-7062-85f5-969c8e486a4b"
	if _, err := db.FinishNativeWorker(grant, reserved.ID, NativeWorkerObserved, session); err != nil {
		t.Fatal(err)
	}
	assertHeld := func() {
		t.Helper()
		if ready, err := db.ReadyDelegatedNativeTasks(grant, next.ID, 1); err != nil || len(ready) != 0 {
			t.Fatalf("pending dependent entered dispatch selection: %+v, %v", ready, err)
		}
		if _, _, _, err := db.ClaimAndQueueDelegatedTaskDirective(grant, next.ID, session, next.Version, "try-early"); err == nil {
			t.Fatal("pending dependent entered the claim transaction")
		}
	}
	assertHeld()
	if _, _, err := db.CoordinatorUnassignedWriterForRecovery(grant, reserved.ID); err != nil {
		t.Fatalf("current writer reservation cannot be replayed: %v", err)
	}
	wrongRoute := issueNativeWorkerFixture(t, db, grant)
	if _, _, err := db.CoordinatorUnassignedWriterForRecovery(wrongRoute, reserved.ID); err == nil {
		t.Fatal("a different runtime socket could adopt the writer")
	}
	replacement := grant
	replacement.Version = wrongRoute.Version + 1
	tx, err := db.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := writeCoordinatorGrant(tx, replacement, "COORDINATOR_GRANT_ISSUED", "fixture matching route"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.CoordinatorUnassignedWriterForRecovery(grant, reserved.ID); err == nil {
		t.Fatal("a displaced grant could recover the writer")
	}
	prior, binding, err := db.CoordinatorUnassignedWriterForRecovery(replacement, reserved.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.WithDispatchLock(func() error {
		_, err := db.AdoptUnassignedWriterWithLockHeld(replacement, prior, binding)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	grant = replacement
	assertHeld()
	for i, task := range prerequisites {
		a, err := db.Claim(task.ID, grant.SessionID, task.Version)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Checkpoint(a, "fixture complete"); err != nil {
			t.Fatal(err)
		}
		evidence, err := db.SubmitEvidence(a, "TEST", "OBSERVED", "sha256:fixture")
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Accept(a, evidence); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			assertHeld()
		}
	}
	ready, err := db.ReadyDelegatedNativeTasks(grant, next.ID, 1)
	if err != nil || len(ready) != 1 || ready[0].Version != next.Version+1 {
		t.Fatalf("last acceptance did not release the same writer route: %+v, %v", ready, err)
	}
	if replay, found, err := db.ReplayWorkspaceWriter(grant, "next-writer", w.ID, next.ID, next.Version); err != nil || !found || replay.NativeSessionID != session {
		t.Fatalf("original provisioning replay changed after release: %+v, %v", replay, err)
	}
	if _, _, _, err := db.ClaimAndQueueDelegatedTaskDirective(grant, next.ID, session, next.Version, "use-stale-version"); err == nil {
		t.Fatal("pre-release task version could dispatch")
	}
	if _, _, _, err := db.ClaimAndQueueDelegatedTaskDirective(grant, next.ID, session, ready[0].Version, "use-released-version"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.CoordinatorUnassignedWriterForRecovery(grant, reserved.ID); err == nil {
		t.Fatal("assigned writer was eligible for never-assigned recovery")
	}
}

func TestWorkspaceWriterUncertaintyAndGrantRotationFence(t *testing.T) {
	f := newWorkerHoldFixture(t)
	grant := f.grant
	grant.WorkspaceWriters = true
	grant.AllowWriterInterrupt = true
	grant.AllowManagedGoalPause = true
	grant.WritableCodexProfile = filepath.Join(t.TempDir(), "private-profile")
	grant.ArtifactGitExecutable = grant.CodexExecutable
	grant = issueNativeWorkerFixture(t, f.db, grant)
	prepare := func(request string) (Workspace, core.Task) {
		t.Helper()
		_, task, err := f.db.AdmitTaskForMission(grant.ProjectID, grant.MissionID, request, "TEST", core.RoleImplementation, nil)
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
		return w, task
	}
	first, firstTask := prepare("first")
	peer, peerTask := prepare("peer")
	pending, err := f.db.ReserveWorkspaceWriter(grant, "first", first.ID, firstTask.ID, firstTask.Version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.FinishNativeWorker(grant, pending.ID, NativeWorkerUnknown, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ReserveWorkspaceWriter(grant, "first-again", first.ID, firstTask.ID, firstTask.Version); err == nil {
		t.Fatal("uncertain writer allowed a new effect for the same workspace")
	}
	reservation, err := f.db.ReserveWorkspaceWriter(grant, "peer", peer.ID, peerTask.ID, peerTask.Version)
	if err != nil {
		t.Fatal(err)
	}
	const nativePeer = "ac0a93e2-7765-7062-85f5-969c8e486a4b"
	if _, err := f.db.FinishNativeWorker(grant, reservation.ID, NativeWorkerObserved, nativePeer); err != nil {
		t.Fatal(err)
	}
	pools, err := f.db.MissionRuntimePools(grant, "route")
	if err != nil || len(pools) != 1 || len(pools[0]) != 1 || pools[0][0] != nativePeer {
		t.Fatalf("uncertainty blocked peer routing or selected wrong task: %v, %v", pools, err)
	}
	if _, err := f.db.TransitionWorkspace(first, "CLEANUP_PENDING", first.AdminID, ""); err == nil {
		t.Fatal("uncertain writer exposed workspace to cleanup")
	}
	calls := 0
	var acceptDuringInterrupt func()
	interrupt := func(_, thread, turn string) (nativecontrol.InterruptResult, error) {
		calls++
		if thread != nativePeer || turn != fixtureInterruptTurn {
			t.Fatalf("native interrupt received a different target: %s, %s", thread, turn)
		}
		acceptDuringInterrupt()
		return observedInterrupt(thread, turn), nil
	}
	approved := func() error { return nil }
	pauseCalls := 0
	var assertPauseFence func()
	pause := func(_, thread, objective string, budget int64) (nativecontrol.GoalEditResult, error) {
		pauseCalls++
		if thread != nativePeer || objective != "" || budget != 0 || assertPauseFence == nil {
			t.Fatalf("unexpected managed pause target or amendment: %q, %q, %d", thread, objective, budget)
		}
		assertPauseFence()
		return nativecontrol.GoalEditResult{State: nativecontrol.Observed, ThreadID: thread, Attempted: true}, nil
	}
	if _, err := f.db.CoordinatorPauseManagedWriterGoal(grant, reservation.ID, "unassigned-pause", approved, pause); err == nil || pauseCalls != 0 {
		t.Fatalf("unassigned managed writer reached the Goal adapter: %v", err)
	}
	if _, err := f.db.CoordinatorInterruptWriter(grant, reservation.ID, fixtureInterruptTurn, "unassigned", approved, interrupt); err == nil || calls != 0 {
		t.Fatalf("unassigned managed writer reached the native runtime: %v", err)
	}
	assignment, outbox, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(grant, peerTask.ID, nativePeer, peerTask.Version, "bound-route")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.db.Exec(`UPDATE workspace_native_writers SET assignment_id=NULL WHERE reservation_id=?`, reservation.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.CoordinatorInterruptWriter(grant, reservation.ID, fixtureInterruptTurn, "unbound", approved, interrupt); err == nil || calls != 0 {
		t.Fatalf("managed writer without the exact assignment binding reached the native runtime: %v", err)
	}
	if _, err := f.db.db.Exec(`UPDATE workspace_native_writers SET assignment_id=? WHERE reservation_id=?`, assignment.ID, reservation.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.db.SetOutboxSubmittedUnknown(outbox, "fixture-message"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.AcknowledgeDirectiveDelivery(grant.ProjectID, assignment.TaskID, assignment.ID, assignment.Generation,
		assignment.SessionID, outbox, "fixture-message", "sha256:fixture-receipt", "receipt"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.CheckpointForSession(grant.ProjectID, assignment, `{"fixture":"handoff"}`); err != nil {
		t.Fatal(err)
	}
	evidence, err := f.db.SubmitEvidence(assignment, "TEST", "OBSERVED", "sha256:fixture")
	if err != nil {
		t.Fatal(err)
	}
	unapproved := grant
	unapproved.AllowManagedGoalPause = false
	if _, err := f.db.CoordinatorPauseManagedWriterGoal(unapproved, reservation.ID, "not-delegated", approved, pause); err == nil || pauseCalls != 0 {
		t.Fatalf("existing grant without the new opt-in reached the Goal adapter: %v", err)
	}
	_, other, err := f.db.AdmitTaskForMission(grant.ProjectID, grant.MissionID, "unrelated", "TEST", core.RoleCoordinator, nil)
	if err != nil {
		t.Fatal(err)
	}
	claimScope := nativeGoalReconcileScope + grant.ProjectID
	if err := f.db.EnrollSessionForProject(claimScope, grant.ProjectID); err != nil {
		t.Fatal(err)
	}
	otherAssignment, err := f.db.ClaimIdempotent(other.ID, claimScope, other.Version, "pause-goal")
	if err != nil {
		t.Fatal(err)
	}
	assertPauseFence = func() {
		if err := f.db.Accept(assignment, evidence); err == nil || !strings.Contains(err.Error(), "unresolved Goal write") {
			t.Fatalf("acceptance raced the Goal pause reservation: %v", err)
		}
	}
	paused, err := f.db.CoordinatorPauseManagedWriterGoal(grant, reservation.ID, "pause-goal", approved, pause)
	if err != nil || paused.State != NativeWorkerObserved || pauseCalls != 1 {
		t.Fatalf("managed writer Goal pause was not recorded: %+v, %v", paused, err)
	}
	f.reopen(t)
	if replay, err := f.db.CoordinatorPauseManagedWriterGoal(grant, reservation.ID, "pause-goal", approved, pause); err != nil || !replay.Replayed || pauseCalls != 1 {
		t.Fatalf("Goal pause replay did not retain its original effect: %+v, %v", replay, err)
	}
	if _, err := f.db.Checkpoint(otherAssignment, `{"fixture":"unrelated"}`); err != nil {
		t.Fatal(err)
	}
	otherEvidence, err := f.db.SubmitEvidence(otherAssignment, "TEST", "OBSERVED", "sha256:unrelated")
	if err != nil {
		t.Fatal(err)
	}
	acceptDuringInterrupt = func() {
		if err := f.db.Accept(assignment, evidence); err == nil || !strings.Contains(err.Error(), "unresolved interruption") {
			t.Fatalf("acceptance raced the interrupt reservation: %v", err)
		}
		if err := f.db.Accept(otherAssignment, otherEvidence); err != nil {
			t.Fatalf("interruption fenced unrelated acceptance: %v", err)
		}
	}
	result, err := f.db.CoordinatorInterruptWriter(grant, reservation.ID, fixtureInterruptTurn, "interrupt", approved, interrupt)
	if err != nil || result.State != NativeWorkerObserved || result.ProvisionID != reservation.ID || calls != 1 {
		t.Fatalf("exact managed writer interruption was not recorded: %+v, %v", result, err)
	}
	f.reopen(t)
	if replay, err := f.db.CoordinatorInterruptWriter(grant, reservation.ID, fixtureInterruptTurn, "interrupt", approved, interrupt); err != nil || !replay.Replayed || calls != 1 {
		t.Fatalf("managed writer interruption did not replay durably: %+v, %v", replay, err)
	}
	if state, err := f.db.AssignmentTaskState(grant.ProjectID, assignment); err != nil || state != core.Verifying {
		t.Fatalf("managed writer interruption changed ownership: %s, %v", state, err)
	}
	if err := f.db.Accept(assignment, evidence); err != nil {
		t.Fatalf("confirmed interruption still fenced acceptance: %v", err)
	}
	legacy := grant
	legacy.WorkspaceWriters = false
	legacy.MaxConcurrency = 1
	legacy = issueNativeWorkerFixture(t, f.db, legacy)
	if _, err := f.db.ReserveNativeWorker(legacy, "legacy", core.RoleImplementation); err == nil {
		t.Fatal("legacy grant opened a primary checkout writer over an outstanding workspace obligation")
	}
	if _, _, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(grant, peerTask.ID, nativePeer, peerTask.Version, "stale-route"); err == nil {
		t.Fatal("displaced workspace grant dispatched after rotation")
	}
}
