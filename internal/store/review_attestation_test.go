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

func TestFailedNativeReviewReportSurvivesReplacementWithoutAcceptance(t *testing.T) {
	f := newWorkerHoldFixture(t)
	const reviewer = "12345678-abcd-7abc-8abc-123456789abc"
	f.provision(t, "native-reviewer", reviewer, core.RoleReviewer)
	task, err := f.db.CoordinatorAdmitTask(f.grant, "review", "Review the changed report", IndependentReviewGate, core.RoleReviewer, nil)
	if err != nil {
		t.Fatal(err)
	}
	assignment, outbox, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(f.grant, task.ID, reviewer, task.Version, "launch-review")
	if err != nil {
		t.Fatal(err)
	}
	const queue = "fixture-receipt"
	if err := f.db.SetOutboxSubmittedUnknown(outbox, queue); err != nil {
		t.Fatal(err)
	}
	input := NativeHandoff{ProjectID: f.grant.ProjectID, Assignment: assignment, OutboxID: outbox, QueueID: queue,
		Payload: "Review concluded with an unresolved finding", Kind: IndependentReviewGate, Outcome: "FAIL", ReviewText: "The checked output omits the required error case."}
	claim, err := f.db.CompleteNativeHandoff(input)
	if err != nil {
		t.Fatal(err)
	}
	evidence := claim["review_artifact_id"]
	f.reopen(t)
	next := issueNativeWorkerFixture(t, f.db, f.grant)
	if _, err := f.db.CoordinatorNativeReviewArtifact(f.grant, task.ID, evidence); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("displaced coordinator retained failed-report access: %v", err)
	}
	report, err := f.db.CoordinatorNativeReviewArtifact(next, task.ID, evidence)
	if err != nil || report.ClaimOutcome != "FAIL" || report.DecisionState != "FAILED_REVIEW_CLAIM" ||
		report.Text != input.ReviewText || report.AssignmentID != assignment.ID || report.AttestedRevision != "" {
		t.Fatalf("replacement lost the exact failed report: %+v, %v", report, err)
	}
	if replay, err := f.db.CompleteNativeHandoff(input); err != nil || replay["review_artifact_id"] != evidence {
		t.Fatalf("failed-review replay changed the original report: %+v, %v", replay, err)
	}
	input.Outcome = "PASS"
	if _, err := f.db.CompleteNativeHandoff(input); err == nil {
		t.Fatal("submitted FAIL report could be replaced with PASS")
	}
	proof := ReviewAttestation{ArtifactID: evidence, Revision: strings.Repeat("a", 40), ReviewerSessionID: "fixture-attester",
		Explanation: "fixture review", UseSubmittedArtifact: true}
	if err := f.db.AcceptReviewed(next.ProjectID, task.ID, report.Version, evidence, report.SHA256, proof, func() error {
		t.Fatal("a failed report reached the revision confirmation callback")
		return nil
	}); err == nil || err.Error() != "required evidence not found" {
		t.Fatalf("failed worker report became acceptance evidence: %v", err)
	}
	other, _, err := f.db.AdmitProjectTaskForRole(next.ProjectID, "Other mission review", IndependentReviewGate, core.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := f.db.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := readNativeReviewArtifact(tx, next.ProjectID, next.MissionID, task.ID, evidence); err == nil {
		t.Fatal("failed report was accessible through the pass-only artifact reader")
	}
	if artifact, err := readNativeReviewArtifactForDecision(tx, next.ProjectID, other.MissionID, task.ID, evidence, true); err == nil || artifact.Text != "" {
		t.Fatalf("another mission disclosed the failed review: %v", err)
	}
}

func TestReviewContinuationRollsBackAndFencesGrantReplacement(t *testing.T) {
	f, grant := makeDispatchBatchFixture(t)
	db := f.db
	const writer, reviewer = "review-fixture-writer", "review-fixture-editor"
	for session, role := range map[string]string{writer: core.RoleImplementation, reviewer: core.RoleReviewer} {
		if err := db.EnrollSessionForProjectRole(session, grant.ProjectID, role); err != nil {
			t.Fatal(err)
		}
	}
	_, task, err := db.AdmitTaskForMission(grant.ProjectID, grant.MissionID, "Draft for independent review", IndependentReviewGate, core.RoleImplementation, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, outbox, _, err := db.ClaimAndQueueTaskDirective(task.ID, writer, grant.ProjectID, task.Version, "review-worker")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetOutboxSubmittedUnknown(outbox, "review-queue"); err != nil {
		t.Fatal(err)
	}
	handoff, err := db.CompleteNativeHandoff(NativeHandoff{ProjectID: grant.ProjectID, Assignment: a, OutboxID: outbox,
		QueueID: "review-queue", Receipt: "sha256:fixture", Payload: "draft complete", Kind: IndependentReviewGate, Outcome: "PASS", ReviewText: "exact test draft"})
	if err != nil {
		t.Fatal(err)
	}
	evidence := handoff["evidence_id"]
	pending, more, err := db.CoordinatorPendingNativeReviews(grant)
	if err != nil || more || len(pending) != 1 || pending[0].EvidenceID != evidence || pending[0].TaskID != task.ID {
		t.Fatalf("could not discover the pending report: %+v, %t, %v", pending, more, err)
	}
	displaced := grant
	grant = issueNativeWorkerFixture(t, db, grant)
	if resumed, more, err := db.CoordinatorPendingNativeReviews(grant); err != nil || more || len(resumed) != 1 || resumed[0] != pending[0] {
		t.Fatalf("replacement did not recover the outstanding report: %+v, %t, %v", resumed, more, err)
	}
	if _, _, err := db.CoordinatorPendingNativeReviews(displaced); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("displaced grant recovered the pending inventory: %v", err)
	}
	preview, err := db.CoordinatorNativeReviewArtifact(grant, task.ID, evidence)
	if err != nil {
		t.Fatal(err)
	}
	legacyPath := filepath.Join(t.TempDir(), "pre-directory.db")
	if err := db.Backup(legacyPath); err != nil {
		t.Fatal(err)
	}
	legacyDB, err := Open(legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacyDB.db.Exec(`DROP TABLE workspace_directory_deliverables; DROP TABLE workspace_writer_runtime_routes; DROP TABLE workspace_native_reviewers`); err != nil {
		_ = legacyDB.Close()
		t.Fatal(err)
	}
	if err := legacyDB.Close(); err != nil {
		t.Fatal(err)
	}
	legacyReadOnly, err := OpenReadOnly(legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	defer legacyReadOnly.Close()
	if report, err := legacyReadOnly.CoordinatorNativeReviewArtifact(grant, task.ID, evidence); err != nil || report != preview ||
		report.AssignmentID != a.ID || report.Generation != a.Generation || report.DecisionState != "AWAITING_OPERATOR_ATTESTATION" {
		t.Fatalf("legacy pending review read lost provenance or text: %+v, %v", report, err)
	}
	proof := ReviewAttestation{ArtifactID: evidence, Revision: strings.Repeat("a", 40), ReviewerSessionID: reviewer,
		Explanation: "fixture review", UseSubmittedArtifact: true}
	drift := errors.New("fixture revision drift")
	if err := db.AcceptReviewedForContinuation(grant, task.ID, preview.Version, evidence, preview.SHA256, proof, func() error { return drift }); !errors.Is(err, drift) {
		t.Fatalf("revision drift did not roll back approval: %v", err)
	}
	if _, err := db.ReserveReviewDispatchBatch(grant, evidence); err == nil {
		t.Fatal("rolled-back approval authorized dispatch")
	}
	if err := db.AcceptReviewedForContinuation(grant, task.ID, preview.Version, evidence, preview.SHA256, proof, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	accepted, err := db.CoordinatorNativeReviewArtifact(grant, task.ID, evidence)
	if err != nil || accepted.DecisionState != "ACCEPTANCE_RECORDED" || accepted.AttestedRevision != proof.Revision {
		t.Fatalf("exact report acceptance was not recovered: %+v, %v", accepted, err)
	}
	// Old acceptance rows omit the selected evidence ID. Even when the task
	// remains accepted, do not attribute that decision to this report.
	if _, err := db.db.Exec(`UPDATE events SET payload='{"state":"ACCEPTED"}' WHERE kind='TASK_ACCEPTED' AND task_id=?`, task.ID); err != nil {
		t.Fatal(err)
	}
	legacy, err := db.CoordinatorNativeReviewArtifact(grant, task.ID, evidence)
	if err != nil || legacy.DecisionState != "ARTIFACT_ATTESTATION_UNCONFIRMED" || legacy.AttestedRevision != "" || legacy.Text != preview.Text {
		t.Fatalf("legacy acceptance changed the historical report: %+v, %v", legacy, err)
	}
	if _, err := db.ReserveDispatchBatch(grant, ReviewCapacityRequestID(evidence), grant.MaxConcurrency); err == nil {
		t.Fatal("generic dispatch consumed a reserved review request")
	}
	replacement := issueNativeWorkerFixture(t, db, grant)
	if pending, more, err := db.CoordinatorPendingNativeReviews(replacement); err != nil || more || len(pending) != 0 {
		t.Fatalf("accepted report remained in the pending inventory: %+v, %t, %v", pending, more, err)
	}
	items, more, err := db.CoordinatorPendingReviewContinuations(replacement)
	if err != nil || more || len(items) != 1 || items[0] != (PendingReviewContinuation{TaskID: task.ID, EvidenceID: evidence, PriorGrant: true, Unstarted: true}) {
		t.Fatalf("replacement did not discover prior approval as history: %+v, %v", items, err)
	}
	if _, err := db.ReserveReviewDispatchBatch(grant, evidence); err == nil {
		t.Fatal("displaced grant retained dispatch authority")
	}
	changedCapacity := replacement
	changedCapacity.MaxConcurrency = 1
	changedCapacity = issueNativeWorkerFixture(t, db, changedCapacity)
	if _, err := db.ReserveReviewDispatchBatch(changedCapacity, evidence); err == nil {
		t.Fatal("replacement changed the approved capacity")
	}
	replacement.Version = changedCapacity.Version
	replacement = issueNativeWorkerFixture(t, db, replacement)
	if _, err := db.db.Exec(`CREATE TRIGGER refuse_review_rebind_batch BEFORE INSERT ON mission_dispatch_batches
		WHEN NEW.request_id LIKE 'review-capacity-%' BEGIN SELECT RAISE(ABORT,'fixture refused replacement batch'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReserveReviewDispatchBatch(replacement, evidence); err == nil {
		t.Fatal("fixture did not interrupt replacement reservation")
	}
	var originalVersion, rebound int
	if err := db.db.QueryRow(`SELECT grant_version FROM review_continuations WHERE evidence_id=?`, evidence).Scan(&originalVersion); err != nil || originalVersion != grant.Version {
		t.Fatalf("interrupted replacement advanced continuation authority: %d, %v", originalVersion, err)
	}
	if err := db.db.QueryRow(`SELECT count(*) FROM events WHERE kind='REVIEW_CONTINUATION_REBOUND' AND task_id=?`, task.ID).Scan(&rebound); err != nil || rebound != 0 {
		t.Fatalf("interrupted reservation published a rebind event: %d, %v", rebound, err)
	}
	if _, err := db.db.Exec(`DROP TRIGGER refuse_review_rebind_batch`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReserveReviewDispatchBatch(replacement, evidence); err != nil {
		t.Fatalf("replacement did not reserve the unstarted continuation: %v", err)
	}
	if err := db.db.QueryRow(`SELECT count(*) FROM events WHERE kind='REVIEW_CONTINUATION_REBOUND' AND task_id=?`, task.ID).Scan(&rebound); err != nil || rebound != 1 {
		t.Fatalf("replacement did not record its exact continuation rebind: %d, %v", rebound, err)
	}
	nextGrant := issueNativeWorkerFixture(t, db, replacement)
	items, more, err = db.CoordinatorPendingReviewContinuations(nextGrant)
	if err != nil || more || len(items) != 1 || items[0].Unstarted || !items[0].PriorGrant {
		t.Fatalf("reserved continuation was advertised as unstarted: %+v, %t, %v", items, more, err)
	}
	if _, err := db.ReserveReviewDispatchBatch(nextGrant, evidence); err == nil {
		t.Fatal("replacement adopted a reserved batch with potentially unresolved effects")
	}
	if status, err := db.CoordinatorReviewContinuationReadback(nextGrant, evidence); err != nil || status.State != "RESERVED" || len(status.Deliveries) != 0 {
		t.Fatalf("empty reserved batch was misreported: %+v, %v", status, err)
	}
	if _, err := db.CoordinatorReviewContinuationReadback(replacement, evidence); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("displaced grant read prior continuation: %v", err)
	}
	if _, err := db.CoordinatorReviewContinuationReadback(nextGrant, "unrelated-evidence"); err == nil {
		t.Fatal("unbound evidence returned a continuation")
	}
	if _, err := db.db.Exec(`UPDATE mission_dispatch_batches SET artifact_evidence_id=NULL WHERE request_id=?`, ReviewCapacityRequestID(evidence)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CoordinatorReviewContinuationReadback(nextGrant, evidence); err == nil {
		t.Fatal("readback accepted a mismatched batch binding")
	}
	if _, err := db.db.Exec(`DROP TABLE workspace_native_reviewers`); err != nil {
		t.Fatal(err)
	}
	readOnly, err := OpenReadOnly(db.path)
	if err != nil {
		t.Fatal(err)
	}
	defer readOnly.Close()
	report, err := readOnly.CoordinatorNativeReviewArtifact(nextGrant, task.ID, evidence)
	if err != nil || report.SnapshotWorkspaceID != "" || report.Text != preview.Text || report.WorkerSessionID != writer {
		t.Fatalf("older read-only schema lost the submitted report: %+v, %v", report, err)
	}
}

func TestProtectedReviewRequiresOperatorAttestationBeforeAcceptance(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for session, role := range map[string]string{"worker": core.RoleImplementation, "reviewer": core.RoleReviewer} {
		if err := db.EnrollSessionForProjectRole(session, "lab", role); err != nil {
			t.Fatal(err)
		}
	}
	_, task, err := db.AdmitProjectTaskForRole("lab", "reviewed implementation", IndependentReviewGate, core.RoleImplementation)
	if err != nil {
		t.Fatal(err)
	}
	assignment, outbox, _, err := db.ClaimAndQueueTaskDirective(task.ID, "worker", "lab", 1, "reviewed-native-claim")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetOutboxSubmittedUnknown(outbox, "fixture-queue-id"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AcknowledgeDirectiveDelivery("lab", task.ID, assignment.ID, assignment.Generation, "worker", outbox,
		"fixture-queue-id", "sha256:fixture-receipt", "fixture-ack"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CheckpointForSession("lab", assignment, "{}"); err != nil {
		t.Fatal(err)
	}
	evidence, assurance, err := db.SubmitWorkerEvidence("lab", assignment, IndependentReviewGate, "OBSERVED", "PASS", "sha256:worker-claim")
	if err != nil || assurance != "CLAIM" {
		t.Fatalf("native review evidence = %q/%s, %v", evidence, assurance, err)
	}
	if err := db.AcceptForSession("lab", assignment, evidence); err == nil {
		t.Fatal("worker accepted a protected gate using its own evidence")
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "review.txt"), []byte("isolated review evidence fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	artifact, err := db.RegisterArtifact("lab", task.ID, root, "review.txt")
	if err != nil {
		t.Fatal(err)
	}
	proof := ReviewAttestation{
		Revision: strings.Repeat("a", 40), ArtifactID: artifact["artifact_id"].(string),
		ReviewerSessionID: "reviewer", Explanation: "operator-attested fixture",
	}
	confirmed := func() error { return nil }
	if err := db.AcceptReviewed("lab", task.ID, 3, evidence, strings.Repeat("0", 64), proof, confirmed); err == nil {
		t.Fatal("accepted a substituted artifact digest")
	}
	if err := db.AcceptReviewed("lab", task.ID, 3, evidence, artifact["sha256"].(string), proof,
		func() error { return fmt.Errorf("test revision changed while accepting") }); err == nil {
		t.Fatal("accepted a review after the revision check failed")
	}
	var auditCount int
	if err := db.db.QueryRow(`SELECT count(*) FROM events WHERE kind='REVIEW_ATTESTED' AND task_id=?`, task.ID).Scan(&auditCount); err != nil || auditCount != 0 {
		t.Fatalf("failed attestation left an audit effect: %d, %v", auditCount, err)
	}
	if err := db.AcceptReviewed("lab", task.ID, 3, evidence, artifact["sha256"].(string), proof, confirmed); err != nil {
		t.Fatal(err)
	}
	status, err := db.StatusForProject(task.ID, "lab")
	if err != nil || status["state"] != core.Accepted {
		t.Fatalf("protected gate did not accept exact attestation: %v, %v", status, err)
	}
	readback := status["acceptance"].(taskAcceptance)
	if readback.Status != "RECORDED" || readback.Assurance != OperatorAttestedAssurance ||
		readback.EvidenceAssurance != "CLAIM" || readback.Source != "WORKER" || readback.Revision != proof.Revision || readback.EvidenceID != evidence {
		t.Fatalf("readback lost the distinction between the review attestation and worker evidence: %+v", readback)
	}
	for _, test := range []struct{ payload, timeOverride, status string }{
		{`{"state":"ACCEPTED"}`, "", "RECORDED"},
		{`{"state":"ACCEPTED","evidence_id":null}`, "", "EVIDENCE_UNATTRIBUTED"},
		{`{"state":"ACCEPTED"}`, "2020-01-01T00:00:00Z", "EVIDENCE_UNATTRIBUTED"},
	} {
		if _, err := db.db.Exec(`UPDATE events SET payload=?,created_at=COALESCE(NULLIF(?,''),created_at) WHERE kind='TASK_ACCEPTED' AND task_id=?`,
			test.payload, test.timeOverride, task.ID); err != nil {
			t.Fatal(err)
		}
		view, err := db.StatusForProject(task.ID, "lab")
		if err != nil || view["acceptance"].(taskAcceptance).Status != test.status {
			t.Fatalf("legacy decision linked evidence incorrectly: %v, %v; want %s", view, err, test.status)
		}
	}
	_, peer, err := db.AdmitProjectTask("lab", "different task", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.RegisterReviewedArtifact("lab", peer.ID, root, "review.txt", artifact["sha256"].(string)); err == nil {
		t.Fatal("review registration rebound an attested artifact")
	}
	if _, err := db.RegisterArtifact("lab", peer.ID, root, "review.txt"); err == nil {
		t.Fatal("ordinary registration rebound an attested artifact")
	}
	replay, err := db.RegisterReviewedArtifact("lab", task.ID, root, "review.txt", artifact["sha256"].(string))
	if err != nil || replay["artifact_id"] != artifact["artifact_id"] {
		t.Fatalf("exact review artifact replay changed the binding: %v, %v", replay, err)
	}
}

func TestReviewAttestationChecksScopeAndRecordsOperatorProvenance(t *testing.T) {
	root := t.TempDir()
	s, err := Open(filepath.Join(root, "review.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const project = "review-project"
	const evidence = "evidence-attested"
	const now = "2026-12-09T00:00:00Z"
	mission, task, err := s.AdmitProjectTaskForRole(project, "verify fixture", IndependentReviewGate, core.RoleImplementation)
	if err != nil {
		t.Fatal(err)
	}
	_, otherTask, err := s.AdmitProjectTask(project, "other fixture", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct{ project, session, role string }{
		{project, "worker-session", core.RoleImplementation},
		{project, "WORKER-SESSION", core.RoleReviewer},
		{project, "reviewer-session", core.RoleReviewer},
		{project, "retired-reviewer", core.RoleReviewer},
		{project, "unexpected-role", core.RoleImplementation},
		{"other-project", "foreign-reviewer", core.RoleReviewer},
	} {
		if err := s.EnrollSessionForProjectRole(entry.session, entry.project, entry.role); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RetireSession(project, "retired-reviewer"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RegisterProvisionalSession("unapproved-reviewer", project, core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	assignment, err := s.Claim(task.ID, "worker-session", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CheckpointForSession(project, assignment, "{}"); err != nil {
		t.Fatal(err)
	}

	content := []byte("fixture review report")
	register := func(name, artifactProject, taskID string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), content, 0600); err != nil {
			t.Fatal(err)
		}
		row, err := s.RegisterArtifact(artifactProject, taskID, root, name)
		if err != nil {
			t.Fatal(err)
		}
		return row["artifact_id"].(string)
	}
	artifactID := register("report.txt", project, task.ID)
	wrongTask := register("wrong-task.txt", project, otherTask.ID)
	wrongProject := register("wrong-project.txt", "other-project", task.ID)
	badDigest := register("bad-digest.txt", project, task.ID)
	if _, err := s.db.Exec("UPDATE artifact_manifest SET sha256=? WHERE id=?", strings.Repeat("Z", 64), badDigest); err != nil {
		t.Fatal(err)
	}
	valid := ReviewAttestation{
		Revision: strings.Repeat("a", 40), ArtifactID: artifactID,
		ReviewerSessionID: "reviewer-session", Explanation: "Reviewed the exact revision and the recorded artifact.",
	}
	cases := []struct {
		name   string
		change func(*ReviewAttestation)
	}{
		{"abbreviated revision", func(a *ReviewAttestation) { a.Revision = "abcdef" }},
		{"uppercase revision", func(a *ReviewAttestation) { a.Revision = strings.Repeat("A", 40) }},
		{"invalid hex revision", func(a *ReviewAttestation) { a.Revision = strings.Repeat("g", 64) }},
		{"other task artifact", func(a *ReviewAttestation) { a.ArtifactID = wrongTask }},
		{"other project artifact", func(a *ReviewAttestation) { a.ArtifactID = wrongProject }},
		{"missing artifact", func(a *ReviewAttestation) { a.ArtifactID = "unknown-artifact" }},
		{"invalid stored digest", func(a *ReviewAttestation) { a.ArtifactID = badDigest }},
		{"worker as reviewer", func(a *ReviewAttestation) { a.ReviewerSessionID = "worker-session" }},
		{"case alias as reviewer", func(a *ReviewAttestation) { a.ReviewerSessionID = "WORKER-SESSION" }},
		{"retired reviewer", func(a *ReviewAttestation) { a.ReviewerSessionID = "retired-reviewer" }},
		{"provisional reviewer", func(a *ReviewAttestation) { a.ReviewerSessionID = "unapproved-reviewer" }},
		{"other role", func(a *ReviewAttestation) { a.ReviewerSessionID = "unexpected-role" }},
		{"other project reviewer", func(a *ReviewAttestation) { a.ReviewerSessionID = "foreign-reviewer" }},
		{"empty explanation", func(a *ReviewAttestation) { a.Explanation = " " }},
		{"oversized explanation", func(a *ReviewAttestation) { a.Explanation = strings.Repeat("界", 171) }},
		{"control character", func(a *ReviewAttestation) { a.Explanation = "review\ncontinued" }},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			claim := valid
			tt.change(&claim)
			tx, err := s.db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := recordReviewAttestation(tx, project, assignment, evidence, claim, now); err == nil {
				t.Fatal("invalid attestation was recorded")
			}
			var count int
			if err := tx.QueryRow("SELECT count(*) FROM events WHERE kind='REVIEW_ATTESTED'").Scan(&count); err != nil || count != 0 {
				t.Fatalf("rejected attestation left audit data: %d, %v", count, err)
			}
		})
	}

	wantDigest := fmt.Sprintf("%x", sha256.Sum256(content))
	record := func(revision string, commit bool) {
		t.Helper()
		tx, err := s.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		claim := valid
		claim.Revision = revision
		digest, err := recordReviewAttestation(tx, project, assignment, evidence, claim, now)
		if err != nil || digest != wantDigest {
			t.Fatalf("artifact digest readback = %q, %v", digest, err)
		}
		if commit {
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
		}
	}
	record(valid.Revision, true)
	record(strings.Repeat("b", 64), false)

	var count int
	var raw, timestamp string
	if err := s.db.QueryRow(`SELECT count(*),max(payload),max(created_at) FROM events
		WHERE kind='REVIEW_ATTESTED' AND task_id=? AND assignment_id=? AND generation=?`,
		task.ID, assignment.ID, assignment.Generation).Scan(&count, &raw, &timestamp); err != nil || count != 1 || timestamp != now {
		t.Fatalf("audit event is missing, duplicated, or outside the caller transaction: %d, %q, %v", count, timestamp, err)
	}
	var audit map[string]any
	if err := json.Unmarshal([]byte(raw), &audit); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]any{
		"project_id": project, "mission_id": mission.MissionID, "task_id": task.ID, "assignment_id": assignment.ID,
		"generation": float64(assignment.Generation), "worker_session_id": assignment.SessionID,
		"reviewer_session_id": valid.ReviewerSessionID, "evidence_id": evidence, "artifact_id": artifactID,
		"artifact_sha256": wantDigest, "revision": valid.Revision, "explanation": valid.Explanation,
		"gate": IndependentReviewGate, "assurance": OperatorAttestedAssurance,
	} {
		if audit[key] != want {
			t.Errorf("audit %s = %v, expected %v", key, audit[key], want)
		}
	}
}
