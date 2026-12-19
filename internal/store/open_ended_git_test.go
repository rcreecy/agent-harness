package store

import (
	"slices"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestDeclaredTargetReviewRequiresIntegratedPeerAndCloseout(t *testing.T) {
	db, grant, _ := sessionAuthorityFixture(t)
	base, peerRev, targetRev, guideRev, combinedRev := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40), strings.Repeat("e", 40)
	root := t.TempDir()
	_, peerTask, err := db.AdmitTaskForMission(grant.ProjectID, grant.MissionID, "peer config", "TEST", core.RoleImplementation, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, guideTask, err := db.AdmitTaskForMission(grant.ProjectID, grant.MissionID, "guide target contract", "TEST", core.RoleImplementation, []string{peerTask.ID})
	if err != nil {
		t.Fatal(err)
	}
	guideScope := OpenEndedGitScope{Version: 1, BaseRevision: base, Paths: []OpenEndedGitPath{{Path: "GUIDE.md", Mode: "100644"}}, MaxFiles: 1, MaxBytes: 1024,
		Checks:            []OpenEndedGitCheck{{ID: "guide", Requirement: "Guide describes the target contract.", Basis: "DECLARED_TARGET_CONTRACT"}},
		IntegrationChecks: []OpenEndedGitCheck{{ID: "example", Requirement: "Example runs with peer configuration.", Basis: "INTEGRATED_EXECUTABLE", PeerTasks: []string{peerTask.ID}}}}
	if err := guideScope.Validate(); err != nil {
		t.Fatal(err)
	}
	invalid := guideScope
	invalid.IntegrationChecks = nil
	if invalid.Validate() == nil {
		t.Fatal("declared target check without downstream verification was admitted")
	}
	invalid = guideScope
	invalid.IntegrationChecks = []OpenEndedGitCheck{{ID: "guide", Requirement: "Wrong duplicate", Basis: "INTEGRATED_EXECUTABLE"}}
	if invalid.Validate() == nil {
		t.Fatal("capture and integration checks reused one name")
	}
	seed := func(task core.Task, revision, path string, policy committedArtifactPolicy) (Workspace, WorkspaceArtifactCapture, string) {
		t.Helper()
		w, err := db.ReserveWorktree(grant.ProjectID, grant.MissionID, "", root, root, base, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		assignment, evidence := "assignment-"+task.ID, "evidence-"+task.ID
		digest := strings.Repeat("f", 64)
		var measurement any
		if policy.OpenEnded != nil {
			measured := OpenEndedGitMeasurement{Version: 1, BaseRevision: base, Revision: revision, ScopeSHA256: openEndedDigest(*policy.OpenEnded),
				Files: []OpenEndedGitMeasuredFile{{Path: "GUIDE.md", Mode: "100644", Size: 10, SHA256: digest}}}
			measurement, digest = Marshal(measured), openEndedDigest(measured)
		}
		exec := func(query string, args ...any) {
			t.Helper()
			if _, err := db.db.Exec(query, args...); err != nil {
				t.Fatal(err)
			}
		}
		exec(`UPDATE tasks SET required_gate=?,state='ACCEPTED',generation=1,version=4 WHERE id=?`, CommittedArtifactGate, task.ID)
		tx, err := db.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if err := insertCommittedArtifactPolicy(tx, task.ID, policy); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO assignments(id,task_id,session_id,generation,state,created_at) VALUES(?,?,?,1,'RELEASED','')`, assignment, task.ID, grant.SessionID)
		exec(`INSERT INTO evidence(id,task_id,assignment_id,generation,kind,assurance,outcome,digest,created_at,source) VALUES(?,?,?,1,?,'OBSERVED','PASS',?,'','LOCAL')`, evidence, task.ID, assignment, CommittedArtifactGate, "sha256:"+digest)
		exec(`INSERT INTO committed_artifact_verifications(task_id,evidence_id,revision,blob_sha256,blob_size,verified_at) VALUES(?,?,?,?,10,'')`, task.ID, evidence, revision, digest)
		exec(`INSERT INTO events(id,kind,task_id,assignment_id,generation,payload,created_at) VALUES(?,'TASK_ACCEPTED',?,?,1,?,'')`, "event-"+task.ID, task.ID, assignment, Marshal(map[string]string{"state": "ACCEPTED", "evidence_id": evidence}))
		exec(`INSERT INTO workspace_candidates(workspace_id,revision,git_ref,state,created_at) VALUES(?,?,?,'PRESERVED','')`, w.ID, revision, "refs/agent-harness/candidates/"+w.ID)
		exec(`INSERT INTO workspace_artifact_captures(workspace_id,task_id,assignment_id,generation,task_version,path,sha256,open_ended_measurement) VALUES(?,?,?,1,3,?,?,?)`, w.ID, task.ID, assignment, path, digest, measurement)
		capture, found, err := db.WorkspaceArtifactCapture(w)
		if err != nil || !found {
			t.Fatalf("capture fixture: %+v %v", capture, err)
		}
		return w, capture, evidence
	}
	peerWorkspace, peerCapture, peerEvidence := seed(peerTask, peerRev, "validation.json", committedArtifactPolicy{Path: "validation.json", ExpectedSHA256: strings.Repeat("f", 64)})
	guideWorkspace, guideCapture, guideEvidence := seed(guideTask, guideRev, "", committedArtifactPolicy{OpenEnded: &guideScope})
	seedIntegration := func(id, base, rev string, w Workspace, capture WorkspaceArtifactCapture, state string) IntegrationCandidate {
		t.Helper()
		c := IntegrationCandidate{ID: id, ProjectID: grant.ProjectID, MissionID: grant.MissionID, RequestID: id, TargetRef: "refs/heads/agent-harness/fixture", TargetRevision: base, LeftWorkspace: w.ID, LeftRevision: capture.Revision, Revision: rev, State: state, Evidence: "verifier-" + id}
		if _, err := db.db.Exec(`INSERT INTO integration_candidates(`+integrationColumns+`,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,'','')`, c.ID, c.ProjectID, c.MissionID, c.RequestID, c.TargetRef, c.TargetRevision, w.ID, w.ID, c.LeftRevision, "", c.Revision, c.State, c.Evidence); err != nil {
			t.Fatal(err)
		}
		return c
	}
	prior := seedIntegration("prior-peer", base, targetRev, peerWorkspace, peerCapture, "PROMOTED")
	candidate := seedIntegration("combined-guide", targetRev, combinedRev, guideWorkspace, guideCapture, "VERIFIED")
	accept := func(c IntegrationCandidate, evidence string) {
		t.Helper()
		if _, err := db.db.Exec(`INSERT INTO integration_acceptances(candidate_id,left_evidence,right_evidence,verification_evidence,created_at) VALUES(?,?,?,?,'')`, c.ID, evidence, evidence, c.Evidence); err != nil {
			t.Fatal(err)
		}
	}
	check := func(wantPeer bool, wantBlock int) {
		t.Helper()
		tx, err := db.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		peers, err := readIntegratedPeerCaptures(tx, candidate, guideCapture)
		if (err == nil) != wantPeer {
			t.Fatalf("peer provenance: %+v %v", peers, err)
		}
		if wantPeer {
			if len(peers) != 1 || peers[0] != peerCapture {
				t.Fatalf("wrong peer: %+v", peers)
			}
			observed, err := expectedIntegratedPeerObservation(tx, candidate, peers[0])
			if err != nil || observed.Revision != candidate.Revision || observed.SHA256 != peerCapture.SHA256 || observed.Size != 10 {
				t.Fatalf("peer byte binding: %+v %v", observed, err)
			}
		}
		blockers, err := missionCompletionBlockers(tx, grant.ProjectID, grant.MissionID)
		if err != nil || blockers["unverified_integrated_checks"] != wantBlock {
			t.Fatalf("deferred check completion: %+v %v", blockers, err)
		}
		binding, err := readReviewPeerBinding(tx, guideTask.ID, peerTask.ID, true)
		var acceptedPeerRevision string
		if err := tx.QueryRow(`SELECT revision FROM committed_artifact_verifications WHERE task_id=?`, peerTask.ID).Scan(&acceptedPeerRevision); err != nil {
			t.Fatal(err)
		}
		if err != nil || binding.EvidenceID != peerEvidence || binding.Revision != acceptedPeerRevision {
			t.Fatalf("direct peer binding: %+v %v", binding, err)
		}
	}
	check(false, 1)
	if _, err := db.db.Exec("UPDATE committed_artifact_verifications SET revision=? WHERE task_id=?", prior.Revision, peerTask.ID); err != nil {
		t.Fatal(err)
	}
	accept(prior, peerEvidence)
	check(true, 1)
	if _, err := db.db.Exec("UPDATE integration_candidates SET state='PROMOTED' WHERE id=?", candidate.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.Exec("UPDATE committed_artifact_verifications SET revision=? WHERE task_id=?", candidate.Revision, guideTask.ID); err != nil {
		t.Fatal(err)
	}
	accept(candidate, guideEvidence)
	// An acceptance row without its protected attestation is insufficient.
	check(true, 1)
	if _, err := db.db.Exec(`INSERT INTO integration_check_evidence(candidate_id,id,candidate_revision,recipe_sha256,executable_sha256,exit_code,duration_ms,recorded_at)
		VALUES(?,?,?,?,?,0,1,'')`, candidate.ID, candidate.Evidence, candidate.Revision, strings.Repeat("a", 64), strings.Repeat("b", 64)); err != nil {
		t.Fatal(err)
	}
	attest := func(peerDigest string) {
		t.Helper()
		tx, err := db.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		peer, err := expectedIntegratedPeerObservation(tx, candidate, peerCapture)
		if err != nil {
			t.Fatal(err)
		}
		peer.SHA256 = peerDigest
		if err := insertMissionEvent(tx, grant.MissionID, "OPEN_ENDED_INTEGRATION_ATTESTED", map[string]any{
			"project_id": grant.ProjectID, "candidate_id": candidate.ID, "target_revision": candidate.TargetRevision, "candidate_revision": candidate.Revision,
			"source_revision": guideCapture.Revision, "source_capture_sha256": guideCapture.SHA256, "verification_evidence_id": candidate.Evidence,
			"passed_checks": []string{"example", "guide"}, "authority_source": "operator_cli",
			"peer_observations": map[string]CommittedArtifactObservation{peerCapture.WorkspaceID: peer},
		}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	attest(strings.Repeat("e", 64))
	check(true, 1)
	attest(peerCapture.SHA256)
	check(true, 0)
	if _, err := db.db.Exec("UPDATE integration_acceptances SET left_evidence=? WHERE candidate_id=?", peerEvidence, candidate.ID); err != nil {
		t.Fatal(err)
	}
	check(true, 1)
	if _, err := db.db.Exec("UPDATE integration_acceptances SET left_evidence=? WHERE candidate_id=?", guideEvidence, candidate.ID); err != nil {
		t.Fatal(err)
	}
	check(true, 0)
	if _, err := db.db.Exec("UPDATE integration_acceptances SET left_evidence=? WHERE candidate_id=?", guideEvidence, prior.ID); err != nil {
		t.Fatal(err)
	}
	check(false, 1)
	if _, err := db.db.Exec("UPDATE integration_acceptances SET left_evidence=? WHERE candidate_id=?", peerEvidence, prior.ID); err != nil {
		t.Fatal(err)
	}
	check(true, 0)
	if _, err := db.db.Exec("DELETE FROM integration_acceptances WHERE candidate_id=?", prior.ID); err != nil {
		t.Fatal(err)
	}
	check(false, 1)
	// Exercise the other supported dependency route: a peer included as the
	// second input of this exact integration instead of an earlier target.
	candidate.RightWorkspace, candidate.RightRevision = peerWorkspace.ID, peerCapture.Revision
	if _, err := db.db.Exec("UPDATE integration_candidates SET right_workspace=?,right_revision=? WHERE id=?", candidate.RightWorkspace, candidate.RightRevision, candidate.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.Exec("UPDATE committed_artifact_verifications SET revision=? WHERE task_id=?", candidate.Revision, peerTask.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.Exec("UPDATE integration_acceptances SET right_evidence=? WHERE candidate_id=?", peerEvidence, candidate.ID); err != nil {
		t.Fatal(err)
	}
	check(true, 0)
	if _, err := db.db.Exec("UPDATE integration_acceptances SET right_evidence=? WHERE candidate_id=?", guideEvidence, candidate.ID); err != nil {
		t.Fatal(err)
	}
	check(true, 1)

	// A legacy check scope may still have an explicit required integration
	// from protected review rebinding. Absence of integration_checks cannot
	// exempt that repair from the same closeout evidence requirement.
	_, legacyTask, err := db.AdmitTaskForMission(grant.ProjectID, grant.MissionID, "legacy guide repair", "TEST", core.RoleImplementation, nil)
	if err != nil {
		t.Fatal(err)
	}
	legacyScope := guideScope
	legacyScope.Checks = []OpenEndedGitCheck{{ID: "guide", Requirement: "Guide describes the target contract."}}
	legacyScope.IntegrationChecks = nil
	_, _, legacyEvidence := seed(legacyTask, strings.Repeat("9", 40), "", committedArtifactPolicy{OpenEnded: &legacyScope})
	_, review, err := db.AdmitTaskForMission(grant.ProjectID, grant.MissionID, "rejected peer review", "TEST", core.RoleReviewer, nil)
	if err != nil {
		t.Fatal(err)
	}
	finding, err := db.RecordFinding(grant.ProjectID, peerTask.ID, peerRev, "fixture review failure", "P1", "high")
	if err != nil {
		t.Fatal(err)
	}
	legacyExec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	legacyExec(`UPDATE tasks SET required_gate=?,generation=1 WHERE id=?`, IndependentReviewGate, review.ID)
	legacyExec(`INSERT INTO assignments(id,task_id,session_id,generation,state,created_at) VALUES('legacy-review',?,?,1,'RELEASED','')`, review.ID, grant.SessionID)
	legacyExec(`INSERT INTO evidence(id,task_id,assignment_id,generation,kind,assurance,outcome,digest,created_at,source) VALUES('legacy-review-evidence',?,'legacy-review',1,?,'CLAIM','FAIL',?,'','WORKER')`, review.ID, IndependentReviewGate, "sha256:"+strings.Repeat("c", 64))
	legacyExec(`INSERT INTO outbox(id,kind,payload,state,created_at) VALUES('legacy-review-outbox','FIXTURE','{}','DELIVERED','')`)
	legacyExec(`INSERT INTO native_handoffs(outbox_id,payload_hash,response,created_at) VALUES('legacy-review-outbox',?,'{}','')`, strings.Repeat("c", 64))
	legacyExec(`INSERT INTO native_review_artifacts(evidence_id,outbox_id,sha256,body) VALUES('legacy-review-evidence','legacy-review-outbox',?,'fixture review failure')`, strings.Repeat("c", 64))
	legacyExec(`INSERT INTO capture_repairs(source_workspace_id,evidence_id,task_id,finding_id,request,context) VALUES(?,'legacy-review-evidence',?,?,'{}','{}')`, peerWorkspace.ID, legacyTask.ID, finding["finding_id"])
	// The repair record alone does not pin an integration target.
	check(true, 1)
	legacyExec(`INSERT INTO capture_repair_closeouts(task_id,source_task_id,review_task_id,request,response) VALUES(?,?,?,'{}',?)`, legacyTask.ID, peerTask.ID, review.ID, Marshal(map[string]string{"review_integration_target": candidate.TargetRef, "acceptance_evidence_id": legacyEvidence}))
	check(true, 2)
}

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
