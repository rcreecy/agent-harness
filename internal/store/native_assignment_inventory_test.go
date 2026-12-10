package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent-harness/internal/core"
)

func TestPriorWriterObservationRequiresExactRuntimeRoute(t *testing.T) {
	f, grant := makeDispatchBatchFixture(t)
	db := f.db
	_, task, err := db.AdmitTaskForMission(grant.ProjectID, grant.MissionID, "write the fixture", "TEST", core.RoleImplementation, nil)
	if err != nil {
		t.Fatal(err)
	}
	w, err := db.ReserveWorktree(grant.ProjectID, grant.MissionID, "", "repo", "pool", strings.Repeat("a", 40), "prepare")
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
	worker, err := db.ReserveWorkspaceWriter(grant, "writer", w.ID, task.ID, task.Version)
	if err != nil {
		t.Fatal(err)
	}
	const session = "ac0a93e2-7765-7062-85f5-969c8e486a4b"
	if _, err := db.FinishNativeWorker(grant, worker.ID, NativeWorkerObserved, session); err != nil {
		t.Fatal(err)
	}
	a, _, _, err := db.ClaimAndQueueDelegatedTaskDirective(grant, task.ID, session, task.Version, "dispatch")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ socket, profile, session string }{
		{filepath.Join(t.TempDir(), "other.sock"), grant.WritableCodexProfile, ""},
		{grant.NativeSocket, filepath.Join(t.TempDir(), "other-profile"), ""},
		{grant.NativeSocket, grant.WritableCodexProfile, session},
	} {
		previous := grant
		grant.Version++
		grant.NativeSocket, grant.WritableCodexProfile = tc.socket, tc.profile
		tx, err := db.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if err := writeCoordinatorGrant(tx, grant, "COORDINATOR_GRANT_ISSUED", "fixture matching route"); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		items, more, err := db.CoordinatorNativeAssignmentInventory(context.Background(), grant)
		if err != nil || more || len(items) != 1 || items[0].CurrentGrant || items[0].AssignmentID != a.ID || items[0].PriorWriterSession != tc.session {
			t.Fatalf("prior workspace route: %+v, %v", items, err)
		}
		if _, _, err := db.CoordinatorNativeAssignmentInventory(context.Background(), previous); err == nil {
			t.Fatal("displaced grant retained observation authority")
		}
	}
}

func TestNativeAssignmentInventorySeparatesCurrentAndDisplacedOwners(t *testing.T) {
	f := newWorkerHoldFixture(t)
	grant := f.grant
	worker := f.provision(t, "native-reviewer", "ac0a93e2-7765-7062-85f5-969c8e486a4b", core.RoleReviewer)
	_, task, err := f.db.AdmitTaskForMission(grant.ProjectID, grant.MissionID, "review the fixture", IndependentReviewGate, core.RoleReviewer, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, outbox, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(grant, task.ID, worker.NativeSessionID, task.Version, "review-task")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.SetOutboxSubmittedUnknown(outbox, "native-queue"); err != nil {
		t.Fatal(err)
	}
	_, peer, err := f.db.AdmitProjectTaskForRole("other-project", "unrelated", "TEST", core.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.EnrollSessionForProjectRole("foreign-reviewer", "other-project", core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Claim(peer.ID, "foreign-reviewer", peer.Version); err != nil {
		t.Fatal(err)
	}
	check := func(g CoordinatorGrant, current bool) {
		t.Helper()
		items, more, err := f.db.CoordinatorNativeAssignmentInventory(context.Background(), g)
		if err != nil || more || len(items) != 1 || items[0].CurrentGrant != current || items[0].ReservationID != worker.ID ||
			items[0].AssignmentID != a.ID || items[0].TaskID != task.ID || items[0].Generation != a.Generation || items[0].Role != core.RoleReviewer ||
			items[0].DeliveryState != "SUBMITTED_UNKNOWN" {
			t.Fatalf("native assignment inventory: %+v, %v", items, err)
		}
	}
	check(grant, true)
	items, _, err := f.db.CoordinatorNativeAssignmentInventory(context.Background(), grant)
	if err != nil || len(items) != 1 {
		t.Fatalf("assignment timestamp unavailable: %+v, %v", items, err)
	}
	if _, err := time.Parse(time.RFC3339Nano, items[0].AssignedAt); err != nil {
		t.Fatalf("invalid recorded assignment timestamp: %q", items[0].AssignedAt)
	}
	if _, err := f.db.db.Exec(`UPDATE assignments SET created_at=? WHERE id=?`, strings.Repeat("x", 64), a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.db.Exec(`UPDATE sessions SET status='RETIRED' WHERE id=?`, worker.NativeSessionID); err != nil {
		t.Fatal(err)
	}
	items, _, err = f.db.CoordinatorNativeAssignmentInventory(context.Background(), grant)
	if err != nil || len(items) != 1 || items[0].Enrollment != core.SessionRetired || items[0].AssignmentID != a.ID || items[0].AssignedAt != "" {
		t.Fatalf("lost enrollment hid existing ownership: %+v, %v", items, err)
	}
	replacement := issueNativeWorkerFixture(t, f.db, grant)
	check(replacement, false)
	if _, _, err := f.db.CoordinatorNativeAssignmentInventory(context.Background(), grant); err == nil {
		t.Fatal("displaced grant retained access to native assignment inventory")
	}
}
