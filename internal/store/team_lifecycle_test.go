package store

import (
	"errors"
	"testing"

	"agent-harness/internal/core"
)

func TestTeamPauseResumeRetirePreservesOwnershipAndPeerEligibility(t *testing.T) {
	s, grant, initial := sessionAuthorityFixture(t)
	lane, err := s.CoordinatorCreateWorkstream(grant, "shared-lane", "Shared", "Independent teams in one workstream")
	if err != nil {
		t.Fatal(err)
	}
	stages := []TeamStage{
		{ID: "first", Objective: "First stage", Role: core.RoleImplementation, Gate: "TEST"},
		{ID: "second", Objective: "Second stage", Role: core.RoleImplementation, Gate: "TEST"},
	}
	if _, err := s.CoordinatorPublishTeamDefinition(grant, "team-fixture", 0, stages); err != nil {
		t.Fatal(err)
	}
	create := func(name string) TeamInstance {
		t.Helper()
		team, err := s.CoordinatorInstantiateTeam(grant, name, TeamInstanceInput{Name: name, DefinitionName: "team-fixture",
			DefinitionVersion: 1, WorkstreamID: lane.ID, Objective: "Independent lab work"})
		if err != nil {
			t.Fatal(err)
		}
		return team
	}
	held, peer := create("held"), create("peer")
	for _, id := range []string{"first-worker", "peer-worker"} {
		if err := s.EnrollSessionForProjectRole(id, grant.ProjectID, core.RoleImplementation); err != nil {
			t.Fatal(err)
		}
	}
	owned, err := s.Claim(held.Stages[0].TaskID, "first-worker", 1)
	if err != nil {
		t.Fatal(err)
	}
	paused, err := s.CoordinatorSetTeamState(grant, held.ID, 0, core.MissionPaused)
	if err != nil || paused.Lifecycle.State != core.MissionPaused || paused.Lifecycle.Version != 1 {
		t.Fatalf("pause = %+v, %v", paused, err)
	}
	if _, err := s.CoordinatorSetTeamState(grant, held.ID, 0, core.MissionActive); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("stale resume = %v", err)
	}
	if _, err := s.CoordinatorSetTeamState(grant, held.ID, 1, teamRetired); err == nil {
		t.Fatal("unfinished team retired")
	}
	if _, err := s.Claim(held.Stages[1].TaskID, "peer-worker", 1); !errors.Is(err, errTeamHeld) {
		t.Fatalf("direct claim = %v", err)
	}
	if _, err := s.QueueTaskDirective(owned, grant.ProjectID); !errors.Is(err, errTeamHeld) {
		t.Fatalf("new directive for existing owner = %v", err)
	}
	if _, err := s.Claim(peer.Stages[0].TaskID, "peer-worker", 1); err != nil {
		t.Fatalf("team hold stranded a peer sharing its workstream: %v", err)
	}
	if _, err := s.CoordinatorSetTeamState(grant, peer.ID, 0, core.MissionPaused); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinatorBlockTask(grant, initial.ID, initial.Version, "FIXTURE", "wait", "release"); err != nil {
		t.Fatal(err)
	}
	if decision, err := s.ContinueMission(grant.ProjectID, grant.MissionID, "held-only"); err != nil || decision["action"] != "WAIT" ||
		decision["reason"] != "all ready tasks are held by teams or workstreams" {
		t.Fatalf("held continuation = %+v, %v", decision, err)
	}
	accept := func(a core.Assignment) {
		t.Helper()
		if _, err := s.Checkpoint(a, "fixture handoff"); err != nil {
			t.Fatal(err)
		}
		evidence, err := s.SubmitEvidence(a, "TEST", "OBSERVED", "sha256:fixture")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Accept(a, evidence); err != nil {
			t.Fatal(err)
		}
	}
	accept(owned)
	reopened, err := Open(s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	replacement, err := reopened.IssueCoordinatorGrant(grant.ProjectID, grant.MissionID, grant.SessionID, grant.Version, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.CoordinatorSetTeamState(grant, held.ID, 1, core.MissionActive); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("displaced grant resumed team: %v", err)
	}
	resumed, err := reopened.CoordinatorSetTeamState(replacement, held.ID, 1, core.MissionActive)
	if err != nil || resumed.Lifecycle.Version != 2 || resumed.Stages[1].Version != 1 {
		t.Fatalf("resume rewrote stage: %+v, %v", resumed, err)
	}
	remaining, err := reopened.Claim(held.Stages[1].TaskID, "first-worker", 1)
	if err != nil {
		t.Fatal(err)
	}
	accept(remaining)
	retired, err := reopened.CoordinatorSetTeamState(replacement, held.ID, 2, teamRetired)
	if err != nil || retired.Lifecycle.State != teamRetired || retired.Lifecycle.Version != 3 {
		t.Fatalf("retirement = %+v, %v", retired, err)
	}
	if _, err := reopened.CoordinatorSetTeamState(replacement, held.ID, 3, core.MissionActive); err == nil {
		t.Fatal("retired team resumed")
	}
}
