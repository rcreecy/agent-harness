package activation

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/nativequeue"
	"agent-harness/internal/observe"
	"agent-harness/internal/scheduler"
	"agent-harness/internal/store"
)

func TestSchedulerRouteReportsUnavailableSocket(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	binding := CoordinatorBinding{Database: filepath.Join(root, "agent-harness.db")}
	grant := store.CoordinatorGrant{Version: 1, SessionID: "aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa"}
	if err := os.Mkdir(binding.Workspace(grant.Version), 0700); err != nil {
		t.Fatal(err)
	}
	err = checkSchedulerCoordinator(t.Context(), binding, grant, filepath.Join(root, "missing.sock"))
	if err == nil || !strings.Contains(err.Error(), "control_socket_unavailable") {
		t.Fatalf("route must surface the scoped observation without assuming readiness: %v", err)
	}
}

func TestSchedulerRouteAllowsCanaryVerifiedPersistedCoordinator(t *testing.T) {
	m := Manifest{
		CoordinatorSession: "coordinator", CanaryScheduleID: "schedule", CanaryVerified: true, TaskCanaryVerified: true,
		CanaryEvidence: "native-session:coordinator;marker=AGENT_HARNESS_CANARY_OK;schedule:schedule",
	}
	grant := store.CoordinatorGrant{SessionID: m.CoordinatorSession}
	view := nativecontrol.Inspection{State: nativecontrol.Observed, Thread: &nativecontrol.ThreadState{Status: "notLoaded"}}
	if !schedulerCoordinatorRouteReady(view, m, grant) {
		t.Fatal("verified persisted coordinator should be eligible for the scheduler route")
	}
	for name, mutate := range map[string]func(*Manifest, *store.CoordinatorGrant, *nativecontrol.Inspection){
		"missing wake canary": func(m *Manifest, _ *store.CoordinatorGrant, _ *nativecontrol.Inspection) { m.CanaryVerified = false },
		"missing task canary": func(m *Manifest, _ *store.CoordinatorGrant, _ *nativecontrol.Inspection) {
			m.TaskCanaryVerified = false
		},
		"wrong canary evidence": func(m *Manifest, _ *store.CoordinatorGrant, _ *nativecontrol.Inspection) { m.CanaryEvidence = "other" },
		"different coordinator": func(_ *Manifest, g *store.CoordinatorGrant, _ *nativecontrol.Inspection) { g.SessionID = "other" },
		"workspace mismatch": func(_ *Manifest, _ *store.CoordinatorGrant, v *nativecontrol.Inspection) {
			v.State = nativecontrol.Mismatch
		},
		"unknown route": func(_ *Manifest, _ *store.CoordinatorGrant, v *nativecontrol.Inspection) {
			v.State = nativecontrol.Unknown
		},
		"ephemeral thread": func(_ *Manifest, _ *store.CoordinatorGrant, v *nativecontrol.Inspection) { v.Thread.Ephemeral = true },
		"system error": func(_ *Manifest, _ *store.CoordinatorGrant, v *nativecontrol.Inspection) {
			v.Thread.Status = "systemError"
		},
	} {
		t.Run(name, func(t *testing.T) {
			otherManifest, otherGrant, otherView := m, grant, view
			thread := *view.Thread
			otherView.Thread = &thread
			mutate(&otherManifest, &otherGrant, &otherView)
			if schedulerCoordinatorRouteReady(otherView, otherManifest, otherGrant) {
				t.Fatal("unverified route was accepted")
			}
		})
	}
}

func TestProjectWakeVerificationRequiresExactQueueReceipt(t *testing.T) {
	m := Manifest{CanaryScheduleID: "sch_trial", CoordinatorSession: "coordinator"}
	result := scheduler.Result{ID: m.CanaryScheduleID, Thread: m.CoordinatorSession, QueuedMessageID: "01a2606f-26e2-7ab2-bf5b-58787d36fc41",
		Status: "completed_unknown", DeliveryState: "turn_start_unknown"}
	if !matchesProjectCanaryReceipt(m, result) {
		t.Fatal("rejected exact terminal scheduler receipt")
	}
	for _, mutate := range []func(*scheduler.Result){
		func(r *scheduler.Result) { r.ID = "sch_other" },
		func(r *scheduler.Result) { r.Thread = "other-coordinator" },
		func(r *scheduler.Result) { r.QueuedMessageID = "" },
		func(r *scheduler.Result) { r.Status, r.DeliveryState = "registered", "not_due" },
	} {
		other := result
		mutate(&other)
		if matchesProjectCanaryReceipt(m, other) {
			t.Fatalf("accepted mismatched or unsubmitted wake: %+v", other)
		}
	}
}

func TestReconcileCanceledCanaryRequiresExactTerminalReadback(t *testing.T) {
	m := Manifest{StateRoot: t.TempDir(), DispatchMode: "CANARY", Revision: 5, CanaryScheduleID: "sch_expected", NativeDelivery: "PASS", Scheduler: "PASS", CoordinatorSession: "test-coordinator"}
	run := func(result scheduler.Result) (Manifest, error) {
		updated, _, err := reconcileCanceledCanary(m, func(_ context.Context, id string) (scheduler.Result, error) {
			if id != m.CanaryScheduleID {
				t.Fatalf("unexpected canary inspected: %s", id)
			}
			return result, nil
		})
		return updated, err
	}
	for _, result := range []scheduler.Result{
		{ID: "sch_other", Status: "canceled", DeliveryState: "canceled", Revision: 1},
		{ID: m.CanaryScheduleID, Status: "canceled", DeliveryState: "cancel_unknown", Revision: 1},
	} {
		if _, err := run(result); err == nil {
			t.Fatalf("accepted invalid terminal readback: %+v", result)
		}
	}
	canceled := scheduler.Result{ID: m.CanaryScheduleID, Status: "canceled", DeliveryState: "canceled", Revision: 1}
	m.TaskCanaryOutboxID = "pending-task-canary"
	if _, err := run(canceled); err == nil {
		t.Fatal("cleared a wake with task canary history")
	}
	m.TaskCanaryOutboxID = ""
	m.CanaryEvidence = "native-session=test-coordinator;marker=AGENT_HARNESS_CANARY_OK;schedule=sch_expected"
	if _, err := run(canceled); err == nil {
		t.Fatal("cleared a wake with evidence for the current registration")
	}
	m.CanaryEvidence = "native-session=test-coordinator;marker=AGENT_HARNESS_CANARY_OK;schedule=sch_previous"
	updated, err := run(canceled)
	if err != nil || updated.DispatchMode != "MANUAL" || updated.CanaryScheduleID != "" || updated.CanaryEvidence != "" || updated.CanaryVerified ||
		updated.Revision != 6 || updated.NativeDelivery != "PASS" || updated.Scheduler != "PASS" {
		t.Fatalf("unexpected reconciliation: %+v, %v", updated, err)
	}
	m.DispatchMode = "PAUSED"
	updated, err = run(canceled)
	if err != nil || updated.DispatchMode != "PAUSED" || updated.CanaryScheduleID != "" {
		t.Fatalf("reconciliation did not preserve operator pause: %+v, %v", updated, err)
	}
}

func TestSetupSelfEnrollApproveAndPreflight(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "project")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	old := os.Getenv("LOCALAPPDATA")
	defer os.Setenv("LOCALAPPDATA", old)
	if err := os.Setenv("LOCALAPPDATA", filepath.Join(base, "localappdata")); err != nil {
		t.Fatal(err)
	}
	m, err := Setup(root, "dogfood")
	if err != nil {
		t.Fatal(err)
	}
	if m.DispatchMode != "MANUAL" || m.ProjectID == "" || m.StateRoot == "" || m.ArtifactRoot == "" {
		t.Fatalf("unexpected manifest: %+v", m)
	}
	e, err := SelfEnroll(m, "native-session", "coordinator")
	if err != nil || e.Status != "PENDING" || e.Code == "" {
		t.Fatalf("unexpected enrollment: %+v %v", e, err)
	}
	m, approved, err := Approve(m, e.Code)
	if err != nil || approved.Status != "APPROVED" || m.CoordinatorSession != "native-session" {
		t.Fatalf("approval failed: %+v %v %+v", m, approved, err)
	}
	if _, _, err := Approve(m, e.Code); err != nil {
		t.Fatalf("approved enrollment replay was not idempotent: %v", err)
	}
	p := PreflightReport(m)
	if p.Ready || len(p.Checks) < 5 {
		t.Fatalf("preflight should remain blocked on native/scheduler evidence: %+v", p)
	}
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	event, err := observe.Normalize("instance", m.ProjectID, "native-session", "UserPromptSubmit", "codex", []byte(`{"turn_id":"t1"}`), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.RecordObservation(event); err != nil {
		t.Fatalf("approved enrollment was not synced to hook store: %v", err)
	}
}

func TestRoleEnrollmentPersistsWithoutReplacingCoordinator(t *testing.T) {
	root := t.TempDir()
	t.Setenv("LOCALAPPDATA", t.TempDir())
	m, err := Setup(root, "dogfood")
	if err != nil {
		t.Fatal(err)
	}
	coordinator, err := SelfEnroll(m, "coord", "coordinator")
	if err != nil {
		t.Fatal(err)
	}
	m, _, err = Approve(m, coordinator.Code)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := SelfEnroll(m, "review", "reviewer")
	if err != nil {
		t.Fatal(err)
	}
	m, approved, err := Approve(m, worker.Code)
	if err != nil {
		t.Fatal(err)
	}
	if approved.Role != "reviewer" || m.CoordinatorSession != "coord" {
		t.Fatalf("role enrollment changed coordinator: %#v", m)
	}
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	role, err := db.SessionRole(m.ProjectID, "review")
	if err != nil || role != "reviewer" {
		t.Fatalf("persisted worker role=%q err=%v", role, err)
	}
}

func TestActivationRequiresConfirmationAndReadyPreflight(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "project")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	old := os.Getenv("LOCALAPPDATA")
	defer os.Setenv("LOCALAPPDATA", old)
	_ = os.Setenv("LOCALAPPDATA", filepath.Join(base, "localappdata"))
	m, err := Setup(root, "dogfood")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Activate(m, "canary", false); err == nil {
		t.Fatal("activation without confirmation succeeded")
	}
	if _, err := Activate(m, "canary", true); err == nil {
		t.Fatal("activation without passing preflight succeeded")
	}
}

func TestPreflightBecomesReadyOnlyWithRecordedEvidence(t *testing.T) {
	base := t.TempDir()
	m := Manifest{ProjectID: "project", ProjectRoot: base, StateRoot: base, ArtifactRoot: base, DispatchMode: "MANUAL", CoordinatorSession: "session", ApprovedSessions: []string{"session"}, RollbackOwner: "operator;procedure=pause", NativeDelivery: "PASS", Scheduler: "PASS"}
	p := PreflightReport(m)
	if !p.Ready {
		t.Fatalf("recorded evidence should make preflight ready: %+v", p)
	}
}

func TestPreflightRequiresRollbackAuthority(t *testing.T) {
	m := Manifest{ProjectRoot: t.TempDir(), StateRoot: t.TempDir(), ArtifactRoot: t.TempDir(), CoordinatorSession: "session", ApprovedSessions: []string{"session"}, NativeDelivery: "PASS", Scheduler: "PASS"}
	p := PreflightReport(m)
	if p.Ready {
		t.Fatal("preflight passed without rollback authority")
	}
	m.RollbackOwner = "operator via authenticated chat;procedure=pause and restore separately"
	p = PreflightReport(m)
	if !p.Ready {
		t.Fatalf("preflight did not pass with rollback authority: %#v", p)
	}
}

func TestPauseFencesStoreClaims(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "project")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	old := os.Getenv("LOCALAPPDATA")
	defer os.Setenv("LOCALAPPDATA", old)
	if err := os.Setenv("LOCALAPPDATA", filepath.Join(base, "localappdata")); err != nil {
		t.Fatal(err)
	}
	m, err := Setup(root, "dogfood")
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProject("session", m.ProjectID); err != nil {
		db.Close()
		t.Fatal(err)
	}
	_, task, err := db.AdmitProjectTask(m.ProjectID, "pause fencing", "IMPLEMENTATION")
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	paused, err := Pause(m)
	if err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ClaimIdempotentForProject(task.ID, m.ProjectID, "session", 1, "paused-claim"); err == nil {
		t.Fatal("claim succeeded while dispatch was paused")
	}
	report, err := db.ReconcileReport(m.ProjectID, m.ArtifactRoot)
	if err != nil || report["dispatch_mode"] != "PAUSED" {
		t.Fatalf("pause was not durable: %#v %v", report, err)
	}
	pausedRevision := paused.Revision
	paused, err = Pause(paused)
	if err != nil || paused.Revision != pausedRevision {
		t.Fatalf("repeated pause was not idempotent: %+v %v", paused, err)
	}
}

func TestPauseKeepsFenceWhenWakeCancellationIsUnconfirmed(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "project")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOCALAPPDATA", filepath.Join(base, "local"))
	m, err := Setup(root, "disposable")
	if err != nil {
		t.Fatal(err)
	}
	m.DispatchMode, m.LoopScheduleID, m.LoopScheduleRevision = "ACTIVE", "unconfirmed-wake", 2
	if err := writeManifest(filepath.Join(m.StateRoot, "manifest.json"), m); err != nil {
		t.Fatal(err)
	}
	calls := 0
	cancelErr := errors.New("fixture scheduler unavailable")
	paused, err := pauseWithLoopStop(m, func(current Manifest, confirmed bool) (Manifest, scheduler.Result, error) {
		calls++
		if !confirmed || current.DispatchMode != "PAUSED" || current.LoopScheduleID != m.LoopScheduleID {
			t.Fatalf("wake cancellation did not receive the paused current binding: %+v", current)
		}
		db, err := store.OpenReadOnly(filepath.Join(m.StateRoot, "agent-harness.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if mode, err := db.RuntimeDispatchMode(); err != nil || mode != "PAUSED" {
			t.Fatalf("database fence was not durable before external cancellation: %q %v", mode, err)
		}
		return current, scheduler.Result{}, cancelErr
	})
	if !errors.Is(err, cancelErr) || calls != 1 || paused.DispatchMode != "PAUSED" || paused.LoopScheduleID != m.LoopScheduleID {
		t.Fatalf("pause lost its fence or unresolved wake: %+v, %v, calls=%d", paused, err, calls)
	}
	persisted, err := Load(root)
	if err != nil || persisted.DispatchMode != paused.DispatchMode || persisted.LoopScheduleID != paused.LoopScheduleID {
		t.Fatalf("reopened instance lost its paused wake binding: %+v, %v", persisted, err)
	}
}

func TestWakeFinalizerPreservesNewerRegistration(t *testing.T) {
	root := t.TempDir()
	t.Setenv("LOCALAPPDATA", t.TempDir())
	old, err := Setup(root, "disposable")
	if err != nil {
		t.Fatal(err)
	}
	old.DispatchMode, old.LoopScheduleID, old.LoopScheduleRevision = "PAUSED", "old-wake", 4
	old.LoopMissionID, old.CoordinatorSession = "mission", "fixture-coordinator"
	current := old
	current.DispatchMode, current.LoopScheduleID = "ACTIVE", "new-wake"
	current.LoopProjectNamespace = true
	current.Revision += 3
	path := filepath.Join(old.StateRoot, "manifest.json")
	if err := writeManifest(path, current); err != nil {
		t.Fatal(err)
	}
	observed, err := finalizeMissionLoopStop(old)
	if err != nil || observed.DispatchMode != "ACTIVE" || observed.LoopScheduleID != "new-wake" || observed.Revision != current.Revision {
		t.Fatalf("stale finalizer projected old state: %+v, %v", observed, err)
	}
	if stored, err := readManifest(path); err != nil || stored.LoopScheduleID != current.LoopScheduleID || stored.Revision != current.Revision {
		t.Fatalf("stale finalizer changed the registration: %+v, %v", stored, err)
	}
	legacyRoute := current
	legacyRoute.LoopProjectNamespace = false
	if unchanged, err := finalizeMissionLoopStop(legacyRoute); err != nil || !unchanged.LoopProjectNamespace || unchanged.Revision != current.Revision {
		t.Fatalf("default namespace finalizer cleared the matching project registration: %+v, %v", unchanged, err)
	}
	cleared, err := finalizeMissionLoopStop(current)
	if err != nil || cleared.LoopScheduleID != "" || cleared.LoopProjectNamespace || cleared.DispatchMode != "ACTIVE" || cleared.Revision != current.Revision+1 {
		t.Fatalf("matching finalizer did not clear the exact wake: %+v, %v", cleared, err)
	}
	if replay, err := finalizeMissionLoopStop(current); err != nil || replay.Revision != cleared.Revision {
		t.Fatalf("wake finalizer replay rewrote the manifest: %+v, %v", replay, err)
	}
}

func TestLoadRecoversPausedRuntimeOverStaleManifest(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "project")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	old := os.Getenv("LOCALAPPDATA")
	defer os.Setenv("LOCALAPPDATA", old)
	if err := os.Setenv("LOCALAPPDATA", filepath.Join(base, "localappdata")); err != nil {
		t.Fatal(err)
	}
	m, err := Setup(root, "dogfood")
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PauseDispatch(); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(root)
	if err != nil || loaded.DispatchMode != "PAUSED" {
		t.Fatalf("paused runtime was not recovered: %+v %v", loaded, err)
	}
}

func TestActivateCannotOverridePausedRuntime(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "project")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	old := os.Getenv("LOCALAPPDATA")
	defer os.Setenv("LOCALAPPDATA", old)
	if err := os.Setenv("LOCALAPPDATA", filepath.Join(base, "localappdata")); err != nil {
		t.Fatal(err)
	}
	m, err := Setup(root, "dogfood")
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PauseDispatch(); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	m.CoordinatorSession = "session"
	m.ApprovedSessions = []string{"session"}
	m.RollbackOwner = "operator;procedure=pause"
	m.NativeDelivery = "PASS"
	m.Scheduler = "PASS"
	m.CanaryVerified = true
	m.CanaryScheduleID = "schedule"
	m.CanaryEvidence = "native-session:session;marker=AGENT_HARNESS_CANARY_OK;schedule:schedule"
	if _, err := Activate(m, "dispatch", true); err == nil {
		t.Fatal("activation over paused runtime succeeded")
	}
}

func TestReconcileRecordsSubmittedUnknownWithoutRetry(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "project")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	old := os.Getenv("LOCALAPPDATA")
	defer os.Setenv("LOCALAPPDATA", old)
	if err := os.Setenv("LOCALAPPDATA", filepath.Join(base, "localappdata")); err != nil {
		t.Fatal(err)
	}
	m, err := Setup(root, "dogfood")
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProject("session", m.ProjectID); err != nil {
		db.Close()
		t.Fatal(err)
	}
	_, task, err := db.AdmitProjectTask(m.ProjectID, "bounded implementation", "IMPLEMENTATION")
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	m.CoordinatorSession = "session"
	m.DispatchMode = "ACTIVE"
	m.RollbackOwner = "operator;procedure=pause"
	m.Revision = 4
	called := 0
	queue := func(_ context.Context, path, thread, message string) (nativequeue.Result, error) {
		called++
		if path != "codex.exe" || thread != "session" || !strings.Contains(message, task.ID) {
			t.Fatalf("unexpected queue request: %q %q %q", path, thread, message)
		}
		return nativequeue.Result{QueuedID: "queued-1"}, nil
	}
	result, err := reconcileWithQueue(m, "codex.exe", 1, true, queue)
	if err != nil || called != 1 {
		t.Fatalf("reconcile failed: %#v %v calls=%d", result, err, called)
	}
	results := result["results"].([]map[string]any)
	if len(results) != 1 || results[0]["state"] != "SUBMITTED_UNKNOWN" || results[0]["queued_message_id"] != "queued-1" {
		t.Fatalf("successful queue outcome was not preserved: %#v", result)
	}
	db, err = store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	state, err := db.StatusForProject(task.ID, m.ProjectID)
	if err != nil || state["state"] != "ASSIGNED" {
		t.Fatalf("task was not assigned: %#v %v", state, err)
	}
	if report, err := db.ReconcileReport(m.ProjectID, m.ArtifactRoot); err != nil || report["unknown_outbox"].(int) != 0 {
		t.Fatalf("submitted outbox state was not preserved: %#v %v", report, err)
	}
	if _, err := reconcileWithQueue(m, "codex.exe", 1, true, queue); err != nil {
		t.Fatal(err)
	}
	if called != 1 {
		t.Fatalf("assigned task was blindly retried: %d calls", called)
	}
}

func TestReconcileRoutesRoleTaskToEnrolledWorker(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	m, err := Setup(t.TempDir(), "dogfood")
	if err != nil {
		t.Fatal(err)
	}
	m.CoordinatorSession = "coordinator"
	m.DispatchMode = "ACTIVE"
	m.RollbackOwner = "operator;procedure=pause"
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProjectRole("coordinator", m.ProjectID, core.RoleCoordinator); err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProjectRole("implementation", m.ProjectID, core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	_, task, err := db.AdmitProjectTaskForRole(m.ProjectID, "worker implementation", "IMPLEMENTATION", core.RoleImplementation)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	var thread string
	queue := func(_ context.Context, _ string, target, message string) (nativequeue.Result, error) {
		thread = target
		if !strings.Contains(message, task.ID) {
			t.Fatal("directive omitted task")
		}
		return nativequeue.Result{QueuedID: "worker-queued"}, nil
	}
	result, err := reconcileWithQueue(m, "codex.exe", 1, true, queue)
	if err != nil {
		t.Fatal(err)
	}
	if thread != "implementation" {
		t.Fatalf("worker task routed to %q", thread)
	}
	results := result["results"].([]map[string]any)
	if results[0]["session_id"] != "implementation" {
		t.Fatalf("worker session missing: %#v", results[0])
	}
}

func TestReconcileDistributesWithinProjectCapacity(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	m, err := Setup(t.TempDir(), "dogfood")
	if err != nil {
		t.Fatal(err)
	}
	m.DispatchMode = "ACTIVE"
	m.RollbackOwner = "operator;procedure=pause"
	m.CoordinatorSession = "coordinator"
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.EnrollSessionForProject(m.CoordinatorSession, m.ProjectID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetProjectConcurrency(m.ProjectID, 1, 3); err != nil {
		t.Fatal(err)
	}
	_, unroutable, err := db.AdmitProjectTaskForRole(m.ProjectID, "reviewer needed", "REVIEW", core.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	for _, worker := range []string{"worker-a", "worker-b", "worker-c", "worker-d"} {
		if err := db.EnrollSessionForProjectRole(worker, m.ProjectID, core.RoleImplementation); err != nil {
			t.Fatal(err)
		}
		if _, _, err := db.AdmitProjectTaskForRole(m.ProjectID, "independent bounded work", "IMPLEMENTATION", core.RoleImplementation); err != nil {
			t.Fatal(err)
		}
	}
	targets := map[string]bool{}
	queue := func(_ context.Context, _ string, session, _ string) (nativequeue.Result, error) {
		if targets[session] {
			t.Fatalf("worker was assigned a second task: %s", session)
		}
		targets[session] = true
		return nativequeue.Result{QueuedID: "queued-" + session}, nil
	}
	if _, err := reconcileWithQueue(m, "codex.exe", 1, true, queue); err != nil || len(targets) != 1 {
		t.Fatalf("unroutable task prevented the first bounded pass: %v, %v", targets, err)
	}
	for range 2 {
		if _, err := reconcileWithQueue(m, "codex.exe", 4, true, queue); err != nil {
			t.Fatal(err)
		}
	}
	ready, err := db.ReadyTasks(m.ProjectID, 10)
	if err != nil || len(targets) != 3 || len(ready) != 2 {
		t.Fatalf("capacity did not preserve one remaining task: targets=%v ready=%v err=%v", targets, ready, err)
	}
	if status, err := db.StatusForProject(unroutable.ID, m.ProjectID); err != nil || status["state"] != core.Ready {
		t.Fatalf("unroutable task was lost: %v, %v", status, err)
	}
}

func TestReconcileRequiresEnrolledCoordinator(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	m, err := Setup(t.TempDir(), "dogfood")
	if err != nil {
		t.Fatal(err)
	}
	m.DispatchMode = "ACTIVE"
	m.RollbackOwner = "operator;procedure=pause"
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.RegisterProvisionalSession("self-coordinator", m.ProjectID, core.RoleCoordinator); err != nil {
		t.Fatal(err)
	}
	_, task, err := db.AdmitProjectTaskForRole(m.ProjectID, "coordinator work", "IMPLEMENTATION", core.RoleCoordinator)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var target string
	queue := func(_ context.Context, _ string, session, message string) (nativequeue.Result, error) {
		target = session
		if !strings.Contains(message, task.ID) {
			t.Fatal("directive omitted task")
		}
		return nativequeue.Result{QueuedID: "coordinator-queued"}, nil
	}
	if _, err := reconcileWithQueue(m, "codex.exe", 1, true, queue); err == nil {
		t.Fatal("provisional coordinator passed the dispatch gate")
	}
	if status, err := db.Status(task.ID); err != nil || status["state"] != core.Ready || target != "" {
		t.Fatalf("rejected dispatch changed state or called the queue: %v, %v, %q", status, err, target)
	}
	if err := db.EnrollSessionForProject("self-coordinator", m.ProjectID); err != nil {
		t.Fatal(err)
	}
	if _, err := reconcileWithQueue(m, "codex.exe", 1, true, queue); err != nil {
		t.Fatal(err)
	}
	if target != "self-coordinator" {
		t.Fatalf("explicitly enrolled coordinator was not used: %q", target)
	}
}

func TestPreflightAcceptsSelfRegisteredCoordinator(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	m, err := Setup(t.TempDir(), "dogfood")
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.RegisterProvisionalSession("self-coordinator", m.ProjectID, core.RoleCoordinator); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	m.RollbackOwner = "operator;procedure=pause"
	m.NativeDelivery = "PASS"
	m.Scheduler = "PASS"
	report := PreflightReport(m)
	if report.Ready || len(report.Checks) < 4 || report.Checks[3].Status != "UNKNOWN" {
		t.Fatalf("self-registered coordinator incorrectly passed production preflight: %#v", report)
	}
}

func TestReconcileRecordsUnknownOnQueueFailure(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "project")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	old := os.Getenv("LOCALAPPDATA")
	defer os.Setenv("LOCALAPPDATA", old)
	_ = os.Setenv("LOCALAPPDATA", filepath.Join(base, "localappdata"))
	m, err := Setup(root, "dogfood")
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProject("session", m.ProjectID); err != nil {
		db.Close()
		t.Fatal(err)
	}
	_, _, err = db.AdmitProjectTask(m.ProjectID, "failed delivery", "IMPLEMENTATION")
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	_, _, err = db.AdmitProjectTask(m.ProjectID, "must remain ready", "IMPLEMENTATION")
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	m.CoordinatorSession = "session"
	m.DispatchMode = "ACTIVE"
	m.RollbackOwner = "operator;procedure=pause"
	called := 0
	queue := func(_ context.Context, _, _, _ string) (nativequeue.Result, error) {
		called++
		return nativequeue.Result{}, errors.New("transport unavailable")
	}
	if _, err := reconcileWithQueue(m, "codex.exe", 2, true, queue); err != nil {
		t.Fatal(err)
	}
	if called != 1 {
		t.Fatalf("reconcile continued after unknown delivery: %d calls", called)
	}
	db, err = store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	report, err := db.ReconcileReport(m.ProjectID, m.ArtifactRoot)
	if err != nil || report["unknown_outbox"].(int) != 1 {
		t.Fatalf("queue failure was not preserved as unknown: %#v %v", report, err)
	}
	ready, err := db.ReadyTasks(m.ProjectID, 10)
	if err != nil || len(ready) != 1 {
		t.Fatalf("later ready task was not left for a separate pass: %d %v", len(ready), err)
	}
}

func TestOverlappingReconcileClaimsAndQueuesOnce(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "project")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	old := os.Getenv("LOCALAPPDATA")
	defer os.Setenv("LOCALAPPDATA", old)
	_ = os.Setenv("LOCALAPPDATA", filepath.Join(base, "localappdata"))
	m, err := Setup(root, "dogfood")
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProject("session", m.ProjectID); err != nil {
		db.Close()
		t.Fatal(err)
	}
	_, _, err = db.AdmitProjectTask(m.ProjectID, "one concurrent task", "IMPLEMENTATION")
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	m.CoordinatorSession = "session"
	m.DispatchMode = "ACTIVE"
	m.RollbackOwner = "operator;procedure=pause"
	var calls int
	var callsMu sync.Mutex
	queue := func(_ context.Context, _, _, _ string) (nativequeue.Result, error) {
		callsMu.Lock()
		calls++
		callsMu.Unlock()
		time.Sleep(25 * time.Millisecond)
		return nativequeue.Result{QueuedID: "queued-once"}, nil
	}
	results := make(chan error, 2)
	go func() { _, callErr := reconcileWithQueue(m, "codex.exe", 1, true, queue); results <- callErr }()
	go func() { _, callErr := reconcileWithQueue(m, "codex.exe", 1, true, queue); results <- callErr }()
	if err := <-results; err != nil {
		t.Fatal(err)
	}
	if err := <-results; err != nil {
		t.Fatal(err)
	}
	callsMu.Lock()
	defer callsMu.Unlock()
	if calls != 1 {
		t.Fatalf("overlapping reconcile delivered more than once: %d", calls)
	}
}

func TestDelegatedNativeContinuationSubmitsOnceAndHonorsRevocation(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	m, err := Setup(t.TempDir(), "disposable")
	if err != nil {
		t.Fatal(err)
	}
	m.CoordinatorSession = core.NewID()
	m.DispatchMode = "ACTIVE"
	m.RollbackOwner = "operator;procedure=pause"
	m.CanaryVerified, m.TaskCanaryVerified = true, true
	m.NativeDelivery, m.Scheduler = "PASS", "PASS"
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.EnrollSessionForProject(m.CoordinatorSession, m.ProjectID); err != nil {
		t.Fatal(err)
	}
	mission, task, err := db.AdmitProjectTask(m.ProjectID, "delegated delivery fixture", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	_, foreign, err := db.AdmitProjectTask(m.ProjectID, "another mission", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	grant, err := db.IssueCoordinatorDispatchGrant(m.ProjectID, mission.MissionID, m.CoordinatorSession, 0, 2, executable)
	if err != nil {
		t.Fatal(err)
	}
	sends := 0
	queue := func(_ context.Context, path, target, directive string) (nativequeue.Result, error) {
		sends++
		if path != executable || target != m.CoordinatorSession || !strings.Contains(directive, task.ID) {
			t.Fatalf("delegated dispatch changed its scope: %s %s %s", path, target, directive)
		}
		return nativequeue.Result{QueuedID: "fixture-queue"}, nil
	}
	if decision, err := db.ContinueDelegatedNativeMission(grant, "pre-pause-wake"); err != nil || decision["action"] != "DISPATCH" {
		t.Fatalf("pre-pause continuation did not select work: %+v, %v", decision, err)
	}
	if _, err := db.CoordinatorSetMissionPaused(grant, 1, true); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CoordinatorSetMissionPaused(grant, 2, false); err != nil {
		t.Fatal(err)
	}
	if _, err := continueDelegatedMission(m, grant, "pre-pause-wake", queue); err != nil || sends != 0 {
		t.Fatalf("pre-pause decision replayed a send after resume: sends=%d, %v", sends, err)
	}
	if decision, err := db.ContinueDelegatedNativeMission(grant, "interrupted-wake"); err != nil || decision["action"] != "DISPATCH" {
		t.Fatalf("could not prepare interrupted continuation fixture: %+v, %v", decision, err)
	}
	for range 2 {
		if _, err := continueDelegatedMission(m, grant, "logical-wake", queue); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.CoordinatorSetMissionPaused(grant, 3, true); err != nil {
		t.Fatal(err)
	}
	if _, err := continueDelegatedMission(m, grant, "interrupted-wake", queue); err == nil || sends != 1 {
		t.Fatalf("a changed assignment finalized as a skipped send: sends=%d, %v", sends, err)
	}
	if decision, err := db.ContinueDelegatedNativeMission(grant, "interrupted-wake"); err != nil || decision["dispatch"] != nil {
		t.Fatalf("the interrupted continuation falsely acquired a dispatch outcome: %+v, %v", decision, err)
	}
	if _, err := db.RevokeCoordinatorGrant(m.ProjectID, grant.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := continueDelegatedMission(m, grant, "after-revocation", queue); err == nil {
		t.Fatal("revoked coordinator reached native dispatch")
	}
	status, err := db.StatusForProject(foreign.ID, m.ProjectID)
	if err != nil || sends != 1 || status["state"] != core.Ready {
		t.Fatalf("unexpected effect after replay or revoke: sends=%d %v %v", sends, status, err)
	}
}

func TestContinuationSkipsUnlinkedHeldTeamWithoutSending(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	m, err := Setup(t.TempDir(), "disposable")
	if err != nil {
		t.Fatal(err)
	}
	m.CoordinatorSession, m.DispatchMode, m.RollbackOwner = core.NewID(), "ACTIVE", "fixture;procedure=pause"
	m.CanaryVerified, m.TaskCanaryVerified = true, true
	m.NativeDelivery, m.Scheduler = "PASS", "PASS"
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.EnrollSessionForProject(m.CoordinatorSession, m.ProjectID); err != nil {
		t.Fatal(err)
	}
	mission, peer, err := db.AdmitProjectTask(m.ProjectID, "Continue the peer task", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	codex, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	grant, err := db.IssueCoordinatorDispatchGrant(m.ProjectID, mission.MissionID, m.CoordinatorSession, 0, 2, codex)
	if err != nil {
		t.Fatal(err)
	}
	reviewer := core.NewID()
	if err := db.EnrollSessionForProjectRole(reviewer, m.ProjectID, core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CoordinatorPublishTeamDefinition(grant, "hold-fixture", 0, []store.TeamStage{{
		ID: "stage", Objective: "Wait for a confirmed route", Role: core.RoleImplementation, Gate: store.IndependentReviewGate,
	}}); err != nil {
		t.Fatal(err)
	}
	team, err := db.CoordinatorInstantiateTeam(grant, "team", store.TeamInstanceInput{Name: "team", DefinitionName: "hold-fixture",
		DefinitionVersion: 1, Objective: "Recover one selected team task"})
	if err != nil {
		t.Fatal(err)
	}
	stage := team.Stages[0]
	if _, err := db.CoordinatorSetTaskPriority(grant, stage.TaskID, stage.Version, 10); err != nil {
		t.Fatal(err)
	}
	const request = "interrupted-team-dispatch"
	if decision, err := db.ContinueDelegatedNativeMission(grant, request); err != nil || decision["task_id"] != stage.TaskID {
		t.Fatalf("initial decision = %+v, %v", decision, err)
	}
	if _, err := db.CoordinatorSetTeamState(grant, team.ID, 0, core.MissionPaused); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		result, err := continueDelegatedMission(m, grant, request, func(context.Context, string, string, string) (nativequeue.Result, error) {
			t.Fatal("replayed held decision sent a directive")
			return nativequeue.Result{}, nil
		})
		encoded := store.Marshal(result)
		if err != nil || !strings.Contains(encoded, `"state":"SKIPPED"`) || !strings.Contains(encoded, `"reason":"TEAM_HOLD"`) {
			t.Fatalf("skipped continuation = %s, %v", encoded, err)
		}
		if stop, err := dispatchBatchStop(result); err != nil || stop != "" {
			t.Fatalf("skipped hold stopped independent capacity: %q, %v", stop, err)
		}
	}
	if decision, err := db.ContinueDelegatedNativeMission(grant, "peer-next"); err != nil || decision["task_id"] != peer.ID {
		t.Fatalf("independent peer not selected = %+v, %v", decision, err)
	}
}

func TestContinuationRecoversExactDispatchAfterRestart(t *testing.T) {
	for _, receipt := range []bool{false, true} {
		t.Run(fmt.Sprint("queue-receipt=", receipt), func(t *testing.T) {
			t.Setenv("LOCALAPPDATA", t.TempDir())
			m, err := Setup(t.TempDir(), "disposable")
			if err != nil {
				t.Fatal(err)
			}
			m.CoordinatorSession, m.DispatchMode, m.RollbackOwner = core.NewID(), "ACTIVE", "fixture;procedure=pause"
			m.CanaryVerified, m.TaskCanaryVerified = true, true
			m.NativeDelivery, m.Scheduler = "PASS", "PASS"
			db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if err := db.EnrollSessionForProject(m.CoordinatorSession, m.ProjectID); err != nil {
				t.Fatal(err)
			}
			mission, task, err := db.AdmitProjectTask(m.ProjectID, "Recover the exact dispatch receipt", "TEST")
			if err != nil {
				t.Fatal(err)
			}
			codex, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			grant, err := db.IssueCoordinatorDispatchGrant(m.ProjectID, mission.MissionID, m.CoordinatorSession, 0, 2, codex)
			if err != nil {
				t.Fatal(err)
			}
			const request = "interrupted-dispatch"
			if decision, err := db.ContinueDelegatedNativeMission(grant, request); err != nil || decision["action"] != "DISPATCH" {
				t.Fatalf("initial decision = %+v, %v", decision, err)
			}
			scope := store.MissionDispatch{MissionID: mission.MissionID, RequestID: request, Coordinator: grant.SessionID}
			assignment, outbox, _, err := db.ClaimAndQueueMissionDispatch(m.ProjectID, task.ID, grant.SessionID, task.Version, "fixture-claim", &grant, scope)
			if err != nil {
				t.Fatal(err)
			}
			want := "PENDING"
			if receipt {
				if err := db.SetOutboxSubmittedUnknown(outbox, "fixture-receipt"); err != nil {
					t.Fatal(err)
				}
				want = "SUBMITTED_UNKNOWN"
			}
			if _, err := db.CoordinatorSetMissionPaused(grant, 1, true); err != nil {
				t.Fatal(err)
			}
			if requests, more, err := db.CoordinatorUnfinishedDispatchRequests(grant); err != nil || more || len(requests) != 1 || requests[0] != request {
				t.Fatalf("unfinished dispatch context = %v, truncated=%v, %v", requests, more, err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				result, err := continueDelegatedMission(m, grant, request, func(context.Context, string, string, string) (nativequeue.Result, error) {
					t.Fatal("restarted continuation resubmitted its old directive")
					return nativequeue.Result{}, nil
				})
				encoded := store.Marshal(result)
				if err != nil || !strings.Contains(encoded, `"recovered":true`) || !strings.Contains(encoded, `"delivery_unconfirmed":true`) ||
					!strings.Contains(encoded, `"state":"`+want+`"`) || !strings.Contains(encoded, outbox) || !strings.Contains(encoded, assignment.ID) ||
					strings.Contains(encoded, "fixture-receipt") != receipt {
					t.Fatalf("restarted continuation = %s, %v", encoded, err)
				}
			}
		})
	}
}

func TestTaskCanaryReplaysWithoutAnotherNativeSend(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "submitted"
		if fail {
			name = "unknown"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("LOCALAPPDATA", t.TempDir())
			m, err := Setup(t.TempDir(), "disposable")
			if err != nil {
				t.Fatal(err)
			}
			m.CoordinatorSession = "test-coordinator"
			m.CanaryVerified = true
			m.CanaryScheduleID = "disposable-observed-wake"
			m.DispatchMode = "CANARY"
			db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if err := db.EnrollSessionForProject(m.CoordinatorSession, m.ProjectID); err != nil {
				t.Fatal(err)
			}
			if err := writeManifest(filepath.Join(m.StateRoot, "manifest.json"), m); err != nil {
				t.Fatal(err)
			}
			nativeCalls := 0
			queue := func(_ context.Context, _, target, directive string) (nativequeue.Result, error) {
				nativeCalls++
				if target != "test-coordinator" || !strings.Contains(directive, ";outbox=") {
					t.Fatalf("canary omitted native binding: %q", directive)
				}
				if fail {
					return nativequeue.Result{}, errors.New("simulated lost response")
				}
				return nativequeue.Result{QueuedID: "message-1"}, nil
			}
			first, _, err := startTaskCanary(m, "codex.exe", true, false, queue)
			if (err != nil) != fail {
				t.Fatalf("initial outcome: %v", err)
			}
			replay, result, err := startTaskCanary(m, "codex.exe", true, false, queue)
			if (err != nil) != fail || nativeCalls != 1 || first.TaskCanaryOutboxID != replay.TaskCanaryOutboxID {
				t.Fatalf("canary replay changed effect: calls=%d err=%v", nativeCalls, err)
			}
			if !fail && result.QueuedID != "message-1" {
				t.Fatalf("canary replay lost readback: %v", result)
			}
			if !fail {
				evidence := "native-session:test-coordinator;marker:AGENT_HARNESS_TASK_CANARY_OK;queued:message-1"
				verified, err := VerifyTaskCanary(replay, evidence, true)
				if err != nil || !verified.TaskCanaryVerified {
					t.Fatalf("operator marker verification failed: %v", err)
				}
				receipt, err := db.HistoricalDirectiveStatus(verified.ProjectID, taskCanaryAssignment(verified), verified.TaskCanaryOutboxID)
				if err != nil || receipt["state"] != "DELIVERED" {
					t.Fatalf("verified canary receipt did not settle: %v, %v", receipt, err)
				}
				status, err := db.StatusForProject(verified.TaskCanaryTaskID, verified.ProjectID)
				if err != nil || status["state"] != core.Accepted {
					t.Fatalf("verified canary still owns work: %v, %v", status, err)
				}
				if _, err := VerifyTaskCanary(replay, evidence, true); err != nil {
					t.Fatalf("canary verification could not replay after closeout: %v", err)
				}
			}
		})
	}
}

func TestMissionLoopRegistersOnlyForCurrentNativeDispatchGrant(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	m, err := Setup(t.TempDir(), "disposable")
	if err != nil {
		t.Fatal(err)
	}
	m.DispatchMode, m.RollbackOwner = "ACTIVE", "fixture operator;procedure=stop disposable wake"
	m.NativeDelivery, m.Scheduler = "PASS", "PASS"
	m.CanaryVerified, m.TaskCanaryVerified = true, true
	m.CoordinatorSession = "fixture-coordinator"
	m.ApprovedSessions = []string{m.CoordinatorSession}
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.EnrollSessionForProject(m.CoordinatorSession, m.ProjectID); err != nil {
		t.Fatal(err)
	}
	mission, _, err := db.AdmitProjectTask(m.ProjectID, "Fixture work", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	m.CanaryScheduleID = "fixture-canary"
	m.CanaryEvidence = "native-session:fixture-coordinator;marker=AGENT_HARNESS_CANARY_OK;schedule:fixture-canary"
	canary, err := db.ReserveTaskCanary(m.ProjectID, m.CoordinatorSession, m.CanaryScheduleID)
	if err != nil {
		t.Fatal(err)
	}
	m.TaskCanaryTaskID, m.TaskCanaryAssignID, m.TaskCanaryOutboxID = canary.TaskID, canary.AssignmentID, canary.OutboxID
	m.TaskCanaryWakeID, m.TaskCanaryQueueID = m.CanaryScheduleID, "fixture-canary-queue"
	if err := db.SetOutboxSubmittedUnknown(canary.OutboxID, m.TaskCanaryQueueID); err != nil {
		t.Fatal(err)
	}
	if err := writeManifest(filepath.Join(m.StateRoot, "manifest.json"), m); err != nil {
		t.Fatal(err)
	}
	ensure := func(context.Context, scheduler.TriggerSpec) (scheduler.Result, error) {
		t.Fatal("scheduler called before the current authority checks passed")
		return scheduler.Result{}, nil
	}
	cancel := func(context.Context, string, int) (scheduler.Result, error) {
		t.Fatal("unexpected scheduler cancellation")
		return scheduler.Result{}, nil
	}
	noRoute := func(_ context.Context, binding CoordinatorBinding, grant store.CoordinatorGrant) error {
		if binding.Manifest.CoordinatorSession != grant.SessionID || grant.MissionID != mission.MissionID {
			t.Fatalf("route check used wrong coordinator or mission: %+v", grant)
		}
		return errors.New("fixture default route unavailable")
	}
	if _, _, err := startMissionLoop(db, m, mission.MissionID, 5, 1, noRoute, ensure, cancel); err == nil {
		t.Fatal("ungranted mission reached the scheduler")
	}
	planning, err := db.IssueCoordinatorGrant(m.ProjectID, mission.MissionID, m.CoordinatorSession, 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := startMissionLoop(db, m, mission.MissionID, 5, 1, noRoute, ensure, cancel); err == nil {
		t.Fatal("planning-only grant reached the scheduler")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	grant, err := db.IssueCoordinatorDispatchGrant(m.ProjectID, mission.MissionID, m.CoordinatorSession, planning.Version, 2, executable)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := startMissionLoop(db, m, "other-mission", 5, 1, noRoute, ensure, cancel); err == nil {
		t.Fatal("a different mission reached the scheduler")
	}
	missingCanary := m
	missingCanary.TaskCanaryVerified = false
	if _, _, err := startMissionLoop(db, missingCanary, mission.MissionID, 5, 1, noRoute, ensure, cancel); err == nil {
		t.Fatal("missing task canary allowed a recurring wake")
	}
	staleCanary := m
	staleCanary.CanaryEvidence = strings.ReplaceAll(m.CanaryEvidence, "fixture-coordinator", "old-coordinator")
	if _, _, err := startMissionLoop(db, staleCanary, mission.MissionID, 5, 1, noRoute, ensure, cancel); err == nil {
		t.Fatal("a different coordinator's canary allowed a recurring wake")
	}
	staleCanary = m
	staleCanary.TaskCanaryQueueID = "wrong-queue"
	if _, _, err := startMissionLoop(db, staleCanary, mission.MissionID, 5, 1, noRoute, ensure, cancel); err == nil {
		t.Fatal("a different task canary queue receipt allowed a recurring wake")
	}
	if unchanged, _, err := startMissionLoop(db, m, mission.MissionID, 5, 1, noRoute, ensure, cancel); err == nil ||
		!strings.Contains(err.Error(), "fixture default route unavailable") || unchanged.Revision != m.Revision || unchanged.LoopScheduleID != "" {
		t.Fatalf("unconfirmed scheduler route changed state: %+v, %v", unchanged, err)
	}
	confirmed := func(_ context.Context, binding CoordinatorBinding, checked store.CoordinatorGrant) error {
		if checked != grant || binding.Workspace(checked.Version) != filepath.Join(m.StateRoot, "coordinator-2") {
			t.Fatalf("route checked wrong grant workspace: %+v", checked)
		}
		return nil
	}
	if err := checkCurrentMissionLoop(m.ProjectRoot, mission.MissionID, noRoute); err == nil ||
		!strings.Contains(err.Error(), "fixture default route unavailable") {
		t.Fatalf("read-only check hid the unavailable route: %v", err)
	}
	if err := checkCurrentMissionLoop(m.ProjectRoot, mission.MissionID, confirmed); err != nil {
		t.Fatalf("read-only check could not verify the eligible route: %v", err)
	}
	afterCheck, err := readManifest(filepath.Join(m.StateRoot, "manifest.json"))
	if err != nil || afterCheck.Revision != m.Revision || afterCheck.hasOutstandingMissionWake() {
		t.Fatalf("route check wrote a wake binding: %+v, %v", afterCheck, err)
	}
	result, _, err := startMissionLoop(db, m, mission.MissionID, 5, 1, confirmed, func(_ context.Context, spec scheduler.TriggerSpec) (scheduler.Result, error) {
		if spec.Thread != grant.SessionID || spec.Mission != grant.MissionID || spec.EveryMinutes != 5 {
			t.Fatalf("unexpected wake scope: %+v", spec)
		}
		return scheduler.Result{ID: "fixture-schedule", Revision: 1}, nil
	}, cancel)
	if err != nil || result.LoopScheduleID != "fixture-schedule" || result.LoopMissionID != grant.MissionID || result.LoopProjectNamespace {
		t.Fatalf("authorized wake was not recorded: %+v, %v", result, err)
	}
	_, status := ObservedProjectRuntime(filepath.Join(m.StateRoot, "agent-harness.db"), m.ProjectID)
	if status.AutonomousContinuation != "COORDINATOR_WAKE_REQUIRES_MODEL_TURN" || status.WakeExpiresAt == "" {
		t.Fatalf("recorded wake was not accurately classified: %+v", status)
	}
	expired := result
	expired.LoopExpiresAt = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	if err := writeManifest(filepath.Join(m.StateRoot, "manifest.json"), expired); err != nil {
		t.Fatal(err)
	}
	_, status = ObservedProjectRuntime(filepath.Join(m.StateRoot, "agent-harness.db"), m.ProjectID)
	if status.AutonomousContinuation != "RECORDED_WAKE_LEASE_EXPIRED" || status.Registration != "WAKE_RECORDED" {
		t.Fatalf("expired lease was not kept distinct from historical registration: %+v", status)
	}
	projectCanary := clearMissionLoop(expired)
	projectCanary.CanaryProjectNamespace, projectCanary.CanaryNamespacePinned = true, true
	path := filepath.Join(m.StateRoot, "manifest.json")
	if err := writeManifest(path, projectCanary); err != nil {
		t.Fatal(err)
	}
	projectLoop, _, err := startMissionLoop(db, projectCanary, mission.MissionID, 5, 1, confirmed, func(_ context.Context, spec scheduler.TriggerSpec) (scheduler.Result, error) {
		if spec.Thread != grant.SessionID || spec.Mission != grant.MissionID || spec.EveryMinutes != 5 {
			t.Fatalf("unexpected project wake scope: %+v", spec)
		}
		return scheduler.Result{ID: "project-schedule", Revision: 1}, nil
	}, cancel)
	stored, readErr := readManifest(path)
	if err != nil || readErr != nil || !projectLoop.LoopProjectNamespace || !stored.LoopProjectNamespace ||
		stored.LoopScheduleID != "project-schedule" || stored.LoopScheduleRevision != 1 {
		t.Fatalf("isolated wake route was not persisted: %+v, start=%v, read=%v", stored, err, readErr)
	}
	next := clearMissionLoop(stored)
	next.Revision++
	if err := writeManifest(path, next); err != nil {
		t.Fatal(err)
	}
	lostReply := errors.New("fixture lost registration reply")
	pending, _, err := startMissionLoop(db, next, mission.MissionID, 5, 1, confirmed, func(_ context.Context, spec scheduler.TriggerSpec) (scheduler.Result, error) {
		intent, err := readManifest(path)
		if err != nil || !intent.LoopRegistrationPending || !intent.LoopProjectNamespace || intent.LoopMissionID != mission.MissionID ||
			intent.Revision != spec.Generation || intent.LoopExpiresAt != spec.Expires.Format(time.RFC3339Nano) {
			t.Fatalf("submission ran without a durable scoped registration intent: %+v, %v", intent, err)
		}
		return scheduler.Result{}, lostReply
	}, cancel)
	if !errors.Is(err, lostReply) || !pending.LoopRegistrationPending || pending.LoopScheduleID != "" {
		t.Fatalf("unknown recurring registration lost its intent: %+v, %v", pending, err)
	}
	_, status = ObservedProjectRuntime(filepath.Join(m.StateRoot, "agent-harness.db"), m.ProjectID)
	if status.Registration != "WAKE_REGISTRATION_UNCONFIRMED" || status.WakeExpiresAt != pending.LoopExpiresAt {
		t.Fatalf("unknown recurring registration was hidden: %+v", status)
	}
	if _, _, err := startMissionLoop(db, pending, mission.MissionID, 5, 1, confirmed, ensure, cancel); err == nil {
		t.Fatal("unconfirmed registration allowed another scheduler call")
	}
	if _, _, err := StopMissionLoop(pending, true); err == nil || !strings.Contains(err.Error(), "recorded lease expires") {
		t.Fatalf("unconfirmed registration cleared before expiry: %v", err)
	}
	pending.LoopExpiresAt = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	if err := writeManifest(path, pending); err != nil {
		t.Fatal(err)
	}
	cleared, stopped, err := StopMissionLoop(pending, true)
	if err != nil || stopped.Status != "registration_lease_expired" || cleared.hasOutstandingMissionWake() || cleared.LoopProjectNamespace {
		t.Fatalf("expired unconfirmed registration was not reconciled: %+v, %+v, %v", cleared, stopped, err)
	}
	if err := checkCurrentMissionLoop(m.ProjectRoot, mission.MissionID, func(_ context.Context, _ CoordinatorBinding, checked store.CoordinatorGrant) error {
		if checked != grant {
			t.Fatalf("route check selected the wrong authority: %+v", checked)
		}
		_, err := db.RevokeCoordinatorGrant(m.ProjectID, grant.Version)
		return err
	}); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("route check returned success after grant revocation: %v", err)
	}
	if _, _, err := startMissionLoop(db, m, mission.MissionID, 5, 1, noRoute, ensure, cancel); err == nil {
		t.Fatal("revoked grant reached the scheduler")
	}
}

func TestDefaultSchedulerRouteRejectsProfileOverride(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	err := checkDefaultSchedulerRoute(t.Context(), CoordinatorBinding{}, store.CoordinatorGrant{})
	if err == nil || !strings.Contains(err.Error(), "profile override") {
		t.Fatalf("an unverified profile override entered scheduler route verification: %v", err)
	}
}

func TestEnrollmentApprovalReadsCurrentManifestBeforeUpdatingCoordinator(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	m, err := Setup(t.TempDir(), "disposable")
	if err != nil {
		t.Fatal(err)
	}
	enrollment, err := SelfEnroll(m, "new-coordinator", core.RoleCoordinator)
	if err != nil {
		t.Fatal(err)
	}
	current := m
	current.CoordinatorSession = "old-coordinator"
	current.LoopScheduleID = "recorded-wake"
	current.Revision++
	path := filepath.Join(m.StateRoot, "manifest.json")
	if err := writeManifest(path, current); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Approve(m, enrollment.Code); err == nil || !strings.Contains(err.Error(), "stop the recorded mission wake") {
		t.Fatalf("coordinator replacement did not honor the latest recorded wake: %v", err)
	}
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.RequireEnrolledRole(m.ProjectID, enrollment.SessionID, core.RoleCoordinator); err == nil {
		t.Fatal("rejected replacement obtained coordinator enrollment")
	}
	current.LoopScheduleID = ""
	current.LoopRegistrationPending = true
	current.Revision++
	if err := writeManifest(path, current); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Approve(current, enrollment.Code); err == nil || !strings.Contains(err.Error(), "stop the recorded mission wake") {
		t.Fatalf("coordinator replacement bypassed the pending registration: %v", err)
	}
	current = clearMissionLoop(current)
	current.RollbackOwner = "fixture operator;procedure=preserve current manifest"
	current.Revision++
	if err := writeManifest(path, current); err != nil {
		t.Fatal(err)
	}
	updated, _, err := Approve(m, enrollment.Code)
	if err != nil || updated.CoordinatorSession != enrollment.SessionID || updated.RollbackOwner != current.RollbackOwner || updated.Revision != current.Revision+1 {
		t.Fatalf("replacement did not preserve the latest activation fields: %+v, %v", updated, err)
	}
	if err := db.RetireSession(m.ProjectID, enrollment.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Approve(updated, enrollment.Code); err == nil {
		t.Fatal("replaying an approval code restored a retired coordinator")
	}
}

func TestCoordinatorReplacementRevokesOldAuthority(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	m, err := Setup(t.TempDir(), "disposable")
	if err != nil {
		t.Fatal(err)
	}
	old, err := SelfEnroll(m, "old-coordinator", core.RoleCoordinator)
	if err != nil {
		t.Fatal(err)
	}
	m, _, err = Approve(m, old.Code)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mission, _, err := db.AdmitProjectTask(m.ProjectID, "Keep outstanding decisions recoverable", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	oldGrant, err := db.IssueCoordinatorGrant(m.ProjectID, mission.MissionID, old.SessionID, 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	m.DispatchMode, m.CanaryVerified, m.TaskCanaryVerified = "ACTIVE", true, true
	m.CanaryScheduleID, m.CanaryEvidence = "verified-old-wake", "old-coordinator evidence"
	if err := writeManifest(filepath.Join(m.StateRoot, "manifest.json"), m); err != nil {
		t.Fatal(err)
	}
	intermediate, err := SelfEnroll(m, "interrupted-replacement", core.RoleCoordinator)
	if err != nil {
		t.Fatal(err)
	}
	manifestTemp := filepath.Join(m.StateRoot, "manifest.json.tmp")
	if err := os.Mkdir(manifestTemp, 0700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Approve(m, intermediate.Code); err == nil {
		t.Fatal("injected manifest write failure was not reported")
	}
	if err := os.Remove(manifestTemp); err != nil {
		t.Fatal(err)
	}
	if err := db.RequireEnrolledRole(m.ProjectID, intermediate.SessionID, core.RoleCoordinator); err != nil {
		t.Fatalf("fixture did not reach the interrupted projection boundary: %v", err)
	}
	m.CanaryVerified = false
	if err := writeManifest(filepath.Join(m.StateRoot, "manifest.json"), m); err != nil {
		t.Fatal(err)
	}
	replacement, err := SelfEnroll(m, "replacement-coordinator", core.RoleCoordinator)
	if err != nil {
		t.Fatal(err)
	}
	wakeState := "submitted_unknown"
	inspectWake := func(_ context.Context, _ Manifest, session, id string) (scheduler.Result, error) {
		if session != old.SessionID || id != m.CanaryScheduleID {
			t.Fatalf("wake inspection used wrong binding: %q, %q", session, id)
		}
		return scheduler.Result{ID: id, Status: wakeState}, nil
	}
	if _, _, err := approveEnrollment(m, replacement.Code, false, inspectWake, nativecontrol.Inspect); err == nil {
		t.Fatal("an unconfirmed wake did not fence replacement")
	}
	wakeState = "completed_unknown"
	updated, _, err := approveEnrollment(m, replacement.Code, false, inspectWake, nativecontrol.Inspect)
	if err != nil || updated.CoordinatorSession != replacement.SessionID || len(updated.ApprovedSessions) != 1 ||
		updated.ApprovedSessions[0] != replacement.SessionID || updated.DispatchMode != "PAUSED" || updated.CanaryVerified ||
		updated.TaskCanaryVerified || updated.CanaryScheduleID != "" || updated.CanaryEvidence != "" {
		t.Fatalf("unexpected replacement authority: %+v, %v", updated, err)
	}
	if err := db.RequireEnrolledRole(m.ProjectID, old.SessionID, core.RoleCoordinator); err == nil {
		t.Fatal("old coordinator remained enrolled")
	}
	if err := db.RequireEnrolledRole(m.ProjectID, intermediate.SessionID, core.RoleCoordinator); err == nil {
		t.Fatal("superseded coordinator from the interrupted approval remained enrolled")
	}
	if _, err := db.CoordinatorAdmitTask(oldGrant, "stale", "Stale admission", "TEST", core.RoleReviewer, nil); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("old coordinator grant retained mutation authority: %v", err)
	}
	revoked, err := db.CoordinatorGrant(m.ProjectID)
	if err != nil || revoked.Active || revoked.Version != oldGrant.Version+1 {
		t.Fatalf("old grant was not revoked exactly once: %+v, %v", revoked, err)
	}
	newGrant, err := db.IssueCoordinatorGrant(m.ProjectID, mission.MissionID, replacement.SessionID, revoked.Version, 2)
	if err != nil {
		t.Fatal(err)
	}
	resumed, err := db.CoordinatorMissionAvailability(newGrant)
	if err != nil || !resumed.MutationsAvailable || resumed.Objective != "Keep outstanding decisions recoverable" {
		t.Fatalf("replacement did not recover the existing mission: %+v, %v", resumed, err)
	}
	if _, _, err := Approve(updated, replacement.Code); err != nil {
		t.Fatalf("replacement approval could not be replayed: %v", err)
	}
	if _, _, err := updateWakeCanary(m, func(Manifest) (Manifest, scheduler.Result, error) {
		t.Fatal("stale coordinator reached wake registration")
		return Manifest{}, scheduler.Result{}, nil
	}); err == nil {
		t.Fatal("stale coordinator wake registration was not rejected")
	}
}

func TestNativeStableTransferRequiresCompletedMissionAndRecoversProjection(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	t.Setenv("CODEX_HOME", "")
	m, err := Setup(t.TempDir(), "disposable")
	if err != nil {
		t.Fatal(err)
	}
	old, err := SelfEnroll(m, "aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa", core.RoleCoordinator)
	if err != nil {
		t.Fatal(err)
	}
	m, _, err = Approve(m, old.Code)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := BindCoordinator(m.ProjectRoot)
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := binding.PrepareStableWorkspace()
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(workspace, ".codex", "config.toml")
	before, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mission, task, err := db.AdmitProjectTask(m.ProjectID, "Completed disposable mission", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	grant, err := db.IssueCoordinatorGrant(m.ProjectID, mission.MissionID, old.SessionID, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	replacement, err := SelfEnroll(m, "bbbbbbbb-bbbb-4bbb-bbbb-bbbbbbbbbbbb", core.RoleCoordinator)
	if err != nil {
		t.Fatal(err)
	}
	previousView := nativecontrol.Inspection{State: nativecontrol.Mismatch, Reason: "thread_workspace_mismatch"}
	replacementView := nativecontrol.Inspection{State: nativecontrol.Observed, Thread: &nativecontrol.ThreadState{Status: "notLoaded"}}
	inspect := func(_ context.Context, _, expected, session string) (nativecontrol.Inspection, error) {
		if expected != workspace {
			t.Fatalf("native transfer inspected the wrong workspace: %s", expected)
		}
		switch session {
		case old.SessionID:
			return previousView, nil
		case replacement.SessionID:
			return replacementView, nil
		default:
			t.Fatalf("native transfer inspected unrelated session %s", session)
			return nativecontrol.Inspection{}, nil
		}
	}
	approveTransfer := func() (Manifest, Enrollment, error) {
		return approveEnrollment(m, replacement.Code, true, nil, inspect)
	}
	if _, _, err := approveTransfer(); err == nil {
		t.Fatal("open native mission allowed stable transfer")
	}
	a, err := db.Claim(task.ID, old.SessionID, task.Version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Checkpoint(a, "fixture checkpoint"); err != nil {
		t.Fatal(err)
	}
	evidence, err := db.SubmitEvidence(a, "TEST", "OBSERVED", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Accept(a, evidence); err != nil {
		t.Fatal(err)
	}
	if result, err := db.ContinueMission(m.ProjectID, mission.MissionID, "fixture-complete"); err != nil || result["mission_state"] != core.MissionCompleted {
		t.Fatalf("mission did not complete: %+v %v", result, err)
	}
	m.DispatchMode, m.CanaryVerified, m.TaskCanaryVerified = "ACTIVE", true, true
	m.CanaryScheduleID, m.CanaryEvidence = "verified-old-wake", "old coordinator evidence"
	m.LoopScheduleID = "recorded-loop"
	manifestPath := filepath.Join(m.StateRoot, "manifest.json")
	if err := writeManifest(manifestPath, m); err != nil {
		t.Fatal(err)
	}
	if _, _, err := approveTransfer(); err == nil {
		t.Fatal("stable transfer bypassed outstanding wake")
	}
	m = clearMissionLoop(m)
	if err := writeManifest(manifestPath, m); err != nil {
		t.Fatal(err)
	}
	previousView = nativecontrol.Inspection{State: nativecontrol.Observed, Thread: &nativecontrol.ThreadState{Status: "idle"}}
	if _, _, err := approveTransfer(); err == nil {
		t.Fatal("previous coordinator still in workspace allowed stable transfer")
	}
	previousView = nativecontrol.Inspection{State: nativecontrol.Mismatch, Reason: "thread_workspace_mismatch"}
	replacementView = nativecontrol.Inspection{State: nativecontrol.Mismatch, Reason: "thread_workspace_mismatch"}
	if _, _, err := approveTransfer(); err == nil {
		t.Fatal("replacement outside workspace allowed stable transfer")
	}
	replacementView = nativecontrol.Inspection{State: nativecontrol.Observed, Thread: &nativecontrol.ThreadState{Status: "notLoaded"}}
	temp := manifestPath + ".tmp"
	if err := os.Mkdir(temp, 0700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := approveTransfer(); err == nil {
		t.Fatal("injected projection failure did not surface")
	}
	if err := os.Remove(temp); err != nil {
		t.Fatal(err)
	}
	enrollmentTemp := filepath.Join(m.StateRoot, "enrollment.json.tmp")
	if err := os.Mkdir(enrollmentTemp, 0700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := approveTransfer(); err == nil {
		t.Fatal("injected enrollment projection failure did not surface")
	}
	if err := os.Remove(enrollmentTemp); err != nil {
		t.Fatal(err)
	}
	// The persisted manifest and enrolled role prove the already authorized transfer.
	replacementView = nativecontrol.Inspection{State: nativecontrol.Unknown}
	updated, enrolled, err := approveTransfer()
	if err != nil {
		t.Fatal(err)
	}
	if enrolled.Status != "APPROVED" || updated.Revision != m.Revision+1 {
		t.Fatalf("enrollment projection replay repeated transfer: %+v %+v", enrolled, updated)
	}
	fresh, err := BindCoordinator(m.ProjectRoot)
	if err != nil || fresh.Workspace(grant.Version) != workspace || updated.CoordinatorSession != replacement.SessionID || updated.DispatchMode != "PAUSED" || updated.CanaryVerified || updated.TaskCanaryVerified {
		t.Fatalf("stable transfer did not preserve workspace and reset canaries: %+v %v", updated, err)
	}
	after, err := os.ReadFile(config)
	if err != nil || string(after) != string(before) {
		t.Fatal("stable transfer changed the existing MCP configuration")
	}
	if db.ValidateCoordinatorGrant(grant) == nil || db.RequireEnrolledRole(m.ProjectID, old.SessionID, core.RoleCoordinator) == nil {
		t.Fatal("stable transfer retained old coordinator authority")
	}
	if err := db.RequireEnrolledRole(m.ProjectID, replacement.SessionID, core.RoleCoordinator); err != nil {
		t.Fatal(err)
	}
}

func TestNativeStableTransferOfUnstartedBlockedPlanningProject(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	t.Setenv("CODEX_HOME", "")
	m, err := Setup(t.TempDir(), "disposable")
	if err != nil {
		t.Fatal(err)
	}
	old, err := SelfEnroll(m, "aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa", core.RoleCoordinator)
	if err != nil {
		t.Fatal(err)
	}
	m, _, err = Approve(m, old.Code)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := BindCoordinator(m.ProjectRoot)
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := binding.PrepareStableWorkspace()
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	first, task, err := db.AdmitProjectTask(m.ProjectID, "Parser planning", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	_, peer, err := db.AdmitProjectTask(m.ProjectID, "Guide planning", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	grant, err := db.IssueCoordinatorGrant(m.ProjectID, first.MissionID, old.SessionID, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.BlockTask(m.ProjectID, task.ID, task.Version, "DEPENDENCY", "inert fixture", "future verification"); err != nil {
		t.Fatal(err)
	}
	replacement, err := SelfEnroll(m, "bbbbbbbb-bbbb-4bbb-bbbb-bbbbbbbbbbbb", core.RoleCoordinator)
	if err != nil {
		t.Fatal(err)
	}
	inspect := func(_ context.Context, _, expected, session string) (nativecontrol.Inspection, error) {
		if expected != workspace {
			t.Fatal("wrong workspace")
		}
		switch session {
		case old.SessionID:
			return nativecontrol.Inspection{State: nativecontrol.Mismatch, Reason: "thread_workspace_mismatch"}, nil
		case replacement.SessionID:
			return nativecontrol.Inspection{State: nativecontrol.Observed, Thread: &nativecontrol.ThreadState{Status: "idle"}}, nil
		default:
			t.Fatal("unrelated session")
			return nativecontrol.Inspection{}, nil
		}
	}
	if _, _, err := approveEnrollment(m, replacement.Code, true, nil, inspect); err == nil {
		t.Fatal("ready peer permitted transfer")
	}
	if _, err := db.BlockTask(m.ProjectID, peer.ID, peer.Version, "DEPENDENCY", "inert fixture", "future verification"); err != nil {
		t.Fatal(err)
	}
	if err := db.RequireStableCoordinatorTransfer(m.ProjectID, old.SessionID, replacement.SessionID, false); err == nil {
		t.Fatal("unstarted transfer bypassed explicit planning guard")
	}
	updated, _, err := approveEnrollment(m, replacement.Code, true, nil, inspect)
	if err != nil {
		t.Fatal(err)
	}
	if updated.CoordinatorSession != replacement.SessionID || updated.DispatchMode != "MANUAL" {
		t.Fatal("unexpected transfer scope")
	}
	newBinding, err := BindCoordinator(m.ProjectRoot)
	if err != nil || newBinding.Workspace(grant.Version) != workspace {
		t.Fatal("stable workspace lost", err)
	}
	if err := db.ValidateCoordinatorGrant(grant); err == nil {
		t.Fatal("displaced planning grant retained authority")
	}
	view, err := db.ProjectSnapshot(m.ProjectID)
	if err != nil || view.AssignmentCapacity["live_assignments"] != 0 || view.TaskStates["BLOCKED"] != 2 {
		t.Fatal("transfer changed blocked tasks or assignment capacity", err)
	}
}

func TestCanaryEvidenceRequiresExactBinding(t *testing.T) {
	m := Manifest{CoordinatorSession: "session", CanaryScheduleID: "schedule"}
	if validCanaryEvidence(m, "native-session:;marker=AGENT_HARNESS_CANARY_OK;schedule:schedule") {
		t.Fatal("empty native session was accepted")
	}
	if !validCanaryEvidence(m, "native-session:session;marker=AGENT_HARNESS_CANARY_OK;schedule:schedule") {
		t.Fatal("valid canary evidence was rejected")
	}
}

func TestNativeObservationEvidenceRejectsDegradedCoverage(t *testing.T) {
	valid := map[string]any{"event_name": "UserPromptSubmit", "coverage": "observed_metadata_only", "unsupported": false}
	if !validNativeObservationEvidence(valid) {
		t.Fatal("valid native observation was rejected")
	}
	for _, degraded := range []map[string]any{
		{"event_name": "UserPromptSubmit", "coverage": "rejected_payload", "unsupported": false},
		{"event_name": "UserPromptSubmit", "coverage": "metadata_truncated", "unsupported": false},
		{"event_name": "Unknown", "coverage": "observed_metadata_only", "unsupported": false},
		{"event_name": "UserPromptSubmit", "coverage": "observed_metadata_only", "unsupported": true},
	} {
		if validNativeObservationEvidence(degraded) {
			t.Fatalf("degraded native observation was accepted: %#v", degraded)
		}
	}
}

func TestSetupRejectsConflictingExistingRegistration(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "one", "project")
	other := filepath.Join(base, "two", "project")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(other, 0700); err != nil {
		t.Fatal(err)
	}
	old := os.Getenv("LOCALAPPDATA")
	defer os.Setenv("LOCALAPPDATA", old)
	_ = os.Setenv("LOCALAPPDATA", filepath.Join(base, "localappdata"))
	if _, err := Setup(root, "dogfood"); err != nil {
		t.Fatal(err)
	}
	if _, err := Setup(other, "dogfood"); err == nil {
		t.Fatal("conflicting registration was accepted")
	}
}

func TestBootstrapIsIdempotentAndDoesNotOverwriteConfig(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "project")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	old := os.Getenv("LOCALAPPDATA")
	defer os.Setenv("LOCALAPPDATA", old)
	_ = os.Setenv("LOCALAPPDATA", filepath.Join(base, "localappdata"))
	first, err := Bootstrap(root, "dogfood")
	if err != nil || first.Config != "CREATED" {
		t.Fatalf("bootstrap failed: %+v %v", first, err)
	}
	second, err := Bootstrap(root, "dogfood")
	if err != nil || second.Config != "EXISTS" {
		t.Fatalf("bootstrap was not idempotent: %+v %v", second, err)
	}
	if err := os.WriteFile(first.ConfigPath, []byte("different"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Bootstrap(root, "dogfood"); err == nil {
		t.Fatal("bootstrap overwrote conflicting project config")
	}
}
