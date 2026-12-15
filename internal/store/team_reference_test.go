package store

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestReferenceTeamsReleaseWritingAndRequireIndependentEditorialAcceptance(t *testing.T) {
	s, planning, _ := sessionAuthorityFixture(t)
	project := planning.ProjectID
	artifact := &TeamStageArtifact{Path: "feature.txt", ExpectedSHA256: strings.Repeat("a", 64)}
	if _, err := s.CoordinatorPublishReferenceTeam(planning, "engineering", 0, "software-development", 3, artifact, nil); err == nil {
		t.Fatal("unknown reference version was published")
	}
	if _, err := s.CoordinatorPublishReferenceTeam(planning, "engineering", 0, "software-development", 2, artifact, nil); err == nil {
		t.Fatal("fresh development reference was published without profile pins")
	}
	if _, err := s.CoordinatorPublishReferenceTeam(planning, "engineering", 0, "software-development", 1, nil, nil); err == nil {
		t.Fatal("development was published without its exact artifact policy")
	}
	dev, err := s.CoordinatorPublishReferenceTeam(planning, "engineering", 0, "software-development", 1, artifact, nil)
	if err != nil || dev.Version != 1 {
		t.Fatalf("development definition: %+v, %v", dev, err)
	}
	if replay, err := s.CoordinatorPublishReferenceTeam(planning, "engineering", 0, "software-development", 1, artifact, nil); err != nil || replay.Version != dev.Version {
		t.Fatalf("reference replay changed: %+v, %v", replay, err)
	}
	input := TeamInstanceInput{Name: "feature", DefinitionName: dev.Name, DefinitionVersion: dev.Version, Objective: "Deliver the feature"}
	if _, err := s.CoordinatorInstantiateTeam(planning, "feature", input); err == nil || !strings.Contains(err.Error(), "does not delegate team artifact admission") {
		t.Fatalf("reference bypassed delegated artifact authority: %v", err)
	}
	grant, err := s.IssueCoordinatorTeamArtifactGrant(project, planning.MissionID, planning.SessionID, planning.Version, 2, "", "", artifactExecutableFixture(t), false)
	if err != nil {
		t.Fatal(err)
	}
	engineering, err := s.CoordinatorInstantiateTeam(grant, "feature", input)
	if err != nil || len(engineering.Stages) != 2 || engineering.Stages[0].StageID != "implement" || engineering.Stages[1].State != core.Pending {
		t.Fatalf("engineering instance: %+v, %v", engineering, err)
	}
	writer, err := s.CoordinatorPublishAgentDefinition(grant, "implementer", 0, AgentDefinitionInput{
		Role: core.RoleImplementation, Description: "Implement the exact change", Instructions: "Write only within the assigned worktree.",
	})
	if err != nil {
		t.Fatal(err)
	}
	reviewer, err := s.CoordinatorPublishAgentDefinition(grant, "validator", 0, AgentDefinitionInput{
		Role: core.RoleReviewer, Description: "Verify the exact change", Instructions: "Review the pinned read-only snapshot.",
	})
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := s.CoordinatorPublishReferenceTeam(grant, dev.Name, dev.Version, "software-development", 2, artifact,
		map[string]AgentDefinitionRef{"implement": writer.AgentDefinitionRef, "validate": reviewer.AgentDefinitionRef})
	if err != nil || fresh.Version != 2 || fresh.Stages[0].FreshWorkspace != "GIT_WORKTREE" ||
		fresh.Stages[1].FreshWorkspace != "READ_ONLY_SNAPSHOT" {
		t.Fatalf("version 2 did not publish the exact fresh routes: %+v, %v", fresh, err)
	}
	original, err := s.CoordinatorTeamDefinition(grant, dev.Name, dev.Version)
	if err != nil || original.Stages[0].FreshWorkspace != "" || original.Stages[1].FreshWorkspace != "" {
		t.Fatalf("fresh reference publication altered the original version: %+v, %v", original, err)
	}
	if _, err := s.CoordinatorPublishReferenceTeam(planning, "writing", 0, "technical-writing", 1, nil, nil); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("displaced grant published a reference: %v", err)
	}
	writing, err := s.CoordinatorPublishReferenceTeam(grant, "writing", 0, "technical-writing", 1, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	withFiles, err := s.CoordinatorPublishReferenceTeam(grant, "writing", writing.Version, "technical-writing", 2, nil, nil)
	if err != nil || withFiles.Version != writing.Version+1 ||
		!strings.Contains(withFiles.Stages[0].Objective, "prerequisite_deliverable_id") {
		t.Fatalf("version 2 did not add downstream file guidance: %+v, %v", withFiles, err)
	}
	prior, err := s.CoordinatorTeamDefinition(grant, writing.Name, writing.Version)
	if err != nil || len(prior.Stages) != 3 || prior.Stages[0].Objective != writing.Stages[0].Objective {
		t.Fatalf("publishing version 2 changed pinned writing guidance: %+v, %v", prior, err)
	}
	consumer, err := s.CoordinatorInstantiateTeam(grant, "document", TeamInstanceInput{Name: "document", DefinitionName: writing.Name,
		DefinitionVersion: writing.Version, Objective: "Document the accepted feature", Prerequisites: []string{engineering.Stages[0].TaskID}})
	if err != nil || len(consumer.Stages) != 3 {
		t.Fatalf("writing instance: %+v, %v", consumer, err)
	}
	for _, stage := range consumer.Stages {
		if stage.State != core.Pending {
			t.Fatalf("writing ignored its development prerequisite: %+v", stage)
		}
	}
	for session, role := range map[string]string{"implementer": core.RoleImplementation, "editor": core.RoleReviewer, "auditor": core.RoleReviewer} {
		if err := s.EnrollSessionForProjectRole(session, project, role); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(stage TeamStageTask, session string) (core.Assignment, DirectiveTaskContext, string) {
		t.Helper()
		status, err := s.StatusForProject(stage.TaskID, project)
		if err != nil || status["state"] != core.Ready {
			t.Fatalf("stage %s is not ready: %+v, %v", stage.StageID, status, err)
		}
		a, outbox, _, err := s.ClaimAndQueueTaskDirective(stage.TaskID, session, project, status["version"].(int), "reference-"+stage.TaskID)
		if err != nil {
			t.Fatal(err)
		}
		queue := "fixture-" + outbox
		if err := s.SetOutboxSubmittedUnknown(outbox, queue); err != nil {
			t.Fatal(err)
		}
		worker, err := s.DirectiveStatusForWorker(project, a, outbox)
		if err != nil || worker["queued_message_id"] != queue {
			t.Fatalf("bounded directive context was unavailable: %+v, %v", worker, err)
		}
		foreign := a
		foreign.Generation++
		if _, err := s.DirectiveStatusForWorker(project, foreign, outbox); err == nil {
			t.Fatal("stale assignment generation received the task context")
		}
		if _, err := s.DirectiveStatusForWorker("foreign-project", a, outbox); err == nil {
			t.Fatal("foreign project received the task context")
		}
		if worker["task_context"].(DirectiveTaskContext).RequiredGate != IndependentReviewGate {
			if _, err := s.AcknowledgeDirectiveDelivery(project, a.TaskID, a.ID, a.Generation, a.SessionID, outbox, queue, "sha256:fixture", "ack-"+outbox); err != nil {
				t.Fatal(err)
			}
		}
		return a, worker["task_context"].(DirectiveTaskContext), outbox
	}
	development, directive, _ := claim(engineering.Stages[0], "implementer")
	if directive.RequiredGate != CommittedArtifactGate || directive.Artifact == nil || directive.Artifact.Path != artifact.Path ||
		directive.Artifact.ExpectedSHA256 != artifact.ExpectedSHA256 {
		t.Fatalf("implementation did not receive its exact artifact policy: %+v", directive)
	}
	if _, err := s.CheckpointForSession(project, development, "fixture implementation handoff"); err != nil {
		t.Fatal(err)
	}
	target, err := s.CoordinatorCommittedArtifactTarget(grant, development.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	revision := strings.Repeat("b", 40)
	observation := CommittedArtifactObservation{Revision: revision, Path: artifact.Path, SHA256: artifact.ExpectedSHA256, Size: 12}
	if _, err := s.CoordinatorAcceptCommittedArtifact(grant, target, observation, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	// The verification stage can run while the writing lane starts the draft.
	verification, _, verificationOutbox := claim(engineering.Stages[1], "auditor")
	draft, directive, draftOutbox := claim(consumer.Stages[0], "implementer")
	if directive.RequiredGate != IndependentReviewGate || len(directive.Prerequisites) != 1 || directive.Prerequisites[0].Artifact == nil ||
		directive.Prerequisites[0].Artifact.Path != artifact.Path || directive.Prerequisites[0].Acceptance.Revision != revision {
		t.Fatalf("writing did not receive the accepted implementation: %+v", directive)
	}
	proofRoot := func() (string, error) { return "", errors.New("SQLite artifact must not use the file store") }
	approve := func(assignment core.Assignment, outbox, reviewer string, share bool) {
		t.Helper()
		content := []byte("independent fixture evidence for " + assignment.TaskID)
		digest := fmt.Sprintf("%x", sha256.Sum256(content))
		h := NativeHandoff{ProjectID: project, Assignment: assignment, OutboxID: outbox, QueueID: "fixture-" + outbox,
			Receipt: "sha256:fixture", Payload: "fixture reviewed-stage handoff", Kind: IndependentReviewGate, Outcome: "PASS", ReviewText: string(content)}
		bad := h
		bad.Digest = "sha256:" + strings.Repeat("b", 64)
		if _, err := s.CompleteNativeHandoff(bad); err == nil {
			t.Fatal("accepted mismatched review artifact bytes")
		}
		result, err := s.CompleteNativeHandoff(h)
		evidence := result["evidence_id"]
		if err != nil || result["assurance"] != "CLAIM" || evidence == "" || evidence != result["review_artifact_id"] {
			t.Fatalf("worker text claim: %+v, %v", result, err)
		}
		if replay, err := s.CompleteNativeHandoff(h); err != nil || replay["evidence_id"] != evidence {
			t.Fatalf("worker text claim replay: %+v, %v", replay, err)
		}
		if err := s.AcceptForSession(project, assignment, evidence); err == nil {
			t.Fatal("worker claim bypassed independent approval")
		}
		if _, err := s.CoordinatorNativeReviewArtifact(planning, assignment.TaskID, evidence); !errors.Is(err, core.ErrStaleVersion) {
			t.Fatalf("displaced grant read review text: %v", err)
		}
		preview, err := s.CoordinatorNativeReviewArtifact(grant, assignment.TaskID, evidence)
		if err != nil || preview.Text != string(content) || preview.SHA256 != digest {
			t.Fatalf("coordinator review preview: %+v, %v", preview, err)
		}
		proof := ReviewAttestation{Revision: revision, ArtifactID: evidence, ReviewerSessionID: assignment.SessionID,
			Explanation: "fixture independent validation", ShareWithDependents: share, UseSubmittedArtifact: true}
		if err := s.AcceptReviewed(project, assignment.TaskID, preview.Version, evidence, digest, proof, func() error { return nil }); err == nil {
			t.Fatal("self-review can accept a reference stage")
		}
		proof.ReviewerSessionID = reviewer
		if err := s.AcceptReviewed(project, assignment.TaskID, preview.Version, evidence, digest, proof, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	approve(draft, draftOutbox, "editor", true)
	edit, directive, editOutbox := claim(consumer.Stages[1], "editor")
	if len(directive.Prerequisites) != 1 || directive.Prerequisites[0].Review == nil ||
		!directive.Prerequisites[0].Review.Submitted || directive.Prerequisites[0].Acceptance.Assurance != OperatorAttestedAssurance {
		t.Fatalf("editor did not receive the independently reviewed draft: %+v", directive)
	}
	draftReference := directive.Prerequisites[0].Review
	if !draftReference.Shared {
		t.Fatal("reviewed draft was not marked shared")
	}
	if text, err := s.ReadSharedReviewArtifact(project, edit, editOutbox, draftReference.ID, proofRoot); err != nil ||
		text.TaskID != draft.TaskID || text.SHA256 != draftReference.SHA256 || text.Text != "independent fixture evidence for "+draft.TaskID {
		t.Fatalf("editor did not receive the exact draft bytes: %+v, %v", text, err)
	}
	wrong := edit
	wrong.Generation++
	if _, err := s.ReadSharedReviewArtifact(project, wrong, editOutbox, draftReference.ID, proofRoot); err == nil {
		t.Fatal("stale dependent read a shared review artifact")
	}
	approve(edit, editOutbox, "auditor", true)
	revisionAssignment, directive, revisionOutbox := claim(consumer.Stages[2], "implementer")
	received := make(map[string]string)
	for _, prerequisite := range directive.Prerequisites {
		if prerequisite.Review != nil {
			received[prerequisite.TaskID] = prerequisite.Review.ID
		}
	}
	if len(directive.Prerequisites) != 2 || received[draft.TaskID] != draftReference.ID || received[edit.TaskID] == "" {
		t.Fatalf("revision did not receive its draft and editorial report references: %+v", directive)
	}
	for _, prerequisite := range directive.Prerequisites {
		if prerequisite.TaskID == edit.TaskID {
			if text, err := s.ReadSharedReviewArtifact(project, revisionAssignment, revisionOutbox, prerequisite.Review.ID, proofRoot); err != nil ||
				text.Text != "independent fixture evidence for "+edit.TaskID {
				t.Fatalf("revision did not receive the exact editorial report: %+v, %v", text, err)
			}
		}
	}
	if text, err := s.ReadSharedReviewArtifact(project, revisionAssignment, revisionOutbox, draftReference.ID, proofRoot); err != nil ||
		text.Text != "independent fixture evidence for "+draft.TaskID {
		t.Fatalf("revision did not receive the exact draft: %+v, %v", text, err)
	}
	backup, restored := filepath.Join(t.TempDir(), "backup.db"), filepath.Join(t.TempDir(), "restored.db")
	if err := s.Backup(backup); err != nil {
		t.Fatal(err)
	}
	if err := Restore(backup, restored); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenReadOnly(restored)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	preview, err := reopened.CoordinatorNativeReviewArtifact(grant, draft.TaskID, draftReference.ID)
	if err != nil || preview.Text != "independent fixture evidence for "+draft.TaskID {
		t.Fatalf("review text did not survive backup and restore: %+v, %v", preview, err)
	}
	if _, err := s.db.Exec(`UPDATE native_review_artifacts SET body='changed fixture bytes' WHERE evidence_id=?`, draftReference.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadSharedReviewArtifact(project, revisionAssignment, revisionOutbox, draftReference.ID, proofRoot); err == nil || !strings.Contains(err.Error(), "accepted digest") {
		t.Fatalf("changed draft was disclosed: %v", err)
	}
	if err := s.Backup(filepath.Join(t.TempDir(), "corrupt.db")); err == nil || !strings.Contains(err.Error(), "failed digest verification") {
		t.Fatalf("backup treated changed review text as verified: %v", err)
	}
	approve(revisionAssignment, revisionOutbox, "editor", false)
	approve(verification, verificationOutbox, "editor", false)
	_, unsharedConsumer, err := s.AdmitTaskForMission(project, grant.MissionID, "Read an unshared report", "TEST", core.RoleImplementation, []string{verification.TaskID})
	if err != nil {
		t.Fatal(err)
	}
	probeAssignment, probeContext, probeOutbox := claim(TeamStageTask{TaskID: unsharedConsumer.ID}, "implementer")
	if len(probeContext.Prerequisites) != 1 || probeContext.Prerequisites[0].Review == nil || probeContext.Prerequisites[0].Review.Shared {
		t.Fatalf("unshared acceptance yielded unexpected disclosure state: %+v", probeContext)
	}
	if _, err := s.ReadSharedReviewArtifact(project, probeAssignment, probeOutbox, probeContext.Prerequisites[0].Review.ID, proofRoot); err == nil {
		t.Fatal("an operator-attested but unshared review was disclosed")
	}
	for _, team := range []TeamInstance{engineering, consumer} {
		if done, err := s.CoordinatorSetTeamState(grant, team.ID, team.Lifecycle.Version, teamRetired); err != nil || done.Lifecycle.State != teamRetired {
			t.Fatalf("reference team did not reach accepted retirement: %+v, %v", done, err)
		}
	}
}

func TestReferenceSpecialistExamplesKeepExactPins(t *testing.T) {
	s, grant, _ := sessionAuthorityFixture(t)
	type publication struct {
		Name            string `json:"name"`
		ExpectedVersion int    `json:"expected_version"`
		AgentDefinitionInput
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "examples", "specialist-profiles.json"))
	if err != nil {
		t.Fatal(err)
	}
	var examples []publication
	if err := json.Unmarshal(raw, &examples); err != nil || len(examples) != 4 {
		t.Fatalf("invalid specialist examples: %v", err)
	}
	profiles := make(map[string]AgentDefinition)
	for _, example := range examples {
		profile, err := s.CoordinatorPublishAgentDefinition(grant, example.Name, example.ExpectedVersion, example.AgentDefinitionInput)
		if err != nil {
			t.Fatal(err)
		}
		replay, err := s.CoordinatorPublishAgentDefinition(grant, example.Name, example.ExpectedVersion, example.AgentDefinitionInput)
		if err != nil || replay != profile {
			t.Fatalf("profile replay: %+v, %v", replay, err)
		}
		profiles[profile.Name] = profile
	}
	engineer, reviewer := profiles["implementation-engineer"], profiles["code-reviewer"]
	writer, editor := profiles["technical-writer"], profiles["technical-editor"]
	artifact := &TeamStageArtifact{Path: "calculator.go", ExpectedSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("package calculator\n\nfunc Add(a, b int) int { return a + b }\n")))}
	software := map[string]AgentDefinitionRef{"implement": engineer.AgentDefinitionRef, "validate": reviewer.AgentDefinitionRef}
	writing := map[string]AgentDefinitionRef{"draft": writer.AgentDefinitionRef, "edit": editor.AgentDefinitionRef, "revise": writer.AgentDefinitionRef, "validate": editor.AgentDefinitionRef}
	for _, item := range []struct {
		name     string
		version  int
		artifact *TeamStageArtifact
		pins     map[string]AgentDefinitionRef
	}{{"software-development", 2, artifact, software}, {"technical-writing", 3, nil, writing}} {
		def, err := s.CoordinatorPublishReferenceTeam(grant, item.name, 0, item.name, item.version, item.artifact, item.pins)
		if err != nil || len(def.Stages) != len(item.pins) {
			t.Fatalf("reference publication: %+v, %v", def, err)
		}
		replay, err := s.CoordinatorPublishReferenceTeam(grant, item.name, 0, item.name, item.version, item.artifact, item.pins)
		if err != nil || replay.Version != def.Version {
			t.Fatalf("reference replay: %+v, %v", replay, err)
		}
		for _, stage := range def.Stages {
			if stage.AgentDefinition == nil || *stage.AgentDefinition != item.pins[stage.ID] {
				t.Fatalf("stage changed profile pin: %+v", stage)
			}
		}
	}
	wrong := map[string]AgentDefinitionRef{"implement": reviewer.AgentDefinitionRef, "validate": reviewer.AgentDefinitionRef}
	if _, err := s.CoordinatorPublishReferenceTeam(grant, "bad-roles", 0, "software-development", 2, artifact, wrong); err == nil {
		t.Fatal("accepted a reviewer profile for implementation")
	}
	team, err := s.CoordinatorInstantiateTeam(grant, "specialist-writing", TeamInstanceInput{
		Name: "specialist-writing", DefinitionName: "technical-writing", DefinitionVersion: 1, Objective: "Document the fixture",
	})
	if err != nil {
		t.Fatal(err)
	}
	stage := TeamStage{ID: "work", Objective: "Check bounds", Role: core.RoleImplementation, Gate: "TEST"}
	if _, err := s.CoordinatorPublishTeamDefinition(grant, "duplicate-specialist", 0, []TeamStage{stage, stage}); err == nil {
		t.Fatal("published duplicate stage identifiers")
	}
	var tooMany []TeamStage
	for i := 0; i <= teamStageLimit; i++ {
		stage.ID = fmt.Sprintf("stage-%d", i)
		tooMany = append(tooMany, stage)
	}
	if _, err := s.CoordinatorPublishTeamDefinition(grant, "large-specialist", 0, tooMany); err == nil {
		t.Fatal("published more than twelve stages")
	}
	originalTask, err := s.CoordinatorAdmitTaskWithProfile(grant, "original-engineer", "Use the original profile", "TEST",
		core.RoleImplementation, nil, "", &engineer.AgentDefinitionRef)
	if err != nil {
		t.Fatal(err)
	}
	update := engineer.AgentDefinitionInput
	update.Instructions += " Report one reproducible negative check when applicable."
	v2, err := s.CoordinatorPublishAgentDefinition(grant, engineer.Name, engineer.Version, update)
	if err != nil || v2.Version != 2 {
		t.Fatalf("profile update: %+v, %v", v2, err)
	}
	newTask, err := s.CoordinatorAdmitTaskWithProfile(grant, "selected-engineer", "Use the explicitly selected revision", "TEST",
		core.RoleImplementation, nil, "", &v2.AgentDefinitionRef)
	if err != nil {
		t.Fatal(err)
	}
	replacement, err := s.IssueCoordinatorGrant(grant.ProjectID, grant.MissionID, grant.SessionID, grant.Version, 1)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenReadOnly(s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	for _, stage := range team.Stages {
		view, err := reopened.CoordinatorTaskNeighborhood(replacement, TaskNeighborhoodInput{TaskID: stage.TaskID, Relations: []string{"PINS"}})
		pin := writing[stage.StageID]
		if err != nil || len(view.Edges) != 1 || view.Edges[0].To != fmt.Sprintf("profile:%s@%d", pin.Name, pin.Version) ||
			view.Edges[0].Source != "team_stage_tasks" {
			t.Fatalf("replacement lost stage pin: %s, %v", Marshal(view), err)
		}
	}
	for _, item := range []struct {
		task core.Task
		pin  AgentDefinitionRef
	}{{originalTask, engineer.AgentDefinitionRef}, {newTask, v2.AgentDefinitionRef}} {
		view, err := reopened.CoordinatorTaskNeighborhood(replacement, TaskNeighborhoodInput{TaskID: item.task.ID, Relations: []string{"PINS"}})
		if err != nil || len(view.Edges) != 1 || view.Edges[0].Source != "task_profile_pins" ||
			view.Edges[0].To != fmt.Sprintf("profile:%s@%d", item.pin.Name, item.pin.Version) {
			t.Fatalf("replacement lost ordinary task %s's explicitly selected profile: %s, %v", item.task.ID, Marshal(view), err)
		}
	}
	frozen, err := reopened.CoordinatorTeamDefinition(replacement, "software-development", 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, stage := range frozen.Stages {
		if stage.AgentDefinition == nil || *stage.AgentDefinition != software[stage.ID] {
			t.Fatalf("reopened workflow lost its version: %+v", stage)
		}
	}
}
