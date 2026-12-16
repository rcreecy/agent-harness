package store

import (
	"slices"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestOpenEndedGitAdmissionAndWorkflowRemainOptIn(t *testing.T) {
	f, grant := makeDispatchBatchFixture(t)
	db := f.db
	base := strings.Repeat("a", 40)
	grant.WorkspacePrepareRoot, grant.WorkspacePrepareBase = t.TempDir(), base
	grant.SnapshotReviewerProfile = grant.WritableCodexProfile
	grant.AllowTeamArtifactAdmission, grant.AllowWorkspaceCapture = true, true
	grant = issueNativeWorkerFixture(t, db, grant)
	profile, err := db.CoordinatorPublishAgentDefinition(grant, "engineer-open", 0, AgentDefinitionInput{
		Role: core.RoleImplementation, Description: "Implement an independently verifiable Go change.", Instructions: "Follow the exact delegated scope.",
	})
	if err != nil {
		t.Fatal(err)
	}
	review, err := db.CoordinatorPublishAgentDefinition(grant, "reviewer-open", 0, AgentDefinitionInput{
		Role: core.RoleReviewer, Description: "Verify the exact candidate.", Instructions: "Check the behavior independently.",
	})
	if err != nil {
		t.Fatal(err)
	}
	scope := OpenEndedGitScope{Version: 1, BaseRevision: base, MaxFiles: 2, MaxBytes: 4096,
		Paths:  []OpenEndedGitPath{{Path: "feature.go", Mode: "100644"}, {Path: "feature_test.go", Mode: "100644"}},
		Checks: []OpenEndedGitCheck{{ID: "returns-sum", Requirement: "The exported Add function returns the integer sum."}}}
	open := TeamStageArtifact{OpenEnded: &scope}
	admit := func(g CoordinatorGrant, request string, artifact TeamStageArtifact) (core.Task, error) {
		return db.CoordinatorAdmitTaskWithArtifact(g, request, "Deliver bounded behavior", CommittedArtifactGate, core.RoleImplementation,
			nil, "", &profile.AgentDefinitionRef, &artifact)
	}
	if _, err := admit(grant, "open-task", open); err == nil {
		t.Fatal("default grant admitted an open-ended artifact")
	}
	known := TeamStageArtifact{Path: "known.go", ExpectedSHA256: strings.Repeat("c", 64)}
	original, err := admit(grant, "known-task", known)
	if err != nil {
		t.Fatal(err)
	}
	grant.AllowOpenEndedGit = true
	grant = issueNativeWorkerFixture(t, db, grant)
	for name, modify := range map[string]func(*OpenEndedGitScope){
		"wrong-base": func(s *OpenEndedGitScope) { s.BaseRevision = strings.Repeat("b", 40) },
		"bad-path": func(s *OpenEndedGitScope) {
			s.Paths = []OpenEndedGitPath{{Path: "../x", Mode: "100644"}}
			s.MaxFiles = 1
		},
		"duplicate": func(s *OpenEndedGitScope) {
			s.Paths = []OpenEndedGitPath{{Path: "x", Mode: "100644"}, {Path: "X", Mode: "100644"}}
		},
		"mode":           func(s *OpenEndedGitScope) { s.Paths = []OpenEndedGitPath{{Path: "x", Mode: "100755"}}; s.MaxFiles = 1 },
		"missing-checks": func(s *OpenEndedGitScope) { s.Checks = nil },
	} {
		invalid := scope
		modify(&invalid)
		if _, err := admit(grant, name, TeamStageArtifact{OpenEnded: &invalid}); err == nil {
			t.Fatalf("admitted invalid policy: %s", name)
		}
	}
	if _, err := admit(grant, "mixed-policy", TeamStageArtifact{Path: known.Path, ExpectedSHA256: known.ExpectedSHA256, OpenEnded: &scope}); err == nil {
		t.Fatal("an open-ended task accepted a predicted digest")
	}
	task, err := admit(grant, "open-task", open)
	if err != nil || task.State != core.Ready || !task.NativeRequired {
		t.Fatalf("open-ended admission: %+v, %v", task, err)
	}
	workflow, err := db.CoordinatorPublishReferenceTeam(grant, "build-open", 0, "software-development", 2, &open,
		map[string]AgentDefinitionRef{"implement": profile.AgentDefinitionRef, "validate": review.AgentDefinitionRef})
	if err != nil {
		t.Fatal(err)
	}
	team, err := db.CoordinatorInstantiateTeam(grant, "open-team", TeamInstanceInput{
		Name: "open-team", DefinitionName: workflow.Name, DefinitionVersion: workflow.Version, Objective: "Implement and review"},
	)
	if err != nil || len(team.Stages) != 2 {
		t.Fatalf("open-ended workflow: %+v, %v", team, err)
	}
	tx, err := db.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, id := range []string{task.ID, team.Stages[0].TaskID} {
		context, err := readDirectiveTaskContext(tx, id)
		if err != nil || context.Artifact == nil || Marshal(context.Artifact.OpenEnded) != Marshal(scope) || context.Artifact.ExpectedSHA256 != "" {
			t.Fatalf("exact scope was not persisted for %s: %+v, %v", id, context, err)
		}
		if err := requireLegacyRuntimeProfile(tx, id); err == nil {
			t.Fatal("open-ended task eligible for legacy workers")
		}
	}
	policy, err := readCommittedArtifactPolicy(tx, original.ID)
	if err != nil || policy != known {
		t.Fatalf("known-answer task changed: %+v, %v", policy, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	granted, err := db.CoordinatorFreshWork(grant, true, false)
	if err != nil || len(granted.Tasks) != 3 {
		t.Fatalf("explicit open-ended launch scope or known-answer compatibility was lost: %+v, %v", granted, err)
	}
	for _, id := range []string{original.ID, task.ID, team.Stages[0].TaskID} {
		if !slices.ContainsFunc(granted.Tasks, func(item FreshWorkItem) bool { return item.TaskID == id }) {
			t.Fatalf("eligible pinned task %s was omitted: %+v", id, granted)
		}
	}
	grant.AllowOpenEndedGit = false
	grant = issueNativeWorkerFixture(t, db, grant)
	if replay, err := admit(grant, "open-task", open); err != nil || replay.ID != task.ID {
		t.Fatalf("exact admission replay: %+v, %v", replay, err)
	}
	if _, err := db.CoordinatorInstantiateTeam(grant, "another-team", TeamInstanceInput{
		Name: "another-team", DefinitionName: workflow.Name, DefinitionVersion: workflow.Version, Objective: "Requires new authority",
	}); err == nil {
		t.Fatal("replacement could instantiate new open-ended work with the opt-in revoked")
	}
}
