package store

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestCommittedArtifactRequiresExactVerificationBeforeAcceptance(t *testing.T) {
	s := openCommittedArtifactFixture(t)
	const project, worker = "lab", "worker"
	if err := s.EnrollSessionForProjectRole(worker, project, core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	sha := strings.Repeat("a", 64)
	m, task, err := s.AdmitCommittedArtifactTask(project, "", "Check committed fixture", core.RoleImplementation, "evidence/fixture.txt", sha, nil)
	if err != nil || task.RequiredGate != CommittedArtifactGate {
		t.Fatalf("operator admission = %+v, %v", task, err)
	}
	if status, err := s.StatusForProject(task.ID, project); err != nil || status["committed_artifact_policy"] != (committedArtifactPolicy{Path: "evidence/fixture.txt", ExpectedSHA256: sha}) {
		t.Fatalf("scoped policy readback = %+v, %v", status, err)
	}
	_, dependent, err := s.AdmitTaskForMission(project, m.MissionID, "Wait for verified blob", "TEST", core.RoleCoordinator, []string{task.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CommittedArtifactTarget(project, task.ID); err == nil {
		t.Fatal("an unassigned task exposed a verification target")
	}
	a, outbox, _, err := s.ClaimAndQueueTaskDirective(task.ID, worker, project, task.Version, "claim")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CheckpointForSession(project, a, `{"ready":true}`); err != nil {
		t.Fatal(err)
	}
	target, err := s.CommittedArtifactTarget(project, task.ID)
	if err != nil || target.TaskID != task.ID || target.MissionID != m.MissionID || target.Version != 3 ||
		target.Assignment.ID != a.ID || target.Assignment.Generation != a.Generation || target.Assignment.State != "HANDOFF" {
		t.Fatalf("verification target = %+v, %v", target, err)
	}
	if _, err := s.CommittedArtifactTarget("other-project", task.ID); err == nil {
		t.Fatal("foreign project discovered an artifact target")
	}
	workerEvidence, assurance, err := s.SubmitWorkerEvidence(project, a, CommittedArtifactGate, "OBSERVED", "PASS", "sha256:"+sha)
	if err != nil || assurance != "CLAIM" {
		t.Fatalf("worker evidence = %q/%s, %v", workerEvidence, assurance, err)
	}
	localEvidence, err := s.SubmitEvidence(a, CommittedArtifactGate, "OBSERVED", "sha256:"+sha)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{workerEvidence, localEvidence} {
		if err := s.AcceptForSession(project, a, id); err == nil || !strings.Contains(err.Error(), "verified Git blob") {
			t.Fatalf("ordinary evidence bypassed committed artifact gate: %v", err)
		}
	}
	if err := s.Accept(a, localEvidence); err == nil {
		t.Fatal("direct ordinary acceptance bypassed committed artifact gate")
	}
	observation := CommittedArtifactObservation{Revision: strings.Repeat("b", 40), Path: target.Path, SHA256: sha, Size: 23}
	confirmCalls := 0
	confirm := func() error { confirmCalls++; return nil }
	stale := target
	stale.Version--
	if _, err := s.AcceptCommittedArtifact(stale, observation, confirm); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("stale target acceptance = %v", err)
	}
	wrongAssignment := target
	wrongAssignment.Assignment.Generation++
	if _, err := s.AcceptCommittedArtifact(wrongAssignment, observation, confirm); err == nil {
		t.Fatal("mismatched assignment generation was accepted")
	}
	wrongPolicy, matchingObservation := target, observation
	wrongPolicy.ExpectedSHA256 = strings.Repeat("c", 64)
	matchingObservation.SHA256 = wrongPolicy.ExpectedSHA256
	if _, err := s.AcceptCommittedArtifact(wrongPolicy, matchingObservation, confirm); err == nil {
		t.Fatal("an observation matching a substituted policy was accepted")
	}
	for _, bad := range []CommittedArtifactObservation{
		{Revision: observation.Revision, Path: "evidence/other.txt", SHA256: sha, Size: 23},
		{Revision: observation.Revision, Path: target.Path, SHA256: strings.Repeat("0", 64), Size: 23},
		{Revision: observation.Revision, Path: target.Path, SHA256: sha, Size: MaxArtifactBytes + 1},
	} {
		if _, err := s.AcceptCommittedArtifact(target, bad, confirm); err == nil {
			t.Fatalf("invalid Git observation was accepted: %+v", bad)
		}
	}
	if _, err := s.AcceptCommittedArtifact(target, observation, confirm); err == nil || !strings.Contains(err.Error(), "unresolved native directive") {
		t.Fatalf("artifact verification bypassed unresolved native delivery: %v", err)
	}
	if err := s.SetOutboxSubmittedUnknown(outbox, "fixture-queue-id"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcknowledgeDirectiveDelivery(project, task.ID, a.ID, a.Generation, worker, outbox,
		"fixture-queue-id", "sha256:fixture", "ack"); err != nil {
		t.Fatal(err)
	}
	finding, err := s.RecordFinding(project, task.ID, observation.Revision, "fixture finding", "P1", "high")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcceptCommittedArtifact(target, observation, confirm); err == nil || !strings.Contains(strings.ToLower(err.Error()), "finding") {
		t.Fatalf("artifact verification bypassed an open task finding: %v", err)
	}
	if _, err := s.DispositionFinding(finding["finding_id"].(string), project, 1, observation.Revision, "VERIFIED",
		"revision="+observation.Revision+";applies_to="+observation.Revision+";ref=fixture-proof;assurance=OBSERVED"); err != nil {
		t.Fatal(err)
	}
	if confirmCalls != 0 {
		t.Fatalf("precondition failure reached the HEAD check %d times", confirmCalls)
	}
	headChanged := errors.New("fixture changed HEAD")
	if id, err := s.AcceptCommittedArtifact(target, observation, func() error { return headChanged }); !errors.Is(err, headChanged) || id != "" {
		t.Fatalf("HEAD drift produced %q/%v", id, err)
	}
	assertCommittedArtifactRows(t, s, task.ID, 2, 0)
	if status, err := s.StatusForProject(dependent.ID, project); err != nil || status["state"] != core.Pending {
		t.Fatalf("HEAD drift released the dependent: %+v, %v", status, err)
	}
	if current, err := s.CommittedArtifactTarget(project, task.ID); err != nil || current != target {
		t.Fatalf("rollback changed the handoff: %+v, %v", current, err)
	}
	evidenceID, err := s.AcceptCommittedArtifact(target, observation, confirm)
	if err != nil || evidenceID == "" || confirmCalls != 1 {
		t.Fatalf("verified observation = %q, %v, HEAD checks=%d", evidenceID, err, confirmCalls)
	}
	var evidence, revision, hash string
	var size int64
	if err := s.db.QueryRow(`SELECT evidence_id,revision,blob_sha256,blob_size FROM committed_artifact_verifications WHERE task_id=?`, task.ID).
		Scan(&evidence, &revision, &hash, &size); err != nil || evidence != evidenceID || revision != observation.Revision || hash != sha || size != observation.Size {
		t.Fatalf("verification provenance = %q/%q/%q/%d, %v", evidence, revision, hash, size, err)
	}
	if status, err := s.StatusForProject(dependent.ID, project); err != nil || status["state"] != core.Ready {
		t.Fatalf("verified Git blob did not release the dependent: %+v, %v", status, err)
	}
	if id, err := s.AcceptCommittedArtifact(target, observation, confirm); err == nil || id != "" || confirmCalls != 1 {
		t.Fatalf("repeat acceptance produced %q/%v with %d HEAD checks", id, err, confirmCalls)
	}
	assertCommittedArtifactRows(t, s, task.ID, 3, 1)
}

func TestCommittedArtifactAdmissionRejectsGenericAndInvalidPolicy(t *testing.T) {
	s := openCommittedArtifactFixture(t)
	const project = "lab"
	sha := strings.Repeat("a", 64)
	if _, _, err := s.AdmitProjectTask(project, "Named gate without policy", CommittedArtifactGate); !errors.Is(err, errCommittedArtifactPolicyRequired) {
		t.Fatalf("generic local admission = %v", err)
	}
	for _, path := range []string{"", "/x", "a/", "a//b", "a/./b", "../x", "a/../b", "C:/x", "a\\b", "a:b", "a\nb", strings.Repeat("x", 513)} {
		if _, _, err := s.AdmitCommittedArtifactTask(project, "", "Invalid path", core.RoleReviewer, path, sha, nil); err == nil {
			t.Fatalf("invalid path %q was accepted", path)
		}
	}
	if _, _, err := s.AdmitCommittedArtifactTask(project, "", "Invalid digest", core.RoleReviewer, "notes.txt", strings.ToUpper(sha), nil); err == nil {
		t.Fatal("uppercase digest was accepted")
	}
	if _, err := s.db.Exec(`CREATE TRIGGER reject_artifact_policy BEFORE INSERT ON committed_artifact_policies
		BEGIN SELECT RAISE(ABORT,'fixture'); END`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AdmitCommittedArtifactTask(project, "", "Failed policy", core.RoleReviewer, "notes.txt", sha, nil); err == nil {
		t.Fatal("admitted task despite a failed policy insert")
	}
	var tasks, missions, events int
	if err := s.db.QueryRow(`SELECT (SELECT count(*) FROM tasks),(SELECT count(*) FROM missions),(SELECT count(*) FROM events)`).
		Scan(&tasks, &missions, &events); err != nil || tasks != 0 || missions != 0 || events != 0 {
		t.Fatalf("failed admission retained partial state: %d/%d/%d, %v", tasks, missions, events, err)
	}
	if err := s.EnrollSessionForProject("coordinator", project); err != nil {
		t.Fatal(err)
	}
	m, _, err := s.AdmitProjectTask(project, "Ordinary mission", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	grant, err := s.IssueCoordinatorGrant(project, m.MissionID, "coordinator", 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinatorAdmitTask(grant, "policyless", "Named gate without policy", CommittedArtifactGate, core.RoleReviewer, nil); !errors.Is(err, errCommittedArtifactPolicyRequired) {
		t.Fatalf("generic coordinator admission = %v", err)
	}
}

func TestCommittedArtifactLegacyMissingAndMalformedPolicyIsUnavailable(t *testing.T) {
	s := openCommittedArtifactFixture(t)
	const project, worker = "lab", "worker"
	if err := s.EnrollSessionForProject(worker, project); err != nil {
		t.Fatal(err)
	}
	_, task, err := s.AdmitProjectTask(project, "Legacy task", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE tasks SET required_gate=? WHERE id=?`, CommittedArtifactGate, task.ID); err != nil {
		t.Fatal(err)
	}
	a, err := s.ClaimIdempotentForProject(task.ID, project, worker, task.Version, "legacy-claim")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CheckpointForSession(project, a, "{}"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CommittedArtifactTarget(project, task.ID); !errors.Is(err, errCommittedArtifactPolicyRequired) {
		t.Fatalf("missing policy readback = %v", err)
	}
	if _, err := s.db.Exec(`INSERT INTO committed_artifact_policies(task_id,repo_path,expected_sha256) VALUES(?,?,?)`,
		task.ID, "../outside.txt", strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CommittedArtifactTarget(project, task.ID); !errors.Is(err, errInvalidCommittedArtifactPolicy) {
		t.Fatalf("malformed policy readback = %v", err)
	}
	if status, err := s.StatusForProject(task.ID, project); err != nil || status["committed_artifact_policy_available"] != false || strings.Contains(Marshal(status), "outside.txt") {
		t.Fatalf("malformed policy leaked in status: %+v, %v", status, err)
	}
}

func openCommittedArtifactFixture(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "committed-artifact.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func assertCommittedArtifactRows(t *testing.T, s *Store, taskID string, wantEvidence, wantVerification int) {
	t.Helper()
	var evidence, verified, audits int
	if err := s.db.QueryRow(`SELECT (SELECT count(*) FROM evidence WHERE task_id=?1),
		(SELECT count(*) FROM committed_artifact_verifications WHERE task_id=?1),
		(SELECT count(*) FROM events WHERE kind='COMMITTED_ARTIFACT_VERIFIED' AND task_id=?1)`, taskID).
		Scan(&evidence, &verified, &audits); err != nil || evidence != wantEvidence || verified != wantVerification || audits != wantVerification {
		t.Fatalf("artifact evidence/provenance/audit = %d/%d/%d, %v", evidence, verified, audits, err)
	}
}
