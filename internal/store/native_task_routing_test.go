package store

import (
	"errors"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestPrivateReviewerTaskRejectsAlternateClaimRoutes(t *testing.T) {
	f := newWorkerHoldFixture(t)
	const reviewer = "12345678-abcd-7abc-8abc-123456789abc"
	const provisional = "alternate-provisional-reviewer"
	const unrelated = "alternate-enrolled-reviewer"
	f.provision(t, "private-reviewer", reviewer, core.RoleReviewer)
	project := f.grant.ProjectID
	if _, _, err := f.db.RegisterProvisionalSession(provisional, project, core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	if err := f.db.EnrollSessionForProjectRole(unrelated, project, core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	task := f.admitReview(t, "private-review")
	if !task.NativeRequired || !strings.Contains(Marshal(task), `"native_required":true`) {
		t.Fatalf("private reviewer admission omitted route: %+v", task)
	}
	for _, alternate := range []string{provisional, unrelated} {
		if ready, err := f.db.ReadyTasksForSession(project, alternate, 10); err != nil || len(ready) != 0 {
			t.Fatalf("alternate identity saw private work: %+v, %v", ready, err)
		}
		if _, err := f.db.ClaimIdempotentForProject(task.ID, project, alternate, task.Version, "alternate-claim"); !errors.Is(err, errTaskRequiresNativeDispatch) {
			t.Fatalf("alternate identity claim = %v", err)
		}
	}
	if ready, err := f.db.ReadyNativeTasks(project, f.grant.MissionID, task.ID, f.grant.SessionID, 1); err != nil || len(ready) != 0 {
		t.Fatalf("unbound native readiness advertised private work: %+v, %v", ready, err)
	}
	if _, _, _, err := f.db.ClaimAndQueueTaskDirective(task.ID, unrelated, project, task.Version, "unbound-claim"); !errors.Is(err, errTaskRequiresNativeDispatch) {
		t.Fatalf("unbound native claim = %v", err)
	}
	if _, _, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(f.grant, task.ID, unrelated, task.Version, "wrong-runtime"); err == nil {
		t.Fatal("private grant routed to an unrelated enrolled reviewer")
	}
	if status, err := f.db.StatusForProject(task.ID, project); err != nil || status["native_required"] != true || status["generation"] != 0 {
		t.Fatalf("denied claims changed the task or lost route readback: %+v, %v", status, err)
	}
	if ready, err := f.db.ReadyDelegatedNativeTasks(f.grant, task.ID, 1); err != nil || len(ready) != 1 || ready[0].ID != task.ID || !ready[0].NativeRequired {
		t.Fatalf("exact native route refused private work: %+v, %v", ready, err)
	}
	if a, outbox, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(f.grant, task.ID, reviewer, task.Version, "private-native"); err != nil || a.SessionID != reviewer || outbox == "" {
		t.Fatalf("exact native claim = %+v/%s, %v", a, outbox, err)
	}
}

func TestPrivateReviewerRoutePersistsAcrossGrantRotationAndRestart(t *testing.T) {
	f := newWorkerHoldFixture(t)
	const objective = "review task from preceding policy"
	project, mission, coordinator := f.grant.ProjectID, f.grant.MissionID, f.grant.SessionID
	planning, err := f.db.IssueCoordinatorGrant(project, mission, coordinator, f.grant.Version, 2)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := f.db.CoordinatorAdmitTask(planning, "old-review", objective, "TEST", core.RoleReviewer, nil)
	if err != nil || legacy.NativeRequired || strings.Contains(Marshal(legacy), "native_required") {
		t.Fatalf("planning route changed the legacy admission: %+v, %v", legacy, err)
	}
	// Simulate opening a pre-upgrade database with cooperative tasks and their
	// original stored replay responses.
	if _, err := f.db.db.Exec(`ALTER TABLE tasks DROP COLUMN native_required`); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	provisionOnly := issueNativeWorkerFixture(t, f.db, planning)
	if task, err := f.db.CoordinatorAdmitTask(provisionOnly, "provision-admit", objective, "TEST", core.RoleReviewer, nil); err != nil || task.NativeRequired {
		t.Fatalf("provision-only grant changed task route: %+v, %v", task, err)
	}
	provisionOnly.CodexExecutable = coordinatorExecutableFixture(t)
	private := issueNativeWorkerFixture(t, f.db, provisionOnly)
	if replay, err := f.db.CoordinatorAdmitTask(private, "old-review", objective, "TEST", core.RoleReviewer, nil); err != nil || Marshal(replay) != Marshal(legacy) {
		t.Fatalf("private grant changed the legacy replay response: %+v, %v", replay, err)
	}
	if task, err := f.db.CoordinatorAdmitTask(private, "ordinary-implementation", "ordinary work", "TEST", core.RoleImplementation, nil); err != nil || task.NativeRequired {
		t.Fatalf("private grant changed a different role's legacy route: %+v, %v", task, err)
	}
	if _, operatorTask, err := f.db.AdmitTaskForMission(project, mission, "operator review", "TEST", core.RoleReviewer, nil); err != nil || operatorTask.NativeRequired {
		t.Fatalf("operator admission adopted private policy: %+v, %v", operatorTask, err)
	}
	stream, err := f.db.CoordinatorCreateWorkstream(private, "workstream", "Independent review", "Evaluate private work")
	if err != nil {
		t.Fatal(err)
	}
	marked, err := f.db.CoordinatorAdmitTaskInWorkstream(private, "new-review", "scoped private review", "TEST", core.RoleReviewer, nil, stream.ID)
	if err != nil || !marked.NativeRequired {
		t.Fatalf("workstream admission missed private route: %+v, %v", marked, err)
	}
	const reviewer = "legacy-reviewer"
	if err := f.db.EnrollSessionForProjectRole(reviewer, project, core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	dispatchOnly, err := f.db.IssueCoordinatorDispatchGrant(project, mission, coordinator, private.Version, 2, private.CodexExecutable)
	if err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	if replay, err := f.db.CoordinatorAdmitTaskInWorkstream(dispatchOnly, "new-review", "scoped private review", "TEST", core.RoleReviewer, nil, stream.ID); err != nil || Marshal(replay) != Marshal(marked) {
		t.Fatalf("rotated grant changed private replay route: %+v, %v", replay, err)
	}
	if _, err := f.db.ReadyDelegatedNativeTasks(private, marked.ID, 1); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("stale private grant advertised dispatch: %v", err)
	}
	if ready, err := f.db.ReadyDelegatedNativeTasks(dispatchOnly, marked.ID, 1); err != nil || len(ready) != 0 {
		t.Fatalf("dispatch-only rotation downgraded private readiness: %+v, %v", ready, err)
	}
	if _, _, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(dispatchOnly, marked.ID, reviewer, marked.Version, "rotated-unbound"); !errors.Is(err, errTaskRequiresNativeDispatch) {
		t.Fatalf("dispatch-only rotation downgraded actual claim: %v", err)
	}
	if _, err := f.db.RevokeCoordinatorGrant(project, dispatchOnly.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ClaimIdempotentForProject(marked.ID, project, reviewer, marked.Version, "after-revoke"); !errors.Is(err, errTaskRequiresNativeDispatch) {
		t.Fatalf("revocation downgraded task claim: %v", err)
	}
	if _, err := f.db.ClaimIdempotentForProject(legacy.ID, project, reviewer, legacy.Version, "cooperative-legacy"); err != nil {
		t.Fatalf("older cooperative task lost its claim route: %v", err)
	}
	if status, err := f.db.StatusForProject(marked.ID, project); err != nil || status["native_required"] != true || status["workstream_id"] != stream.ID {
		t.Fatalf("durable private route status = %+v, %v", status, err)
	}
}

func TestNativeRequiredTaskPreservesHistoricalClaimReadbackAndFencesEvidence(t *testing.T) {
	f := newWorkerHoldFixture(t)
	task := f.admitReview(t, "historical-private-review")
	project := f.grant.ProjectID
	const alternate, request = "cooperative-legacy-owner", "legacy-request"
	if _, _, err := f.db.RegisterProvisionalSession(alternate, project, core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	a := core.Assignment{ID: core.NewID(), TaskID: task.ID, SessionID: alternate, Generation: 1, State: "CLAIMED"}
	if _, err := f.db.db.Exec(`INSERT INTO assignments(id,task_id,session_id,generation,state,created_at)
		VALUES(?,?,?,?,?,'fixture')`, a.ID, a.TaskID, a.SessionID, a.Generation, a.State); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.db.Exec(`UPDATE tasks SET state='ASSIGNED',version=2,generation=1 WHERE id=?`, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.db.Exec(`INSERT INTO idempotency(scope,request_id,payload_hash,response,created_at) VALUES(?,?,?,?,'fixture')`,
		alternate, request, hashPayload(task.ID, alternate, task.Version), Marshal(a)); err != nil {
		t.Fatal(err)
	}
	if replay, err := f.db.ClaimIdempotentForProject(task.ID, project, alternate, task.Version, request); err != nil || replay != a {
		t.Fatalf("historic exact claim readback = %+v, %v", replay, err)
	}
	if _, err := f.db.QueueTaskDirective(a, project); !errors.Is(err, errTaskRequiresNativeDispatch) {
		t.Fatalf("historical assignment gained unconditional native queue authority: %v", err)
	}
	if _, err := f.db.CheckpointForSession(project, a, "{}"); err != nil {
		t.Fatal(err)
	}
	if evidence, assurance, err := f.db.SubmitWorkerEvidence(project, a, task.RequiredGate, "OBSERVED", "PASS", "sha256:claim"); err != nil || assurance != "CLAIM" {
		t.Fatalf("historical worker evidence = %s/%s, %v", evidence, assurance, err)
	}
	const legacy = "pre-fence-evidence"
	if _, err := f.db.db.Exec(`INSERT INTO evidence(id,task_id,assignment_id,generation,kind,assurance,outcome,digest,created_at)
		VALUES(?,?,?,?,?,'OBSERVED','PASS','sha256:old-claim','fixture')`, legacy, a.TaskID, a.ID, a.Generation, task.RequiredGate); err != nil {
		t.Fatal(err)
	}
	if err := f.db.AcceptForSession(project, a, legacy); err == nil || !strings.Contains(err.Error(), "requires independent verification") {
		t.Fatalf("historical cooperative evidence bypassed task routing policy: %v", err)
	}
}

func TestNativeRequiredTaskDeclinesHistoricalUnboundDirectiveRetry(t *testing.T) {
	f := newDirectiveRetryFixture(t, false)
	f.recordFailure(t)
	// Recreate a persisted effect from the unbound path on a private task.
	if _, err := f.db.db.Exec(`UPDATE tasks SET native_required=1,required_role='reviewer' WHERE id=?`, f.assignment.TaskID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.db.Exec(`UPDATE sessions SET role='reviewer' WHERE id=?`, f.assignment.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ReadDefiniteDirectiveRetryTarget(f.grant, f.outbox, "unbound-retry"); err == nil {
		t.Fatal("unbound dispatch could read an eligible retry for a private task")
	}
	if result, err := f.reserve("unbound-retry"); err == nil || result.Fresh {
		t.Fatalf("unbound dispatch reserved a retry for a private task: %+v, %v", result, err)
	}
}
