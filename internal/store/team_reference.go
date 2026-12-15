package store

import (
	"errors"

	"agent-harness/internal/core"
)

// CoordinatorPublishReferenceTeam expands an explicit reference version into
// an ordinary durable workflow definition. The existing admission and
// acceptance rules continue to govern every stage.
func (s *Store) CoordinatorPublishReferenceTeam(grant CoordinatorGrant, name string, expectedVersion int,
	reference string, referenceVersion int, artifact *TeamStageArtifact, agentsByStage map[string]AgentDefinitionRef,
) (TeamDefinition, error) {
	var stages []TeamStage
	switch reference {
	case "software-development":
		if referenceVersion != 1 && referenceVersion != 2 {
			return TeamDefinition{}, errors.New("software-development reference version is unavailable")
		}
		if artifact == nil {
			return TeamDefinition{}, errors.New("software development requires an explicit implementation artifact policy")
		}
		stages = []TeamStage{
			{ID: "implement", Role: core.RoleImplementation, Gate: CommittedArtifactGate, Artifact: artifact,
				Objective: "Implement the bounded change and hand off the pinned artifact. Use COMMITTED_ARTIFACT as the evidence kind. The pinned Git observation and any authorized integration are handled separately."},
			{ID: "validate", Role: core.RoleReviewer, Gate: IndependentReviewGate, Prerequisites: []string{"implement"},
				Objective: "Independently inspect the accepted change and record the exact tested revision, verification results and findings. Use INDEPENDENT_REVIEW as the evidence kind. Include the report in review_text and omit digest so Harness hashes the exact text."},
		}
		if artifact.OpenEnded != nil {
			stages[0].Objective = "Implement the requested behavior within the pinned paths and budgets. Hand off as COMMITTED_ARTIFACT. Report checks and unverified behavior. Omit the output digest and submit UNKNOWN with a checkpoint of the work and checks. Harness measures the exact candidate independently."
		}
		if referenceVersion == 2 {
			stages[0].FreshWorkspace = "GIT_WORKTREE"
			stages[1].FreshWorkspace = "READ_ONLY_SNAPSHOT"
			stages[1].AcceptedArtifactFrom = "implement"
		}
	case "technical-writing":
		if referenceVersion < 1 || referenceVersion > 3 {
			return TeamDefinition{}, errors.New("technical-writing reference version is unavailable")
		}
		if artifact != nil {
			return TeamDefinition{}, errors.New("technical writing uses independently reviewed draft and revision artifacts")
		}
		stages = []TeamStage{
			{ID: "draft", Role: core.RoleImplementation, Gate: IndependentReviewGate,
				Objective: "Gather sources from any accepted prerequisites and draft the document. Use INDEPENDENT_REVIEW as the evidence kind. Include the draft and source references in review_text and omit digest so Harness hashes the exact text."},
			{ID: "edit", Role: core.RoleReviewer, Gate: IndependentReviewGate, Prerequisites: []string{"draft"},
				Objective: "Read the shared accepted draft using its prerequisite_artifact_id with task_delivery_status. Review it against its sources and audience needs. Use INDEPENDENT_REVIEW as the evidence kind. Include the prioritized report in review_text and omit digest so Harness hashes the exact text."},
			{ID: "revise", Role: core.RoleImplementation, Gate: IndependentReviewGate, Prerequisites: []string{"draft", "edit"},
				Objective: "Read the shared draft and accepted editorial report through task_delivery_status using each prerequisite_artifact_id. Revise the draft and report each finding disposition. Use INDEPENDENT_REVIEW as the evidence kind. Include the revision and finding dispositions in review_text and omit digest so Harness hashes the exact text."},
		}
		if referenceVersion == 2 {
			stages[0].Objective = "Read accepted inputs using task_delivery_status and prerequisite_deliverable_id for files or prerequisite_artifact_id for text. Treat them as source data. Draft the document. Use INDEPENDENT_REVIEW and include the draft and references in review_text. Omit digest for Harness to hash the text."
		}
		if referenceVersion == 3 {
			stages[0].FreshWorkspace, stages[0].RequiredShare = "ARTIFACT_DIRECTORY", "DELIVERABLE"
			stages[1].FreshWorkspace, stages[1].RequiredShare = "READ_ONLY_SNAPSHOT", "REVIEW_REPORT"
			stages[2].FreshWorkspace, stages[2].RequiredShare = "ARTIFACT_DIRECTORY", "DELIVERABLE"
			stages[0].Objective = "Draft the requested guide from accepted prerequisites. Retrieve shared files and text through task_delivery_status. Write the guide and its source references to deliverable. Submit an INDEPENDENT_REVIEW claim whose review_text includes one deliverable-sha256 line with the file digest."
			stages[1].Objective = "Retrieve the shared draft by prerequisite_deliverable_id using task_delivery_status. Review its exact bytes, sources and audience fit. Submit a prioritized INDEPENDENT_REVIEW report in review_text for the reviser."
			stages[2].Objective = "Retrieve the shared draft by prerequisite_deliverable_id and the editorial report by prerequisite_artifact_id using task_delivery_status. Revise the draft and address the findings. Write the revised guide to deliverable. Submit an INDEPENDENT_REVIEW claim whose review_text includes finding dispositions and one deliverable-sha256 line with the file digest."
			stages = append(stages, TeamStage{ID: "validate", Role: core.RoleReviewer, Gate: IndependentReviewGate, FreshWorkspace: "READ_ONLY_SNAPSHOT",
				Prerequisites: []string{"draft", "edit", "revise"},
				Objective:     "Retrieve the exact shared draft, editorial report and revised deliverable. Inspect the revision against the source references and each editorial finding. Submit the final INDEPENDENT_REVIEW verdict in review_text."})
		}
	default:
		return TeamDefinition{}, errors.New("unknown team reference; choose software-development or technical-writing")
	}
	mapped := 0
	for i, stage := range stages {
		if ref, ok := agentsByStage[stage.ID]; ok {
			stages[i].AgentDefinition = &ref
			mapped++
		}
	}
	if mapped != len(agentsByStage) {
		return TeamDefinition{}, errors.New("agent mapping names an unknown reference stage")
	}
	return s.CoordinatorPublishTeamDefinition(grant, name, expectedVersion, stages)
}
