package mcp

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/activation"
	"agent-harness/internal/store"
)

func TestApprovalInboxReadOnlyCoordinatorSurface(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	mission, _, err := db.AdmitProjectTask("lab", "approval fixture", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	grant, err := db.IssueCoordinatorGrant("lab", mission.MissionID, "coordinator", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	reads := 0
	server := &Server{Project: "lab", Store: db, Coordinator: &grant, InspectNativeAssignments: func(context.Context) (activation.NativeAssignmentInventory, error) {
		reads++
		return activation.NativeAssignmentInventory{}, nil
	}}
	const tool = "coordinator_approval_inbox"
	worker := &Server{Project: "lab", Store: db}
	tools, err := worker.dispatch("tools/list", nil)
	if err != nil || strings.Contains(store.Marshal(tools), tool) {
		t.Fatal("worker acquired inbox")
	}
	if _, err := callCoordinatorTaskFixture(t, worker, tool, map[string]any{}); err == nil || reads != 0 {
		t.Fatal("worker invoked coordinator observation")
	}
	if _, err := callCoordinatorTaskFixture(t, server, tool, map[string]any{"decision": "accept", "request_id": "forged"}); err == nil || reads != 0 {
		t.Fatal("model response reached an observer")
	}
	view, err := callCoordinatorTaskFixture(t, server, tool, map[string]any{})
	if err != nil || reads != 1 || view["response_enabled"] != false || view["mission_id"] != grant.MissionID {
		t.Fatalf("read-only fixture: %+v %v", view, err)
	}
	for _, name := range []string{"coordinator_approve_native_request", "coordinator_native_approval_response", "coordinator_record_approval_fixture"} {
		if _, err := callCoordinatorTaskFixture(t, server, name, map[string]any{}); err == nil {
			t.Fatalf("response mutation %s exposed", name)
		}
	}
	backup := filepath.Join(t.TempDir(), "backup.db")
	clone := filepath.Join(t.TempDir(), "restored.db")
	if err := db.Backup(backup); err != nil {
		t.Fatal(err)
	}
	if err := store.Restore(backup, clone); err != nil {
		t.Fatal(err)
	}
	restored, err := store.Open(clone)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	copy := &Server{Project: "lab", Store: restored, Coordinator: &grant, InspectNativeAssignments: func(context.Context) (activation.NativeAssignmentInventory, error) {
		t.Fatal("restored inbox attempted native observation")
		return activation.NativeAssignmentInventory{}, nil
	}}
	fenced, err := callCoordinatorTaskFixture(t, copy, tool, map[string]any{})
	if err != nil || fenced["observation_state"] != "RESTORE_PENDING" || fenced["response_enabled"] != false {
		t.Fatalf("restored inbox: %+v %v", fenced, err)
	}
	if _, err := db.RevokeCoordinatorGrant(grant.ProjectID, grant.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := callCoordinatorTaskFixture(t, server, tool, map[string]any{}); err == nil {
		t.Fatal("revoked grant read inbox")
	}
}
