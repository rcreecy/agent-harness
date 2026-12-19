package store

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestFreshWorkRanksCreationTimeAcrossFractionalSecond(t *testing.T) {
	f := newWorkerHoldFixture(t)
	f.grant.SnapshotReviewerProfile = t.TempDir()
	f.grant.ArtifactGitExecutable = coordinatorExecutableFixture(t)
	grant := issueNativeWorkerFixture(t, f.db, f.grant)
	reviewer, err := f.db.CoordinatorPublishAgentDefinition(grant, "clock-reviewer", 0, AgentDefinitionInput{
		Role: core.RoleReviewer, Description: "Fixture reviewer", Instructions: "Review the exact snapshot.",
	})
	if err != nil {
		t.Fatal(err)
	}
	timestamps := []string{"2026-12-16T12:00:00Z", "2026-12-16T12:00:00.1Z", "2026-12-16T12:00:00.1Z", "2026-12-16T12:00:00.100000001Z"}
	var want []string
	for i, stamp := range timestamps {
		task, err := f.db.CoordinatorAdmitTaskWithProfile(grant, fmt.Sprintf("timestamp-%d", i), "Fixture review",
			IndependentReviewGate, core.RoleReviewer, nil, "", &reviewer.AgentDefinitionRef)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.db.Exec(`UPDATE tasks SET created_at=? WHERE id=?`, stamp, task.ID); err != nil {
			t.Fatal(err)
		}
		want = append(want, task.ID)
	}
	slices.Sort(want[1:3]) // Equal timestamps use task ID.
	report, err := f.db.CoordinatorFreshWork(grant, false, true)
	if err != nil || report.State != "READY" || report.Truncated || len(report.Tasks) != len(want) {
		t.Fatalf("fresh chronological work: %+v, %v", report, err)
	}
	for i, item := range report.Tasks {
		if item.TaskID != want[i] {
			t.Fatalf("rank %d selected %s, expected %s", i, item.TaskID, want[i])
		}
	}
}

func TestFreshWorkRanksOnlyScopedReadyTasksAndCapsReadback(t *testing.T) {
	f := newWorkerHoldFixture(t)
	f.grant.SnapshotReviewerProfile = t.TempDir()
	f.grant.ArtifactGitExecutable = coordinatorExecutableFixture(t)
	grant := issueNativeWorkerFixture(t, f.db, f.grant)
	reviewer, err := f.db.CoordinatorPublishAgentDefinition(grant, "fresh-reviewer", 0, AgentDefinitionInput{
		Role: core.RoleReviewer, Description: "Fixture reviewer", Instructions: "Review the exact snapshot.",
	})
	if err != nil {
		t.Fatal(err)
	}
	admit := func(id string, priority int, prerequisites []string, profile *AgentDefinitionRef) core.Task {
		t.Helper()
		task, err := f.db.CoordinatorAdmitTaskWithProfile(grant, id, "Fixture review", IndependentReviewGate,
			core.RoleReviewer, prerequisites, "", profile)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.CoordinatorSetTaskPriority(grant, task.ID, task.Version, priority); err != nil {
			t.Fatal(err)
		}
		return task
	}
	legacy := admit("legacy-review", 99, nil, nil)
	pending := admit("waiting-review", 98, []string{legacy.ID}, &reviewer.AgentDefinitionRef)
	var ready []core.Task
	for i := 1; i <= 9; i++ {
		ready = append(ready, admit(fmt.Sprintf("fresh-review-%d", i), i, nil, &reviewer.AgentDefinitionRef))
	}
	report, err := f.db.CoordinatorFreshWork(grant, false, true)
	if err != nil || report.State != "READY" || !report.Truncated || len(report.Tasks) != 8 {
		t.Fatalf("fresh ready page: %+v, %v", report, err)
	}
	for i, item := range report.Tasks {
		expected := ready[len(ready)-1-i]
		if item.TaskID != expected.ID || item.TaskID == pending.ID || item.Priority != len(ready)-i ||
			item.ExpectedVersion != expected.Version+1 || item.Profile != reviewer.AgentDefinitionRef || item.WorkspaceStrategy != "READ_ONLY_SNAPSHOT" {
			t.Fatalf("rank %d did not preserve the exact ready task: %+v", i, item)
		}
	}
	if used, err := f.db.CoordinatorNativeWorkerProvisionBudget(grant); err != nil || used.Used != 0 {
		t.Fatalf("readback charged the provision budget: %+v, %v", used, err)
	}
	mission, err := f.db.CoordinatorMissionAvailability(grant)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.CoordinatorSetMissionPaused(grant, mission.Version, true); err != nil {
		t.Fatal(err)
	}
	if paused, err := f.db.CoordinatorFreshWork(grant, false, true); err != nil || paused.State != "MISSION_PAUSED" || len(paused.Tasks) != 0 {
		t.Fatalf("paused mission advertised fresh work: %+v, %v", paused, err)
	}
	replacement := issueNativeWorkerFixture(t, f.db, grant)
	if _, err := f.db.CoordinatorFreshWork(grant, false, true); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("displaced coordinator read planning state: %v", err)
	}
	if current, err := f.db.CoordinatorFreshWork(replacement, false, true); err != nil || current.State != "MISSION_PAUSED" {
		t.Fatalf("replacing the coordinator discarded the pause: %+v, %v", current, err)
	}
}

func TestFreshWorkReusesPreparedEditorialSnapshot(t *testing.T) {
	f := newWorkerHoldFixture(t)
	grant := f.grant
	grant.WorkspaceWriters = true
	grant.WritableCodexProfile = t.TempDir()
	grant.SnapshotReviewerProfile = grant.WritableCodexProfile
	grant.ArtifactGitExecutable = grant.CodexExecutable
	grant.WorkspacePrepareRoot = t.TempDir()
	grant.WorkspacePrepareBase = strings.Repeat("a", 40)
	grant = issueNativeWorkerFixture(t, f.db, grant)
	profile, err := f.db.CoordinatorPublishAgentDefinition(grant, "editor", 0, AgentDefinitionInput{
		Role: core.RoleReviewer, Description: "Fixture editor", Instructions: "Review the given source dossier.",
	})
	if err != nil {
		t.Fatal(err)
	}
	writing, err := f.db.CoordinatorCreateWorkstream(grant, "writing", "Writing", "Review the guide")
	if err != nil {
		t.Fatal(err)
	}
	admit := func(request, workstream string, priority int) core.Task {
		t.Helper()
		task, err := f.db.CoordinatorAdmitTaskWithProfile(grant, request, "Verify the documented behavior", IndependentReviewGate,
			core.RoleReviewer, nil, workstream, &profile.AgentDefinitionRef)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.CoordinatorSetTaskPriority(grant, task.ID, task.Version, priority); err != nil {
			t.Fatal(err)
		}
		return task
	}
	other := admit("other-review", "", 30)
	editor := admit("edit", writing.ID, 20)
	peer := admit("validate", writing.ID, 10)
	snapshot, err := f.db.CoordinatorReserveWorkspace(grant, writing.ID, "repo", "prepare-editorial", "READ_ONLY_SNAPSHOT")
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err = f.db.TransitionWorkspace(snapshot, "PROVISIONING", "", "")
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err = f.db.RecordRevisionSnapshotDirectory(snapshot, "fixture-identity")
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err = f.db.TransitionWorkspace(snapshot, "READY", snapshot.AdminID, "")
	if err != nil {
		t.Fatal(err)
	}
	replacement := issueNativeWorkerFixture(t, f.db, grant)
	work, err := f.db.CoordinatorFreshWork(replacement, false, true)
	if err != nil || len(work.Tasks) != 3 || work.Tasks[0].TaskID != other.ID || work.Tasks[1].TaskID != editor.ID || work.Tasks[2].TaskID != peer.ID ||
		work.Tasks[0].PreparedWorkspaceID != "" || work.Tasks[2].PreparedWorkspaceID != "" ||
		work.Tasks[1].PreparedWorkspaceID != snapshot.ID || work.Tasks[1].BaseRevision != snapshot.BaseRevision || work.Tasks[1].CaptureSnapshot != nil {
		t.Fatalf("prepared snapshot must be suggested once to the highest matching reviewer: %+v, %v", work, err)
	}
	if capacity := work.WorkspaceReservationCapacity; capacity == nil || capacity.Used != 1 || capacity.CurrentMission != 1 || capacity.Remaining != instanceConcurrencyLimit-1 {
		t.Fatalf("planning did not expose the exact reservation capacity: %+v", capacity)
	}
	var occupied []Workspace
	for i := 1; i < instanceConcurrencyLimit; i++ {
		w, err := f.db.CoordinatorReserveWorkspace(replacement, "", "repo", fmt.Sprintf("unprepared-%d", i), "READ_ONLY_SNAPSHOT")
		if err != nil {
			t.Fatal(err)
		}
		occupied = append(occupied, w)
	}
	full, err := f.db.CoordinatorFreshWork(replacement, false, true)
	if err != nil || full.State != "READY" || full.WorkspaceReservationCapacity == nil || full.WorkspaceReservationCapacity.Remaining != 0 ||
		full.WorkspaceReservationCapacity.Used != instanceConcurrencyLimit || len(full.Tasks) != 1 || full.Tasks[0].TaskID != editor.ID ||
		full.Tasks[0].PreparedWorkspaceID != snapshot.ID || len(full.Blocked) != 2 ||
		full.Blocked[0] != (FreshWorkBlock{TaskID: other.ID, Cause: "WORKSPACE_RESERVATION_CAPACITY_EXHAUSTED"}) ||
		full.Blocked[1] != (FreshWorkBlock{TaskID: peer.ID, Cause: "WORKSPACE_RESERVATION_CAPACITY_EXHAUSTED"}) {
		t.Fatalf("full reservation capacity did not preserve the prepared choice and block new preparations: %+v, %v", full, err)
	}
	for _, w := range occupied {
		if _, err := f.db.TransitionWorkspace(w, "REMOVED", w.AdminID, "fixture confirmed unused reservation absent"); err != nil {
			t.Fatal(err)
		}
	}
	if budget, err := f.db.CoordinatorNativeWorkerProvisionBudget(replacement); err != nil || budget.Used != 0 {
		t.Fatalf("advisory planning allocated a worker: %+v, %v", budget, err)
	}
	changed := replacement
	changed.WorkspacePrepareBase = strings.Repeat("b", 40)
	changed = issueNativeWorkerFixture(t, f.db, changed)
	if next, err := f.db.CoordinatorFreshWork(changed, false, true); err != nil || len(next.Tasks) != 3 ||
		next.Tasks[1].BaseRevision != changed.WorkspacePrepareBase || next.Tasks[1].PreparedWorkspaceID != "" {
		t.Fatalf("replacement base must not reuse an old snapshot: %+v, %v", next, err)
	}
	replacement.Version = changed.Version
	replacement = issueNativeWorkerFixture(t, f.db, replacement)
	if _, err := f.db.ReserveFreshSnapshotReviewer(replacement, "launch-editor", snapshot.ID, editor.ID, work.Tasks[1].ExpectedVersion); err != nil {
		t.Fatal(err)
	}
	work, err = f.db.CoordinatorFreshWork(replacement, false, true)
	if err != nil || len(work.Tasks) != 2 || work.Tasks[1].TaskID != peer.ID || work.Tasks[1].PreparedWorkspaceID != "" {
		t.Fatalf("a bound snapshot must not be suggested for another review: %+v, %v", work, err)
	}
}

func TestFreshWorkSurfacesPeerBeyondOversizedInputs(t *testing.T) {
	f := newWorkerHoldFixture(t)
	f.grant.SnapshotReviewerProfile = t.TempDir()
	f.grant.ArtifactGitExecutable = coordinatorExecutableFixture(t)
	grant := issueNativeWorkerFixture(t, f.db, f.grant)
	profile, err := f.db.CoordinatorPublishAgentDefinition(grant, "snapshot-reviewer", 0, AgentDefinitionInput{
		Role: core.RoleReviewer, Description: "Review fixture artifacts", Instructions: "Inspect the exact accepted inputs.",
	})
	if err != nil {
		t.Fatal(err)
	}
	const worker = "fixture-artifact-writer"
	if err := f.db.EnrollSessionForProjectRole(worker, grant.ProjectID, core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	var dependencies []string
	for i := 0; i < 32; i++ {
		// Valid Git paths contain ampersands. JSON escaping their bytes makes
		// the serialized context exceed its limit even at 32 prerequisites.
		path := fmt.Sprintf("fixture/%s/%02d.txt", strings.Repeat("&", 200), i)
		digest := strings.Repeat("a", 64)
		_, task, err := f.db.AdmitCommittedArtifactTask(grant.ProjectID, grant.MissionID, "Preserve an accepted fixture input",
			core.RoleImplementation, path, digest, nil)
		if err != nil {
			t.Fatal(err)
		}
		a, err := f.db.ClaimIdempotentForProject(task.ID, grant.ProjectID, worker, task.Version, "claim-"+task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.CheckpointForSession(grant.ProjectID, a, "{}"); err != nil {
			t.Fatal(err)
		}
		target, err := f.db.CommittedArtifactTarget(grant.ProjectID, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.AcceptCommittedArtifact(target, CommittedArtifactObservation{
			Path: path, SHA256: digest, Revision: strings.Repeat("b", 40), Size: 1,
		}, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
		dependencies = append(dependencies, task.ID)
	}
	var highest string
	for i := 1; i <= 9; i++ {
		task, err := f.db.CoordinatorAdmitTaskWithProfile(grant, fmt.Sprintf("large-review-%d", i), "Review the oversized fixture inputs",
			IndependentReviewGate, core.RoleReviewer, dependencies, "", &profile.AgentDefinitionRef)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.CoordinatorSetTaskPriority(grant, task.ID, task.Version, i); err != nil {
			t.Fatal(err)
		}
		highest = task.ID
	}
	peer, err := f.db.CoordinatorAdmitTaskWithProfile(grant, "small-review", "Review an independent fixture",
		IndependentReviewGate, core.RoleReviewer, nil, "", &profile.AgentDefinitionRef)
	if err != nil {
		t.Fatal(err)
	}
	report, err := f.db.CoordinatorFreshWork(grant, false, true)
	if err != nil || report.State != "READY" || !report.Truncated || len(report.Tasks) != 1 || report.Tasks[0].TaskID != peer.ID ||
		len(report.Blocked) != 8 || report.Blocked[0] != (FreshWorkBlock{TaskID: highest, Cause: "CONTEXT_TOO_LARGE"}) {
		t.Fatalf("oversized inputs masked eligible peer or lost the blocking cause: %+v, %v", report, err)
	}
}
