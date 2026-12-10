package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestTeamArtifactManagedWriterRequiresCaptureAfterGrantRotation(t *testing.T) {
	s, grant, _ := sessionAuthorityFixture(t)
	git := artifactExecutableFixture(t)
	planning, err := s.IssueCoordinatorTeamArtifactGrant(grant.ProjectID, grant.MissionID, grant.SessionID, grant.Version, 2, "", "", git, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinatorPublishTeamDefinition(planning, "artifact", 0, []TeamStage{{
		ID: "build", Objective: "Produce the pinned file", Role: core.RoleImplementation, Gate: CommittedArtifactGate,
		Artifact: &TeamStageArtifact{Path: "fixture.txt", ExpectedSHA256: strings.Repeat("a", 64)},
	}}); err != nil {
		t.Fatal(err)
	}
	team, err := s.CoordinatorInstantiateTeam(planning, "build", TeamInstanceInput{Name: "build", DefinitionName: "artifact",
		DefinitionVersion: 1, Objective: "Exercise grant rotation"})
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.ReserveWorktree(grant.ProjectID, grant.MissionID, "", "repo", "pool", strings.Repeat("a", 40), "worktree")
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
	managed := planning
	managed.WorkspaceWriters = true
	managed.CodexExecutable = coordinatorExecutableFixture(t)
	managed.WritableCodexProfile = filepath.Join(t.TempDir(), "private")
	managed = issueNativeWorkerFixture(t, s, managed)
	stage := team.Stages[0]
	if _, err := s.ReserveWorkspaceWriter(managed, "unavailable", w.ID, stage.TaskID, stage.Version); err == nil ||
		!strings.Contains(err.Error(), "delegated workspace capture") {
		t.Fatalf("missing capture delegation produced a writer reservation: %v", err)
	}
	managed.AllowWorkspaceCapture = true
	managed = issueNativeWorkerFixture(t, s, managed)
	if r, err := s.ReserveWorkspaceWriter(managed, "available", w.ID, stage.TaskID, stage.Version); err != nil || !r.Fresh {
		t.Fatalf("authorized capture route was not available: %+v, %v", r, err)
	}
}

func TestTeamWorkflowPinsVersionAndReleasesCrossTeamDependency(t *testing.T) {
	s, grant, _ := sessionAuthorityFixture(t)
	development := []TeamStage{
		{ID: "verify", Objective: "Verify the implementation", Role: core.RoleReviewer, Gate: "TEST", Prerequisites: []string{"implement"}},
		{ID: "implement", Objective: "Implement the bounded change", Role: core.RoleImplementation, Gate: "TEST"},
	}
	writing := []TeamStage{
		{ID: "draft", Objective: "Document the accepted change", Role: core.RoleImplementation, Gate: IndependentReviewGate},
	}
	for name, stages := range map[string][]TeamStage{"development": development, "writing": writing} {
		if _, err := s.CoordinatorPublishTeamDefinition(grant, name, 0, stages); err != nil {
			t.Fatal(err)
		}
	}
	lane, err := s.CoordinatorCreateWorkstream(grant, "dev-lane", "Development", "Deliver an implementation")
	if err != nil {
		t.Fatal(err)
	}
	devInput := TeamInstanceInput{Name: "feature-one", DefinitionName: "development", DefinitionVersion: 1, WorkstreamID: lane.ID, Objective: "Build feature one"}
	dev, err := s.CoordinatorInstantiateTeam(grant, "feature-one", devInput)
	if err != nil || dev.WorkstreamID != lane.ID || len(dev.Stages) != 2 || dev.Stages[0].State != core.Ready ||
		dev.Stages[1].State != core.Pending {
		t.Fatalf("development instance = %+v, %v", dev, err)
	}
	implement, verify := dev.Stages[0], dev.Stages[1]
	docInput := TeamInstanceInput{Name: "document-one", DefinitionName: "writing", DefinitionVersion: 1,
		Objective: "Publish internal usage notes", Prerequisites: []string{verify.TaskID}}
	doc, err := s.CoordinatorInstantiateTeam(grant, "document-one", docInput)
	if err != nil || len(doc.Stages) != 1 || doc.Stages[0].State != core.Pending {
		t.Fatalf("writing instance = %+v, %v", doc, err)
	}
	for session, role := range map[string]string{"engineer": core.RoleImplementation, "reviewer": core.RoleReviewer} {
		if err := s.EnrollSessionForProjectRole(session, grant.ProjectID, role); err != nil {
			t.Fatal(err)
		}
	}
	accept := func(id, session, gate string, version int) error {
		t.Helper()
		a, err := s.Claim(id, session, version)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Checkpoint(a, "fixture handoff"); err != nil {
			t.Fatal(err)
		}
		ev, err := s.SubmitEvidence(a, gate, "OBSERVED", "sha256:fixture")
		if err != nil {
			t.Fatal(err)
		}
		return s.Accept(a, ev)
	}
	if err := accept(implement.TaskID, "engineer", "TEST", 1); err != nil {
		t.Fatal(err)
	}
	if err := accept(verify.TaskID, "reviewer", "TEST", 2); err != nil {
		t.Fatal(err)
	}
	if err := accept(doc.Stages[0].TaskID, "engineer", IndependentReviewGate, 2); err == nil {
		t.Fatal("workflow bypassed independent attestation")
	}
	development[1].Objective = "Updated implementation contract"
	if updated, err := s.CoordinatorPublishTeamDefinition(grant, "development", 1, development); err != nil || updated.Version != 2 {
		t.Fatalf("definition publication = %+v, %v", updated, err)
	}
	reopened, err := Open(s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	replacement, err := reopened.IssueCoordinatorGrant(grant.ProjectID, grant.MissionID, grant.SessionID, grant.Version, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.CoordinatorTeams(grant); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("displaced grant returned %v", err)
	}
	stored, err := reopened.CoordinatorInstantiateTeam(replacement, "feature-one", devInput)
	if err != nil || stored.ID != dev.ID || stored.DefinitionVersion != 1 || stored.Stages[1].TaskID != verify.TaskID ||
		stored.Stages[1].State != core.Accepted {
		t.Fatalf("replayed team = %+v, %v", stored, err)
	}
	def, err := reopened.CoordinatorTeamDefinition(replacement, "development", 1)
	if err != nil || def.Stages[1].Objective != "Implement the bounded change" {
		t.Fatalf("pinned definition = %+v, %v", def, err)
	}
	badInput := devInput
	badInput.Prerequisites = []string{"nonexistent-task"}
	if _, err := reopened.CoordinatorInstantiateTeam(replacement, "bad-dependency", badInput); err == nil {
		t.Fatal("team with foreign prerequisite was admitted")
	}
	inventory, err := reopened.CoordinatorTeams(replacement)
	if err != nil || len(inventory.Teams) != 2 || len(inventory.Definitions) != 2 || inventory.Definitions[0].Version != 2 {
		t.Fatalf("inventory included partial or non-current records: %+v, %v", inventory, err)
	}
}

func TestTeamWorkflowRejectsOversizedEncodedDefinitionAndUnsupportedNativeGate(t *testing.T) {
	fixture := newWorkerHoldFixture(t)
	s, grant := fixture.db, fixture.grant
	var stages []TeamStage
	for i := 0; i < teamStageLimit; i++ {
		stage := TeamStage{ID: fmt.Sprintf("stage-%02d%s", i, strings.Repeat("a", 40)),
			Objective: strings.Repeat("<", 400), Role: core.RoleReviewer, Gate: "TEST"}
		for _, previous := range stages {
			stage.Prerequisites = append(stage.Prerequisites, previous.ID)
		}
		stages = append(stages, stage)
	}
	if _, err := orderTeamStages(stages); err != nil {
		t.Fatalf("fixture is invalid before encoding: %v", err)
	}
	if _, err := s.CoordinatorPublishTeamDefinition(grant, "oversized", 0, stages); err == nil {
		t.Fatal("unreadable encoded definition was published")
	}
	stage := TeamStage{ID: "review", Objective: "Check native evidence route", Role: core.RoleReviewer, Gate: "TEST"}
	if _, err := s.CoordinatorPublishTeamDefinition(grant, "native-review", 0, []TeamStage{stage}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinatorInstantiateTeam(grant, "native-review", TeamInstanceInput{Name: "native-review",
		DefinitionName: "native-review", DefinitionVersion: 1, Objective: "Confirm the native acceptance gate"}); err == nil {
		t.Fatal("native task admitted without a supported acceptance route")
	}
}

func TestTeamWorkflowRejectsUnenforceableDefinitionsAndRollsBack(t *testing.T) {
	s, grant, _ := sessionAuthorityFixture(t)
	first := TeamStage{ID: "first", Objective: "First fixture stage", Role: core.RoleImplementation, Gate: "TEST"}
	second := TeamStage{ID: "second", Objective: "Second fixture stage", Role: core.RoleReviewer, Gate: "TEST", Prerequisites: []string{"first"}}
	invalidRole := first
	invalidRole.Role = core.RoleCoordinator
	invalidGate := first
	invalidGate.Gate = CommittedArtifactGate
	loop := first
	loop.Prerequisites = []string{"second"}
	for _, stages := range [][]TeamStage{{invalidRole}, {invalidGate}, {loop, second}} {
		if _, err := s.CoordinatorPublishTeamDefinition(grant, "fixture-team", 0, stages); err == nil {
			t.Fatal("unenforceable definition was published")
		}
	}
	if _, err := s.CoordinatorPublishTeamDefinition(grant, "fixture-team", 0, []TeamStage{first, second}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER fixture_team_stage_failure BEFORE INSERT ON team_stage_tasks
		WHEN NEW.stage_id='second' BEGIN SELECT RAISE(ABORT,'fixture'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinatorInstantiateTeam(grant, "atomic", TeamInstanceInput{Name: "fixture-instance", DefinitionName: "fixture-team",
		DefinitionVersion: 1, Objective: "Exercise transaction rollback"}); err == nil {
		t.Fatal("late stage fault was ignored")
	}
	var tasks, instances, stages int
	if err := s.db.QueryRow(`SELECT (SELECT count(*) FROM tasks),(SELECT count(*) FROM team_instances),(SELECT count(*) FROM team_stage_tasks)`).
		Scan(&tasks, &instances, &stages); err != nil || tasks != 1 || instances != 0 || stages != 0 {
		t.Fatalf("partial task admission survived: %d/%d/%d, %v", tasks, instances, stages, err)
	}
}

func TestTeamWorkflowTestStageStaysCooperativeAfterNativeGrantRotation(t *testing.T) {
	s, planning, _ := sessionAuthorityFixture(t)
	stages := []TeamStage{{ID: "review", Objective: "Review through a cooperative route", Role: core.RoleReviewer, Gate: "TEST"}}
	if _, err := s.CoordinatorPublishTeamDefinition(planning, "cooperative", 0, stages); err != nil {
		t.Fatal(err)
	}
	team, err := s.CoordinatorInstantiateTeam(planning, "cooperative", TeamInstanceInput{Name: "cooperative",
		DefinitionName: "cooperative", DefinitionVersion: 1, Objective: "Preserve the original acceptance contract"})
	if err != nil {
		t.Fatal(err)
	}
	stage := team.Stages[0]
	current, err := s.IssueCoordinatorDispatchGrant(planning.ProjectID, planning.MissionID, planning.SessionID, planning.Version, 2, coordinatorExecutableFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	current = issueNativeWorkerFixture(t, s, current)
	worker, err := s.ReserveNativeWorker(current, "reviewer", core.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishNativeWorker(current, worker.ID, NativeWorkerObserved, workerFixtureUUID); err != nil {
		t.Fatal(err)
	}
	if tasks, err := s.ReadyDelegatedNativeTasks(current, stage.TaskID, 1); err != nil || len(tasks) != 0 {
		t.Fatalf("native selection exposed a cooperative team stage: %+v, %v", tasks, err)
	}
	if _, _, _, err := s.ClaimAndQueueDelegatedTaskDirective(current, stage.TaskID, workerFixtureUUID, stage.Version, "native-claim"); err == nil {
		t.Fatal("native claim bypassed the cooperative acceptance fence")
	}
	if err := s.EnrollSessionForProjectRole("fixture-cooperative-reviewer", current.ProjectID, core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	a, err := s.Claim(stage.TaskID, "fixture-cooperative-reviewer", stage.Version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.QueueTaskDirective(a, current.ProjectID); err == nil {
		t.Fatal("legacy directive path bypassed the cooperative acceptance fence")
	}
}
