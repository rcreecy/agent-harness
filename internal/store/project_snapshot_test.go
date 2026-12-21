package store

import (
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/observe"
)

func TestProjectSnapshotScopesDeliveryAndReportsHookCoverage(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, project := range []string{"alpha", "beta"} {
		_, task, err := s.AdmitProjectTask(project, "queued task", "TEST")
		if err != nil {
			t.Fatal(err)
		}
		worker := project + "-coordinator"
		if err := s.EnrollSessionForProject(worker, project); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := s.ClaimAndQueueTaskDirective(task.ID, worker, project, task.Version, "queue"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.RecordObservation(observe.Event{ProjectID: project, SessionID: worker, InstanceID: project,
			DedupeKey: "native-observation", EventName: "UserPromptSubmit", Coverage: "observed_metadata_only"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`INSERT INTO outbox(id,kind,payload,state,created_at)
		VALUES('unbound','TASK_DIRECTIVE','not a valid payload','UNKNOWN','2026-12-09T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	for n := range 51 {
		if _, _, err := s.RecordObservation(observe.Event{ProjectID: "beta", SessionID: "beta-coordinator", InstanceID: "beta",
			DedupeKey: fmt.Sprintf("newer-%d", n), EventName: "Stop", Coverage: "observed_metadata_only"}); err != nil {
			t.Fatal(err)
		}
	}
	view, err := s.ProjectSnapshot("alpha")
	if err != nil || view.NativeDelivery.Status != "PARTIAL" || !reflect.DeepEqual(view.NativeDelivery.States, map[string]int{"PENDING": 1}) {
		t.Fatalf("incorrect delivery scope: %+v, %v", view.NativeDelivery, err)
	}
	if view.HookObservation.Coverage != "observed_metadata_only" || view.HookObservation.EventName != "UserPromptSubmit" ||
		view.HookObservation.RecordedAt == "" || strings.Contains(Marshal(view.HookObservation), "coordinator") {
		t.Fatalf("incorrect hook coverage: %+v", view.HookObservation)
	}
	unknown, err := s.ProjectSnapshot("other")
	if err != nil || unknown.HookObservation.Coverage != "UNKNOWN" || len(unknown.NativeDelivery.States) != 0 {
		t.Fatalf("unobserved project received unrelated metadata: %+v, %v", unknown, err)
	}
}

func TestProjectSnapshotRecoversScopedStateAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	mission, task, err := s.AdmitProjectTask("project", "visible objective", "GATE")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnrollSessionForProject("project-coordinator", "project"); err != nil {
		t.Fatal(err)
	}
	assignment, err := s.Claim(task.ID, "project-coordinator", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Checkpoint(assignment, `{"private":"checkpoint sentinel"}`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AdmitProjectTask("other-project", "other objective sentinel", "OTHER-GATE"); err != nil {
		t.Fatal(err)
	}
	if err := s.EnrollSessionForProject("other session sentinel", "other-project"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE events SET payload='event payload sentinel', created_at=CASE kind
		WHEN 'CHECKPOINT_HANDOFF' THEN '2026-12-09T00:00:00.11Z'
		WHEN 'TASK_CLAIMED' THEN '2026-12-09T00:00:00.1Z'
		ELSE '2026-12-09T00:00:00Z' END WHERE task_id=?`, task.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.PauseDispatch(); err != nil {
		t.Fatal(err)
	}
	before, err := s.ProjectSnapshot("project")
	if err != nil {
		t.Fatal(err)
	}
	if before.DispatchMode != "PAUSED" || !reflect.DeepEqual(before.TaskStates, map[string]int{core.Verifying: 1}) {
		t.Fatalf("unexpected dispatch or task state: %+v", before)
	}
	if len(before.Missions.Items) != 1 || before.Missions.Items[0].ID != mission.MissionID ||
		len(before.Tasks.Items) != 1 || before.Tasks.Items[0].ID != task.ID ||
		len(before.Assignments.Items) != 1 || before.Assignments.Items[0].ID != assignment.ID ||
		before.Assignments.Items[0].SessionID != "project-coordinator" ||
		len(before.Sessions.Items) != 1 || before.Sessions.Items[0].ID != "project-coordinator" {
		t.Fatalf("project recovery records are missing or unscoped: %+v", before)
	}
	if len(before.Events.Items) != 3 || before.Events.Items[0].Kind != "CHECKPOINT_HANDOFF" {
		t.Fatalf("expected a recent scoped task timeline: %+v", before.Events)
	}
	encoded := Marshal(before)
	for _, forbidden := range []string{"sentinel", "other-project", `"authority"`, `"payload"`} {
		if strings.Contains(encoded, forbidden) {
			t.Fatalf("snapshot included unrelated or private data: %q", forbidden)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	readOnly, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer readOnly.Close()
	after, err := readOnly.ProjectSnapshot("project")
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("read-only restart changed the recovery view: %+v, %v", after, err)
	}
}

func TestProjectSnapshotShowsAcceptanceDecisionAndCurrentBlocker(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const project = "project"
	mission, acceptedTask, err := s.AdmitProjectTask(project, "artifact check", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	_, blockedTask, err := s.AdmitTaskForMission(project, mission.MissionID, "blocked branch", "TEST", core.RoleCoordinator, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.BlockTask(project, blockedTask.ID, 1, "DEPENDENCY", "internal detail", "operator verifies prerequisite"); err != nil {
		t.Fatal(err)
	}
	if err := s.EnrollSessionForProject("coordinator", project); err != nil {
		t.Fatal(err)
	}
	a, err := s.Claim(acceptedTask.ID, "coordinator", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Checkpoint(a, `{}`); err != nil {
		t.Fatal(err)
	}
	winner, err := s.SubmitEvidence(a, "TEST", "OBSERVED", "sha256:chosen-evidence")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SubmitEvidence(a, "TEST", "OBSERVED", "sha256:other-evidence"); err != nil {
		t.Fatal(err)
	}
	if err := s.Accept(a, winner); err != nil {
		t.Fatal(err)
	}
	const admission = "2026-12-16T12:00:00Z"
	const decision = "2026-12-16T12:00:01.234Z"
	if _, err := s.db.Exec(`UPDATE tasks SET created_at=? WHERE id=?`, admission, acceptedTask.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE events SET created_at=? WHERE kind='TASK_ACCEPTED' AND task_id=?`, decision, acceptedTask.ID); err != nil {
		t.Fatal(err)
	}
	view, err := s.ProjectSnapshot(project)
	if err != nil || len(view.Tasks.Items) != 2 {
		t.Fatalf("missing task snapshot: %+v, %v", view, err)
	}
	tasks := map[string]taskSnapshot{}
	for _, task := range view.Tasks.Items {
		tasks[task.ID] = task
	}
	accepted := tasks[acceptedTask.ID].Acceptance
	if accepted == nil || accepted.Status != "RECORDED" || accepted.EvidenceID != winner || accepted.Assurance != "OBSERVED" || accepted.Source != "LOCAL" {
		t.Fatalf("missing or inaccurate acceptance evidence: %+v", accepted)
	}
	blocker := tasks[blockedTask.ID].Blocker
	if blocker == nil || blocker.Cause != "DEPENDENCY" || blocker.UnblockCondition != "operator verifies prerequisite" ||
		strings.Contains(Marshal(view), "internal detail") {
		t.Fatalf("blocker readback lost needed fields or exposed detail: %+v", blocker)
	}
	_, otherTask, err := s.AdmitProjectTask(project, "separate mission", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.BlockTask(project, otherTask.ID, 1, "FOREIGN", "foreign detail", "foreign release"); err != nil {
		t.Fatal(err)
	}
	condition := strings.Repeat("é", taskBlockerConditionBytes/2)
	if _, err := s.db.Exec(`UPDATE task_blockers SET unblock_condition=? WHERE task_id=?`, condition, blockedTask.ID); err != nil {
		t.Fatal(err)
	}
	grant, err := s.IssueCoordinatorGrant(project, mission.MissionID, "coordinator", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnrollSessionForProject("replacement", project); err != nil {
		t.Fatal(err)
	}
	replacement, err := s.IssueCoordinatorGrant(project, mission.MissionID, "replacement", grant.Version, 1)
	if err != nil {
		t.Fatal(err)
	}
	open, err := s.RecordFinding(project, blockedTask.ID, "blocked-revision", "must be resolved", "P1", "high")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordFinding(project, otherTask.ID, "other-revision", "separate mission", "P0", "high"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinatorMissionProgress(grant); err == nil {
		t.Fatal("displaced coordinator retained mission progress access")
	}
	progress, err := s.CoordinatorMissionProgress(replacement)
	if err != nil || progress.CompletionState != "WORK_REMAINS" || len(progress.AcceptedTasks.Items) != 1 || progress.AcceptedTasks.Items[0].Acceptance.EvidenceID != winner ||
		progress.TaskStates[core.Accepted] != 1 || progress.TaskStates[core.Blocked] != 1 || progress.TaskStates[core.Ready] != 0 ||
		progress.BlockingFindingCount != 1 || len(progress.BlockingFindings.Items) != 1 || progress.BlockingFindings.Items[0].ID != open["finding_id"] {
		t.Fatalf("replacement progress lost exact acceptance or mission scope: %+v, %v", progress, err)
	}
	if latency := progress.AcceptedTasks.Items[0].AdmissionToAcceptanceMs; latency == nil || *latency != 1234 {
		t.Fatalf("replacement progress lost the measured admission-to-acceptance interval: %+v", progress.AcceptedTasks)
	}
	for _, badTime := range []string{"invalid", "2026-12-16T12:01:00Z"} {
		if _, err := s.db.Exec(`UPDATE tasks SET created_at=? WHERE id=?`, badTime, acceptedTask.ID); err != nil {
			t.Fatal(err)
		}
		withoutTiming, err := s.CoordinatorMissionProgress(replacement)
		if err != nil || len(withoutTiming.AcceptedTasks.Items) != 1 ||
			withoutTiming.AcceptedTasks.Items[0].Acceptance.EvidenceID != winner || withoutTiming.AcceptedTasks.Items[0].AdmissionToAcceptanceMs != nil {
			t.Fatalf("invalid timing changed or embellished the acceptance readback: %+v, %v", withoutTiming, err)
		}
	}
	if _, err := s.db.Exec(`UPDATE tasks SET created_at=? WHERE id=?`, decision, acceptedTask.ID); err != nil {
		t.Fatal(err)
	}
	sameTime, err := s.CoordinatorMissionProgress(replacement)
	if err != nil || len(sameTime.AcceptedTasks.Items) != 1 {
		t.Fatalf("missing acceptance at matching timestamps: %+v, %v", sameTime, err)
	}
	if latency := sameTime.AcceptedTasks.Items[0].AdmissionToAcceptanceMs; latency == nil || *latency != 0 {
		t.Fatalf("observed zero interval was lost: %+v", sameTime.AcceptedTasks)
	}
	page := progress.TaskBlockers
	if page.Truncated || len(page.Items) != 1 || page.Items[0].TaskID != blockedTask.ID || page.Items[0].TaskVersion != 2 ||
		page.Items[0].Cause != "DEPENDENCY" || page.Items[0].UnblockCondition != condition || page.Items[0].DetailsOmitted ||
		strings.Contains(Marshal(progress), "internal detail") || strings.Contains(Marshal(progress), "foreign release") {
		t.Fatalf("replacement progress lost the current blocker or leaked details: %+v", page)
	}
	if _, err := s.UnblockTask(project, blockedTask.ID, 2, "Prerequisite verified"); err != nil {
		t.Fatal(err)
	}
	progress, err = s.CoordinatorMissionProgress(replacement)
	if err != nil || len(progress.TaskBlockers.Items) != 0 || progress.TaskStates[core.Ready] != 1 {
		t.Fatalf("replacement progress retained a resolved blocker: %+v, %v", progress, err)
	}
	if _, err := s.db.Exec(`UPDATE events SET payload='{"state":"ACCEPTED"}' WHERE kind='TASK_ACCEPTED' AND task_id=?`, acceptedTask.ID); err != nil {
		t.Fatal(err)
	}
	legacyStatus, err := s.StatusForProject(acceptedTask.ID, project)
	if err != nil {
		t.Fatal(err)
	}
	legacy := legacyStatus["acceptance"].(taskAcceptance)
	if legacy.Status != "EVIDENCE_UNATTRIBUTED" || legacy.EventID == "" || legacy.EvidenceID != "" || legacyStatus["state"] != core.Accepted {
		t.Fatalf("legacy decision misattributed: %+v", legacy)
	}
	unattributed, err := s.CoordinatorMissionProgress(replacement)
	if err != nil || len(unattributed.AcceptedTasks.Items) != 1 ||
		unattributed.AcceptedTasks.Items[0].AdmissionToAcceptanceMs != nil {
		t.Fatalf("unattributed acceptance supplied a measured interval: %+v, %v", unattributed, err)
	}
	graph, err := s.CoordinatorTaskNeighborhood(replacement, TaskNeighborhoodInput{TaskID: acceptedTask.ID})
	if err != nil || graph.Truncated || len(graph.Nodes) == 0 || graph.Nodes[0].State != core.Accepted ||
		graph.Nodes[0].AcceptanceStatus != legacy.Status || len(graph.Nodes) < 3 {
		t.Fatalf("graph lost the historical acceptance attribution gap or its evidence attachments: %+v, %v", graph, err)
	}
	for _, edge := range graph.Edges {
		if edge.Relation == "ACCEPTED_WITH" {
			t.Fatalf("graph promoted a legacy evidence attachment to acceptance: %+v", edge)
		}
	}
	dependencies, err := s.CoordinatorTaskNeighborhood(replacement, TaskNeighborhoodInput{TaskID: acceptedTask.ID, Relations: []string{"DEPENDS_ON"}})
	if err != nil || len(dependencies.Nodes) != 1 || dependencies.Nodes[0].AcceptanceStatus != "" {
		t.Fatalf("graph included unrequested acceptance details: %+v, %v", dependencies, err)
	}
}

func TestProjectSnapshotBoundsRecentRecords(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	objective := strings.Repeat("文", projectSnapshotObjectiveChars+1)
	for i := 0; i < projectSnapshotLimit+2; i++ {
		missionID := fmt.Sprintf("mission-%02d", i)
		mission := core.Mission{ProjectID: "project", MissionID: missionID, Objective: objective, Authority: "fixture", PolicyVersion: 1}
		task := core.Task{ID: fmt.Sprintf("task-%02d", i), MissionID: missionID, Objective: objective, RequiredGate: "GATE", Version: 1}
		if err := s.Admit(mission, task); err != nil {
			t.Fatal(err)
		}
		if err := s.EnrollSessionForProjectRole(fmt.Sprintf("worker-%02d", i), "project", core.RoleImplementation); err != nil {
			t.Fatal(err)
		}
	}
	for _, table := range []string{"missions", "tasks", "sessions", "events"} {
		if _, err := s.db.Exec(`UPDATE ` + table + ` SET created_at='2026-12-09T00:00:00Z'`); err != nil {
			t.Fatal(err)
		}
	}
	view, err := s.ProjectSnapshot("project")
	if err != nil {
		t.Fatal(err)
	}
	assertTruncatedPage := func(name string, size int, truncated bool) {
		t.Helper()
		if size != projectSnapshotLimit || !truncated {
			t.Errorf("%s has %d records and truncated=%t", name, size, truncated)
		}
	}
	assertTruncatedPage("missions", len(view.Missions.Items), view.Missions.Truncated)
	assertTruncatedPage("tasks", len(view.Tasks.Items), view.Tasks.Truncated)
	assertTruncatedPage("sessions", len(view.Sessions.Items), view.Sessions.Truncated)
	assertTruncatedPage("events", len(view.Events.Items), view.Events.Truncated)
	if t.Failed() {
		return
	}
	if view.TaskStates[core.Ready] != projectSnapshotLimit+2 || view.Tasks.Items[0].ID != fmt.Sprintf("task-%02d", projectSnapshotLimit+1) ||
		!view.Tasks.Items[0].ObjectiveTruncated || !view.Missions.Items[0].ObjectiveTruncated ||
		view.Tasks.Items[0].Objective != strings.Repeat("文", projectSnapshotObjectiveChars) {
		t.Fatalf("counts, deterministic ordering, or objective clipping failed: %+v", view.Tasks.Items[0])
	}
	if len(view.Assignments.Items) != 0 || view.Assignments.Items == nil || view.Assignments.Truncated {
		t.Fatalf("expected a non-nil empty assignment page: %+v", view.Assignments)
	}
}

func TestProjectSnapshotTruncatesPagesBySerializedSize(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for range projectSnapshotLimit {
		if _, _, err := s.AdmitProjectTask("project", strings.Repeat("<", 500), strings.Repeat(">", 256)); err != nil {
			t.Fatal(err)
		}
	}
	view, err := s.ProjectSnapshot("project")
	if err != nil {
		t.Fatal(err)
	}
	if view.TaskStates[core.Ready] != projectSnapshotLimit || !view.Tasks.Truncated || !view.Missions.Truncated {
		t.Fatalf("expected complete totals and truncated detail: %+v", view.TaskStates)
	}
	if len(view.Tasks.Items) == 0 || len(view.Missions.Items) == 0 || len(Marshal(view)) > projectSnapshotMaxBytes {
		t.Fatal("snapshot lost all details or exceeded the byte limit")
	}
}

func TestProjectSnapshotOmitsOversizedLegacyFields(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	legacyValue := strings.Repeat("界", projectSnapshotMaxBytes)
	boundaryValue := strings.Repeat("x", projectSnapshotFieldBytes)
	execFixture := func(query string, args ...any) {
		t.Helper()
		if _, err := s.db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	execFixture(`INSERT INTO missions(id,project_id,objective,authority,policy_version,status,version,created_at)
		VALUES(?,'project','mission objective','fixture',1,?,1,'2026-12-09T00:00:00Z')`, legacyValue, legacyValue)
	execFixture(`INSERT INTO tasks(id,mission_id,objective,state,version,generation,required_gate,required_role,created_at)
		VALUES(?,?,'task objective',?,1,1,?,?,'2026-12-09T00:00:00Z')`, legacyValue, legacyValue, legacyValue, legacyValue, legacyValue)
	execFixture(`INSERT INTO tasks(id,mission_id,objective,state,version,generation,required_gate,created_at)
		VALUES('normal-task',?,'task objective','READY',1,0,?,'2026-12-09T00:00:01Z')`, legacyValue, boundaryValue)
	execFixture(`INSERT INTO sessions(id,project_id,status,role,created_at)
		VALUES(?,'project',?,?,'2026-12-09T00:00:00Z')`, legacyValue, legacyValue, legacyValue)
	execFixture(`INSERT INTO assignments(id,task_id,session_id,generation,state,created_at)
		VALUES(?,?,?,1,'HANDOFF','2026-12-09T00:00:00Z')`, legacyValue, legacyValue, legacyValue)
	execFixture(`INSERT INTO events(id,kind,task_id,assignment_id,generation,payload,created_at)
		VALUES(?,?,?,?,1,'{}',?)`, legacyValue, legacyValue, legacyValue, legacyValue, legacyValue)
	execFixture(`UPDATE runtime_state SET value=? WHERE key='dispatch_mode'`, legacyValue)

	view, err := s.ProjectSnapshot("project")
	if err != nil {
		t.Fatal(err)
	}
	if !view.DetailsOmitted || view.DispatchMode != "" || !reflect.DeepEqual(view.TaskStates, map[string]int{"READY": 1, "UNKNOWN": 1}) {
		t.Fatalf("unbounded dispatch mode or task state: %+v", view.TaskStates)
	}
	if len(view.Missions.Items) != 1 || len(view.Tasks.Items) != 2 || len(view.Assignments.Items) != 1 || len(view.Sessions.Items) != 1 || len(view.Events.Items) != 1 {
		t.Fatal("legacy metadata prevented otherwise readable records from appearing")
	}
	mission, task := view.Missions.Items[0], view.Tasks.Items[1]
	if !mission.DetailsOmitted || mission.ID != "" || mission.Status != "" || mission.Objective != "mission objective" ||
		!task.DetailsOmitted || task.ID != "" || task.MissionID != "" || task.State != "" || task.RequiredGate != "" || task.RequiredRole != "" {
		t.Fatal("mission or task exposed a partial legacy value or lost usable details")
	}
	if normalTask := view.Tasks.Items[0]; normalTask.ID != "normal-task" || normalTask.RequiredGate != boundaryValue || !normalTask.DetailsOmitted {
		t.Fatal("fields at the maximum size must remain readable alongside omitted links")
	}
	assignment, session, event := view.Assignments.Items[0], view.Sessions.Items[0], view.Events.Items[0]
	if !assignment.DetailsOmitted || assignment.ID != "" || assignment.TaskID != "" || assignment.SessionID != "" || assignment.State != "HANDOFF" ||
		!session.DetailsOmitted || session.ID != "" || session.Role != "" || session.Status != "" ||
		!event.DetailsOmitted || event.ID != "" || event.TaskID != "" || event.AssignmentID != "" || event.Kind != "" || event.CreatedAt != "" {
		t.Fatal("assignment, session, or event exposed a partial legacy value or lost usable details")
	}
	if encoded := Marshal(view); len(encoded) > 4096 || strings.Contains(encoded, "界") || strings.Contains(encoded, `"mission_id":`) {
		t.Fatal("the response serialized oversized or omitted details")
	}
}
