package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"agent-harness/internal/core"
)

func TestFreshSnapshotReviewerPinAndCapacity(t *testing.T) {
	f := newWorkerHoldFixture(t)
	f.grant.SnapshotReviewerProfile = t.TempDir()
	f.grant.ArtifactGitExecutable = coordinatorExecutableFixture(t)
	f.grant.MaxConcurrency = 1
	grant := issueNativeWorkerFixture(t, f.db, f.grant)
	input := AgentDefinitionInput{Role: core.RoleReviewer, Description: "Review the candidate", Instructions: "Review the exact pinned revision."}
	input.Runtime = core.ProfileRuntime{Provider: "openai", Model: "fixture-model", ReasoningEffort: "low"}
	profile, err := f.db.CoordinatorPublishAgentDefinition(grant, "reviewer", 0, input)
	if err != nil {
		t.Fatal(err)
	}
	admit := func(request string, pin *AgentDefinitionRef) (core.Task, error) {
		return f.db.CoordinatorAdmitTaskWithProfile(grant, request, "Review the fixture", IndependentReviewGate, core.RoleReviewer, nil, "", pin)
	}
	if _, err := admit("missing-profile", &AgentDefinitionRef{Name: profile.Name, Version: 99}); err == nil {
		t.Fatal("admitted a missing profile version")
	}
	if _, err := f.db.CoordinatorAdmitTaskWithProfile(grant, "wrong-role", "Implement the fixture", "TEST", core.RoleImplementation, nil, "", &profile.AgentDefinitionRef); err == nil {
		t.Fatal("admitted a reviewer profile for an implementation task")
	}
	task, err := admit("pinned-review", &profile.AgentDefinitionRef)
	if err != nil {
		t.Fatal(err)
	}
	input.Instructions = "Use new review instructions."
	input.Runtime.ReasoningEffort = "high"
	updated, err := f.db.CoordinatorPublishAgentDefinition(grant, profile.Name, profile.Version, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admit("pinned-review", &updated.AgentDefinitionRef); err == nil {
		t.Fatal("request replay changed the admitted profile version")
	}
	unpinned, err := admit("unpinned-review", nil)
	if err != nil {
		t.Fatal(err)
	}
	makeSnapshot := func(request string) Workspace {
		t.Helper()
		w, err := f.db.ReserveRevisionSnapshot(grant.ProjectID, grant.MissionID, "", "repo", "pool", strings.Repeat("a", 40), request)
		if err != nil {
			t.Fatal(err)
		}
		w, err = f.db.TransitionWorkspace(w, "PROVISIONING", "", "")
		if err != nil {
			t.Fatal(err)
		}
		w, err = f.db.RecordRevisionSnapshotDirectory(w, "fixture-identity")
		if err != nil {
			t.Fatal(err)
		}
		w, err = f.db.TransitionWorkspace(w, "READY", w.AdminID, "")
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	snapshot, peer := makeSnapshot("first-snapshot"), makeSnapshot("peer-snapshot")
	if _, err := f.db.ReserveFreshSnapshotReviewer(grant, "missing-pin", peer.ID, unpinned.ID, unpinned.Version); err == nil {
		t.Fatal("fresh reviewer reserved capacity without a task profile pin")
	}
	reservation, err := f.db.ReserveFreshSnapshotReviewer(grant, "fresh-review", snapshot.ID, task.ID, task.Version)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.RequireEnrolledRole(grant.ProjectID, "fresh-review", core.RoleReviewer); err == nil {
		t.Fatal("an unconfirmed reservation should have no enrolled reviewer")
	}
	if _, _, err := f.db.ReplaySnapshotReviewer(grant, "fresh-review", snapshot.ID, task.ID, task.Version); err == nil {
		t.Fatal("legacy provisioning replay accepted a fresh reviewer")
	}
	peerTask, err := admit("peer-review", &updated.AgentDefinitionRef)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ReserveFreshSnapshotReviewer(grant, "peer", peer.ID, peerTask.ID, peerTask.Version); !errors.Is(err, errAssignmentCapacity) {
		t.Fatalf("unattached reviewer did not consume the single slot: %v", err)
	}
	const discardedThread = "24681357-abcd-7abc-8abc-123456789abc"
	if _, err := f.db.FinishNativeWorker(grant, reservation.ID, NativeWorkerUnknown, discardedThread); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ReserveFreshSnapshotReviewer(grant, "peer", peer.ID, peerTask.ID, peerTask.Version); !errors.Is(err, errAssignmentCapacity) {
		t.Fatalf("uncertain reviewer lost its slot before archive: %v", err)
	}
	if reserved, err := f.db.ReserveSnapshotReviewerArchive(grant, reservation.ID, false); err != nil || !reserved {
		t.Fatalf("could not reserve an exact fixture archive: %t, %v", reserved, err)
	}
	if err := f.db.FinishSnapshotReviewerArchive(grant, reservation.ID); err != nil {
		t.Fatal(err)
	}
	reservation, err = f.db.ReserveFreshSnapshotReviewer(grant, "after-archive", snapshot.ID, task.ID, task.Version)
	if err != nil {
		t.Fatalf("verified archive did not release unattached capacity: %v", err)
	}
	required, err := f.db.FreshExecutionRuntime(grant, reservation.ID)
	if err != nil || required != profile.Runtime {
		t.Fatalf("fresh reservation lost its runtime pin: %+v, %v", required, err)
	}
	// Hold a second SQLite connection's write reservation during the first receipt attempt.
	ctx := context.Background()
	contender, err := sql.Open("sqlite", f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer contender.Close()
	writer, err := contender.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	released := make(chan error, 1)
	time.AfterFunc(70*time.Millisecond, func() {
		_, err := writer.ExecContext(ctx, "ROLLBACK")
		released <- err
	})
	observed, err := f.db.FinishFreshNativeWorker(grant, reservation.ID, NativeWorkerObserved, workerFixtureUUID, &required)
	if rollbackErr := <-released; rollbackErr != nil {
		t.Fatal(rollbackErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(grant, task.ID, observed.NativeSessionID, task.Version, "legacy"); err == nil {
		t.Fatal("legacy dispatch claimed a fresh-only reviewer")
	}
	var recordedRuntime string
	if err := f.db.db.QueryRow(`SELECT observed_runtime FROM fresh_writer_contexts WHERE reservation_id=?`, reservation.ID).Scan(&recordedRuntime); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.db.Exec(`UPDATE fresh_writer_contexts SET observed_runtime=NULL WHERE reservation_id=?`, reservation.ID); err != nil {
		t.Fatal(err)
	}
	render := func(core.Assignment, string, string, bool) string { return "exact source directive" }
	if _, _, _, err := f.db.ClaimFreshExecution(grant, observed, task.ID, task.Version, render); err == nil {
		t.Fatal("fresh claim bypassed the missing runtime observation")
	}
	if _, err := f.db.db.Exec(`UPDATE fresh_writer_contexts SET observed_runtime=? WHERE reservation_id=?`, recordedRuntime, reservation.ID); err != nil {
		t.Fatal(err)
	}
	assignment, outbox, directive, err := f.db.ClaimFreshExecution(grant, observed, task.ID, task.Version, render)
	if err != nil {
		t.Fatal(err)
	}
	// Exercise an old launch for which no digest was persisted.
	if _, err := f.db.db.Exec(`UPDATE fresh_writer_contexts SET start_directive_digest=NULL WHERE reservation_id=?`, reservation.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.db.Exec(`ALTER TABLE fresh_writer_contexts DROP COLUMN started_turn_id`); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	if _, err := f.db.FreshRecoveryTarget(grant, reservation.ID); err == nil {
		t.Fatal("pre-digest launch was eligible for recovery")
	}
	if _, err := f.db.db.Exec(`UPDATE fresh_writer_contexts SET start_directive_digest=? WHERE reservation_id=?`,
		freshExecutionDigest([]byte(directive)), reservation.ID); err != nil {
		t.Fatal(err)
	}
	pending, err := f.db.FreshRecoveryTarget(grant, reservation.ID)
	if err != nil || pending.DeliveryState != "PENDING" {
		t.Fatalf("initial recovered target: %+v, %v", pending, err)
	}
	if err := f.db.SetOutboxState(outbox, "UNKNOWN"); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	if err := f.db.RecordRecoveredFreshStart(grant, pending, fixtureInterruptTurn); err == nil {
		t.Fatal("stale pre-observation recovery target changed delivery state")
	}
	type receiptResult struct {
		status map[string]any
		err    error
	}
	workerReceipt := make(chan receiptResult, 1)
	project := grant.ProjectID
	go func() {
		status, err := f.db.AwaitFreshDirectiveReceipt(project, assignment, outbox, 3*time.Second)
		workerReceipt <- receiptResult{status, err}
	}()
	select {
	case result := <-workerReceipt:
		t.Fatalf("worker wait returned before the original receipt: %+v", result)
	case <-time.After(50 * time.Millisecond):
	}
	previousGrant := grant
	grant.Version++
	tx, err := f.db.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeCoordinatorGrant(tx, grant, "COORDINATOR_GRANT_ISSUED", "same reviewed runtime fixture"); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.FreshRecoveryTarget(previousGrant, reservation.ID); err == nil {
		t.Fatal("displaced grant retained fresh recovery authority")
	}
	target, err := f.db.FreshRecoveryTarget(grant, reservation.ID)
	if err != nil || target.Digest != freshExecutionDigest([]byte("exact source directive")) ||
		target.Assignment.ID != assignment.ID || target.DeliveryState != "UNKNOWN" {
		t.Fatalf("replacement grant did not load the original start intent: %+v, %v", target, err)
	}
	items, more, err := f.db.CoordinatorNativeAssignmentInventory(context.Background(), grant)
	if err != nil || more || len(items) != 1 || !items[0].StartReceiptUnconfirmed || items[0].ReservationID != reservation.ID {
		t.Fatalf("replacement coordinator could not discover the unresolved start: %+v, %v", items, err)
	}
	if err := f.db.RecordRecoveredFreshStart(grant, target, fixtureInterruptTurn); err != nil {
		t.Fatalf("could not recover the exact migrated submission: %v", err)
	}
	result := <-workerReceipt
	if result.err != nil || result.status["receipt_wait"] != "OBSERVED" || result.status["native_turn_id"] != fixtureInterruptTurn ||
		result.status["queued_message_id"] != fixtureInterruptTurn || result.status["receipt_digest"] == nil {
		t.Fatalf("waiting fresh worker did not observe the recovered original receipt: %+v", result)
	}
	waitContext, ok := result.status["task_context"].(DirectiveTaskContext)
	if !ok || waitContext.AgentDefinition == nil || *waitContext.AgentDefinition != profile || waitContext.SnapshotRevision != snapshot.BaseRevision {
		t.Fatalf("waiting fresh worker lost its original manifest: %+v", result)
	}
	foreignAssignment := assignment
	foreignAssignment.Generation++
	if _, err := f.db.AwaitFreshDirectiveReceipt(grant.ProjectID, foreignAssignment, outbox, 150*time.Millisecond); err == nil {
		t.Fatal("receipt wait exposed another assignment generation")
	}
	if _, err := f.db.AwaitFreshDirectiveReceipt("foreign", assignment, outbox, 150*time.Millisecond); err == nil {
		t.Fatal("receipt wait exposed another project")
	}
	if err := f.db.RecordRecoveredFreshStart(grant, target, workerFixtureUUID); err == nil {
		t.Fatal("recovery overwrote the acknowledged turn")
	}
	items, more, err = f.db.CoordinatorNativeAssignmentInventory(context.Background(), grant)
	if err != nil || more || len(items) != 1 || items[0].StartReceiptUnconfirmed || items[0].StartedTurnID != fixtureInterruptTurn {
		t.Fatalf("inventory did not reflect the recovered receipt: %+v, %v", items, err)
	}
	delivery, err := f.db.DirectiveStatusForWorker(grant.ProjectID, assignment, outbox)
	pinned, ok := delivery["task_context"].(DirectiveTaskContext)
	if err != nil || !ok || pinned.AgentDefinition == nil || *pinned.AgentDefinition != profile || pinned.SnapshotRevision != snapshot.BaseRevision ||
		delivery["receipt_kind"] != "native_turn" || delivery["native_turn_id"] != fixtureInterruptTurn || delivery["queued_message_id"] != fixtureInterruptTurn {
		t.Fatalf("review context did not preserve the original profile and revision: %+v, %v", delivery, err)
	}
}

func TestRuntimeProfilePinsDoNotMaskLegacyReviewWork(t *testing.T) {
	f := newWorkerHoldFixture(t)
	const reviewer = "12345678-abcd-7abc-8abc-123456789abc"
	executable := f.grant.CodexExecutable
	planning, err := f.db.IssueCoordinatorGrant(f.grant.ProjectID, f.grant.MissionID, f.grant.SessionID, f.grant.Version, f.grant.MaxConcurrency)
	if err != nil {
		t.Fatal(err)
	}
	f.grant = planning
	input := AgentDefinitionInput{Role: core.RoleReviewer, Description: "Exact runtime review", Instructions: "Review the pinned revision."}
	input.Runtime.Model = "fixture\nmodel"
	if _, err := f.db.CoordinatorPublishAgentDefinition(f.grant, "reviewer", 0, input); err == nil {
		t.Fatal("accepted a runtime selector containing a newline")
	}
	input.Runtime.Model = "fixture-model"
	profile, err := f.db.CoordinatorPublishAgentDefinition(f.grant, "reviewer", 0, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.CoordinatorAdmitTaskWithProfile(f.grant, "unsupported", "Review the output", "TEST", core.RoleReviewer,
		nil, "", &profile.AgentDefinitionRef); err == nil {
		t.Fatal("admitted a constrained profile on a gate without a fresh execution route")
	}
	direct, err := f.db.CoordinatorAdmitTaskWithProfile(f.grant, "direct", "Review the output", IndependentReviewGate, core.RoleReviewer,
		nil, "", &profile.AgentDefinitionRef)
	if err != nil {
		t.Fatal(err)
	}
	stages := []TeamStage{{
		ID: "review", Objective: "Review the output", Role: core.RoleReviewer, Gate: IndependentReviewGate, AgentDefinition: &profile.AgentDefinitionRef,
	}}
	stages[0].MaxReviewRepairs = 1
	if _, err := f.db.CoordinatorPublishTeamDefinition(f.grant, "repairs", 0, stages); err == nil {
		t.Fatal("published a constrained reviewer that cannot enter the snapshot repair route")
	}
	stages[0].MaxReviewRepairs = 0
	definition, err := f.db.CoordinatorPublishTeamDefinition(f.grant, "reviews", 0, stages)
	if err != nil {
		t.Fatal(err)
	}
	team, err := f.db.CoordinatorInstantiateTeam(f.grant, "team-review", TeamInstanceInput{
		Name: "review", DefinitionName: definition.Name, DefinitionVersion: definition.Version, Objective: "Review the output",
	})
	if err != nil {
		t.Fatal(err)
	}
	input.Runtime = core.ProfileRuntime{}
	unconstrained, err := f.db.CoordinatorPublishAgentDefinition(f.grant, "reviewer", profile.Version, input)
	if err != nil {
		t.Fatal(err)
	}
	stages[0].AgentDefinition, stages[0].FreshWorkspace = &unconstrained.AgentDefinitionRef, "READ_ONLY_SNAPSHOT"
	fresh, err := f.db.CoordinatorPublishTeamDefinition(f.grant, "snapshot-reviews", 0, stages)
	if err != nil {
		t.Fatal(err)
	}
	snapshotTeam, err := f.db.CoordinatorInstantiateTeam(f.grant, "snapshot-team-review", TeamInstanceInput{
		Name: "snapshot-review", DefinitionName: fresh.Name, DefinitionVersion: fresh.Version, Objective: "Review the exact snapshot",
	})
	if err != nil {
		t.Fatal(err)
	}
	f.grant.CodexExecutable = executable
	f.grant = issueNativeWorkerFixture(t, f.db, f.grant)
	f.provision(t, "reviewer", reviewer, core.RoleReviewer)
	peer := f.admitReview(t, "legacy-peer")
	for _, task := range []string{direct.ID, team.Stages[0].TaskID, snapshotTeam.Stages[0].TaskID} {
		var nativeRequired bool
		if err := f.db.db.QueryRow(`SELECT native_required FROM tasks WHERE id=?`, task).Scan(&nativeRequired); err != nil || !nativeRequired {
			t.Fatalf("planning-only admission did not preserve the task's future native route: %t, %v", nativeRequired, err)
		}
		if _, err := f.db.CoordinatorSetTaskPriority(f.grant, task, 1, 5); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(f.grant, task, reviewer, 2, "legacy-"+task); err == nil ||
			!strings.Contains(err.Error(), "requires a fresh execution") && !strings.Contains(err.Error(), "requires its pinned fresh workspace") {
			t.Fatalf("legacy claim did not reject constrained task %s: %v", task, err)
		}
	}
	tx, err := f.db.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	candidates, session, err := probeMissionRoutes(tx, f.grant, func(pool []string) (string, string, error) {
		if len(pool) == 1 && pool[0] == reviewer {
			return reviewer, "", nil
		}
		return "", "no worker", nil
	}, map[string]any{})
	if err != nil || session != reviewer || len(candidates) != 1 || candidates[0].ID != peer.ID {
		t.Fatalf("constrained tasks masked an eligible legacy peer: %+v, %q, %v", candidates, session, err)
	}
}
