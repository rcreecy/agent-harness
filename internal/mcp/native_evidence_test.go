package mcp

import (
	"reflect"
	"strconv"
	"strings"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/store"
)

func TestNativeHandoffToolKeepsEvidenceAtClaim(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	const project, session, queue = "lab", "fixture-native-session", "queue-1"
	mission, task, err := db.AdmitProjectTask(project, "Verify fixture", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	_, dependent, err := db.AdmitTaskForMission(project, mission.MissionID, "Use verified input", "TEST", core.RoleImplementation, []string{task.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProject(session, project); err != nil {
		t.Fatal(err)
	}
	a, outbox, _, err := db.ClaimAndQueueTaskDirective(task.ID, session, project, task.Version, "fixture-send")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetOutboxSubmittedUnknown(outbox, queue); err != nil {
		t.Fatal(err)
	}
	worker := &Server{Store: db, Project: project}
	statusArgs := map[string]any{"project_id": project, "task_id": task.ID, "assignment_id": a.ID,
		"generation": strconv.Itoa(a.Generation), "session_id": session, "outbox_id": outbox}
	status, err := callCoordinatorTaskFixture(t, worker, "task_delivery_status", statusArgs)
	context, _ := status["task_context"].(map[string]any)
	if err != nil || status["queued_message_id"] != queue || context["required_gate"] != "TEST" || context["objective"] != "Verify fixture" {
		t.Fatalf("worker delivery context = %+v, %v", status, err)
	}
	args := map[string]any{"project_id": project, "task_id": task.ID, "assignment_id": a.ID,
		"generation": strconv.Itoa(a.Generation), "session_id": session, "outbox_id": outbox,
		"queued_message_id": queue, "payload": `{"fixture":"done"}`,
		"kind": "TEST", "outcome": "PASS", "digest": "sha256:claim"}
	const tool = "task_complete_native_handoff"
	for name, invalid := range map[string]string{"queued_message_id": "other-queue", "project_id": "other-project",
		"session_id": "other-session", "generation": strconv.Itoa(a.Generation + 1)} {
		original := args[name]
		args[name] = invalid
		if _, err := callCoordinatorTaskFixture(t, worker, tool, args); err == nil {
			t.Fatalf("handoff accepted invalid %s", name)
		}
		args[name] = original
	}
	args["assurance"] = "OBSERVED"
	if _, err := callCoordinatorTaskFixture(t, worker, tool, args); err == nil {
		t.Fatal("handoff accepted caller-provided assurance")
	}
	delete(args, "assurance")
	args["kind"], args["outcome"] = store.CommittedArtifactGate, "UNKNOWN"
	delete(args, "digest")
	if _, err := callCoordinatorTaskFixture(t, worker, tool, args); err == nil || !strings.Contains(err.Error(), "evidence digest") {
		t.Fatalf("missing digest reached a handoff without an open-ended policy: %v", err)
	}
	args["kind"], args["outcome"], args["digest"] = "TEST", "PASS", "sha256:claim"

	result, err := callCoordinatorTaskFixture(t, worker, tool, args)
	if err != nil || result["state"] != "VERIFYING" || result["delivery_state"] != "DELIVERED" || result["assurance"] != "CLAIM" {
		t.Fatalf("handoff result = %+v, %v", result, err)
	}
	if replay, err := callCoordinatorTaskFixture(t, worker, tool, args); err != nil || !reflect.DeepEqual(replay, result) {
		t.Fatalf("handoff replay = %+v, %v", replay, err)
	}
	receipt, ok := status["receipt_digest"].(string)
	if !ok || receipt == "" {
		t.Fatal("delivery status omitted the derived receipt digest")
	}
	args["receipt_digest"] = receipt
	if replay, err := callCoordinatorTaskFixture(t, worker, tool, args); err != nil || !reflect.DeepEqual(replay, result) {
		t.Fatalf("handoff replay with the advertised receipt = %+v, %v", replay, err)
	}
	args["payload"] = "different"
	if _, err := callCoordinatorTaskFixture(t, worker, tool, args); err == nil {
		t.Fatal("handoff replay replaced the original checkpoint")
	}
	evidenceID, ok := result["evidence_id"].(string)
	if !ok || evidenceID == "" {
		t.Fatalf("handoff evidence ID missing: %+v", result)
	}
	if err := db.AcceptForSession(project, a, evidenceID); err == nil {
		t.Fatal("combined handoff allowed worker acceptance")
	}
	if state, err := db.StatusForProject(dependent.ID, project); err != nil || state["state"] != core.Pending {
		t.Fatalf("combined handoff released dependent: %+v, %v", state, err)
	}
}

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
