package store

import (
	"agent-harness/internal/core"
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

func TestCaptureAccessRetry(t *testing.T) {
	f, g := makeDispatchBatchFixture(t)
	db := f.db
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	base, rev := strings.Repeat("a", 40), strings.Repeat("b", 40)
	g.WorkspacePrepareRoot, g.WorkspacePrepareBase = t.TempDir(), base
	g.SnapshotReviewerProfile = g.WritableCodexProfile
	g.AllowTeamArtifactAdmission, g.AllowWorkspaceCapture = true, true
	g.MaxProvisionAttempts = 4
	g = issueNativeWorkerFixture(t, db, g)
	contents := "package fixture\n// " + strings.Repeat("x", 485) + "\n"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(contents)))
	pin := func(role string) *AgentDefinitionRef {
		p, e := db.CoordinatorPublishAgentDefinition(g, role, 0, AgentDefinitionInput{Role: role, Description: "Fixture specialist", Instructions: "Use only supplied inputs."})
		check(e)
		return &p.AgentDefinitionRef
	}
	writer, e := db.CoordinatorAdmitTaskWithArtifact(g, "writer", "Write fixture", CommittedArtifactGate, core.RoleImplementation, nil, "", pin(core.RoleImplementation), &TeamStageArtifact{Path: "fixture.go", ExpectedSHA256: digest})
	check(e)
	w, e := db.ReserveWorktree(g.ProjectID, g.MissionID, "", "repo", g.WorkspacePrepareRoot, base, "worktree")
	check(e)
	w, e = db.TransitionWorkspace(w, "PROVISIONING", "", "")
	check(e)
	w, e = db.TransitionWorkspace(w, "READY", w.ID, "")
	check(e)
	wr, e := db.ReserveFreshWriter(g, "writer-launch", w.ID, writer.ID, writer.Version)
	check(e)

	run := func(res NativeWorkerReservation, task string, version int, session, gate, outcome, report string) (string, string) {
		t.Helper()
		res, e := db.FinishNativeWorker(g, res.ID, NativeWorkerObserved, session)
		check(e)
		a, out, directive, e := db.ClaimFreshExecution(g, res, task, version, func(_ core.Assignment, _ string, objective string, compact bool) string {
			if compact {
				return strings.Repeat("x", 450)
			}
			return strings.Repeat("x", 1128) + objective
		})
		check(e)
		check(db.RecordFreshExecutionStart(res.ID, out, fixtureInterruptTurn))
		h := NativeHandoff{ProjectID: g.ProjectID, Assignment: a, OutboxID: out, QueueID: fixtureInterruptTurn, Kind: gate, Outcome: outcome, ReviewText: report, Payload: "Work finished"}
		if gate == CommittedArtifactGate {
			h.Digest = "sha256:" + digest
		}
		handoff, e := db.CompleteNativeHandoff(h)
		check(e)
		return handoff["evidence_id"], directive
	}
	run(wr, writer.ID, writer.Version, workerFixtureUUID, CommittedArtifactGate, "PASS", "")
	source, e := db.CoordinatorWorkspaceCaptureSource(g, w.ID, writer.ID, writer.Version+2)
	check(e)
	capture, e := db.ReserveCoordinatorWorkspaceArtifactCapture(g, source, rev)
	check(e)
	check(db.ConfirmCoordinatorWorkspaceArtifactCapture(g, w, capture, &WorkspaceCaptureObservation{Worker: source.Worker, TurnID: fixtureInterruptTurn}))
	review, e := db.CoordinatorAdmitTaskWithProfile(g, "review", strings.Repeat("Inspect fixture. ", 29), IndependentReviewGate, core.RoleReviewer, nil, "", pin(core.RoleReviewer))
	check(e)
	snapshot, e := db.CoordinatorReserveCaptureSnapshot(g, "snapshot", w.ID, review.ID)
	check(e)
	snapshot, e = db.TransitionWorkspace(snapshot, "PROVISIONING", "", "")
	check(e)
	snapshot, e = db.RecordRevisionSnapshotDirectory(snapshot, "fixture-identity")
	check(e)
	snapshot, e = db.TransitionWorkspace(snapshot, "READY", snapshot.AdminID, "")
	check(e)
	first, e := db.ReserveFreshSnapshotReviewer(g, "first-review", snapshot.ID, review.ID, review.Version)
	check(e)
	const reviewer1, reviewer2 = "23456781-abcd-7abc-8abc-123456789abc", "34567812-abcd-7abc-8abc-123456789abc"
	failed, _ := run(first, review.ID, review.Version, reviewer1, IndependentReviewGate, "FAIL", "Read-only source access was unavailable.")
	state, e := db.CaptureReviewSettlementTarget(g, first.ID, failed, true)
	check(e)
	report, e := db.CoordinatorNativeReviewArtifact(g, review.ID, failed)
	check(e)

	in := ReviewRepairInput{TaskID: review.ID, ExpectedVersion: report.Version, EvidenceID: failed, SHA256: report.SHA256, Revision: rev, Reason: "Supply the exact source", ReservationID: first.ID, SnapshotID: snapshot.ID, InspectionText: contents}
	apply := func(in ReviewRepairInput, turn string) (ReviewRepair, error) {
		return db.AuthorizeReviewRepairWithLockHeld(g, in, func(NativeWorkerReservation) (string, error) { return turn, nil }, func() error { return nil })
	}
	if _, e := apply(in, fixtureInterruptTurn); e == nil {
		t.Fatal("accepted unsettled turn")
	}
	check(db.RecordCaptureReviewSettlement(g, state, fixtureInterruptTurn))
	prior := g
	g.Version++
	tx, e := db.db.Begin()
	check(e)
	check(writeCoordinatorGrant(tx, g, "COORDINATOR_GRANT_ISSUED", "fixture replacement on the exact same runtime"))
	check(tx.Commit())
	if _, e := db.AuthorizeReviewRepairWithLockHeld(prior, in, func(NativeWorkerReservation) (string, error) {
		t.Fatal("displaced grant reached native observation")
		return "", nil
	}, func() error { return nil }); e == nil {
		t.Fatal("displaced grant authorized access retry")
	}
	wrong := in
	wrong.InspectionText += "changed"
	if _, e := apply(wrong, fixtureInterruptTurn); e == nil {
		t.Fatal("accepted changed bytes")
	}
	if _, e := apply(in, workerFixtureUUID); e == nil {
		t.Fatal("accepted wrong turn")
	}
	retry, e := apply(in, fixtureInterruptTurn)
	if e != nil || retry.State != core.Ready {
		t.Fatalf("retry: %+v, %v", retry, e)
	}
	_, e = db.db.Exec("CREATE UNIQUE INDEX legacy_native_task_repairs_task ON native_task_repairs(task_id)")
	check(e)
	f.reopen(t)
	db = f.db
	old, e := db.CoordinatorNativeReviewArtifact(g, review.ID, failed)
	if e != nil || old.Text != report.Text || old.DecisionState != "ACCESS_RETRIED_REVIEW_CLAIM" {
		t.Fatalf("history: %+v, %v", old, e)
	}
	items, _, e := db.CoordinatorNativeAssignmentInventory(context.Background(), g)
	check(e)
	if len(items) != 2 || !items[0].ArchiveRequired && !items[1].ArchiveRequired {
		t.Fatalf("old reviewer archive not discoverable: %+v", items)
	}
	if _, e := db.ReserveFreshSnapshotReviewer(g, "before-archive", snapshot.ID, review.ID, retry.Version); e == nil {
		t.Fatal("reused unarchived snapshot")
	}
	reserved, e := db.ReserveSnapshotReviewerArchive(g, first.ID, false)
	if e != nil || !reserved {
		t.Fatalf("archive: %t, %v", reserved, e)
	}
	check(db.FinishSnapshotReviewerArchive(g, first.ID))
	second, e := db.ReserveFreshSnapshotReviewer(g, "replacement", snapshot.ID, review.ID, retry.Version)
	check(e)
	secondFailure, directive := run(second, review.ID, retry.Version, reviewer2, IndependentReviewGate, "FAIL", "The older worker omitted the inspection field.")
	if len(directive) > 2000 || !strings.Contains(directive, "Captured file data (JSON string): "+Marshal(contents)) {
		t.Fatal("inspection data missing from launch brief")
	}
	secondReport, e := db.CoordinatorNativeReviewArtifact(g, review.ID, secondFailure)
	check(e)
	state, e = db.CaptureReviewSettlementTarget(g, second.ID, secondFailure, true)
	check(e)
	check(db.RecordCaptureReviewSettlement(g, state, fixtureInterruptTurn))
	in.ExpectedVersion, in.EvidenceID, in.SHA256, in.ReservationID = secondReport.Version, secondFailure, secondReport.SHA256, second.ID
	if _, e := apply(in, fixtureInterruptTurn); e == nil {
		t.Fatal("ordinary retry exceeded its budget")
	}
	in.FinalAccessRetry = true
	in.FinalEvidence = Marshal(map[string]string{"fixture.go": contents, "fixture_test.go": strings.Repeat("x", 600)})
	final, e := apply(in, fixtureInterruptTurn)
	check(e)
	reserved, e = db.ReserveSnapshotReviewerArchive(g, second.ID, false)
	if e != nil || !reserved {
		t.Fatalf("second archive: %t, %v", reserved, e)
	}
	check(db.FinishSnapshotReviewerArchive(g, second.ID))
	third, e := db.ReserveFreshSnapshotReviewer(g, "final-review", snapshot.ID, review.ID, final.Version)
	check(e)
	passing, finalDirective := run(third, review.ID, final.Version, "45678123-abcd-7abc-8abc-123456789abc", IndependentReviewGate, "PASS", "Inspected the exact file independently.")
	if len(finalDirective) > 2000 || !strings.Contains(finalDirective, in.FinalEvidence) {
		t.Fatal("final inspection files were lost")
	}
	result, e := db.CoordinatorNativeReviewArtifact(g, review.ID, passing)
	if e != nil || result.DecisionState != "AWAITING_OPERATOR_ATTESTATION" {
		t.Fatalf("replacement report: %+v, %v", result, e)
	}
	const attester = "fixture-attester"
	check(db.EnrollSessionForProjectRole(attester, g.ProjectID, core.RoleReviewer))
	proof := ReviewAttestation{ArtifactID: passing, Revision: rev, ReviewerSessionID: attester, Explanation: "Independently inspected the exact fixture.", UseSubmittedArtifact: true}
	accept := func() error {
		return db.AcceptReviewed(g.ProjectID, review.ID, result.Version, passing, result.SHA256, proof, func() error { return nil })
	}
	if e := accept(); e == nil {
		t.Fatal("accepted before native settlement")
	}
	state, e = db.CaptureReviewSettlementTarget(g, third.ID, passing, false)
	check(e)
	check(db.RecordCaptureReviewSettlement(g, state, fixtureInterruptTurn))
	check(accept())
	old, e = db.CoordinatorNativeReviewArtifact(g, review.ID, failed)
	if e != nil || old.ClaimOutcome != "FAIL" || old.AttestedRevision != "" {
		t.Fatalf("acceptance rewrote failed evidence: %+v, %v", old, e)
	}
}
