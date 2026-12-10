package store

import (
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestSnapshotReviewerRouteAndCustody(t *testing.T) {
	f := newWorkerHoldFixture(t)
	f.grant.SnapshotReviewerProfile = t.TempDir()
	f.grant.ArtifactGitExecutable = coordinatorExecutableFixture(t)
	f.grant = issueNativeWorkerFixture(t, f.db, f.grant)
	grant := f.grant
	const worker = "12345678-abcd-7abc-8abc-123456789abc"
	const generic = "34567812-abcd-7abc-8abc-123456789abc"
	f.provision(t, "generic", generic, core.RoleReviewer)
	admit := func(request string) core.Task {
		t.Helper()
		task, err := f.db.CoordinatorAdmitTask(grant, request, "Review a fixture", IndependentReviewGate, core.RoleReviewer, nil)
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	pinned, other := admit("pinned"), admit("other")
	revision := strings.Repeat("a", 40)
	w, err := f.db.ReserveRevisionSnapshot(grant.ProjectID, grant.MissionID, "", "repo", "pool", revision, "prepare")
	if err != nil {
		t.Fatal(err)
	}
	w, err = f.db.TransitionWorkspace(w, "PROVISIONING", "", "")
	if err != nil {
		t.Fatal(err)
	}
	w, err = f.db.RecordRevisionSnapshotDirectory(w, "fixture-identity")
	if err != nil {
		t.Fatal(err)
	}
	w, err = f.db.TransitionWorkspace(w, "READY", w.AdminID, "")
	if err != nil {
		t.Fatal(err)
	}
	reservation, err := f.db.ReserveSnapshotReviewer(grant, "pinned-reviewer", w.ID, pinned.ID, pinned.Version)
	if err != nil {
		t.Fatal(err)
	}
	source, err := f.db.ReserveWorktree(grant.ProjectID, grant.MissionID, "", "repo", "pool", revision, "source")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.db.Exec(`INSERT INTO workspace_candidates(workspace_id,revision,git_ref,state,created_at)
		VALUES(?,?,'refs/agent-harness/candidates/fixture','PRESERVED','fixture')`, source.ID, revision); err != nil {
		t.Fatal(err)
	}
	const origin = "fixture-capture-assignment"
	if _, err := f.db.db.Exec(`INSERT INTO assignments(id,task_id,session_id,generation,state,created_at)
		VALUES(?,?,?,1,'RELEASED','fixture')`, origin, other.ID, generic); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.db.Exec(`INSERT INTO workspace_artifact_captures(workspace_id,task_id,assignment_id,generation,task_version,path,sha256)
		VALUES(?,?,?,1,1,'fixture.txt','fixture')`, source.ID, other.ID, origin); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.db.Exec(`INSERT INTO coordinator_capture_snapshot_requests(project_id,mission_id,request_id,source_workspace_id,review_task_id,workspace_id)
		VALUES(?,?,'pin-capture-fixture',?,?,?)`, w.ProjectID, w.MissionID, source.ID, pinned.ID, w.ID); err != nil {
		t.Fatal(err)
	}
	if assigned, err := f.db.SnapshotHasCapturedReview(w); err != nil || assigned {
		t.Fatalf("unassigned reviewer spent the capture snapshot cleanup path: %t, %v", assigned, err)
	}
	if err := f.db.RecordSnapshotReviewerNativeIdentity(grant, reservation.ID, generic); err == nil {
		t.Fatal("checkpoint adopted an enrolled generic reviewer")
	}
	if err := f.db.RecordSnapshotReviewerNativeIdentity(grant, reservation.ID, worker); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	if provision, enrollment, err := f.db.CoordinatorNativeWorker(grant, reservation.ID); err != nil ||
		provision.NativeSessionID != worker || provision.State != NativeWorkerPending || enrollment != "UNCONFIRMED" {
		t.Fatalf("checkpoint did not survive restart as a non-enrolled reservation: %+v, %q, %v", provision, enrollment, err)
	}
	if _, err := f.db.FinishNativeWorker(grant, reservation.ID, NativeWorkerFailedDefinite, ""); err == nil {
		t.Fatal("checkpointed allocation accepted a definite no-attempt outcome")
	}
	if fresh, err := f.db.ReserveSnapshotReviewerGoal(grant, reservation.ID, generic); err == nil || fresh {
		t.Fatal("Goal spend accepted an unrelated native thread")
	}
	if fresh, err := f.db.ReserveSnapshotReviewerGoal(grant, reservation.ID, worker); err != nil || !fresh {
		t.Fatalf("exact checkpoint did not authorize a single Goal write: %t, %v", fresh, err)
	}
	f.reopen(t)
	if fresh, err := f.db.ReserveSnapshotReviewerGoal(grant, reservation.ID, worker); err != nil || fresh {
		t.Fatalf("durable spend allowed a second Goal write: %t, %v", fresh, err)
	}
	if _, _, err := f.db.RegisterProvisionalSession(strings.ToUpper(worker), grant.ProjectID, core.RoleReviewer); err == nil {
		t.Fatal("provisional registration adopted a checkpointed reviewer identity")
	}
	if err := f.db.EnrollSessionForProjectRole(worker, grant.ProjectID, core.RoleReviewer); err == nil {
		t.Fatal("manual enrollment adopted an unfinished snapshot reviewer")
	}
	if _, err := f.db.FinishNativeWorker(grant, reservation.ID, NativeWorkerObserved, worker); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ReserveSnapshotReviewerArchive(grant, reservation.ID, true); err == nil {
		t.Fatal("external archive bypassed the durable quiescence reservation")
	}
	if _, err := f.db.CoordinatorSetTaskPriority(grant, pinned.ID, pinned.Version, 8); err != nil {
		t.Fatal(err)
	}
	pool, err := f.db.UnassignedBoundNativeWorkersForTask(grant, core.RoleReviewer, pinned.ID)
	if err != nil || len(pool) != 1 || pool[0] != worker {
		t.Fatalf("pinned task route: %v, %v", pool, err)
	}
	if _, _, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(grant, other.ID, worker, other.Version, "wrong-task"); err == nil {
		t.Fatal("snapshot worker claimed an unrelated task")
	}
	if _, _, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(grant, pinned.ID, generic, pinned.Version+1, "wrong-worker"); err == nil {
		t.Fatal("generic reviewer claimed the snapshot task")
	}
	a, outbox, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(grant, pinned.ID, worker, pinned.Version+1, "dispatch")
	if err != nil {
		t.Fatal(err)
	}
	if assigned, err := f.db.SnapshotHasCapturedReview(w); err != nil || !assigned {
		t.Fatalf("consumed snapshot lost captured review custody: %t, %v", assigned, err)
	}
	if err := f.db.SetOutboxSubmittedUnknown(outbox, "queue-fixture"); err != nil {
		t.Fatal(err)
	}
	handoff, err := f.db.CompleteNativeHandoff(NativeHandoff{ProjectID: grant.ProjectID, Assignment: a, OutboxID: outbox,
		QueueID: "queue-fixture", Receipt: "sha256:fixture", Payload: "Review report", Kind: IndependentReviewGate, Outcome: "PASS", ReviewText: "Fixture review report"})
	if err != nil {
		t.Fatal(err)
	}
	report, err := f.db.CoordinatorNativeReviewArtifact(grant, pinned.ID, handoff["evidence_id"])
	if err != nil || report.SnapshotWorkspaceID != w.ID || report.SnapshotRevision != revision || report.WorkerSessionID != worker ||
		report.DecisionState != "AWAITING_OPERATOR_ATTESTATION" {
		t.Fatalf("unexpected pending review identity: %+v, %v", report, err)
	}
	f.reopen(t)
	if snapshot, found, err := f.db.ReviewHandoffSnapshot(grant.ProjectID, pinned.ID, report.Version); err != nil || !found || snapshot.ID != w.ID {
		t.Fatalf("snapshot handoff readback: %+v, %v", snapshot, err)
	}
	approve := func(revision, reviewer string) error {
		return f.db.AcceptReviewed(grant.ProjectID, pinned.ID, report.Version, report.EvidenceID, report.SHA256,
			ReviewAttestation{Revision: revision, ReviewerSessionID: reviewer, ArtifactID: report.EvidenceID,
				UseSubmittedArtifact: true, Explanation: "Confirmed from the fixture"}, func() error { return nil })
	}
	if err := approve(strings.Repeat("b", 40), generic); err == nil {
		t.Fatal("review was accepted for a different revision")
	}
	if err := approve(revision, worker); err == nil {
		t.Fatal("reviewer attested its own report")
	}
	if err := approve(revision, generic); err != nil {
		t.Fatal(err)
	}
	if accepted, err := f.db.CoordinatorNativeReviewArtifact(grant, pinned.ID, report.EvidenceID); err != nil ||
		accepted.DecisionState != "ACCEPTANCE_RECORDED" || accepted.SnapshotRevision != report.SnapshotRevision || accepted.SHA256 != report.SHA256 {
		t.Fatalf("unexpected accepted review identity: %+v, %v", accepted, err)
	}
	if obligation, err := f.db.WorkspaceCleanupObligation(w); err != nil || obligation != "NATIVE_REVIEWER_ARCHIVE_REQUIRED" {
		t.Fatalf("unarchived custody was lost: %q, %v", obligation, err)
	}
	checkCompletion := func(expected int) {
		t.Helper()
		tx, err := f.db.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		blockers, err := missionCompletionBlockers(tx, grant.ProjectID, grant.MissionID)
		if err != nil || blockers["unarchived_snapshot_reviewers"] != expected {
			t.Fatalf("snapshot completion fence: %v, %v", blockers, err)
		}
	}
	checkCompletion(1)
	if fresh, err := f.db.ReserveSnapshotReviewerArchive(grant, reservation.ID, false); err != nil || !fresh {
		t.Fatalf("archive reservation: %t, %v", fresh, err)
	}
	f.reopen(t)
	if fresh, err := f.db.ReserveSnapshotReviewerArchive(grant, reservation.ID, false); err != nil || fresh {
		t.Fatalf("uncertain archive allowed resend: %t, %v", fresh, err)
	}
	if err := f.db.FinishSnapshotReviewerArchive(grant, reservation.ID); err != nil {
		t.Fatal(err)
	}
	checkCompletion(0)
	if obligation, err := f.db.WorkspaceCleanupObligation(w); err != nil || obligation != "" {
		t.Fatalf("observed archive failed to release custody: %q, %v", obligation, err)
	}
}
