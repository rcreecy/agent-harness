package store

import (
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
)

func TestNativeInterruptDiagnosticsReadsLegacyDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnrollSessionForProjectRole("legacy-coordinator", "legacy", core.RoleCoordinator); err != nil {
		s.Close()
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DROP TABLE native_turn_interrupts`); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()
	readOnly, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer readOnly.Close()
	report, err := readOnly.ReconcileReport("legacy", "")
	if err != nil || report["unresolved_native_interrupts"] != 0 {
		t.Fatalf("legacy read-only report failed: %v, %v", report, err)
	}
}

func TestNativeInterruptDispositionClearsDiagnosticsWithoutPermittingResubmission(t *testing.T) {
	f := newWorkerHoldFixture(t)
	grant := f.grant
	worker := f.provision(t, "reviewer", workerFixtureUUID, core.RoleReviewer)
	peer := f.provision(t, "peer", "a2345678-abcd-7abc-8abc-000000000001", core.RoleReviewer)
	const request = "uncertain-interruption"
	interrupt := func(_, thread, turn string) (nativecontrol.InterruptResult, error) {
		return nativecontrol.InterruptResult{State: nativecontrol.Unknown, Attempted: true, ThreadID: thread, TurnID: turn,
			Reason: "interrupt_write_unconfirmed"}, nil
	}
	if _, err := f.db.InterruptNativeTurn(grant, request, worker.NativeSessionID, fixtureInterruptTurn, interrupt); err != nil {
		t.Fatal(err)
	}
	// A cooperative mutation can choose its legacy idempotency scope. Its
	// record must have no effect on the operator-only interruption ledger.
	forgedScope := "native-interrupt-disposition/v1/" + Marshal([2]string{grant.ProjectID, grant.MissionID})
	if _, err := f.db.db.Exec(`INSERT INTO idempotency(scope,request_id,payload_hash,response,created_at) VALUES(?,?,?,?,?)`,
		forgedScope, request, "cooperative-claim", `{}`, "fixture"); err != nil {
		t.Fatal(err)
	}
	pool, err := f.db.UnassignedBoundNativeWorkers(grant, core.RoleReviewer)
	if err != nil || len(pool) != 1 || pool[0] != peer.NativeSessionID {
		t.Fatalf("uncertain worker or peer incorrectly routed: %v, %v", pool, err)
	}
	if err := f.db.PauseDispatch(); err != nil {
		t.Fatal(err)
	}
	generation, err := f.db.DispatchGeneration()
	if err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	report, err := f.db.ReconcileReport(grant.ProjectID, "")
	if err != nil || report["unresolved_native_interrupts"] != 1 || report["action"] != "MANUAL_RECONCILE_REQUIRED" {
		t.Fatalf("unresolved result missing from report: %v, %v", report, err)
	}
	items := report["unresolved_native_interrupt_items"].([]map[string]string)
	if len(items) != 1 || items[0]["turn_id"] != fixtureInterruptTurn || items[0]["request_id"] != request {
		t.Fatalf("missing exact reconciliation target: %v", items)
	}
	pending, _, err := f.db.CoordinatorInterruptions(grant)
	if err != nil || len(pending) != 1 || pending[0].RequestID != request || pending[0].CurrentAssignment != nil {
		t.Fatalf("coordinator readback of unassigned interruption: %+v, %v", pending, err)
	}
	if err := f.db.ResumeDispatchWithManifest(grant.ProjectID, grant.SessionID, generation, nil); err == nil ||
		!strings.Contains(err.Error(), "unresolved native interruptions") {
		t.Fatalf("resumed before reconciliation: %v", err)
	}
	const reason = "operator checked native state and recorded the remaining uncertainty"
	if _, err := f.db.ReconcileNativeInterrupt(grant.ProjectID, grant.MissionID, worker.NativeSessionID, fixtureSecondInterruptTurn, request, reason); err == nil {
		t.Fatal("reconciliation accepted a different turn")
	}
	disposition, err := f.db.ReconcileNativeInterrupt(grant.ProjectID, grant.MissionID, worker.NativeSessionID, fixtureInterruptTurn, request, reason)
	if err != nil || disposition.State != "RECONCILED_UNKNOWN" || disposition.PriorState != "UNKNOWN" {
		t.Fatalf("unexpected disposition: %+v, %v", disposition, err)
	}
	replay, err := f.db.ReconcileNativeInterrupt(grant.ProjectID, grant.MissionID, worker.NativeSessionID, fixtureInterruptTurn, request, reason)
	if err != nil || replay != disposition {
		t.Fatalf("disposition replay changed the record: %+v, %v", replay, err)
	}
	if _, err := f.db.InterruptNativeTurn(grant, "repeat-interruption", worker.NativeSessionID, fixtureInterruptTurn,
		func(_, _, _ string) (nativecontrol.InterruptResult, error) {
			t.Fatal("disposition permitted another interruption")
			return nativecontrol.InterruptResult{}, nil
		}); err == nil {
		t.Fatal("disposed turn was no longer fenced")
	}
	report, err = f.db.ReconcileReport(grant.ProjectID, "")
	if err != nil || report["unresolved_native_interrupts"] != 0 {
		t.Fatalf("disposed result still in report: %v, %v", report, err)
	}
	disposed, _, err := f.db.CoordinatorInterruptions(grant)
	if err != nil || len(disposed) != 0 {
		t.Fatalf("disposed uncertainty remained in coordinator recovery: %+v, %v", disposed, err)
	}
	if err := f.db.ResumeDispatchWithManifest(grant.ProjectID, grant.SessionID, generation, nil); err != nil {
		t.Fatal(err)
	}
}
