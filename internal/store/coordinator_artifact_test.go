package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestCoordinatorArtifactGrantVerifiesOnlyCurrentScopedHandoff(t *testing.T) {
	s := openCommittedArtifactFixture(t)
	const project, coordinator = "lab", "coordinator"
	if err := s.EnrollSessionForProject(coordinator, project); err != nil {
		t.Fatal(err)
	}
	target, observed := coordinatorArtifactHandoff(t, s, project, "worker-a")
	other, otherObserved := coordinatorArtifactHandoff(t, s, project, "worker-b")
	foreign, foreignObserved := coordinatorArtifactHandoff(t, s, "foreign-project", "worker-c")
	planning, err := s.IssueCoordinatorGrant(project, target.MissionID, coordinator, 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinatorCommittedArtifactTarget(planning, target.TaskID); err == nil {
		t.Fatal("planning-only grant gained verification readback")
	}
	git := artifactExecutableFixture(t)
	grant, err := s.IssueCoordinatorArtifactGrant(project, target.MissionID, coordinator, planning.Version, 2, "", "", git, false)
	if err != nil || grant.ArtifactGitExecutable != git || grant.CodexExecutable != "" || grant.NativeSocket != "" || grant.AllowObjectiveAmendment {
		t.Fatalf("artifact-only grant = %+v, %v", grant, err)
	}
	if got, err := s.CoordinatorCommittedArtifactTarget(grant, target.TaskID); err != nil || got != target {
		t.Fatalf("current scoped target = %+v, %v", got, err)
	}
	if _, err := s.CoordinatorCommittedArtifactTarget(grant, other.TaskID); err == nil {
		t.Fatal("grant read another mission's verification policy")
	}
	if _, err := s.CoordinatorCommittedArtifactTarget(grant, foreign.TaskID); err == nil {
		t.Fatal("grant read another project's verification policy")
	}
	confirmCalls := 0
	confirm := func() error { confirmCalls++; return nil }
	if _, err := s.CoordinatorAcceptCommittedArtifact(grant, other, otherObserved, confirm); err == nil {
		t.Fatal("grant verified a different mission")
	}
	if _, err := s.CoordinatorAcceptCommittedArtifact(grant, foreign, foreignObserved, confirm); err == nil {
		t.Fatal("grant verified a different project")
	}
	forgedTarget := other
	forgedTarget.MissionID = grant.MissionID
	if _, err := s.CoordinatorAcceptCommittedArtifact(grant, forgedTarget, otherObserved, confirm); err == nil {
		t.Fatal("caller-supplied mission id concealed a foreign task")
	}
	forgedGrant := grant
	forgedGrant.ArtifactGitExecutable = artifactExecutableFixture(t)
	if _, err := s.CoordinatorCommittedArtifactTarget(forgedGrant, target.TaskID); err == nil {
		t.Fatal("caller-supplied Git executable replaced the approved executable")
	}
	if _, err := s.CoordinatorAcceptCommittedArtifact(forgedGrant, target, observed, confirm); err == nil {
		t.Fatal("spoofed grant reached acceptance")
	}
	if _, err := s.db.Exec(`UPDATE missions SET status='COMPLETED' WHERE id=?`, grant.MissionID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinatorAcceptCommittedArtifact(grant, target, observed, confirm); err == nil {
		t.Fatal("a grant on a terminal mission reached acceptance")
	}
	if _, err := s.db.Exec(`UPDATE missions SET status='ACTIVE' WHERE id=?`, grant.MissionID); err != nil {
		t.Fatal(err)
	}
	revoked, err := s.RevokeCoordinatorGrant(project, grant.Version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinatorCommittedArtifactTarget(grant, target.TaskID); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("revoked grant target = %v", err)
	}
	if _, err := s.CoordinatorAcceptCommittedArtifact(grant, target, observed, confirm); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("revoked grant acceptance = %v", err)
	}
	if confirmCalls != 0 {
		t.Fatalf("denied verification ran its confirmation %d times", confirmCalls)
	}
	assertCommittedArtifactRows(t, s, target.TaskID, 0, 0)
	assertCommittedArtifactRows(t, s, other.TaskID, 0, 0)
	assertCommittedArtifactRows(t, s, foreign.TaskID, 0, 0)
	replacement, err := s.IssueCoordinatorArtifactGrant(project, target.MissionID, coordinator, revoked.Version, 2, "", "", git, false)
	if err != nil {
		t.Fatal(err)
	}
	if id, err := s.CoordinatorAcceptCommittedArtifact(replacement, target, observed, confirm); err != nil || id == "" || confirmCalls != 1 {
		t.Fatalf("authorized replacement verification = %q, %v, confirms=%d", id, err, confirmCalls)
	}
	assertCommittedArtifactRows(t, s, target.TaskID, 1, 1)
	if id, err := s.AcceptCommittedArtifact(other, otherObserved, confirm); err != nil || id == "" {
		t.Fatalf("existing direct operator verification = %q, %v", id, err)
	}
}

func TestArtifactContinuationRequiresAtomicAcceptanceIntent(t *testing.T) {
	s := openCommittedArtifactFixture(t)
	const project, coordinator = "lab", "coordinator"
	if err := s.EnrollSessionForProject(coordinator, project); err != nil {
		t.Fatal(err)
	}
	old, oldObservation := coordinatorArtifactHandoff(t, s, project, "old-reviewer")
	newTarget, observation := coordinatorArtifactHandoff(t, s, project, "new-reviewer")
	if _, err := s.AcceptCommittedArtifact(old, oldObservation, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	executable := artifactExecutableFixture(t)
	oldGrant, err := s.IssueCoordinatorArtifactGrant(project, old.MissionID, coordinator, 0, 1, executable, "", executable, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinatorAcceptedArtifact(oldGrant, old.TaskID, old.Version, oldObservation.Revision); err == nil {
		t.Fatal("standalone acceptance acquired continuation intent")
	}
	grant, err := s.IssueCoordinatorArtifactGrant(project, newTarget.MissionID, coordinator, oldGrant.Version, 1, executable, "", executable, false)
	if err != nil {
		t.Fatal(err)
	}
	drift := errors.New("fixture HEAD moved")
	if _, err := s.CoordinatorAcceptArtifactForContinuation(grant, newTarget, observation, func() error { return drift }); !errors.Is(err, drift) {
		t.Fatalf("missing HEAD race guard: %v", err)
	}
	if got, err := s.CoordinatorAcceptedArtifact(grant, newTarget.TaskID, newTarget.Version, observation.Revision); err != nil || got != nil {
		t.Fatalf("rollback left evidence or runnable continuation: %+v, %v", got, err)
	}
	id, err := s.CoordinatorAcceptArtifactForContinuation(grant, newTarget, observation, func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.CoordinatorAcceptedArtifact(grant, newTarget.TaskID, newTarget.Version, observation.Revision)
	if err != nil || got["evidence_id"] != id {
		t.Fatalf("lost-response readback: %+v, %v", got, err)
	}
	if _, err := s.db.Exec(`ALTER TABLE committed_artifact_continuations DROP COLUMN request_id`); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(); err != nil {
		t.Fatal(err)
	}
	pending, more, err := s.CoordinatorPendingArtifactContinuations(grant)
	want := PendingArtifactContinuation{TaskID: newTarget.TaskID, Version: newTarget.Version, Revision: observation.Revision, EvidenceID: id}
	if err != nil || more || len(pending) != 1 || pending[0] != want {
		t.Fatalf("upgrade lost pending continuation: %+v, %v", pending, err)
	}
	if _, err := s.CoordinatorAcceptedArtifact(grant, newTarget.TaskID, newTarget.Version, strings.Repeat("c", 40)); err == nil {
		t.Fatal("accepted a different revision on replay")
	}
	replacement, err := s.IssueCoordinatorArtifactGrant(project, newTarget.MissionID, coordinator, grant.Version, 1, executable, "", executable, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinatorAcceptedArtifact(replacement, newTarget.TaskID, newTarget.Version, observation.Revision); err == nil {
		t.Fatal("grant rotation transferred continuation intent")
	}
	if pending, _, err := s.CoordinatorPendingArtifactContinuations(replacement); err != nil || len(pending) != 0 {
		t.Fatalf("grant rotation transferred pending continuation inventory: %+v, %v", pending, err)
	}
}

func TestCompletedArtifactContinuationRecoversLinkedDispatch(t *testing.T) {
	f := newWorkerHoldFixture(t)
	worker := f.provision(t, "reviewer", workerFixtureUUID, core.RoleReviewer)
	task := f.admitReview(t, "continue")
	const request = "fixture-linked-continuation"
	decision, err := f.db.ContinueDelegatedNativeMission(f.grant, request)
	if err != nil || decision["task_id"] != task.ID {
		t.Fatalf("select dispatch: %+v, %v", decision, err)
	}
	a, outbox, _, err := f.db.ClaimAndQueueMissionDispatch(f.grant.ProjectID, task.ID, worker.NativeSessionID, task.Version,
		"fixture-claim", &f.grant, MissionDispatch{MissionID: f.grant.MissionID, RequestID: request, Coordinator: f.grant.SessionID})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.SetOutboxSubmittedUnknown(outbox, "fixture-native-queue"); err != nil {
		t.Fatal(err)
	}
	// Inject a later terminal decision without finalizing the linked request.
	if _, err := f.db.db.Exec(`UPDATE missions SET status='COMPLETED' WHERE id=?`, f.grant.MissionID); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	recovered, err := f.db.CoordinatorCompletedArtifactContinuation(f.grant, request)
	if err != nil || !strings.Contains(Marshal(recovered), "fixture-native-queue") || !strings.Contains(Marshal(recovered), a.ID) {
		t.Fatalf("readback lost the linked native result: %+v, %v", recovered, err)
	}
	if _, err := f.db.db.Exec(`DELETE FROM mission_dispatch_links WHERE mission_id=? AND request_id=?`, f.grant.MissionID, request); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.CoordinatorCompletedArtifactContinuation(f.grant, request); err == nil {
		t.Fatal("bare selection was accepted as a recorded dispatch")
	}
}

func TestCoordinatorArtifactHandoffsExcludeUnavailableBindingsAndPolicies(t *testing.T) {
	s := openCommittedArtifactFixture(t)
	const project, coordinator = "lab", "coordinator"
	if err := s.EnrollSessionForProject(coordinator, project); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetProjectConcurrency(project, 1, 4); err != nil {
		t.Fatal(err)
	}
	valid, _ := coordinatorArtifactHandoff(t, s, project, "worker-valid")
	retired, _ := coordinatorArtifactHandoff(t, s, project, "worker-retired")
	legacy, _ := coordinatorArtifactHandoff(t, s, project, "worker-legacy")
	malformed, _ := coordinatorArtifactHandoff(t, s, project, "worker-malformed")
	for _, taskID := range []string{retired.TaskID, legacy.TaskID, malformed.TaskID} {
		if _, err := s.db.Exec(`UPDATE tasks SET mission_id=?,priority=100 WHERE id=?`, valid.MissionID, taskID); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RetireSession(project, retired.Assignment.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM committed_artifact_policies WHERE task_id=?`, legacy.TaskID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE committed_artifact_policies SET repo_path='../invalid.txt' WHERE task_id=?`, malformed.TaskID); err != nil {
		t.Fatal(err)
	}
	grant, err := s.IssueCoordinatorArtifactGrant(project, valid.MissionID, coordinator, 0, 2, "", "", artifactExecutableFixture(t), false)
	if err != nil {
		t.Fatal(err)
	}
	items, truncated, err := s.CoordinatorCommittedArtifactHandoffs(grant)
	if err != nil || truncated || len(items) != 1 || items[0] != (CommittedArtifactHandoff{TaskID: valid.TaskID, Version: valid.Version}) {
		t.Fatalf("handoff discovery returned the wrong work: %+v, truncated=%v, %v", items, truncated, err)
	}
}

func TestCoordinatorArtifactGrantValidatesPathAndPreservesLegacyEncoding(t *testing.T) {
	s, planning, _ := sessionAuthorityFixture(t)
	var raw string
	if err := s.db.QueryRow(`SELECT value FROM runtime_state WHERE key=?`, coordinatorGrantKey+planning.ProjectID).Scan(&raw); err != nil || raw != Marshal(planning) || strings.Contains(raw, "artifact_git_executable") {
		t.Fatalf("legacy grant encoding changed: %q, %v", raw, err)
	}
	git := artifactExecutableFixture(t)
	issue := func(session, gitPath, socket string, version int) (CoordinatorGrant, error) {
		return s.IssueCoordinatorArtifactGrant(planning.ProjectID, planning.MissionID, session, version, 2,
			coordinatorExecutableFixture(t), socket, gitPath, true)
	}
	for _, invalid := range []string{"", "relative.exe", filepath.Dir(git), git + ".missing.exe"} {
		if _, err := issue(planning.SessionID, invalid, "", planning.Version); err == nil {
			t.Fatalf("invalid Git executable received authority: %q", invalid)
		}
	}
	if _, err := issue("foreign-session", git, "", planning.Version); err == nil {
		t.Fatal("unenrolled coordinator received artifact authority")
	}
	if _, err := issue(planning.SessionID, git, filepath.Join(t.TempDir(), "unavailable.sock"), planning.Version); err == nil {
		t.Fatal("artifact delegation bypassed the existing socket validation")
	}
	grant, err := issue(planning.SessionID, git, "", planning.Version)
	if err != nil || grant.ArtifactGitExecutable != git || grant.CodexExecutable == "" || !grant.AllowObjectiveAmendment || grant.Version != planning.Version+1 {
		t.Fatalf("explicit combined grant = %+v, %v", grant, err)
	}
	if current, err := s.CoordinatorGrant(planning.ProjectID); err != nil || current != grant {
		t.Fatalf("persisted combined grant = %+v, %v", current, err)
	}
	var audit string
	if err := s.db.QueryRow(`SELECT payload FROM events WHERE kind='COORDINATOR_GRANT_ISSUED' AND json_extract(payload,'$.result.grant_version')=?`,
		grant.Version).Scan(&audit); err != nil || !strings.Contains(audit, `"artifact_verification_delegated":true`) ||
		strings.Contains(audit, "artifact_git_executable") || strings.Contains(audit, filepath.Base(git)) {
		t.Fatalf("artifact capability audit disclosed its path or omitted its authority: %q, %v", audit, err)
	}
	if err := os.Remove(git); err != nil {
		t.Fatal(err)
	}
	if err := s.ValidateCoordinatorGrant(grant); err != nil {
		t.Fatalf("a missing Git executable disabled unrelated grant operations: %v", err)
	}
	if _, err := s.CoordinatorCommittedArtifactTarget(grant, "missing-task"); err == nil || !strings.Contains(err.Error(), "direct local Git executable") {
		t.Fatalf("verification availability did not account for the removed Git executable: %v", err)
	}
}

func coordinatorArtifactHandoff(t *testing.T, s *Store, project, worker string) (CommittedArtifactVerificationTarget, CommittedArtifactObservation) {
	t.Helper()
	if err := s.EnrollSessionForProjectRole(worker, project, core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	sha := strings.Repeat("a", 64)
	_, task, err := s.AdmitCommittedArtifactTask(project, "", "Verify committed artifact", core.RoleImplementation, "evidence/fixture.txt", sha, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.ClaimIdempotentForProject(task.ID, project, worker, task.Version, "claim")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CheckpointForSession(project, a, "{}"); err != nil {
		t.Fatal(err)
	}
	target, err := s.CommittedArtifactTarget(project, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	return target, CommittedArtifactObservation{Revision: strings.Repeat("b", 40), Path: target.Path, SHA256: sha, Size: 4}
}

func artifactExecutableFixture(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "git-fixture.exe")
	if err := os.WriteFile(path, []byte("inert fixture for path validation"), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}
