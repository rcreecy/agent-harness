package store

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestProjectReadMembershipAtomicityAndRestore(t *testing.T) {
	s, g, _ := sessionAuthorityFixture(t)
	peer, _, err := s.AdmitProjectTask(g.ProjectID, "Peer membership fixture", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER fixture_membership_audit_failure BEFORE INSERT ON events
		WHEN NEW.kind='COORDINATOR_PROJECT_READ_MEMBERSHIP_CHANGED'
		BEGIN SELECT RAISE(ABORT,'fixture audit failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetCoordinatorProjectReadMembership(g, 0, []string{peer.MissionID}); err == nil {
		t.Fatal("membership committed without its audit record")
	}
	if p, err := s.CoordinatorProjectReadSnapshot(g); err != nil || p.Membership.Revision != 0 || len(p.Missions) != 0 {
		t.Fatal("failed write changed membership", err)
	}
	if _, err := s.db.Exec(`DROP TRIGGER fixture_membership_audit_failure`); err != nil {
		t.Fatal(err)
	}
	active, err := s.SetCoordinatorProjectReadMembership(g, 0, []string{peer.MissionID})
	if err != nil {
		t.Fatal(err)
	}
	if p, err := s.CoordinatorProjectReadSnapshot(g); err != nil || p.Membership.Revision != 1 || len(p.Missions) != 1 {
		t.Fatal("membership snapshot unavailable", err)
	}
	var audits int
	if err := s.db.QueryRow(`SELECT count(*) FROM events WHERE kind='COORDINATOR_PROJECT_READ_MEMBERSHIP_CHANGED'`).Scan(&audits); err != nil || audits != 1 {
		t.Fatal("audit count not atomic", err)
	}
	root := t.TempDir()
	backup, restored := filepath.Join(root, "backup.db"), filepath.Join(root, "restored.db")
	if err := s.Backup(backup); err != nil {
		t.Fatal(err)
	}
	if err := Restore(backup, restored); err != nil {
		t.Fatal(err)
	}
	copy, err := Open(restored)
	if err != nil {
		t.Fatal(err)
	}
	defer copy.Close()
	if p, err := copy.CoordinatorProjectReadSnapshot(g); err == nil || len(p.Missions) != 0 {
		t.Fatal("restored membership remained effective")
	}
	if _, err := copy.SetCoordinatorProjectReadMembership(g, active.Revision, nil); err == nil {
		t.Fatal("restore-pending copy changed membership")
	}
	if _, err := s.db.Exec(`UPDATE runtime_state SET value=? WHERE key=?`, "{broken", projectReadMembershipKey(g)); err != nil {
		t.Fatal(err)
	}
	if p, err := s.CoordinatorProjectReadSnapshot(g); err == nil || len(p.Missions) != 0 {
		t.Fatal("corrupt membership appeared as empty or usable")
	}
	if _, err := s.SetCoordinatorProjectReadMembership(g, active.Revision, nil); err == nil || !strings.Contains(err.Error(), "membership unavailable") {
		t.Fatal("corrupt membership silently replaced")
	}
}

func TestProjectReadMembershipConcurrentRevision(t *testing.T) {
	s, g, _ := sessionAuthorityFixture(t)
	a, _, err := s.AdmitProjectTask(g.ProjectID, "A", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := s.AdmitProjectTask(g.ProjectID, "B", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	results := make(chan error, 2)
	for _, peer := range []string{a.MissionID, b.MissionID} {
		go func() {
			<-release
			_, err := s.SetCoordinatorProjectReadMembership(g, 0, []string{peer})
			results <- err
		}()
	}
	close(release)
	wins := 0
	for range 2 {
		switch err := <-results; {
		case err == nil:
			wins++
		case errors.Is(err, core.ErrStaleVersion):
		default:
			t.Fatal(err)
		}
	}
	p, err := s.CoordinatorProjectReadSnapshot(g)
	if err != nil || wins != 1 || p.Membership.Revision != 1 || len(p.Missions) != 1 {
		t.Fatal("simultaneous writers bypassed membership revision", err)
	}
}
