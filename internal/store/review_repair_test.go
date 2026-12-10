package store

import (
	"errors"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestReviewRepairPreservesEvidenceAndRequiresFreshIndependentAcceptance(t *testing.T) {
	f := newWorkerHoldFixture(t)
	grant := f.grant
	const replaced = "12345678-abcd-7abc-8abc-123456789abc"
	const replacement = "34567812-abcd-7abc-8abc-123456789abc"
	const attester = "independent-attester"
	first := f.provision(t, "original", replaced, core.RoleReviewer)
	nextWorker := f.provision(t, "replacement", replacement, core.RoleReviewer)
	if err := f.db.EnrollSessionForProjectRole(attester, grant.ProjectID, core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	review := TeamStage{ID: "edit", Objective: "Review the documentation", Role: core.RoleReviewer, Gate: IndependentReviewGate, MaxReviewRepairs: 1}
	dependent := TeamStage{ID: "publish", Objective: "Prepare final document", Role: core.RoleReviewer, Gate: IndependentReviewGate, Prerequisites: []string{"edit"}}
	invalid := review
	invalid.MaxReviewRepairs = 2
	if _, err := f.db.CoordinatorPublishTeamDefinition(grant, "invalid", 0, []TeamStage{invalid}); err == nil {
		t.Fatal("unimplemented repair budget was published")
	}
	if _, err := f.db.CoordinatorPublishTeamDefinition(grant, "docs", 0, []TeamStage{review, dependent}); err != nil {
		t.Fatal(err)
	}
	team, err := f.db.CoordinatorInstantiateTeam(grant, "docs", TeamInstanceInput{
		Name: "docs", DefinitionName: "docs", DefinitionVersion: 1, Objective: "Review the exact draft",
	})
	if err != nil {
		t.Fatal(err)
	}
	stage := team.Stages[0]
	claim := func(session string, version int, request string) (core.Assignment, string) {
		t.Helper()
		a, outbox, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(grant, stage.TaskID, session, version, request)
		if err != nil {
			t.Fatal(err)
		}
		return a, outbox
	}
	handoff := func(a core.Assignment, outbox, text string) NativeReviewArtifact {
		t.Helper()
		queue := "queue-" + outbox
		if err := f.db.SetOutboxSubmittedUnknown(outbox, queue); err != nil {
			t.Fatal(err)
		}
		result, err := f.db.CompleteNativeHandoff(NativeHandoff{ProjectID: grant.ProjectID, Assignment: a, OutboxID: outbox,
			QueueID: queue, Receipt: "sha256:fixture", Payload: "Editorial review ready", Kind: IndependentReviewGate, Outcome: "PASS", ReviewText: text})
		if err != nil {
			t.Fatal(err)
		}
		artifact, err := f.db.CoordinatorNativeReviewArtifact(grant, a.TaskID, result["evidence_id"])
		if err != nil {
			t.Fatal(err)
		}
		return artifact
	}
	firstAssignment, outbox := claim(replaced, stage.Version, "first")
	preview := handoff(firstAssignment, outbox, "A report without source references")
	input := ReviewRepairInput{TaskID: stage.TaskID, ExpectedVersion: preview.Version, EvidenceID: preview.EvidenceID,
		SHA256: preview.SHA256, Revision: strings.Repeat("a", 40), Reviewer: attester, Reason: "Record the source references", ReservationID: first.ID}
	observe := func(worker NativeWorkerReservation) (string, error) {
		if worker.ID != first.ID || worker.NativeSessionID != replaced {
			t.Fatalf("wrong worker observed: %+v", worker)
		}
		return "fixture-terminal-turn", nil
	}
	confirmed := func() error { return nil }
	repair := func(input ReviewRepairInput, observe func(NativeWorkerReservation) (string, error), confirm func() error) (ReviewRepair, error) {
		t.Helper()
		var result ReviewRepair
		err := f.db.WithDispatchLock(func() error {
			var err error
			result, err = f.db.AuthorizeReviewRepairWithLockHeld(grant, input, observe, confirm)
			return err
		})
		return result, err
	}
	wrong := input
	wrong.Reviewer = replaced
	if _, err := repair(wrong, observe, confirmed); err == nil {
		t.Fatal("worker independently rejected its own handoff")
	}
	drift := errors.New("reviewed revision moved")
	if _, err := repair(input, observe, func() error { return drift }); !errors.Is(err, drift) {
		t.Fatalf("unconfirmed revision: %v", err)
	}
	busy := errors.New("native reviewer is still working")
	if _, err := repair(input, func(NativeWorkerReservation) (string, error) { return "", busy }, confirmed); !errors.Is(err, busy) {
		t.Fatalf("unconfirmed quiescence: %v", err)
	}
	disposition, err := repair(input, observe, confirmed)
	if err != nil || disposition.State != core.Ready || disposition.Generation != firstAssignment.Generation || disposition.OutboxID != outbox {
		t.Fatalf("review repair: %+v, %v", disposition, err)
	}
	f.reopen(t)
	if _, enrollment, err := f.db.CoordinatorNativeWorker(grant, first.ID); err != nil || enrollment != core.SessionRetired {
		t.Fatalf("prior reviewer remained eligible: %q, %v", enrollment, err)
	}
	if err := verifyNativeReviewArtifacts(f.db.db); err != nil {
		t.Fatal(err)
	}
	if err := f.db.EnrollSessionForProjectRole(replaced, grant.ProjectID, core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	pool, err := f.db.UnassignedBoundNativeWorkersForTask(grant, core.RoleReviewer, stage.TaskID)
	if err != nil || len(pool) != 1 || pool[0] != replacement {
		t.Fatalf("repair selection reused original reviewer after re-enrollment: %v, %v", pool, err)
	}
	if _, _, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(grant, stage.TaskID, replaced, disposition.Version, "old-reviewer"); err == nil {
		t.Fatal("re-enrollment allowed original reviewer to claim the repair")
	}
	peerTask := f.admitReview(t, "peer-review")
	priority, err := f.db.CoordinatorSetTaskPriority(grant, stage.TaskID, disposition.Version, 4)
	if err != nil {
		t.Fatal(err)
	}
	pools, err := f.db.MissionRuntimePools(grant, "independent-route")
	if err != nil || len(pools) != 2 || len(pools[0]) != 1 || pools[0][0] != replacement || len(pools[1]) != 2 {
		t.Fatalf("unavailable repair target could block an independent reviewer: %+v, %v", pools, err)
	}
	peerDecision, err := f.db.ContinueDelegatedNativeMissionWithProbe(grant, "select-peer", func(pool []string) (string, string, error) {
		if len(pool) == 1 && pool[0] == replacement {
			return "", "WAITING_ON_APPROVAL", nil
		}
		return replaced, "", nil
	})
	if err != nil || peerDecision["task_id"] != peerTask.ID || peerDecision["target_session"] != replaced {
		t.Fatalf("independent reviewer was not selected while the repair waited: %+v, %v", peerDecision, err)
	}
	peerState, err := f.db.StatusForProject(peerTask.ID, grant.ProjectID)
	if err != nil || peerState["state"] != core.Ready {
		t.Fatalf("peer work became blocked: %+v, %v", peerState, err)
	}
	second, secondOutbox := claim(replacement, priority["version"].(int), "replacement")
	if second.Generation != firstAssignment.Generation+1 || secondOutbox == outbox {
		t.Fatalf("repair re-used assignment or outbox: %+v, %s", second, secondOutbox)
	}
	failObserve := func(NativeWorkerReservation) (string, error) {
		t.Fatal("replay triggered another native observation")
		return "", nil
	}
	if replay, err := repair(input, failObserve, confirmed); err != nil || replay != disposition {
		t.Fatalf("disposition did not replay: %+v, %v", replay, err)
	}
	wrong = input
	wrong.Reason = "Different review"
	if _, err := repair(wrong, failObserve, confirmed); err == nil {
		t.Fatal("changed disposition replay succeeded")
	}
	view, err := f.db.DirectiveStatusForWorker(grant.ProjectID, second, secondOutbox)
	if err != nil {
		t.Fatal(err)
	}
	context := view["task_context"].(DirectiveTaskContext)
	if context.ReviewRepair == nil || context.ReviewRepair.Reason != input.Reason || context.ReviewRepair.SHA256 != input.SHA256 {
		t.Fatalf("repair worker did not recover the rejection scope: %+v", context)
	}
	state, err := f.db.StatusForProject(team.Stages[1].TaskID, grant.ProjectID)
	if err != nil || state["state"] != core.Pending {
		t.Fatalf("dependent released before fresh acceptance: %+v, %v", state, err)
	}
	revised := handoff(second, secondOutbox, "A report with exact source references")
	repeat := input
	repeat.ExpectedVersion, repeat.EvidenceID, repeat.SHA256 = revised.Version, revised.EvidenceID, revised.SHA256
	repeat.ReservationID = nextWorker.ID
	if _, err := repair(repeat, failObserve, confirmed); err == nil {
		t.Fatal("the workflow exceeded its repair budget")
	}
	proof := ReviewAttestation{ArtifactID: revised.EvidenceID, Revision: input.Revision, ReviewerSessionID: attester,
		Explanation: "Verified the revised sources", UseSubmittedArtifact: true}
	substitute := proof
	substitute.UseSubmittedArtifact = false
	if err := f.db.AcceptReviewed(grant.ProjectID, stage.TaskID, revised.Version, revised.EvidenceID, revised.SHA256, substitute, confirmed); err == nil ||
		!strings.Contains(err.Error(), "changed submitted artifact") {
		t.Fatalf("unrelated file-backed artifact could substitute for replacement report: %v", err)
	}
	if err := f.db.AcceptReviewed(grant.ProjectID, stage.TaskID, revised.Version, revised.EvidenceID, preview.SHA256, proof, confirmed); err == nil ||
		!strings.Contains(err.Error(), "changed submitted artifact") {
		t.Fatalf("rejected hash could be approved: %v", err)
	}
	if err := f.db.AcceptReviewed(grant.ProjectID, stage.TaskID, revised.Version, revised.EvidenceID, revised.SHA256, proof, confirmed); err != nil {
		t.Fatal(err)
	}
	state, err = f.db.StatusForProject(team.Stages[1].TaskID, grant.ProjectID)
	if err != nil || state["state"] != core.Ready {
		t.Fatalf("dependents did not release after fresh review: %+v, %v", state, err)
	}
}
