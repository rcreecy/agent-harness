package mcp

import (
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/store"
)

func TestFreshReceiptWaitThroughWorkerTool(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "receipt.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const project, coordinator = "lab", "fixture-coordinator"
	mission, _, err := db.AdmitProjectTask(project, "Fixture mission", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProjectRole(coordinator, project, core.RoleCoordinator); err != nil {
		t.Fatal(err)
	}
	grant, err := db.IssueCoordinatorGrant(project, mission.MissionID, coordinator, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The test store has a synthetic runtime grant; no socket, process or native authority is created.
	grant.CodexExecutable, grant.ArtifactGitExecutable = executable, executable
	grant.NativeSocket, grant.SnapshotReviewerProfile = filepath.Join(root, "fixture.sock"), root
	seed, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Exec(`UPDATE runtime_state SET value=? WHERE key=?`, store.Marshal(grant), "coordinator_grant/"+project); err != nil {
		seed.Close()
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	profile, err := db.CoordinatorPublishAgentDefinition(grant, "reviewer", 0, store.AgentDefinitionInput{Role: core.RoleReviewer, Description: "Fixture reviewer", Instructions: "Read the exact fixture."})
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.CoordinatorAdmitTaskWithProfile(grant, "review", "Fixture review", store.IndependentReviewGate, core.RoleReviewer, nil, "", &profile.AgentDefinitionRef)
	if err != nil {
		t.Fatal(err)
	}
	w, err := db.ReserveRevisionSnapshot(project, mission.MissionID, "", root, root, strings.Repeat("a", 40), "snapshot")
	if err != nil {
		t.Fatal(err)
	}
	w, err = db.TransitionWorkspace(w, "PROVISIONING", "", "")
	if err != nil {
		t.Fatal(err)
	}
	w, err = db.RecordRevisionSnapshotDirectory(w, "fixture-identity")
	if err != nil {
		t.Fatal(err)
	}
	w, err = db.TransitionWorkspace(w, "READY", w.AdminID, "")
	if err != nil {
		t.Fatal(err)
	}
	reservation, err := db.ReserveFreshSnapshotReviewer(grant, "fresh-review", w.ID, task.ID, task.Version)
	if err != nil {
		t.Fatal(err)
	}
	reservation, err = db.FinishNativeWorker(grant, reservation.ID, store.NativeWorkerObserved, core.NewID())
	if err != nil {
		t.Fatal(err)
	}
	assignment, outbox, _, err := db.ClaimFreshExecution(grant, reservation, task.ID, task.Version,
		func(core.Assignment, string, string, bool) string { return "fixture directive" })
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetOutboxState(outbox, "UNKNOWN"); err != nil {
		t.Fatal(err)
	}
	target, err := db.FreshRecoveryTarget(grant, reservation.ID)
	if err != nil {
		t.Fatal(err)
	}
	turn := core.NewID()
	recorded := make(chan error, 1)
	time.AfterFunc(100*time.Millisecond, func() { recorded <- db.RecordRecoveredFreshStart(grant, target, turn) })
	worker := &Server{Store: db, Project: project}
	result, err := callCoordinatorTaskFixture(t, worker, "task_delivery_status", map[string]any{
		"project_id": project, "task_id": task.ID, "assignment_id": assignment.ID, "generation": strconv.Itoa(assignment.Generation),
		"session_id": assignment.SessionID, "outbox_id": outbox, "wait_for_receipt": "true",
	})
	if recordErr := <-recorded; recordErr != nil {
		t.Fatal(recordErr)
	}
	if err != nil || result["state"] != "SUBMITTED_UNKNOWN" || result["receipt_wait"] != "OBSERVED" ||
		result["native_turn_id"] != turn || result["queued_message_id"] != turn || result["receipt_digest"] == nil || result["task_context"] == nil {
		t.Fatalf("worker tool failed to observe recovered original receipt: %+v, %v", result, err)
	}
	handoff, err := callCoordinatorTaskFixture(t, worker, "task_complete_native_handoff", map[string]any{
		"project_id": project, "task_id": task.ID, "assignment_id": assignment.ID, "generation": strconv.Itoa(assignment.Generation),
		"session_id": assignment.SessionID, "outbox_id": outbox, "queued_message_id": turn, "payload": "fixture review completed",
		"kind": store.IndependentReviewGate, "outcome": "PASS", "review_text": "Fixture review claim on the recovered original turn.",
	})
	if err != nil || handoff["state"] != "VERIFYING" || handoff["delivery_state"] != "DELIVERED" || handoff["assurance"] != "CLAIM" {
		t.Fatalf("original recovered receipt did not support the same handoff gate: %+v, %v", handoff, err)
	}
}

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
	statusArgs["wait_for_receipt"] = "true"
	if _, err := callCoordinatorTaskFixture(t, worker, "task_delivery_status", statusArgs); err == nil || !strings.Contains(err.Error(), "exact fresh execution intent") {
		t.Fatalf("legacy delivery acquired a fresh receipt wait: %v", err)
	}
	statusArgs["review_capture_path"] = "calculator.go"
	if _, err := callCoordinatorTaskFixture(t, worker, "task_delivery_status", statusArgs); err == nil || !strings.Contains(err.Error(), "cannot select other delivery data") {
		t.Fatalf("receipt wait accepted another selector: %v", err)
	}
	delete(statusArgs, "review_capture_path")
	statusArgs["wait_for_receipt"] = "false"
	if _, err := callCoordinatorTaskFixture(t, worker, "task_delivery_status", statusArgs); err == nil || !strings.Contains(err.Error(), "must be the string true") {
		t.Fatalf("invalid receipt wait argument: %v", err)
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
