package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestCompletedPinnedWorkspaceDoesNotConsumeNewMissionReservation(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		pinned, completed, mismatched bool
	}{
		{name: "completed pinned", pinned: true, completed: true},
		{name: "completed unpinned", completed: true},
		{name: "active pinned", pinned: true},
		{name: "completed pinned mismatched request", pinned: true, completed: true, mismatched: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWorkerHoldFixture(t)
			grant := f.grant
			grant.WorkspaceWriters, grant.AllowWorkspaceCleanup, grant.AllowArtifactWorkspace = true, true, true
			grant.WritableCodexProfile, grant.WorkspacePrepareRoot = t.TempDir(), t.TempDir()
			grant.WorkspacePrepareBase, grant.ArtifactGitExecutable = strings.Repeat("a", 40), grant.CodexExecutable
			grant = issueNativeWorkerFixture(t, f.db, grant)
			old, err := f.db.CoordinatorReserveWorkspace(grant, "", "repo", "old-artifact", "ARTIFACT_DIRECTORY")
			if err != nil {
				t.Fatal(err)
			}
			old, err = f.db.TransitionWorkspace(old, "PROVISIONING", "", "")
			if err != nil {
				t.Fatal(err)
			}
			old, err = f.db.RecordWorkspaceDirectory(old, "fixture-identity")
			if err != nil {
				t.Fatal(err)
			}
			old, err = f.db.TransitionWorkspace(old, "READY", old.AdminID, "")
			if err != nil {
				t.Fatal(err)
			}
			if tc.pinned {
				old, err = f.db.CoordinatorSetWorkspaceRetention(grant, old.ID, old.Version, true)
				if err != nil {
					t.Fatal(err)
				}
			}
			if tc.completed {
				// The fixture's initial task is accepted; use the real completion transition.
				if _, err := f.db.db.Exec(`UPDATE tasks SET state='ACCEPTED' WHERE mission_id=?`, grant.MissionID); err != nil {
					t.Fatal(err)
				}
				mission, err := f.db.CoordinatorMissionAvailability(grant)
				if err != nil {
					t.Fatal(err)
				}
				if completed, err := f.db.CoordinatorCompleteMission(grant, mission.Version); err != nil || completed["completion_state"] != "COMPLETED" {
					t.Fatalf("completion: %+v %v", completed, err)
				}
				init, err := f.db.IssueCoordinatorInitializationGrant(grant.ProjectID, grant.SessionID, grant.Version, 3)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.db.CoordinatorInitializeMission(init, "next-mission", "Prepare a new bounded mission"); err != nil {
					t.Fatal(err)
				}
				grant.Version, grant.MissionID = init.Version, init.MissionID
				grant = issueNativeWorkerFixture(t, f.db, grant)
				if tc.mismatched {
					if _, err := f.db.db.Exec(`UPDATE coordinator_worktree_requests SET mission_id=? WHERE workspace_id=?`, grant.MissionID, old.ID); err != nil {
						t.Fatal(err)
					}
				}
			}
			limit := instanceConcurrencyLimit
			if !tc.pinned || !tc.completed || tc.mismatched {
				limit--
			}
			// Forecast three writers plus one additional repair before any new
			// reservation is created, including retained earlier mission custody.
			demand := CapacityDemand{OrdinaryWorkspaces: 3, RepairWorkspaces: 1, CaptureSnapshots: 3, ExecutionSlots: 3, Provisions: 11}
			plan, err := f.db.CoordinatorCapacityPlan(grant, demand)
			if err != nil || plan.Ordinary.Remaining != limit || plan.Demand != demand {
				t.Fatalf("unexpected pre-admission capacity: %+v %v", plan, err)
			}
			wantRetention := 0
			if tc.completed && !tc.pinned && !tc.mismatched {
				wantRetention = 1
			}
			if plan.CompletedRetentionCharges != wantRetention || (plan.Recommendation != "") != (wantRetention == 1) ||
				strings.Contains(strings.Join(plan.Shortfalls, ","), "ORDINARY_WORKSPACES") != (limit < 4) ||
				!strings.Contains(strings.Join(plan.Shortfalls, ","), "PROVISIONS") {
				t.Fatalf("forecast did not identify exact retention/repair budget conflict: %+v", plan)
			}
			for i := 0; i < limit; i++ {
				if _, err := f.db.CoordinatorReserveWorkspace(grant, "", "repo", fmt.Sprintf("worktree-%d", i), "GIT_WORKTREE"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.db.CoordinatorReserveWorkspace(grant, "", "repo", "over-limit", "GIT_WORKTREE"); err == nil {
				t.Fatal("outstanding reservation bound bypassed")
			}
			tx, err := f.db.db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			capacity, err := readWorkspaceReservationCapacity(tx, grant.ProjectID, grant.MissionID)
			_ = tx.Rollback()
			wantOther := 0
			if tc.completed && (!tc.pinned || tc.mismatched) {
				wantOther = 1
			}
			if err != nil || capacity != (WorkspaceReservationCapacity{Limit: instanceConcurrencyLimit, Used: instanceConcurrencyLimit,
				CurrentMission: instanceConcurrencyLimit - wantOther, OtherReservations: wantOther}) {
				t.Fatalf("project reservation readback disagrees with enforcement: %+v, %v", capacity, err)
			}
			stored, err := f.db.Workspace(grant.ProjectID, old.ID)
			if err != nil || stored != old {
				t.Fatalf("retained workspace changed: %+v %v", stored, err)
			}
			if tc.pinned {
				if _, err := f.db.TransitionWorkspace(old, "CLEANUP_PENDING", old.AdminID, ""); err == nil {
					t.Fatal("reservation exemption released pinned custody")
				}
			}
		})
	}
}

func TestProjectWorkspaceCapacityAfterHeldWorkerFinishes(t *testing.T) {
	f := newWorkerHoldFixture(t)
	s := f.db
	b, err := s.IssueCoordinatorGrant(f.grant.ProjectID, f.grant.MissionID, f.grant.SessionID, f.grant.Version, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetProjectConcurrency(b.ProjectID, 1, 1); err != nil {
		t.Fatal(err)
	}
	ws, err := s.CoordinatorCreateWorkstream(b, "guide", "Guide", "Guide fixture")
	if err != nil {
		t.Fatal(err)
	}
	work, err := s.CoordinatorAdmitTaskInWorkstream(b, "guide-task", "Guide task", "TEST", core.RoleImplementation, nil, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnrollSessionForProjectRole("guide-writer", b.ProjectID, core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	ass, err := s.ClaimIdempotentForProject(work.ID, b.ProjectID, "guide-writer", work.Version, "guide-claim")
	if err != nil {
		t.Fatal(err)
	}
	// Operator fixture changes the preparation authority in sequence. The
	// existing cooperative assignment remains owned and no worker is launched.
	prepare := f.grant
	prepare.Version = b.Version
	prepare.WorkspaceWriters = true
	prepare.WritableCodexProfile, prepare.WorkspacePrepareRoot = t.TempDir(), t.TempDir()
	prepare.ArtifactGitExecutable, prepare.WorkspacePrepareBase = prepare.CodexExecutable, strings.Repeat("a", 40)
	b = issueNativeWorkerFixture(t, s, prepare)
	for i := 0; i < instanceConcurrencyLimit-1; i++ {
		if _, err := s.CoordinatorReserveWorkspace(b, ws.ID, "repo", fmt.Sprintf("retained-%d", i), "GIT_WORKTREE"); err != nil {
			t.Fatal(err)
		}
	}
	start := make(chan struct{})
	result := make(chan error, 2)
	for _, name := range []string{"last-a", "last-b"} {
		go func(name string) {
			<-start
			result <- s.WithDispatchLock(func() error {
				_, err := s.CoordinatorReserveWorkspace(b, ws.ID, "repo", name, "GIT_WORKTREE")
				return err
			})
		}(name)
	}
	close(start)
	wins := 0
	for range 2 {
		if err := <-result; err == nil {
			wins++
		} else if !strings.Contains(err.Error(), "delegated worktree reservation limit reached") {
			t.Fatal("X04: unexpected contender refusal", err)
		}
	}
	if wins != 1 {
		t.Fatalf("X04: last workspace had %d successful contenders", wins)
	}
	if _, err := s.CoordinatorSetWorkstreamHold(b, ws.ID, 0, true); err != nil {
		t.Fatal(err)
	}
	demand := CapacityDemand{OrdinaryWorkspaces: 1, ExecutionSlots: 1}
	held, err := s.CoordinatorCapacityPlan(b, demand)
	if err != nil || held.ExecutionSlots.Remaining != 0 || held.Ordinary.Remaining != 0 {
		t.Fatalf("X05: hold released capacity: %+v %v", held, err)
	}
	if _, err := s.Checkpoint(ass, "fixture guide handoff"); err != nil {
		t.Fatal(err)
	}
	evidence, err := s.SubmitEvidence(ass, "TEST", "OBSERVED", "sha256:fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Accept(ass, evidence); err != nil {
		t.Fatal(err)
	}
	a, peer, err := s.AdmitProjectTaskForRole(b.ProjectID, "Parser", "TEST", core.RoleImplementation)
	if err != nil {
		t.Fatal(err)
	}
	next, err := s.IssueCoordinatorGrant(b.ProjectID, a.MissionID, b.SessionID, b.Version, 1)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := s.CoordinatorCapacityPlan(next, demand)
	if err != nil || plan.ExecutionSlots.Remaining != 1 || plan.Ordinary.Remaining != 0 ||
		plan.Ordinary.OtherReservations != instanceConcurrencyLimit || strings.Join(plan.Shortfalls, ",") != "ORDINARY_WORKSPACES" {
		t.Fatalf("X05: slot release changed retained workspace charge: %+v %v", plan, err)
	}
	if err := s.EnrollSessionForProjectRole("parser-worker", b.ProjectID, core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimIdempotentForProject(peer.ID, b.ProjectID, "parser-worker", peer.Version, "parser-no-workspace"); err != nil {
		t.Fatal("workspace-free fixture claim blocked:", err)
	}
	t.Log("last workspace: one reservation; held guide finished; one slot became available, four other-mission reservations remained; workspace-free parser claimed.")
}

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
	reserve := func(db *Store, g CoordinatorGrant, workstream, request string) (Workspace, error) {
		return db.CoordinatorReserveWorkspace(g, workstream, "repo", request, "GIT_WORKTREE")
	}
	operator, err := s.ReserveWorktree(grant.ProjectID, grant.MissionID, lane.ID,
		"repo", grant.WorkspacePrepareRoot, grant.WorkspacePrepareBase, request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reserve(s, previous, lane.ID, request); err == nil {
		t.Fatal("displaced grant reserved a workspace")
	}
	if _, err := reserve(s, grant, "missing-lane", request); err == nil {
		t.Fatal("unknown workstream reserved a workspace")
	}
	w, err := reserve(s, grant, lane.ID, request)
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
	if _, err := reserve(s, grant, "", request); err == nil {
		t.Fatal("request replay rewrote workstream membership")
	}
	for i := 1; i < instanceConcurrencyLimit; i++ {
		if _, err := reserve(s, grant, "", fmt.Sprintf("slot-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := reserve(s, grant, "", "over-limit"); err == nil {
		t.Fatal("delegated worktree limit was bypassed")
	}
	f.reopen(t)
	current := issueNativeWorkerFixture(t, f.db, grant)
	if _, err := reserve(f.db, grant, lane.ID, request); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("stale preparation returned %v", err)
	}
	if replay, err := reserve(f.db, current, lane.ID, request); err != nil || replay != w {
		t.Fatalf("replacement replay = %+v, %v", replay, err)
	}
	preparations, err := f.db.CoordinatorUnfinishedWorkspacePreparations(current)
	if err != nil || len(preparations) != instanceConcurrencyLimit {
		t.Fatalf("replacement preparation inventory = %+v, %v", preparations, err)
	}
	found := false
	for _, preparation := range preparations {
		if preparation.WorkspaceID == operator.ID {
			t.Fatal("worktree replay inventory included an operator-owned workspace")
		}
		if preparation.WorkspaceID == w.ID {
			found = preparation == (UnfinishedWorkspacePreparation{RequestID: request, WorkspaceID: w.ID, Workstream: lane.ID,
				Strategy: "GIT_WORKTREE", State: "RESERVED"})
		}
	}
	if !found {
		t.Fatalf("replacement lost the workstream preparation: %+v", preparations)
	}
	if _, err := f.db.db.Exec(`UPDATE events SET payload=json_remove(payload,'$.result.project_id')
		WHERE kind='WORKSPACE_RESERVED' AND json_extract(payload,'$.result.workspace_id')=?`, w.ID); err != nil {
		t.Fatal(err)
	}
	if history, err := f.db.CoordinatorWorkspaceHistory(current, w.ID); err != nil || len(history.Events) != 1 || history.Events[0].Kind != "WORKSPACE_RESERVED" {
		t.Fatalf("legacy delegated workspace history = %+v, %v", history, err)
	}
	mission, err := f.db.CoordinatorMissionAvailability(current)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.CoordinatorSetMissionPaused(current, mission.Version, true); err != nil {
		t.Fatal(err)
	}
	if items, err := f.db.CoordinatorUnfinishedWorkspacePreparations(current); err != nil || len(items) != 0 {
		t.Fatalf("paused mission exposed workspace replay: %+v, %v", items, err)
	}
	if _, err := f.db.CoordinatorSetMissionPaused(current, mission.Version+1, false); err != nil {
		t.Fatal(err)
	}
	current.WorkspacePrepareBase = strings.Repeat("b", 40)
	current = issueNativeWorkerFixture(t, f.db, current)
	if items, err := f.db.CoordinatorUnfinishedWorkspacePreparations(current); err != nil || len(items) != 0 {
		t.Fatalf("grant with a different Git base exposed old preparations: %+v, %v", items, err)
	}
}

func TestCoordinatorBaseSnapshotRequiresCurrentReviewerPoolAndBase(t *testing.T) {
	f := newWorkerHoldFixture(t)
	grant := f.grant
	grant.WorkspaceWriters = true
	grant.WritableCodexProfile = t.TempDir()
	grant.ArtifactGitExecutable = grant.CodexExecutable
	grant.WorkspacePrepareRoot = t.TempDir()
	grant.WorkspacePrepareBase = strings.Repeat("a", 40)
	grant = issueNativeWorkerFixture(t, f.db, grant)
	reserve := func(g CoordinatorGrant) (Workspace, error) {
		return f.db.CoordinatorReserveWorkspace(g, "", "repo", "base-snapshot", "READ_ONLY_SNAPSHOT")
	}
	if _, err := reserve(grant); err == nil {
		t.Fatal("base snapshot reservation lacked reviewer authority")
	}
	grant.SnapshotReviewerProfile = t.TempDir()
	grant = issueNativeWorkerFixture(t, f.db, grant)
	snapshot, err := reserve(grant)
	if err != nil || snapshot.BaseRevision != grant.WorkspacePrepareBase || snapshot.Strategy != "READ_ONLY_SNAPSHOT" {
		t.Fatalf("snapshot was not pinned to the delegated base: %+v, %v", snapshot, err)
	}
	replacement := issueNativeWorkerFixture(t, f.db, grant)
	if replay, err := reserve(replacement); err != nil || replay != snapshot {
		t.Fatalf("same-base replacement lost the reservation: %+v, %v", replay, err)
	}
	replacement.WorkspacePrepareBase = strings.Repeat("b", 40)
	replacement = issueNativeWorkerFixture(t, f.db, replacement)
	if _, err := reserve(replacement); err == nil {
		t.Fatal("snapshot replay changed the approved base")
	}
	if pending, err := f.db.CoordinatorUnfinishedWorkspacePreparations(replacement); err != nil || len(pending) != 0 {
		t.Fatalf("changed base exposed the earlier snapshot preparation: %+v, %v", pending, err)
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

func TestWorkspaceRetentionFencesCleanupAcrossReopen(t *testing.T) {
	s, grant, _ := sessionAuthorityFixture(t)
	cleanup, err := s.IssueCoordinatorWorkspaceCleanupGrant(grant.ProjectID, grant.MissionID, grant.SessionID,
		grant.Version, coordinatorExecutableFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.ReserveWorktree(grant.ProjectID, grant.MissionID, "", "repo", "pool", strings.Repeat("a", 40), "pin")
	if err != nil {
		t.Fatal(err)
	}
	w, err = s.TransitionWorkspace(w, "PROVISIONING", "", "")
	if err != nil {
		t.Fatal(err)
	}
	w, err = s.TransitionWorkspace(w, "READY", w.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	pin, err := s.CoordinatorSetWorkspaceRetention(cleanup, w.ID, w.Version, true)
	if err != nil || !pin.Pinned || pin.Version != w.Version+1 {
		t.Fatalf("pin = %+v, %v", pin, err)
	}
	if _, err := s.CoordinatorSetWorkspaceRetention(grant, w.ID, pin.Version, false); err == nil {
		t.Fatal("planning grant released a retention pin")
	}
	if _, err := s.CoordinatorSetWorkspaceRetention(cleanup, w.ID, w.Version, false); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("stale release = %v", err)
	}
	if _, err := s.TransitionWorkspace(pin, "CLEANUP_PENDING", pin.AdminID, ""); err == nil {
		t.Fatal("direct cleanup transition bypassed retention")
	}
	reopened, err := Open(s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if stored, obligation, _, err := reopened.CoordinatorWorkspaceCleanup(cleanup, w.ID); err != nil || stored != pin || obligation != "RETENTION_PINNED" {
		t.Fatalf("reopened pin = %+v, %s, %v", stored, obligation, err)
	}
	released, err := reopened.CoordinatorSetWorkspaceRetention(cleanup, w.ID, pin.Version, false)
	if err != nil || released.Pinned || released.Version != pin.Version+1 {
		t.Fatalf("release = %+v, %v", released, err)
	}
	pending, err := reopened.TransitionWorkspace(released, "CLEANUP_PENDING", released.AdminID, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.CoordinatorSetWorkspaceRetention(cleanup, pending.ID, pending.Version, true); err == nil {
		t.Fatal("retention pin accepted after a cleanup attempt began")
	}
	removed, err := reopened.TransitionWorkspace(pending, "REMOVED", pending.AdminID, "absence observed")
	if err != nil {
		t.Fatal(err)
	}
	// Windows can give consecutive commits the same timestamp. Force that
	// case with IDs that would put CLEANUP_PENDING ahead of REMOVED.
	var terminalTime string
	if err := reopened.db.QueryRow(`SELECT created_at FROM events WHERE kind='WORKSPACE_TRANSITION'
		AND json_extract(payload,'$.workspace_id')=? AND json_extract(payload,'$.to')='REMOVED'`, removed.ID).Scan(&terminalTime); err != nil {
		t.Fatal(err)
	}
	for state, id := range map[string]string{"CLEANUP_PENDING": "zz-pending-history", "REMOVED": "aa-removed-history"} {
		if _, err := reopened.db.Exec(`UPDATE events SET id=?,created_at=?
			WHERE kind='WORKSPACE_TRANSITION' AND json_extract(payload,'$.workspace_id')=? AND json_extract(payload,'$.to')=?`, id, terminalTime, removed.ID, state); err != nil {
			t.Fatal(err)
		}
	}
	history, err := reopened.CoordinatorWorkspaceHistory(cleanup, removed.ID)
	if err != nil || history.State != "REMOVED" || history.Attempts != 1 || len(history.Events) != 6 || history.Truncated ||
		history.Events[0].To != "REMOVED" || history.Events[0].Reason != "absence observed" || history.Events[0].CleanupAttempts == nil ||
		*history.Events[0].CleanupAttempts != 1 || history.Events[3].Pinned == nil || !*history.Events[3].Pinned {
		t.Fatalf("removed workspace history = %+v, %v", history, err)
	}
	if _, err := reopened.CoordinatorWorkspaceHistory(grant, removed.ID); err == nil {
		t.Fatal("displaced grant read removed workspace history")
	}
	if _, err := reopened.db.Exec(`INSERT INTO events(id,kind,payload,created_at) VALUES('malformed-history-fixture','WORKSPACE_TRANSITION','{','2026-12-09T00:00:00Z')`); err != nil {
		t.Fatalf("malformed legacy payload could not coexist with the history index: %v", err)
	}
	for i := 0; i < 16; i++ {
		if _, err := reopened.db.Exec(`INSERT INTO events(id,kind,payload,created_at) VALUES(?,'WORKSPACE_TRANSITION',?,'2026-12-09T00:00:00Z')`,
			core.NewID(), Marshal(map[string]string{"project_id": removed.ProjectID, "workspace_id": removed.ID, "from": "READY", "to": "CLEANUP_PENDING"})); err != nil {
			t.Fatal(err)
		}
	}
	if history, err := reopened.CoordinatorWorkspaceHistory(cleanup, removed.ID); err != nil || !history.Truncated || len(history.Events) != 16 {
		t.Fatalf("history did not enforce its recent event bound: %+v, %v", history, err)
	}
}

func TestWorkspaceRetentionReadsLegacySchemaWithoutMigrating(t *testing.T) {
	s, grant, _ := sessionAuthorityFixture(t)
	w, err := s.ReserveWorktree(grant.ProjectID, grant.MissionID, "", "repo", "pool", strings.Repeat("a", 40), "legacy-workspace")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DROP TRIGGER workspace_retention_cleanup_fence; DROP TABLE workspace_retention_pins`); err != nil {
		t.Fatal(err)
	}
	read, err := OpenReadOnly(s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	if items, truncated, err := read.Workspaces(grant.ProjectID); err != nil || truncated || len(items) != 1 || items[0] != w {
		t.Fatalf("legacy inventory = %+v, %t, %v", items, truncated, err)
	}
	if stored, err := read.Workspace(grant.ProjectID, w.ID); err != nil || stored != w {
		t.Fatalf("legacy workspace = %+v, %v", stored, err)
	}
	if stored, obligation, _, err := read.CoordinatorWorkspaceCleanup(grant, w.ID); err != nil || stored != w || obligation != "" {
		t.Fatalf("legacy preview state = %+v, %q, %v", stored, obligation, err)
	}
	var exists bool
	if err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='workspace_retention_pins')`).Scan(&exists); err != nil || exists {
		t.Fatalf("read-only lookup migrated the workspace schema: %t, %v", exists, err)
	}
}
