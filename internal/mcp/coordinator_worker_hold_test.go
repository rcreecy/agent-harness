package mcp

import (
	"strings"
	"testing"

	"agent-harness/internal/store"
)

func TestCoordinatorReviewerInterruptRejectsUnboundOrIncompleteCalls(t *testing.T) {
	const name = "coordinator_interrupt_reviewer"
	args := map[string]any{"reservation_id": "reservation", "turn_id": "turn", "request_id": "request"}
	calls := 0
	interrupt := func(reservation, turn, request string) (store.NativeInterruptAttempt, error) {
		calls++
		return store.NativeInterruptAttempt{ProvisionID: reservation, TurnID: turn, RequestID: request}, nil
	}
	ordinary := store.CoordinatorGrant{ProjectID: "lab", NativeSocket: "fixture.sock"}
	for _, srv := range []Server{{Project: "lab"}, {Project: "lab", Coordinator: &ordinary, InterruptReviewer: interrupt}} {
		if _, err := callCoordinatorTaskFixture(t, &srv, name, args); err == nil || calls != 0 {
			t.Fatalf("unbound request reached the callback: %v", err)
		}
	}
	delegated := ordinary
	delegated.AllowReviewerInterrupt = true
	srv := &Server{Project: "lab", Coordinator: &delegated, InterruptReviewer: interrupt}
	for _, invalid := range []map[string]any{
		{"reservation_id": "reservation", "request_id": "request"},
		{"reservation_id": "reservation", "turn_id": "turn", "request_id": "request", "session_id": "arbitrary"},
	} {
		if _, err := callCoordinatorTaskFixture(t, srv, name, invalid); err == nil || calls != 0 {
			t.Fatalf("invalid input reached the callback: %v", err)
		}
	}
	if _, err := callCoordinatorTaskFixture(t, srv, name, args); err != nil || calls != 1 {
		t.Fatalf("valid delegated request did not reach its callback: %v", err)
	}
}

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
