package store

import (
	"errors"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestProvisionedReviewerClaimsOnlyThroughDelegatedNativeDispatch(t *testing.T) {
	f := newWorkerHoldFixture(t)
	const reviewer = "12345678-abcd-7abc-8abc-123456789abc"
	f.provision(t, "native-reviewer", reviewer, core.RoleReviewer)
	task := f.admitReview(t, "native-review")
	project := f.grant.ProjectID
	if _, err := f.db.ClaimIdempotentForProject(task.ID, project, reviewer, task.Version, "cooperative"); !errors.Is(err, errNativeWorkerRequiresDispatch) {
		t.Fatalf("provisioned reviewer cooperative claim = %v", err)
	}
	if ready, err := f.db.ReadyTasksForSession(project, reviewer, 1); err != nil || len(ready) != 0 {
		t.Fatalf("cooperative readiness advertised work to the provisioned reviewer: %+v, %v", ready, err)
	}
	if state, err := f.db.StatusForProject(task.ID, project); err != nil || state["state"] != core.Ready || state["generation"] != 0 {
		t.Fatalf("denied claim changed the task: %+v, %v", state, err)
	}
	if assignment, outbox, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(f.grant, task.ID, reviewer, task.Version, "native"); err != nil || assignment.SessionID != reviewer || outbox == "" {
		t.Fatalf("authorized native dispatch failed: %+v, %q, %v", assignment, outbox, err)
	}
	const cooperative = "legacy-cooperative-reviewer"
	if _, _, err := f.db.RegisterProvisionalSession(cooperative, project, core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	_, legacy, err := f.db.AdmitProjectTaskForRole(project, "ordinary cooperative review", "TEST", core.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ClaimIdempotentForProject(legacy.ID, project, cooperative, legacy.Version, "legacy"); err != nil {
		t.Fatalf("cooperative claim with an unrelated binding failed: %v", err)
	}
}

func TestLegacyCooperativeAssignmentOfNativeWorkerRequiresVerifiedEvidence(t *testing.T) {
	f := newWorkerHoldFixture(t)
	const reviewer = "12345678-abcd-7abc-8abc-123456789abc"
	f.provision(t, "native-reviewer", reviewer, core.RoleReviewer)
	task := f.admitReview(t, "legacy-review")
	a := core.Assignment{ID: "legacy-assignment", TaskID: task.ID, SessionID: reviewer, Generation: 1}
	// Simulate an already persisted cooperative claim from before the fence.
	if _, err := f.db.db.Exec(`UPDATE tasks SET state='ASSIGNED',version=2,generation=1 WHERE id=?`, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.db.Exec(`INSERT INTO assignments(id,task_id,session_id,generation,state,created_at)
		VALUES(?,?,?,?,'CLAIMED','2026-01-01T00:00:00Z')`, a.ID, a.TaskID, a.SessionID, a.Generation); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.CheckpointForSession(f.grant.ProjectID, a, "{}"); err != nil {
		t.Fatalf("historical assignment lost checkpoint access: %v", err)
	}
	if _, assurance, err := f.db.SubmitWorkerEvidence(f.grant.ProjectID, a, task.RequiredGate, "OBSERVED", "PASS", "sha256:claimed"); err != nil || assurance != "CLAIM" {
		t.Fatalf("worker evidence assurance = %q, %v", assurance, err)
	}
	const evidenceID = "old-worker-evidence"
	if _, err := f.db.db.Exec(`INSERT INTO evidence(id,task_id,assignment_id,generation,kind,assurance,outcome,digest,created_at)
		VALUES(?,?,?,?,?,'OBSERVED','PASS','sha256:legacy','2026-01-01T00:00:00Z')`, evidenceID, a.TaskID, a.ID, a.Generation, task.RequiredGate); err != nil {
		t.Fatal(err)
	}
	if err := f.db.AcceptForSession(f.grant.ProjectID, a, evidenceID); err == nil || !strings.Contains(err.Error(), "requires independent verification") {
		t.Fatalf("legacy worker evidence acceptance = %v", err)
	}
}
