package main

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"

	"agent-harness/internal/activation"
	"agent-harness/internal/core"
	"agent-harness/internal/mcp"
	"agent-harness/internal/store"
)

func TestTeamArtifactMCPVerifiesPinnedGitOutputAndReleasesWriting(t *testing.T) {
	f := newWorkspaceFixture(t)
	const coordinator, worker = "team-artifact-coordinator", "team-artifact-writer"
	enrollment, err := activation.SelfEnroll(f.binding.Manifest, coordinator, core.RoleCoordinator)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := activation.Approve(f.binding.Manifest, enrollment.Code); err != nil {
		t.Fatal(err)
	}
	project := f.binding.Manifest.ProjectID
	legacy, err := f.db.IssueCoordinatorArtifactGrant(project, f.mission, coordinator, 0, 2, "", "", f.git, false)
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte("committed result\n")))
	input := store.TeamInstanceInput{Name: "build-change", DefinitionName: "development", DefinitionVersion: 1, Objective: "Deliver the pinned result"}
	stages := []store.TeamStage{{ID: "build", Objective: "Prepare the expected bytes", Role: core.RoleImplementation, Gate: store.CommittedArtifactGate,
		Artifact: &store.TeamStageArtifact{Path: "verified artifact.txt", ExpectedSHA256: digest}}}
	if _, err := f.db.CoordinatorPublishTeamDefinition(legacy, "development", 0, stages); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.CoordinatorInstantiateTeam(legacy, "legacy", input); err == nil {
		t.Fatal("verification-only grant admitted a new committed artifact policy")
	}
	grant, err := f.db.IssueCoordinatorTeamArtifactGrant(project, f.mission, coordinator, legacy.Version, 2, "", "", f.git, false)
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := f.binding.PrepareWorkspace(grant.Version)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(workspace)
	server, err := openCoordinatorMCP(f.repo, grant.Version)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Store.Close()
	call := func(server *mcp.Server, name string, args map[string]any) string {
		t.Helper()
		return coordinatorArtifactMCP(t, server, "tools/call", map[string]any{"name": name, "arguments": args})
	}
	if output := call(server, "coordinator_context", map[string]any{}); !strings.Contains(output, `\"team_artifact_admission_delegated\":true`) {
		t.Fatalf("coordinator omitted artifact admission authority: %s", output)
	}
	if out := call(server, "coordinator_team_instantiate", map[string]any{"request_id": "build-change", "name": input.Name,
		"definition_name": input.DefinitionName, "definition_version": 1, "objective": input.Objective}); strings.Contains(out, `"error":`) {
		t.Fatalf("coordinator could not instantiate artifact stage: %s", out)
	}
	team, err := f.db.CoordinatorInstantiateTeam(grant, "build-change", input)
	if err != nil || len(team.Stages) != 1 {
		t.Fatalf("artifact instance = %+v, %v", team, err)
	}
	stage := team.Stages[0]
	stages[0].Artifact = &store.TeamStageArtifact{Path: "other.txt", ExpectedSHA256: strings.Repeat("a", 64)}
	if _, err := f.db.CoordinatorPublishTeamDefinition(grant, "development", 1, stages); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.CoordinatorPublishTeamDefinition(grant, "writing", 0, []store.TeamStage{{
		ID: "draft", Objective: "Explain the accepted change", Role: core.RoleImplementation, Gate: "TEST",
	}}); err != nil {
		t.Fatal(err)
	}
	writing, err := f.db.CoordinatorInstantiateTeam(grant, "write", store.TeamInstanceInput{Name: "write-notes", DefinitionName: "writing",
		DefinitionVersion: 1, Objective: "Document the result", Prerequisites: []string{stage.TaskID}})
	if err != nil || len(writing.Stages) != 1 || writing.Stages[0].State != core.Pending {
		t.Fatalf("writing instance = %+v, %v", writing, err)
	}
	if err := f.db.EnrollSessionForProjectRole(worker, project, core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	assignment, outbox, _, err := f.db.ClaimAndQueueTaskDirective(stage.TaskID, worker, project, stage.Version, "fixture-dispatch")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.SetOutboxSubmittedUnknown(outbox, "fixture-queue"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.AcknowledgeDirectiveDelivery(project, stage.TaskID, assignment.ID, assignment.Generation, worker, outbox,
		"fixture-queue", "sha256:fixture", "fixture-ack"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.CheckpointForSession(project, assignment, "{}"); err != nil {
		t.Fatal(err)
	}
	target, err := f.db.CoordinatorCommittedArtifactTarget(grant, stage.TaskID)
	if err != nil || target.Path != "verified artifact.txt" || target.ExpectedSHA256 != digest {
		t.Fatalf("pinned policy drifted after publication: %+v, %v", target, err)
	}
	args := map[string]any{"task_id": stage.TaskID, "expected_version": target.Version, "revision": strings.Repeat("0", len(f.base))}
	if output := call(server, "coordinator_verify_artifact", args); !strings.Contains(output, `"error":`) {
		t.Fatalf("a foreign revision passed the team stage: %s", output)
	}
	draftID := writing.Stages[0].TaskID
	if status, err := f.db.StatusForProject(draftID, project); err != nil || status["state"] != core.Pending {
		t.Fatalf("writing stage released before independent acceptance: %+v, %v", status, err)
	}
	args["revision"] = f.base
	if output := call(server, "coordinator_verify_artifact", args); strings.Contains(output, `"error":`) || !strings.Contains(output, "ACCEPTED") {
		t.Fatalf("exact artifact was not accepted: %s", output)
	}
	if status, err := f.db.StatusForProject(draftID, project); err != nil || status["state"] != core.Ready {
		t.Fatalf("writing stage was not released by exact verification: %+v, %v", status, err)
	}
}
