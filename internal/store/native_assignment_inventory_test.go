package store

import (
	"context"
	"testing"

	"agent-harness/internal/core"
)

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
	if _, err := f.db.db.Exec(`UPDATE sessions SET status='RETIRED' WHERE id=?`, worker.NativeSessionID); err != nil {
		t.Fatal(err)
	}
	items, _, err := f.db.CoordinatorNativeAssignmentInventory(context.Background(), grant)
	if err != nil || len(items) != 1 || items[0].Enrollment != core.SessionRetired || items[0].AssignmentID != a.ID {
		t.Fatalf("lost enrollment hid existing ownership: %+v, %v", items, err)
	}
	replacement := issueNativeWorkerFixture(t, f.db, grant)
	check(replacement, false)
	if _, _, err := f.db.CoordinatorNativeAssignmentInventory(context.Background(), grant); err == nil {
		t.Fatal("displaced grant retained access to native assignment inventory")
	}
}
