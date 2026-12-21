//go:build windows

package activation

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/store"
)

func TestRecoveredSnapshotCleanupReadback(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "cleanup.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m, _, err := db.AdmitProjectTask("lab", "Cleanup recovery fixture", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	g, err := db.IssueCoordinatorGrant("lab", m.MissionID, "coordinator", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	w, err := db.ReserveRevisionSnapshot("lab", m.MissionID, "", "fixture-repository", t.TempDir(), strings.Repeat("a", 40), "snapshot")
	if err != nil {
		t.Fatal(err)
	}
	w, err = db.TransitionWorkspace(w, "PROVISIONING", "", "")
	if err != nil {
		t.Fatal(err)
	}
	w, err = db.RecordRevisionSnapshotDirectory(w, "fixture-directory-id")
	if err != nil {
		t.Fatal(err)
	}
	w, err = db.TransitionWorkspace(w, "READY", w.AdminID, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(w.Directory, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := readRecoveredSnapshotCleanup(db, g, w); err == nil {
		t.Fatal("ready snapshot incorrectly inferred removed")
	}
	pending, err := db.TransitionWorkspace(w, "CLEANUP_PENDING", w.AdminID, "fixture cleanup")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readRecoveredSnapshotCleanup(db, g, w); err == nil {
		t.Fatal("pending cleanup incorrectly inferred removed")
	}
	removed, err := db.TransitionWorkspace(pending, "REMOVED", pending.AdminID, "fixture recorded removal")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readRecoveredSnapshotCleanup(db, g, w); err == nil {
		t.Fatal("record alone inferred physical removal")
	}
	if err := os.Remove(w.Directory); err != nil {
		t.Fatal(err)
	}
	if got, err := readRecoveredSnapshotCleanup(db, g, w); err != nil || got != removed {
		t.Fatalf("exact durable cleanup readback: %+v %v", got, err)
	}
	wrong := w
	wrong.BaseRevision = strings.Repeat("b", 40)
	if _, err := readRecoveredSnapshotCleanup(db, g, wrong); err == nil {
		t.Fatal("changed snapshot identity accepted")
	}
	for _, change := range []func(*store.Workspace){
		func(w *store.Workspace) { w.Version-- },
		func(w *store.Workspace) { w.Repository = "other" },
		func(w *store.Workspace) { w.WorkstreamID = "other" },
		func(w *store.Workspace) { w.State = "PROVISIONING" },
	} {
		wrong = w
		change(&wrong)
		if _, err := readRecoveredSnapshotCleanup(db, g, wrong); err == nil {
			t.Fatal("stale or changed pre-cleanup identity accepted")
		}
	}
	if _, err := db.IssueCoordinatorGrant("lab", m.MissionID, "coordinator", g.Version, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := readRecoveredSnapshotCleanup(db, g, w); err == nil {
		t.Fatal("displaced grant recovered cleanup")
	}
}
