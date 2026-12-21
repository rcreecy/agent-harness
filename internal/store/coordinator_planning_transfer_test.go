package store

import (
	"path/filepath"
	"testing"
)

func TestUnstartedPlanningTransferRejectsDurableDispatchHistory(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "planning.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m, task, err := s.AdmitProjectTask("planning", "Blocked planning fixture", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnrollSessionForProject("old", "planning"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.IssueCoordinatorGrant("planning", m.MissionID, "old", 0, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BlockTask("planning", task.ID, task.Version, "DEPENDENCY", "inert", "verify prerequisite"); err != nil {
		t.Fatal(err)
	}
	if err := s.RequireStableCoordinatorTransfer("planning", "old", "new", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO mission_dispatch_batches(project_id,mission_id,request_id,coordinator_session_id,grant_version,nonce,slot_limit,results,created_at)
		VALUES('planning',?,'fixture-history','old',1,'fixture-nonce',1,'[]','fixture')`, m.MissionID); err != nil {
		t.Fatal(err)
	}
	if err := s.RequireStableCoordinatorTransfer("planning", "old", "new", true); err == nil {
		t.Fatal("dispatch batch history allowed transfer")
	}
}
