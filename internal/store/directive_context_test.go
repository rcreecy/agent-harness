package store

import (
	"fmt"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestWorkerDirectiveIncludesAllSupportedPrerequisites(t *testing.T) {
	s, grant, _ := sessionAuthorityFixture(t)
	var prerequisites []string
	for i := range 32 {
		_, input, err := s.AdmitTaskForMission(grant.ProjectID, grant.MissionID, fmt.Sprintf("Input %d", i), "TEST", core.RoleCoordinator, nil)
		if err != nil {
			t.Fatal(err)
		}
		a, err := s.Claim(input.ID, grant.SessionID, input.Version)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Checkpoint(a, "fixture input"); err != nil {
			t.Fatal(err)
		}
		evidence, err := s.SubmitEvidence(a, "TEST", "OBSERVED", "sha256:fixture")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Accept(a, evidence); err != nil {
			t.Fatal(err)
		}
		prerequisites = append(prerequisites, input.ID)
	}
	_, task, err := s.AdmitTaskForMission(grant.ProjectID, grant.MissionID, "Consume all supported inputs", "TEST", core.RoleCoordinator, prerequisites)
	if err != nil {
		t.Fatal(err)
	}
	a, outbox, _, err := s.ClaimAndQueueTaskDirective(task.ID, grant.SessionID, grant.ProjectID, task.Version, "all-prerequisites")
	if err != nil {
		t.Fatal(err)
	}
	view, err := s.DirectiveStatusForWorker(grant.ProjectID, a, outbox)
	if err != nil {
		t.Fatal(err)
	}
	context := view["task_context"].(DirectiveTaskContext)
	if view["receipt_digest"] != nil {
		t.Fatal("pending directive exposed a receipt digest before queue acknowledgement")
	}
	if len(context.Prerequisites) != len(prerequisites) || context.PrereqsTruncated {
		t.Fatalf("supported prerequisites were truncated: %+v", context)
	}
	for _, item := range context.Prerequisites {
		if item.State != core.Accepted || item.Acceptance == nil || item.Acceptance.Status != "RECORDED" {
			t.Fatalf("prerequisite lost acceptance provenance: %+v", item)
		}
	}
	if err := s.SetOutboxSubmittedUnknown(outbox, "fixture-context-queue"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE tasks SET required_gate=? WHERE id=?`, strings.Repeat("x", 257), prerequisites[0]); err != nil {
		t.Fatal(err)
	}
	view, err = s.DirectiveStatusForWorker(grant.ProjectID, a, outbox)
	if err != nil || view["queued_message_id"] != "fixture-context-queue" || view["task_context_status"] != "UNAVAILABLE" || view["task_context"] != nil {
		t.Fatalf("legacy prerequisite context hid the exact receipt or exposed incomplete context: %+v, %v", view, err)
	}
	wantReceipt := "sha256:" + hashDeliveryReceipt(grant.ProjectID, a.TaskID, a.ID, a.Generation, a.SessionID, outbox, "fixture-context-queue", "")
	if view["receipt_digest"] != wantReceipt {
		t.Fatalf("exact queue readback omitted its receipt digest: %v", view["receipt_digest"])
	}
}
