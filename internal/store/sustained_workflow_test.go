package store

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

// This fixture drives the public local control contracts. Its worker turns,
// native receipts, interruption, and operator attestation are all simulated.
func TestSustainedWorkflowSimulatedRuntime(t *testing.T) {
	const project = "sustained-fixture"
	const coordinator = "fixture-coordinator"
	const replacement = "fixture-implementation-replacement"
	path := filepath.Join(t.TempDir(), "sustained.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if db != nil {
			db.Close()
		}
	}()

	roles := []string{core.RoleImplementation, core.RoleSecurity, core.RoleReviewer}
	workers := map[string]string{
		core.RoleImplementation: "fixture-implementation",
		core.RoleSecurity:       "fixture-security",
		core.RoleReviewer:       "fixture-reviewer",
	}
	for role, worker := range workers {
		if err := db.EnrollSessionForProjectRole(worker, project, role); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.EnrollSessionForProjectRole(replacement, project, core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProject(coordinator, project); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetProjectConcurrency(project, 1, 3); err != nil {
		t.Fatal(err)
	}
	mission := core.Mission{ProjectID: project, MissionID: "fixture-mission", Objective: "Integrate three isolated fixture workstreams",
		Authority: "operator-fixture", PolicyVersion: 1}
	var lanes [3][3]core.Task
	var tasks []core.Task
	byID := map[string]core.Task{}
	admit := func(task core.Task) {
		t.Helper()
		if err := db.Admit(mission, task); err != nil {
			t.Fatal(err)
		}
		tasks = append(tasks, task)
		byID[task.ID] = task
	}
	for lane, role := range roles {
		for step := range lanes[lane] {
			task := core.Task{ID: fmt.Sprintf("%s-%d", role, step+1), MissionID: mission.MissionID,
				Objective: fmt.Sprintf("Perform fixture work for %s step %d", role, step+1), Version: 1,
				RequiredGate: "TEST", RequiredRole: role}
			if step > 0 {
				task.Dependencies = []string{lanes[lane][step-1].ID}
			}
			lanes[lane][step] = task
			admit(task)
		}
	}
	final := core.Task{ID: "integrate", MissionID: mission.MissionID, Objective: "Integrate the three fixture lanes and verify the result",
		Version: 1, RequiredGate: IndependentReviewGate, RequiredRole: core.RoleImplementation,
		Dependencies: []string{lanes[0][2].ID, lanes[1][2].ID, lanes[2][2].ID}}
	admit(final)

	type taskObservation struct {
		state   string
		version int
	}
	last := map[string]taskObservation{}
	transitions := map[string]int{}
	observe := func() {
		t.Helper()
		for _, task := range tasks {
			status, err := db.StatusForProject(task.ID, project)
			if err != nil {
				t.Fatal(err)
			}
			current := taskObservation{state: status["state"].(string), version: status["version"].(int)}
			if previous, seen := last[task.ID]; seen && current != previous {
				if current.state == previous.state || current.version != previous.version+1 {
					t.Fatalf("task %s skipped or duplicated a transition: %+v → %+v", task.ID, previous, current)
				}
				transitions[previous.state+"→"+current.state]++
			}
			last[task.ID] = current
		}
	}
	observe()
	for _, task := range tasks {
		want := core.Ready
		if len(task.Dependencies) != 0 {
			want = core.Pending
		}
		if last[task.ID] != (taskObservation{state: want, version: 1}) {
			t.Fatalf("initial task projection for %s = %+v", task.ID, last[task.ID])
		}
	}

	decisions, attempts, handoffs := 0, 0, 0
	interrupted := lanes[0][0]
	active := map[string]core.Assignment{}
	outboxIDs := map[string]bool{}
	decide := func(want string) map[string]any {
		t.Helper()
		decisions++
		decision, err := db.ContinueNativeMission(project, mission.MissionID, fmt.Sprintf("fixture-continuation-%d", decisions), coordinator)
		if err != nil || decision["action"] != want || (decision["mission_state"] == core.MissionCompleted) != (want == "COMPLETE") {
			t.Fatalf("decision %d = %+v, %v; expected %s", decisions, decision, err, want)
		}
		return decision
	}
	start := func(wantTaskID string) core.Assignment {
		t.Helper()
		decision := decide("DISPATCH")
		taskID, _ := decision["task_id"].(string)
		task, known := byID[taskID]
		if !known || (wantTaskID != "" && taskID != wantTaskID) || active[taskID].ID != "" || last[taskID].state != core.Ready ||
			decision["task_version"] != last[taskID].version || decision["required_role"] != task.RequiredRole {
			t.Fatalf("invalid fixture dispatch decision: %+v, expected task %s", decision, wantTaskID)
		}
		attempts++
		worker := workers[task.RequiredRole]
		request := fmt.Sprintf("fixture-dispatch-%d", attempts)
		cooperative := taskID == interrupted.ID && last[task.ID].version == 1
		var a core.Assignment
		var outbox string
		var err error
		if cooperative {
			a, err = db.ClaimIdempotentForProject(task.ID, project, worker, last[task.ID].version, request)
		} else {
			a, outbox, _, err = db.ClaimAndQueueTaskDirective(task.ID, worker, project, last[task.ID].version, request)
		}
		if err != nil || a.SessionID != worker || (!cooperative && outbox == "") || outboxIDs[outbox] {
			t.Fatalf("fixture assignment or outbox conflict: %+v/%q, %v", a, outbox, err)
		}
		active[task.ID] = a
		observe()
		if last[task.ID].state != core.Assigned {
			t.Fatalf("task %s was not assigned", task.ID)
		}
		if cooperative {
			return a
		}
		outboxIDs[outbox] = true
		queued := fmt.Sprintf("fixture-native-message-%d", attempts)
		if err := db.SetOutboxSubmittedUnknown(outbox, queued); err != nil {
			t.Fatal(err)
		}
		readback, err := db.DirectiveStatus(project, a, outbox)
		if err != nil || readback["queued_message_id"] != queued {
			t.Fatalf("fixture queue readback = %+v, %v", readback, err)
		}
		if _, err := db.AcknowledgeDirectiveDelivery(project, a.TaskID, a.ID, a.Generation, a.SessionID, outbox,
			readback["queued_message_id"], "sha256:simulated-receipt", fmt.Sprintf("fixture-ack-%d", attempts)); err != nil {
			t.Fatal(err)
		}
		return a
	}
	handoff := func(task core.Task) string {
		t.Helper()
		a := active[task.ID]
		if _, err := db.CheckpointForSession(project, a, `{"fixture":"simulated worker turn finished"}`); err != nil {
			t.Fatal(err)
		}
		observe()
		if last[task.ID].state != core.Verifying {
			t.Fatalf("task %s did not reach verification", task.ID)
		}
		handoffs++
		digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(fmt.Sprintf("simulated validated result for %s generation %d", task.ID, a.Generation))))
		if task.RequiredGate == IndependentReviewGate {
			evidence, assurance, err := db.SubmitWorkerEvidence(project, a, task.RequiredGate, "OBSERVED", "PASS", digest)
			if err != nil || assurance != "CLAIM" {
				t.Fatalf("protected review worker evidence = %q/%s, %v", evidence, assurance, err)
			}
			return evidence
		}
		// The fixture drives a trusted, deterministic local validation result for
		// ordinary tasks. Worker declarations cannot grant fixture acceptance.
		evidence, err := db.SubmitEvidence(a, task.RequiredGate, "OBSERVED", digest)
		if err != nil {
			t.Fatal(err)
		}
		return evidence
	}
	finish := func(task core.Task) {
		t.Helper()
		evidence := handoff(task)
		if err := db.AcceptForSession(project, active[task.ID], evidence); err != nil {
			t.Fatal(err)
		}
		delete(active, task.ID)
		observe()
		if last[task.ID].state != core.Accepted {
			t.Fatalf("task %s did not persist acceptance", task.ID)
		}
	}
	for range roles {
		start("")
	}
	if snapshot, err := db.ProjectSnapshot(project); err != nil || len(snapshot.Assignments.Items) != 3 || snapshot.TaskStates[core.Assigned] != 3 {
		t.Fatalf("three lanes did not own independent outstanding work: %+v, %v", snapshot.Assignments, err)
	}
	decide("WAIT")

	old := active[interrupted.ID]
	if err := db.RetireSession(project, old.SessionID); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	observe()
	if snapshot, err := db.ProjectSnapshot(project); err != nil || len(snapshot.Assignments.Items) != 3 || last[interrupted.ID].state != core.Assigned {
		t.Fatalf("reopen lost outstanding ownership: %+v, %v", snapshot.Assignments, err)
	}
	if _, _, _, err := db.ClaimAndQueueTaskDirective(interrupted.ID, replacement, project, last[interrupted.ID].version, "duplicate-before-recovery"); err == nil {
		t.Fatal("replacement claimed work before the interrupted ownership was reconciled")
	}
	finish(lanes[1][0])
	start(lanes[1][1].ID)
	finish(lanes[2][0])
	start(lanes[2][1].ID)
	if last[interrupted.ID].state != core.Assigned {
		t.Fatal("independent progress changed interrupted task ownership")
	}
	recovery, err := db.RecoverStaleAssignment(project, interrupted.ID, old.Generation, "operator confirms stopped writer in the simulated fixture")
	if err != nil || recovery["assignment_state"] != "QUARANTINED" || recovery["state"] != core.Ready || recovery["unknown_outbox"] != 0 {
		t.Fatalf("fixture recovery = %+v, %v", recovery, err)
	}
	delete(active, interrupted.ID)
	observe()
	workers[core.RoleImplementation] = replacement
	newOwner := start(interrupted.ID)
	if newOwner.ID == old.ID || newOwner.Generation != old.Generation+1 || newOwner.SessionID != replacement {
		t.Fatalf("replacement did not acquire a distinct generation: %+v → %+v", old, newOwner)
	}
	if _, err := db.CheckpointForSession(project, old, "stale fixture checkpoint"); err == nil {
		t.Fatal("old generation retained write authority")
	}
	if _, err := db.RecoverStaleAssignment(project, interrupted.ID, old.Generation, "fixture replay"); err == nil {
		t.Fatal("old recovery displaced the replacement owner")
	}
	finish(interrupted)
	start(lanes[0][1].ID)
	finish(lanes[1][1])
	start(lanes[1][2].ID)
	finish(lanes[2][1])
	start(lanes[2][2].ID)
	finish(lanes[0][1])
	start(lanes[0][2].ID)
	finish(lanes[1][2])
	finish(lanes[2][2])
	decide("WAIT")
	finish(lanes[0][2])
	finalAssignment := start(final.ID)
	evidence := handoff(final)
	if err := db.AcceptForSession(project, finalAssignment, evidence); err == nil {
		t.Fatal("protected review accepted a simulated worker's own claim")
	}
	decide("WAIT")

	reviewArtifact := []byte("Simulated independent reviewer report for the isolated fixture\n")
	reviewRoot := t.TempDir()
	const artifactName = "review.txt"
	if err := os.WriteFile(filepath.Join(reviewRoot, artifactName), reviewArtifact, 0600); err != nil {
		t.Fatal(err)
	}
	sha := fmt.Sprintf("%x", sha256.Sum256(reviewArtifact))
	registered, err := db.RegisterReviewedArtifact(project, final.ID, reviewRoot, artifactName, sha)
	if err != nil {
		t.Fatal(err)
	}
	review := ReviewAttestation{Revision: strings.Repeat("a", 40), ArtifactID: registered["artifact_id"].(string),
		ReviewerSessionID: workers[core.RoleReviewer], Explanation: "operator-attested simulated reviewer result"}
	operatorApprovals := 0
	if err := db.AcceptReviewed(project, final.ID, last[final.ID].version, evidence, sha, review, func() error {
		operatorApprovals++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	delete(active, final.ID)
	observe()
	decide("COMPLETE")
	snapshot, err := db.ProjectSnapshot(project)
	if err != nil || len(snapshot.Assignments.Items) != 0 || !reflect.DeepEqual(snapshot.TaskStates, map[string]int{core.Accepted: 10}) {
		t.Fatalf("terminal projection retained outstanding work: %+v, %v", snapshot, err)
	}
	wantTransitions := map[string]int{
		"READY→ASSIGNED": 11, "ASSIGNED→VERIFYING": 10, "VERIFYING→ACCEPTED": 10, "PENDING→READY": 7, "ASSIGNED→READY": 1,
	}
	if !reflect.DeepEqual(transitions, wantTransitions) || attempts != 11 || len(outboxIDs) != 10 || decisions != 15 || handoffs != 10 || operatorApprovals != 1 {
		t.Fatalf("unexpected measured fixture results: transitions=%+v attempts=%d directives=%d decisions=%d handoffs=%d approvals=%d",
			transitions, attempts, len(outboxIDs), decisions, handoffs, operatorApprovals)
	}
	t.Logf("SIMULATED RUNTIME: 39 observed task state transitions %+v; 15 reconciliation decisions; 11 assignments (10 unique native directive intents and 1 cooperative interruption); 10 handoffs; 1 fixture restart", transitions)
	t.Log("After setup, 3 simulated operator-authority actions (retire, recover confirmed-stopped writer, accept attested review); 0 routine human activations; 0 native calls. Scenario L still needs real runtime evidence.")
}
