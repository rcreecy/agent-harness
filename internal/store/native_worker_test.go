package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
)

const workerFixtureUUID = "12345678-abcd-7abc-8abc-123456789abc"

func TestBoundNativeDispatchSkipsOtherRuntimesAndUnresolvedGoals(t *testing.T) {
	s, planning, _ := sessionAuthorityFixture(t)
	var err error
	planning.CodexExecutable, err = os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	grant := issueNativeWorkerFixture(t, s, planning)
	const manual = "12345678-4321-7abc-8abc-123456789abc"
	if err := s.EnrollSessionForProjectRole(manual, grant.ProjectID, core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	task, err := s.CoordinatorAdmitTask(grant, "admit-review", "Review the fixture", "TEST", core.RoleReviewer, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.ClaimAndQueueDelegatedTaskDirective(grant, task.ID, manual, task.Version, "foreign-runtime"); err == nil ||
		!strings.Contains(err.Error(), "not observed") {
		t.Fatalf("manually enrolled worker entered the wrong native runtime: %v", err)
	}
	reservation, err := s.ReserveNativeWorker(grant, "test-reviewer", core.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishNativeWorker(grant, reservation.ID, NativeWorkerObserved, workerFixtureUUID); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.ClaimAndQueueTaskDirective(task.ID, workerFixtureUUID, grant.ProjectID, task.Version, "default-native-runtime"); err == nil ||
		!strings.Contains(err.Error(), "requires its delegated native runtime") {
		t.Fatalf("private runtime worker was accepted by the default route: %v", err)
	}
	if unbound, err := s.UnassignedNativeDispatchSessionForRole(grant.ProjectID, core.RoleReviewer); err != nil || unbound != manual {
		t.Fatalf("unbound selection found the wrong route: %q, %v", unbound, err)
	}
	if _, err := s.PauseNativeGoal(grant, "uncertain-goal", workerFixtureUUID, "", 0,
		func(string, string, string, int64) (nativecontrol.GoalEditResult, error) {
			return nativecontrol.GoalEditResult{State: nativecontrol.Unknown, Attempted: true}, nil
		}); err != nil {
		t.Fatal(err)
	}
	if ready, err := s.ReadyDelegatedNativeTasks(grant, task.ID, 1); err != nil || len(ready) != 0 {
		t.Fatalf("available route was invented despite two ineligible sessions: %v, %v", ready, err)
	}
	if _, _, _, err := s.ClaimAndQueueDelegatedTaskDirective(grant, task.ID, workerFixtureUUID, task.Version, "unresolved-goal"); err == nil ||
		!strings.Contains(err.Error(), "unresolved native Goal") {
		t.Fatalf("uncertain native Goal permitted a new claim: %v", err)
	}
	report, err := s.ReconcileReport(grant.ProjectID, "")
	if err != nil || report["unresolved_native_goal_edits"] != 1 || report["action"] != "MANUAL_RECONCILE_REQUIRED" {
		t.Fatalf("uncertain native Goal missing in recovery report: %v, %v", report, err)
	}
	items := report["unresolved_native_goal_edit_items"].([]map[string]string)
	if len(items) != 1 || items[0]["request_id"] != "uncertain-goal" || items[0]["session_id"] != workerFixtureUUID {
		t.Fatalf("recovery report did not identify the affected request: %v", items)
	}
	if err := s.PauseDispatch(); err != nil {
		t.Fatal(err)
	}
	pausedGeneration, err := s.DispatchGeneration()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ResumeDispatchWithManifest(grant.ProjectID, grant.SessionID, pausedGeneration, nil); err == nil ||
		!strings.Contains(err.Error(), "unresolved native Goal edits") {
		t.Fatalf("dispatch resumed with an unresolved Goal edit: %v", err)
	}
	if _, err := s.ReconcileNativeGoal(grant.ProjectID, grant.MissionID, workerFixtureUUID, "uncertain-goal", "fixture operator disposition"); err != nil {
		t.Fatal(err)
	}
	if err := s.ResumeDispatchWithManifest(grant.ProjectID, grant.SessionID, pausedGeneration, nil); err != nil {
		t.Fatal(err)
	}
	pool, err := s.UnassignedBoundNativeWorkers(grant, core.RoleReviewer)
	if err != nil || len(pool) != 1 || pool[0] != workerFixtureUUID {
		t.Fatalf("resolved worker was not routed: %q, %v", pool, err)
	}
	selected := pool[0]
	if assignment, _, _, err := s.ClaimAndQueueDelegatedTaskDirective(grant, task.ID, selected, task.Version, "resolved-goal"); err != nil || assignment.SessionID != selected {
		t.Fatalf("could not assign to verified route: %v, %v", assignment, err)
	}
	// Simulate an older enrollment that stored another casing of the same
	// native UUID under an unrelated project.
	alias := strings.ToUpper(workerFixtureUUID)
	if err := s.EnrollSessionForProjectRole(alias, "foreign", core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	foreignMission, foreignTask, err := s.AdmitProjectTaskForRole("foreign", "Foreign review", "TEST", core.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	if ready, err := s.ReadyNativeTasks("foreign", foreignMission.MissionID, "", "foreign-coordinator", 1); err != nil || len(ready) != 0 {
		t.Fatalf("legacy case alias was selected by the default route: %v, %v", ready, err)
	}
	if _, _, _, err := s.ClaimAndQueueTaskDirective(foreignTask.ID, alias, "foreign", foreignTask.Version, "default-alias"); err == nil ||
		!strings.Contains(err.Error(), "requires its delegated native runtime") {
		t.Fatalf("legacy case alias bypassed the runtime fence: %v", err)
	}
}

func TestNativeWorkerProvisionReservesOnceAndEnrollsOnlyObservedIdentity(t *testing.T) {
	s, planning, _ := sessionAuthorityFixture(t)
	if _, err := s.ReserveNativeWorker(planning, "worker-request", core.RoleImplementation); err == nil {
		t.Fatal("planning grant reserved a native worker")
	}
	grant := issueNativeWorkerFixture(t, s, planning)
	first, err := s.ReserveNativeWorker(grant, "worker-request", "worker")
	if err != nil || !first.Fresh || first.State != NativeWorkerPending || first.NativeSessionID != "" || first.Role != core.RoleImplementation {
		t.Fatalf("new reservation = %+v, %v", first, err)
	}
	if _, err := s.ReserveNativeWorker(grant, "fresh-id", core.RoleImplementation); err == nil {
		t.Fatal("fresh request bypassed pending native provisioning")
	}
	first.Fresh = false
	reopened, err := OpenReadOnly(s.path)
	if err != nil {
		t.Fatal(err)
	}
	replay, replayErr := reopened.ReserveNativeWorker(grant, "worker-request", core.RoleImplementation)
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	if replayErr != nil || replay != first {
		t.Fatalf("pending replay after reopening = %+v, %v; want %+v", replay, replayErr, first)
	}
	if _, err := s.ReserveNativeWorker(grant, "worker-request", core.RoleReviewer); err == nil {
		t.Fatal("request replay changed the worker role")
	}
	if _, err := s.ReserveNativeWorker(grant, "coordinator-request", core.RoleCoordinator); err == nil {
		t.Fatal("worker provisioning admitted a coordinator role")
	}
	if _, err := s.FinishNativeWorker(grant, first.ID, NativeWorkerObserved, "fabricated-id"); err == nil {
		t.Fatal("non-UUID native identity was enrolled")
	}
	if _, err := s.SessionRole(grant.ProjectID, workerFixtureUUID); err == nil {
		t.Fatal("reservation granted worker ownership before a resolved observation")
	}
	finished, err := s.FinishNativeWorker(grant, first.ID, NativeWorkerObserved, workerFixtureUUID)
	if err != nil || finished.Fresh || finished.State != NativeWorkerObserved || finished.NativeSessionID != workerFixtureUUID || finished.FinishedAt == "" {
		t.Fatalf("observed outcome = %+v, %v", finished, err)
	}
	if err := s.RequireEnrolledRole(grant.ProjectID, workerFixtureUUID, core.RoleImplementation); err != nil {
		t.Fatalf("observed worker lacked the scoped enrolled role: %v", err)
	}
	if replay, err := s.FinishNativeWorker(grant, first.ID, NativeWorkerObserved, strings.ToUpper(workerFixtureUUID)); err != nil || replay != finished {
		t.Fatalf("finish replay = %+v, %v", replay, err)
	}
	if replay, err := s.ReserveNativeWorker(grant, "worker-request", core.RoleImplementation); err != nil || replay != finished {
		t.Fatalf("terminal reserve replay = %+v, %v", replay, err)
	}
	if _, err := s.FinishNativeWorker(grant, first.ID, NativeWorkerUnknown, workerFixtureUUID); err == nil {
		t.Fatal("terminal outcome was overwritten")
	}
	duplicate, err := s.ReserveNativeWorker(grant, "duplicate-identity", core.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishNativeWorker(grant, duplicate.ID, NativeWorkerObserved, strings.ToUpper(workerFixtureUUID)); err == nil {
		t.Fatal("native UUID was enrolled a second time")
	}
	var enrolled, events, claims, directives int
	if err := s.db.QueryRow(`SELECT
		(SELECT count(*) FROM sessions WHERE project_id=? AND id=? AND status='ENROLLED'),
		(SELECT count(*) FROM events WHERE kind='NATIVE_WORKER_PROVISION_OBSERVED'),
		(SELECT count(*) FROM assignments), (SELECT count(*) FROM outbox WHERE kind='TASK_DIRECTIVE')`,
		grant.ProjectID, workerFixtureUUID).Scan(&enrolled, &events, &claims, &directives); err != nil ||
		enrolled != 1 || events != 1 || claims != 0 || directives != 0 {
		t.Fatalf("native worker outcomes enrolled/events/claims/directives = %d/%d/%d/%d, %v", enrolled, events, claims, directives, err)
	}
}

func TestNativeWorkerAmbiguousAndDefiniteOutcomesNeverEnrollOrRetry(t *testing.T) {
	s, planning, _ := sessionAuthorityFixture(t)
	grant := issueNativeWorkerFixture(t, s, planning)
	for _, fixture := range []struct{ request, state, nativeID string }{
		{"unconfirmed", NativeWorkerUnknown, workerFixtureUUID},
		{"no-attempt", NativeWorkerFailedDefinite, ""},
	} {
		first, err := s.ReserveNativeWorker(grant, fixture.request, core.RoleReviewer)
		if err != nil || !first.Fresh {
			t.Fatalf("new reservation for %s = %+v, %v", fixture.state, first, err)
		}
		if fixture.state == NativeWorkerFailedDefinite {
			if _, err := s.FinishNativeWorker(grant, first.ID, fixture.state, workerFixtureUUID); err == nil {
				t.Fatal("definite no-attempt outcome accepted a thread UUID")
			}
		}
		finished, err := s.FinishNativeWorker(grant, first.ID, fixture.state, fixture.nativeID)
		if err != nil || finished.State != fixture.state || finished.NativeSessionID != fixture.nativeID {
			t.Fatalf("outcome for %s = %+v, %v", fixture.state, finished, err)
		}
		if replay, err := s.ReserveNativeWorker(grant, fixture.request, core.RoleReviewer); err != nil || replay != finished || replay.Fresh {
			t.Fatalf("terminal request permitted a retry: %+v, %v", replay, err)
		}
		if _, err := s.FinishNativeWorker(grant, first.ID, NativeWorkerObserved, workerFixtureUUID); err == nil {
			t.Fatalf("terminal %s outcome converted to observed", fixture.state)
		}
		if fixture.state == NativeWorkerUnknown {
			if _, err := s.ReserveNativeWorker(grant, "fresh-id", core.RoleReviewer); err == nil {
				t.Fatal("fresh request bypassed uncertain native provisioning")
			}
			if _, err := s.ReconcileNativeWorker(grant.ProjectID, grant.MissionID, fixture.request, "runtime observation remained unconfirmed"); err != nil {
				t.Fatal(err)
			}
		}
	}
	var enrolled int
	if err := s.db.QueryRow(`SELECT count(*) FROM sessions WHERE role<>'coordinator'`).Scan(&enrolled); err != nil || enrolled != 0 {
		t.Fatalf("unobserved work enrolled %d workers: %v", enrolled, err)
	}
}

func TestNativeWorkerProvisionFencesPauseAndAttempts(t *testing.T) {
	s, planning, _ := sessionAuthorityFixture(t)
	if _, err := s.CoordinatorNativeWorkerProvisionBudget(planning); err == nil {
		t.Fatal("planning grant exposed a native provisioning budget")
	}
	grant := issueNativeWorkerFixture(t, s, planning)
	readBudget := func(expected int) {
		t.Helper()
		budget, err := s.CoordinatorNativeWorkerProvisionBudget(grant)
		if err != nil || budget != (NativeWorkerProvisionBudget{Limit: nativeWorkerAttemptLimit, Used: expected, Remaining: nativeWorkerAttemptLimit - expected}) {
			t.Fatalf("provision budget after %d attempts: %+v, %v", expected, budget, err)
		}
	}
	readBudget(0)
	for i := 0; i < nativeWorkerAttemptLimit; i++ {
		reservation, err := s.ReserveNativeWorker(grant, fmt.Sprintf("allowed-%d", i), core.RoleReviewer)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.FinishNativeWorker(grant, reservation.ID, NativeWorkerFailedDefinite, ""); err != nil {
			t.Fatal(err)
		}
		readBudget(i + 1)
	}
	if _, err := s.ReserveNativeWorker(grant, "over-budget", core.RoleReviewer); err == nil || !strings.Contains(err.Error(), "budget exhausted") {
		t.Fatalf("over-budget native attempt = %v", err)
	}
	if err := s.PauseDispatch(); err != nil {
		t.Fatal(err)
	}
	displaced := grant
	grant = issueNativeWorkerFixture(t, s, grant)
	if _, err := s.CoordinatorNativeWorkerProvisionBudget(displaced); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("displaced coordinator could read provisioning budget: %v", err)
	}
	readBudget(0)
	if _, err := s.ReserveNativeWorker(grant, "while-paused", core.RoleReviewer); err == nil || !strings.Contains(err.Error(), "enabled runtime dispatch") {
		t.Fatalf("native attempt while dispatch paused = %v", err)
	}
	mission, err := s.CoordinatorMissionProgress(grant)
	if err != nil || mission.NativeExecution != (MissionNativeExecution{ProvisionAttempts: nativeWorkerAttemptLimit}) {
		t.Fatalf("grant replacement lost recorded prior provisioning attempts: %+v, %v", mission.NativeExecution, err)
	}
}

func TestNativeWorkerProvisionHonorsOperatorBudget(t *testing.T) {
	s, grant, _ := sessionAuthorityFixture(t)
	planning := grant
	planning.MaxProvisionAttempts = 2
	if _, err := s.issueCoordinatorGrant(planning, grant.Version); err == nil {
		t.Fatal("planning grant accepted a native provisioning budget")
	}
	grant.WorkspaceWriters = true
	grant.CodexExecutable = coordinatorExecutableFixture(t)
	grant.ArtifactGitExecutable = grant.CodexExecutable
	grant.WritableCodexProfile = t.TempDir()
	for _, limit := range []int{-1, MaxNativeWorkerProvisionAttempts + 1} {
		invalid := grant
		invalid.MaxProvisionAttempts = limit
		if _, err := s.issueCoordinatorGrant(invalid, grant.Version); err == nil {
			t.Fatalf("accepted invalid provisioning budget %d", limit)
		}
	}
	grant.MaxProvisionAttempts = 2
	grant = issueNativeWorkerFixture(t, s, grant)
	for _, request := range []string{"first", "second"} {
		worker, err := s.ReserveNativeWorker(grant, request, core.RoleReviewer)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.FinishNativeWorker(grant, worker.ID, NativeWorkerFailedDefinite, ""); err != nil {
			t.Fatal(err)
		}
	}
	if budget, err := s.CoordinatorNativeWorkerProvisionBudget(grant); err != nil || budget != (NativeWorkerProvisionBudget{Limit: 2, Used: 2}) {
		t.Fatalf("custom limit readback = %+v, %v", budget, err)
	}
	if _, err := s.ReserveNativeWorker(grant, "third", core.RoleReviewer); err == nil || !strings.Contains(err.Error(), "budget exhausted") {
		t.Fatalf("configured limit allowed another allocation: %v", err)
	}
	forged := grant
	forged.MaxProvisionAttempts++
	if _, err := s.ReserveNativeWorker(forged, "third", core.RoleReviewer); err == nil {
		t.Fatal("caller-supplied budget replaced the operator's cap")
	}
	if replay, err := s.ReserveNativeWorker(grant, "second", core.RoleReviewer); err != nil || replay.Fresh || replay.State != NativeWorkerFailedDefinite {
		t.Fatalf("exhaustion blocked exact request replay: %+v, %v", replay, err)
	}
}

func TestNativeWorkerScopeAndCurrentGrantFenceFinishing(t *testing.T) {
	s, planning, _ := sessionAuthorityFixture(t)
	grant := issueNativeWorkerFixture(t, s, planning)
	initial, err := s.ReserveNativeWorker(grant, "worker-request", core.RoleImplementation)
	if err != nil {
		t.Fatal(err)
	}
	foreignMission, _ := coordinatorMissionFixture(t, s, "other", "other-coordinator")
	foreignPlanning, err := s.IssueCoordinatorGrant("other", foreignMission.MissionID, "other-coordinator", 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	foreign := issueNativeWorkerFixture(t, s, foreignPlanning)
	if _, err := s.FinishNativeWorker(foreign, initial.ID, NativeWorkerObserved, workerFixtureUUID); err == nil {
		t.Fatal("foreign grant completed the reservation")
	}
	replacement := issueNativeWorkerFixture(t, s, grant)
	if _, err := s.FinishNativeWorker(grant, initial.ID, NativeWorkerObserved, workerFixtureUUID); err == nil {
		t.Fatal("stale grant completed the reservation")
	}
	if _, err := s.FinishNativeWorker(replacement, initial.ID, NativeWorkerObserved, workerFixtureUUID); err == nil {
		t.Fatal("replacement grant completed another grant's attempt")
	}
	initial.Fresh = false
	if replay, err := s.ReserveNativeWorker(replacement, "worker-request", core.RoleImplementation); err != nil || replay != initial {
		t.Fatalf("replacement did not reconstruct the original reservation: %+v, %v", replay, err)
	}
}

func TestNativeWorkerEnrollmentRollsBackWithOutcomeAudit(t *testing.T) {
	s, planning, _ := sessionAuthorityFixture(t)
	grant := issueNativeWorkerFixture(t, s, planning)
	initial, err := s.ReserveNativeWorker(grant, "worker-request", core.RoleImplementation)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER fixture_worker_audit_failure BEFORE INSERT ON events
		WHEN NEW.kind='NATIVE_WORKER_PROVISION_OBSERVED' BEGIN SELECT RAISE(ABORT,'fixture'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishNativeWorker(grant, initial.ID, NativeWorkerObserved, workerFixtureUUID); err == nil {
		t.Fatal("observation returned success without its required audit event")
	}
	if _, err := s.SessionRole(grant.ProjectID, workerFixtureUUID); err == nil {
		t.Fatal("worker enrollment survived a rolled-back observation")
	}
	initial.Fresh = false
	if replay, err := s.ReserveNativeWorker(grant, "worker-request", core.RoleImplementation); err != nil || replay != initial {
		t.Fatalf("failed finish changed retryability or outcome: %+v, %v", replay, err)
	}
}

func TestCoordinatorNativeWorkerRequestsReadBackExactMissionAfterReopen(t *testing.T) {
	s, planning, _ := sessionAuthorityFixture(t)
	grant := issueNativeWorkerFixture(t, s, planning)
	for i := 0; i < nativeWorkerReadbackLimit+2; i++ {
		if i > 0 && i%nativeWorkerAttemptLimit == 0 {
			grant = issueNativeWorkerFixture(t, s, grant)
		}
		reservation, err := s.ReserveNativeWorker(grant, fmt.Sprintf("worker-%02d", i), core.RoleImplementation)
		if err != nil {
			t.Fatal(err)
		}
		createdAt := fmt.Sprintf("2026-12-09T00:00:%02dZ", i)
		if _, err := s.db.Exec(`UPDATE native_worker_provisions SET created_at=? WHERE id=?`, createdAt, reservation.ID); err != nil {
			t.Fatal(err)
		}
		if i != nativeWorkerReadbackLimit+1 {
			if _, err := s.FinishNativeWorker(grant, reservation.ID, NativeWorkerFailedDefinite, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	peer, _, err := s.AdmitProjectTask(grant.ProjectID, "same project outside granted mission", "CANARY")
	if err != nil {
		t.Fatal(err)
	}
	peerPlanning, err := s.IssueCoordinatorGrant(grant.ProjectID, peer.MissionID, grant.SessionID, grant.Version, 2)
	if err != nil {
		t.Fatal(err)
	}
	peerGrant := issueNativeWorkerFixture(t, s, peerPlanning)
	if _, err := s.ReserveNativeWorker(peerGrant, "same-project-peer", core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	foreignMission, _ := coordinatorMissionFixture(t, s, "other", "other-coordinator")
	foreignPlanning, err := s.IssueCoordinatorGrant("other", foreignMission.MissionID, "other-coordinator", 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	foreignGrant := issueNativeWorkerFixture(t, s, foreignPlanning)
	if _, err := s.ReserveNativeWorker(foreignGrant, "other-project", core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinatorNativeWorkerRequests(grant); err == nil {
		t.Fatal("stale grant listed provisioning history")
	}
	reader, err := s.IssueCoordinatorGrant(grant.ProjectID, grant.MissionID, grant.SessionID, peerGrant.Version, 2)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenReadOnly(s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	requests, err := reopened.CoordinatorNativeWorkerRequests(reader)
	if err != nil || len(requests) != nativeWorkerReadbackLimit {
		t.Fatalf("bounded readback returned %d records, %v", len(requests), err)
	}
	for i, request := range requests {
		wantID := fmt.Sprintf("worker-%02d", nativeWorkerReadbackLimit+1-i)
		if request.ProjectID != grant.ProjectID || request.MissionID != grant.MissionID || request.Fresh || request.RequestID != wantID {
			t.Fatalf("unscoped, out-of-order, or retryable readback: %+v, want %s", request, wantID)
		}
	}
	if requests[0].State != NativeWorkerPending || requests[1].State != NativeWorkerFailedDefinite {
		t.Fatalf("readback omitted persisted outcome states: %s, %s", requests[0].State, requests[1].State)
	}
}

func issueNativeWorkerFixture(t *testing.T, s *Store, grant CoordinatorGrant) CoordinatorGrant {
	t.Helper()
	// Store fixtures authorize a synthetic path without starting a listener or
	// inferring that the installed native runtime accepted it.
	grant.NativeSocket = filepath.Join(t.TempDir(), "fixture.sock")
	grant.Version++
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := writeCoordinatorGrant(tx, grant, "COORDINATOR_GRANT_ISSUED", "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return grant
}
