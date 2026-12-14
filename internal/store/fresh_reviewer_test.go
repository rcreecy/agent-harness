package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestFreshSnapshotReviewerPinAndCapacity(t *testing.T) {
	f := newWorkerHoldFixture(t)
	f.grant.SnapshotReviewerProfile = t.TempDir()
	f.grant.ArtifactGitExecutable = coordinatorExecutableFixture(t)
	f.grant.MaxConcurrency = 1
	grant := issueNativeWorkerFixture(t, f.db, f.grant)
	input := AgentDefinitionInput{Role: core.RoleReviewer, Description: "Review the candidate", Instructions: "Review the exact pinned revision."}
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
	observed, err := f.db.FinishNativeWorker(grant, reservation.ID, NativeWorkerObserved, workerFixtureUUID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(grant, task.ID, observed.NativeSessionID, task.Version, "legacy"); err == nil {
		t.Fatal("legacy dispatch claimed a fresh-only reviewer")
	}
	assignment, outbox, _, err := f.db.ClaimFreshExecution(grant, observed, task.ID, task.Version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.db.Exec(`ALTER TABLE fresh_writer_contexts DROP COLUMN started_turn_id`); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	if _, err := f.db.FreshRecoveryTarget(grant, reservation.ID); err == nil {
		t.Fatal("pre-digest launch was eligible for recovery")
	}
	if err := f.db.RecordFreshStartIntent(grant, reservation.ID, outbox, "exact source directive"); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RecordFreshStartIntent(grant, reservation.ID, outbox, "changed directive"); err == nil {
		t.Fatal("fresh start intent could be overwritten")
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
