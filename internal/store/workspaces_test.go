package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestCoordinatorWorktreeReservationIsScopedReplayableAndBounded(t *testing.T) {
	f := newWorkerHoldFixture(t)
	s, previous := f.db, f.grant
	grant := previous
	grant.WorkspaceWriters = true
	grant.AllowWorkspaceCleanup = true
	grant.WritableCodexProfile = filepath.Join(t.TempDir(), "profile")
	grant.ArtifactGitExecutable = grant.CodexExecutable
	grant.WorkspacePrepareRoot = t.TempDir()
	grant.WorkspacePrepareBase = strings.Repeat("a", 40)
	grant = issueNativeWorkerFixture(t, s, grant)
	lane, err := s.CoordinatorCreateWorkstream(grant, "lane", "Worktree lane", "Prepare one workspace")
	if err != nil {
		t.Fatal(err)
	}
	const request = "same-request"
	operator, err := s.ReserveWorktree(grant.ProjectID, grant.MissionID, lane.ID,
		"repo", grant.WorkspacePrepareRoot, grant.WorkspacePrepareBase, request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinatorReserveWorktree(previous, lane.ID, "repo", request); err == nil {
		t.Fatal("displaced grant reserved a workspace")
	}
	if _, err := s.CoordinatorReserveWorktree(grant, "missing-lane", "repo", request); err == nil {
		t.Fatal("unknown workstream reserved a workspace")
	}
	w, err := s.CoordinatorReserveWorktree(grant, lane.ID, "repo", request)
	if err != nil || w.ID == operator.ID || w.WorkstreamID != lane.ID || filepath.Dir(w.Directory) != grant.WorkspacePrepareRoot {
		t.Fatalf("scoped reservation = %+v, %v", w, err)
	}
	if err := s.CoordinatorUnusedWorktreeCleanup(grant, w); err == nil {
		t.Fatal("preserved-worktree cleanup grant authorized unused removal")
	}
	grant.AllowUnusedWorktreeCleanup = true
	grant = issueNativeWorkerFixture(t, s, grant)
	if err := s.CoordinatorUnusedWorktreeCleanup(grant, operator); err == nil {
		t.Fatal("unused workspace cleanup accepted an operator-owned reservation")
	}
	if err := s.CoordinatorUnusedWorktreeCleanup(grant, w); err != nil {
		t.Fatalf("unused delegated workspace cleanup scope failed: %v", err)
	}
	if _, err := s.CoordinatorReserveWorktree(grant, "", "repo", request); err == nil {
		t.Fatal("request replay rewrote workstream membership")
	}
	for i := 1; i < instanceConcurrencyLimit; i++ {
		if _, err := s.CoordinatorReserveWorktree(grant, "", "repo", fmt.Sprintf("slot-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.CoordinatorReserveWorktree(grant, "", "repo", "over-limit"); err == nil {
		t.Fatal("delegated worktree limit was bypassed")
	}
	f.reopen(t)
	current := issueNativeWorkerFixture(t, f.db, grant)
	if _, err := f.db.CoordinatorReserveWorktree(grant, lane.ID, "repo", request); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("stale preparation returned %v", err)
	}
	if replay, err := f.db.CoordinatorReserveWorktree(current, lane.ID, "repo", request); err != nil || replay != w {
		t.Fatalf("replacement replay = %+v, %v", replay, err)
	}
}

func TestCoordinatorWorkspaceInventorySurvivesMissionCompletion(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "workspaces.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const project, coordinator = "project", "coordinator"
	mission, _, err := db.AdmitProjectTask(project, "first mission", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := db.AdmitProjectTask(project, "unrelated mission", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProjectRole(coordinator, project, core.RoleCoordinator); err != nil {
		t.Fatal(err)
	}
	grant, err := db.IssueCoordinatorGrant(project, mission.MissionID, coordinator, 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	base := strings.Repeat("a", 40)
	w, err := db.ReserveWorktree(project, mission.MissionID, "", "repo", "pool", base, "first")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := db.ReserveWorktree(project, other.MissionID, "", "repo", "pool", base, "second")
	if err != nil {
		t.Fatal(err)
	}
	if current, obligation, _, err := db.CoordinatorWorkspaceCleanup(grant, w.ID); err != nil || current != w || obligation != "" {
		t.Fatalf("exact workspace lookup failed: %+v, %v", current, err)
	}
	if _, _, _, err := db.CoordinatorWorkspaceCleanup(grant, foreign.ID); err == nil {
		t.Fatal("workspace lookup crossed the mission boundary")
	}
	if _, err := db.db.Exec(`UPDATE missions SET status=? WHERE id=?`, core.MissionCompleted, mission.MissionID); err != nil {
		t.Fatal(err)
	}
	if items, truncated, err := db.CoordinatorWorkspaces(grant); err != nil || truncated || len(items) != 1 || items[0].ID != w.ID {
		t.Fatalf("completed mission workspace obligations: %+v, %t, %v", items, truncated, err)
	}
	grant.Version++
	if _, _, _, err := db.CoordinatorWorkspaceCleanup(grant, w.ID); err == nil {
		t.Fatal("stale or forged grant read an exact workspace")
	}
	if _, _, err := db.CoordinatorWorkspaces(grant); err == nil {
		t.Fatal("stale or forged grant read workspace inventory")
	}
}
