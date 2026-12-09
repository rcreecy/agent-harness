package store

import (
	"path/filepath"
	"testing"

	"agent-harness/internal/core"
)

func TestDirectiveReadbackAndDelayedReceiptFenceAcceptance(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.EnrollSessionForProject("worker", "lab"); err != nil {
		t.Fatal(err)
	}
	mission, task, err := db.AdmitProjectTask("lab", "test delivered assignment", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	assignment, outbox, _, err := db.ClaimAndQueueTaskDirective(task.ID, "worker", "lab", 1, "dispatch-once")
	if err != nil {
		t.Fatal(err)
	}
	pending, err := db.DirectiveStatus("lab", assignment, outbox)
	if err != nil || pending["state"] != "PENDING" || pending["queued_message_id"] != "" {
		t.Fatalf("unexpected pending readback: %v, %v", pending, err)
	}
	if _, err := db.DirectiveStatus("other", assignment, outbox); err == nil {
		t.Fatal("directive readback exposed another project's binding")
	}
	if _, err := db.Checkpoint(assignment, "{}"); err != nil {
		t.Fatal(err)
	}
	evidence, err := db.SubmitEvidence(assignment, "TEST", "OBSERVED", "sha256:fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetOutboxSubmittedUnknown(outbox, "native-message"); err != nil {
		t.Fatal(err)
	}
	if err := db.Accept(assignment, evidence); err == nil {
		t.Fatal("accepted task while native directive was unresolved")
	}
	if _, err := db.db.Exec(`UPDATE outbox SET payload=json_set(payload,'$.assignment_id','replacement') WHERE id=?`, outbox); err != nil {
		t.Fatal(err)
	}
	if err := db.Accept(assignment, evidence); err == nil {
		t.Fatal("accepted task while native directive ownership was inconsistent")
	}
	if _, err := db.db.Exec(`UPDATE outbox SET payload=json_set(payload,'$.assignment_id',?) WHERE id=?`, assignment.ID, outbox); err != nil {
		t.Fatal(err)
	}
	receipt, err := db.DirectiveStatus("lab", assignment, outbox)
	if err != nil || receipt["queued_message_id"] != "native-message" {
		t.Fatalf("matching readback could not supply the receipt ID: %v, %v", receipt, err)
	}
	if _, err := db.AcknowledgeDirectiveDelivery("lab", task.ID, assignment.ID, assignment.Generation, "worker",
		outbox, receipt["queued_message_id"], "sha256:receipt", "receipt-once"); err != nil {
		t.Fatal(err)
	}
	if err := db.Accept(assignment, evidence); err != nil {
		t.Fatal(err)
	}
	completed, err := db.ContinueMission("lab", mission.MissionID, "after-receipt")
	if err != nil || completed["mission_state"] != core.MissionCompleted {
		t.Fatalf("resolved directive and completed task did not release the mission: %v, %v", completed, err)
	}
}
