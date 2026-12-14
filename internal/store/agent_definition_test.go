package store

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestAgentDefinitionPinsExactWorkerContext(t *testing.T) {
	s, grant, _ := sessionAuthorityFixture(t)
	input := AgentDefinitionInput{Role: core.RoleImplementation, Description: "Technical writer", Instructions: "Cite the accepted source revision."}
	input.Capabilities = "Source-based documentation and editorial revision"
	input.Outputs = "Draft with exact source references and a list of unresolved questions"
	first, err := s.CoordinatorPublishAgentDefinition(grant, "writer", 0, input)
	if err != nil {
		t.Fatal(err)
	}
	if replay, err := s.CoordinatorPublishAgentDefinition(grant, "writer", 0, input); err != nil || replay != first {
		t.Fatalf("exact publication replay: %+v, %v", replay, err)
	}
	pins := map[string]AgentDefinitionRef{"draft": first.AgentDefinitionRef, "revise": first.AgentDefinitionRef}
	teamDef, err := s.CoordinatorPublishReferenceTeam(grant, "writing", 0, "technical-writing", 1, nil, pins)
	if err != nil {
		t.Fatal(err)
	}
	team, err := s.CoordinatorInstantiateTeam(grant, "original", TeamInstanceInput{Name: "original",
		DefinitionName: teamDef.Name, DefinitionVersion: teamDef.Version, Objective: "Document the feature"})
	if err != nil {
		t.Fatal(err)
	}
	input.Instructions = "Record which sources changed."
	input.Outputs = "Revised draft with source changes and finding dispositions"
	if _, err := s.CoordinatorPublishAgentDefinition(grant, "writer", 0, input); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("conflicting publication replay: %v", err)
	}
	second, err := s.CoordinatorPublishAgentDefinition(grant, "writer", 1, input)
	if err != nil || second.Version != 2 {
		t.Fatalf("new version: %+v, %v", second, err)
	}
	pins["draft"] = second.AgentDefinitionRef
	if _, err := s.CoordinatorPublishReferenceTeam(grant, "writing", 1, "technical-writing", 1, nil, pins); err != nil {
		t.Fatal(err)
	}
	if err := s.EnrollSessionForProjectRole("writer-session", grant.ProjectID, core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	stage := team.Stages[0]
	assignment, outbox, _, err := s.ClaimAndQueueTaskDirective(stage.TaskID, "writer-session", grant.ProjectID, stage.Version, "writer-claim")
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if _, err := reopened.CooperativeAgentDefinition(grant.ProjectID, assignment); err == nil {
		t.Fatal("native assignment context was available through the cooperative route")
	}
	view, err := reopened.DirectiveStatusForWorker(grant.ProjectID, assignment, outbox)
	if err != nil {
		t.Fatal(err)
	}
	ctx, ok := view["task_context"].(DirectiveTaskContext)
	if !ok || ctx.AgentDefinition == nil || *ctx.AgentDefinition != first || ctx.RequiredGate != IndependentReviewGate {
		t.Fatalf("worker lost its pinned definition or gate after reopen: %+v", view)
	}
	status, err := reopened.StatusForProject(stage.TaskID, grant.ProjectID)
	if err != nil || status["agent_definition"] != first.AgentDefinitionRef {
		t.Fatalf("task status lost the historical profile pin: %+v, %v", status, err)
	}
	if _, err := reopened.StatusForProject(stage.TaskID, "foreign"); err == nil {
		t.Fatal("foreign project read the task profile pin")
	}
	inventory, err := reopened.CoordinatorAgentDefinitions(grant, "")
	if err != nil || len(inventory.Definitions) != 1 || inventory.Definitions[0] != second.AgentDefinitionRef {
		t.Fatalf("inventory did not show the latest version: %+v, %v", inventory, err)
	}
	stale := assignment
	stale.Generation++
	if _, err := reopened.DirectiveStatusForWorker(grant.ProjectID, stale, outbox); err == nil {
		t.Fatal("stale assignment could read the pinned context")
	}
	backup, recovered := filepath.Join(t.TempDir(), "backup.db"), filepath.Join(t.TempDir(), "restored.db")
	if err := reopened.Backup(backup); err != nil {
		t.Fatal(err)
	}
	if err := Restore(backup, recovered); err != nil {
		t.Fatal(err)
	}
	restored, err := Open(recovered)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if readback, err := restored.CoordinatorAgentDefinition(grant, first.AgentDefinitionRef); err != nil || readback != first {
		t.Fatalf("restore lost the historical definition: %+v, %v", readback, err)
	}
	view, err = restored.DirectiveStatusForWorker(grant.ProjectID, assignment, outbox)
	ctx, ok = view["task_context"].(DirectiveTaskContext)
	if err != nil || !ok || ctx.AgentDefinition == nil || *ctx.AgentDefinition != first {
		t.Fatalf("restore lost the assignment pin: %+v, %v", view, err)
	}
}

func TestAgentDefinitionMetadataMigrationAndValidation(t *testing.T) {
	s, grant, _ := sessionAuthorityFixture(t)
	input := AgentDefinitionInput{Role: core.RoleReviewer, Description: "Reviewer", Instructions: "Review the exact document."}
	first, err := s.CoordinatorPublishAgentDefinition(grant, "editor", 0, input)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`ALTER TABLE agent_definitions DROP COLUMN capabilities`,
		`ALTER TABLE agent_definitions DROP COLUMN outputs`,
	} {
		if _, err := s.db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	reopened, err := Open(s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if actual, err := reopened.CoordinatorPublishAgentDefinition(grant, first.Name, 0, input); err != nil || actual != first {
		t.Fatalf("migration changed historical publication replay: %+v, %v", actual, err)
	}
	input.Capabilities = "editorial verification"
	input.Outputs = strings.Repeat("é", 321)
	if _, err := reopened.CoordinatorPublishAgentDefinition(grant, first.Name, first.Version, input); err == nil {
		t.Fatal("accepted an oversized output contract")
	}
	input.Capabilities = "editorial\tverification"
	input.Outputs = "Exact-document findings and verdict"
	if _, err := reopened.CoordinatorPublishAgentDefinition(grant, first.Name, first.Version, input); err == nil {
		t.Fatal("accepted control characters in capability metadata")
	}
}

func TestAgentDefinitionRejectsCrossScopeAndRoleExpansion(t *testing.T) {
	s, grant, _ := sessionAuthorityFixture(t)
	input := AgentDefinitionInput{Role: core.RoleReviewer, Description: "Verification specialist", Instructions: "Check the exact revision."}
	definition, err := s.CoordinatorPublishAgentDefinition(grant, "verification", 0, input)
	if err != nil {
		t.Fatal(err)
	}
	stage := TeamStage{ID: "build", Role: core.RoleImplementation, Objective: "Build fixture", Gate: IndependentReviewGate, AgentDefinition: &definition.AgentDefinitionRef}
	if _, err := s.CoordinatorPublishTeamDefinition(grant, "team", 0, []TeamStage{stage}); err == nil {
		t.Fatal("stage used a definition for a different role")
	}
	if _, err := s.CoordinatorPublishReferenceTeam(grant, "writing", 0, "technical-writing", 1, nil,
		map[string]AgentDefinitionRef{"approve-release": definition.AgentDefinitionRef}); err == nil {
		t.Fatal("profile mapping injected a stage")
	}
	input.Role = core.RoleCoordinator
	if _, err := s.CoordinatorPublishAgentDefinition(grant, "owner", 0, input); err == nil {
		t.Fatal("definition granted coordinator role")
	}
	input.Role = core.RoleReviewer
	input.Instructions = strings.Repeat("é", 801)
	if _, err := s.CoordinatorPublishAgentDefinition(grant, "large", 0, input); err == nil {
		t.Fatal("instruction byte limit was bypassed")
	}
	mission, _, err := s.AdmitProjectTask("unrelated", "Unrelated fixture", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnrollSessionForProject("other-coordinator", "unrelated"); err != nil {
		t.Fatal(err)
	}
	other, err := s.IssueCoordinatorGrant("unrelated", mission.MissionID, "other-coordinator", 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinatorAgentDefinition(other, definition.AgentDefinitionRef); err == nil {
		t.Fatal("unrelated project read the profile")
	}
	stage.Role = core.RoleReviewer
	if _, err := s.CoordinatorPublishTeamDefinition(other, "team", 0, []TeamStage{stage}); err == nil {
		t.Fatal("unrelated project published a foreign profile pin")
	}
	recovery := grant
	recovery.WritableCodexProfile = filepath.Join(t.TempDir(), "profile")
	if _, err := s.CoordinatorAgentDefinition(recovery, definition.AgentDefinitionRef); err == nil {
		t.Fatal("recovery-only grant shape revealed agent behavior instructions")
	}
	if _, err := s.CoordinatorAgentDefinitions(recovery, ""); err == nil {
		t.Fatal("archive-recovery grant accessed the agent catalog")
	}
	if _, err := s.RevokeCoordinatorGrant(grant.ProjectID, grant.Version); err != nil {
		t.Fatal(err)
	}
	input.Instructions = definition.Instructions
	if _, err := s.CoordinatorPublishAgentDefinition(grant, "verification", 0, input); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("revoked grant replay bypassed authorization: %v", err)
	}
}
