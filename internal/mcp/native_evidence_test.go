package mcp

import (
	"strconv"
	"testing"

	"agent-harness/internal/core"
)

func TestNativeWorkerReportDoesNotAcceptTask(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	const project, session = "lab", "fixture-native-session"
	_, task, err := db.AdmitProjectTask(project, "fixture verification", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProject(session, project); err != nil {
		t.Fatal(err)
	}
	assignment, outbox, _, err := db.ClaimAndQueueTaskDirective(task.ID, session, project, task.Version, "fixture-send")
	if err != nil {
		t.Fatal(err)
	}
	const queued = "fixture-queue"
	if err := db.SetOutboxSubmittedUnknown(outbox, queued); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AcknowledgeDirectiveDelivery(project, task.ID, assignment.ID, assignment.Generation, session,
		outbox, queued, "sha256:fixture-receipt", "fixture-ack"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CheckpointForSession(project, assignment, `{"fixture":"handoff"}`); err != nil {
		t.Fatal(err)
	}
	worker := &Server{Store: db, Project: project}
	args := map[string]any{"project_id": project, "task_id": task.ID, "assignment_id": assignment.ID,
		"generation": strconv.Itoa(assignment.Generation), "session_id": session}
	args["kind"], args["assurance"], args["outcome"], args["digest"] = "TEST", "OBSERVED", "PASS", "sha256:worker-report"
	result, err := callCoordinatorTaskFixture(t, worker, "evidence_submit", args)
	if err != nil || result["assurance"] != "CLAIM" {
		t.Fatalf("worker report returned elevated assurance: %v, %v", result, err)
	}
	delete(args, "kind")
	delete(args, "assurance")
	delete(args, "outcome")
	delete(args, "digest")
	args["evidence_id"], args["commit"] = result["evidence_id"], "true"
	if _, err := callCoordinatorTaskFixture(t, worker, "acceptance_evaluate", args); err == nil {
		t.Fatal("native worker accepted its own test assertion")
	}
	if state, err := db.AssignmentTaskState(project, assignment); err != nil || state != core.Verifying {
		t.Fatalf("rejected acceptance changed assignment state: %s, %v", state, err)
	}
}
