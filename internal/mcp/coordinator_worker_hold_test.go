package mcp

import (
	"strings"
	"testing"

	"agent-harness/internal/store"
)

func TestCoordinatorWorkerDispatchHoldRequiresBoundGrantAndCompleteInput(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	mission, _, err := db.AdmitProjectTask("lab", "fixture objective", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	grant, err := db.IssueCoordinatorGrant("lab", mission.MissionID, "coordinator", 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	const read, update = "coordinator_worker_dispatch_hold", "coordinator_set_worker_dispatch_hold"
	args := map[string]any{"reservation_id": "fixture-worker", "expected_version": 0, "held": true}
	for _, srv := range []*Server{{Store: db, Project: "lab"}, {Store: db, Project: "lab", Coordinator: &grant}} {
		catalog, err := srv.dispatch("tools/list", nil)
		if err != nil || strings.Contains(store.Marshal(catalog), read) || strings.Contains(store.Marshal(catalog), update) {
			t.Fatalf("worker or planning grant exposed reviewer dispatch controls: %v, %v", catalog, err)
		}
		if _, err := callCoordinatorTaskFixture(t, srv, update, args); err == nil {
			t.Fatal("worker or planning grant changed a reviewer hold")
		}
	}
	forged := grant
	forged.NativeSocket, forged.CodexExecutable = "fixture.sock", "fixture.exe"
	srv := &Server{Store: db, Project: "lab", Coordinator: &forged}
	for _, incomplete := range []map[string]any{
		{"reservation_id": "fixture-worker", "held": true},
		{"reservation_id": "fixture-worker", "expected_version": 0},
		{"reservation_id": "fixture-worker", "expected_version": 0, "held": nil},
	} {
		if _, err := callCoordinatorTaskFixture(t, srv, update, incomplete); err == nil || !strings.Contains(err.Error(), "expected version, and held state") {
			t.Fatalf("incomplete input reached the store: %v", err)
		}
	}
	if _, err := callCoordinatorTaskFixture(t, srv, update, args); err == nil {
		t.Fatal("claimed dispatch bindings conferred mutation authority")
	}
	if _, err := callCoordinatorTaskFixture(t, srv, read, map[string]any{"reservation_id": "fixture-worker"}); err == nil {
		t.Fatal("claimed dispatch bindings conferred read authority")
	}
}
