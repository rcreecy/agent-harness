package store

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
)

func TestNativeTaskRepairAllowsOneFreshGeneration(t *testing.T) {
	f := newWorkerHoldFixture(t)
	worker := f.provision(t, "reviewer", workerFixtureUUID, core.RoleReviewer)
	peer := f.provision(t, "peer", "d2345678-abcd-7abc-8abc-123456789abc", core.RoleReviewer)
	task := f.admitReview(t, "review")
	a, outbox, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(f.grant, task.ID, worker.NativeSessionID, task.Version, "first-claim")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.SetOutboxSubmittedUnknown(outbox, "old-queue"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.InterruptNativeTurn(f.grant, "uncertain", worker.NativeSessionID, fixtureInterruptTurn,
		func(_, thread, turn string) (nativecontrol.InterruptResult, error) {
			return nativecontrol.InterruptResult{State: nativecontrol.Unknown, Attempted: true, ThreadID: thread, TurnID: turn}, nil
		}); err != nil {
		t.Fatal(err)
	}
	recovery, err := f.db.RecoverStaleAssignment(f.grant.ProjectID, task.ID, a.Generation, "operator verified stopped writer")
	if err != nil || recovery["state"] != core.Blocked {
		t.Fatalf("quarantine: %+v, %v", recovery, err)
	}
	version := recovery["version"].(int)
	const reason = " operator checked checkout and native delivery; authorize one safe retry"
	repair := func(outboxID, requestID string, version, generation int) (map[string]any, error) {
		return f.db.AuthorizeNativeTaskRepair(f.grant.ProjectID, task.ID, outboxID, requestID, reason, version, generation)
	}
	if _, err := repair(outbox, "repair", version, a.Generation); err == nil {
		t.Fatal("unresolved delivery authorized retry")
	}
	if _, err := f.db.ReconcileUnknownOutbox(f.grant.ProjectID, outbox, "disposition", "operator resolved external effects"); err != nil {
		t.Fatal(err)
	}
	if _, err := repair(outbox, "repair", version, a.Generation); err == nil {
		t.Fatal("enabled dispatch permitted repair")
	}
	if err := f.db.PauseDispatch(); err != nil {
		t.Fatal(err)
	}
	if _, err := repair(outbox, "repair", version, a.Generation); err == nil {
		t.Fatal("unresolved interrupt authorized repair")
	}
	if _, err := f.db.ReconcileNativeInterrupt(f.grant.ProjectID, f.grant.MissionID, worker.NativeSessionID,
		fixtureInterruptTurn, "uncertain", "operator checked turn disposition"); err != nil {
		t.Fatal(err)
	}
	if _, err := repair("different-outbox", "repair", version, a.Generation); err == nil {
		t.Fatal("wrong directive authorized repair")
	}
	if _, err := repair(outbox, "repair", version-1, a.Generation); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("stale version changed repair: %v", err)
	}
	authorized, err := repair(outbox, "repair", version, a.Generation)
	if err != nil || authorized["state"] != core.Ready {
		t.Fatalf("explicit native repair: %+v, %v", authorized, err)
	}
	// Earlier binaries allowed these user-supplied IDs for generic repairs.
	const legacyID = reviewRepairRequestPrefix + "legacy"
	if _, err := f.db.db.Exec(`UPDATE native_task_repairs SET request_id=? WHERE outbox_id=?`, legacyID, outbox); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	replay, err := repair(outbox, legacyID, version, a.Generation)
	var normalized map[string]any
	if normalizeErr := json.Unmarshal([]byte(Marshal(authorized)), &normalized); err != nil || normalizeErr != nil || !reflect.DeepEqual(normalized, replay) {
		t.Fatalf("repair replay changed outcome: %+v, %v", replay, err)
	}
	generation, err := f.db.DispatchGeneration()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.ResumeDispatchWithManifest(f.grant.ProjectID, f.grant.SessionID, generation, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.InterruptNativeTurn(f.grant, "later-uncertainty", worker.NativeSessionID, fixtureSecondInterruptTurn,
		func(_, thread, turn string) (nativecontrol.InterruptResult, error) {
			return nativecontrol.InterruptResult{State: nativecontrol.Unknown, Attempted: true, ThreadID: thread, TurnID: turn}, nil
		}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(f.grant, task.ID, peer.NativeSessionID, version+1, "too-early"); !errors.Is(err, errNativeRepairRequired) {
		t.Fatalf("new uncertainty on the old worker did not fence the replacement: %v", err)
	}
	if _, err := f.db.ReconcileNativeInterrupt(f.grant.ProjectID, f.grant.MissionID, worker.NativeSessionID,
		fixtureSecondInterruptTurn, "later-uncertainty", "operator checked the later native effect"); err != nil {
		t.Fatal(err)
	}
	b, nextOutbox, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(f.grant, task.ID, peer.NativeSessionID, version+1, "fresh-claim")
	if err != nil || b.Generation != a.Generation+1 || b.ID == a.ID || nextOutbox == outbox {
		t.Fatalf("fresh generation: %+v, %q, %v", b, nextOutbox, err)
	}
	view, err := f.db.DirectiveStatusForWorker(f.grant.ProjectID, b, nextOutbox)
	if context, ok := view["task_context"].(DirectiveTaskContext); err != nil || !ok || context.ReviewRepair != nil {
		t.Fatalf("legacy prefix contaminated directive context: %+v, %v", view, err)
	}
	if old, err := f.db.HistoricalDirectiveStatus(f.grant.ProjectID, a, outbox); err != nil || old["state"] != "RECONCILED_UNKNOWN" {
		t.Fatalf("prior uncertainty was changed: %+v, %v", old, err)
	}
	second, err := f.db.RecoverStaleAssignment(f.grant.ProjectID, task.ID, b.Generation, "operator checked second writer")
	if err != nil || second["state"] != core.Blocked {
		t.Fatalf("second quarantine: %+v, %v", second, err)
	}
	if _, err := f.db.ReconcileUnknownOutbox(f.grant.ProjectID, nextOutbox, "second-disposition", "operator checked the second effect"); err != nil {
		t.Fatal(err)
	}
	if err := f.db.PauseDispatch(); err != nil {
		t.Fatal(err)
	}
	if _, err := repair(nextOutbox, "second-repair", second["version"].(int), b.Generation); err == nil {
		t.Fatal("repair budget allowed a second new generation")
	}
}
