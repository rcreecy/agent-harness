package store

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/nativecontrol"
)

// Exercise the actual fresh assignment receipt fixture. No native send or
// simulated approval is available through this store API.
func checkApprovalFixtureAudit(t *testing.T, f *workerHoldFixture, grant CoordinatorGrant, reservation, thread, turn string) {
	t.Helper()
	parse := func(raw string) nativecontrol.ApprovalFrame {
		t.Helper()
		frame, err := nativecontrol.NewApprovalObserver(strings.NewReader(raw)).Next()
		if err != nil {
			t.Fatal(err)
		}
		return frame
	}
	req := func(id, approval, whichTurn, command string) nativecontrol.ApprovalFrame {
		return parse(fmt.Sprintf(`{"id":%s,"method":"item/commandExecution/requestApproval","params":{"threadId":%q,"turnId":%q,"itemId":"parent","approvalId":%q,"startedAtMs":123,"kind":"command","command":%q,"cwd":"C:/fixture"}}`, id, thread, whichTurn, approval, command))
	}
	generation, err := f.db.DispatchGeneration()
	if err != nil {
		t.Fatal(err)
	}
	first := req("7", "first", turn, "private fixture command")
	second := req(`"7"`, "second", turn, "different private command")
	if err := f.db.RecordApprovalFixture(grant, reservation, generation, req("7", "first", "wrong-turn", "private fixture command")); err == nil {
		t.Fatal("foreign turn recorded")
	}
	if err := f.db.RecordApprovalFixture(grant, reservation, generation+1, first); err == nil {
		t.Fatal("stale dispatch generation recorded")
	}
	if err := f.db.RecordApprovalFixture(grant, reservation, generation, first); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RecordApprovalFixture(grant, reservation, generation, first); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RecordApprovalFixture(grant, reservation, generation, second); err != nil {
		t.Fatal(err)
	}
	lost := first
	lost.Event = "OBSERVATION_LOST"
	if err := f.db.RecordApprovalFixture(grant, reservation, generation, lost); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RecordApprovalFixture(grant, reservation, generation, first); err != nil {
		t.Fatal(err)
	}
	clear := parse(fmt.Sprintf(`{"method":"serverRequest/resolved","params":{"threadId":%q,"requestId":7}}`, thread))
	if err := f.db.RecordApprovalFixture(grant, reservation, generation, clear); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RecordApprovalFixture(grant, reservation, generation, first); err == nil {
		t.Fatal("late request reinstated a cleared request")
	}
	if err := f.db.RecordApprovalFixture(grant, reservation, generation, req(`"7"`, "second", turn, "changed private command")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.db.Exec(`CREATE TRIGGER approval_audit_fault BEFORE INSERT ON native_approval_audit BEGIN SELECT RAISE(ABORT,'fixture audit fault'); END`); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RecordApprovalFixture(grant, reservation, generation, req("9", "fault", turn, "fixture")); err == nil {
		t.Fatal("failed audit append reported success")
	}
	if _, err := f.db.db.Exec(`DROP TRIGGER approval_audit_fault`); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	view, err := f.db.CoordinatorApprovalAudit(grant)
	if err != nil || len(view.Entries) != 6 || view.Truncated {
		t.Fatalf("audit not durable or replayed twice: %+v %v", view, err)
	}
	if strings.Contains(Marshal(view), "private") || strings.Contains(Marshal(view), "parent") {
		t.Fatal("native payload leaked into coordinator audit")
	}
	for _, entry := range view.Entries {
		if entry.EvidenceClass != "FIXTURE" {
			t.Fatal("fixture mislabeled as native evidence")
		}
	}
	if err := f.db.EnrollSessionForProject("foreign-approval-coordinator", "foreign-approval-project"); err != nil {
		t.Fatal(err)
	}
	foreignMission, _, err := f.db.AdmitProjectTask("foreign-approval-project", "unrelated fixture", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := f.db.IssueCoordinatorGrant("foreign-approval-project", foreignMission.MissionID, "foreign-approval-coordinator", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.db.CoordinatorApprovalAudit(foreign)
	if err != nil || len(other.Entries) != 0 {
		t.Fatalf("foreign project saw audit: %+v %v", other, err)
	}
	stale := grant
	stale.Version++
	if _, err := f.db.CoordinatorApprovalAudit(stale); err == nil {
		t.Fatal("displaced grant read approval history")
	}
	backup := filepath.Join(t.TempDir(), "backup.db")
	clone := filepath.Join(t.TempDir(), "restored.db")
	if err := f.db.Backup(backup); err != nil {
		t.Fatal(err)
	}
	if err := Restore(backup, clone); err != nil {
		t.Fatal(err)
	}
	restored, err := Open(clone)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	copy, err := restored.CoordinatorApprovalAudit(grant)
	if err != nil || Marshal(copy) != Marshal(view) {
		t.Fatalf("restore lost audit: %+v %v", copy, err)
	}
	if err := restored.RecordApprovalFixture(grant, reservation, generation+1, req("8", "third", turn, "fixture")); err == nil {
		t.Fatal("restore accepted a new observation while fenced")
	}
}
