package store

import (
	"crypto/sha256"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestCoordinatorWorkstreamCreationAndTaskCountsAreDurable(t *testing.T) {
	s, grant, _ := sessionAuthorityFixture(t)
	objective := "Implement the first fixture lane.\nKeep its checks reproducible."
	first, err := s.CoordinatorCreateWorkstream(grant, "lane-a", "  Implementation  ", objective)
	if err != nil || first.Name != "Implementation" || first.MissionID != grant.MissionID || first.ProjectID != grant.ProjectID {
		t.Fatalf("created workstream = %+v, %v", first, err)
	}
	if replay, err := s.CoordinatorCreateWorkstream(grant, "lane-a", "Implementation", objective); err != nil || replay != first {
		t.Fatalf("canonical workstream replay = %+v, %v", replay, err)
	}
	if _, err := s.CoordinatorCreateWorkstream(grant, "lane-a", "Implementation", "changed objective"); err == nil || !strings.Contains(err.Error(), "different payload") {
		t.Fatalf("mutated workstream replay = %v", err)
	}
	if _, err := s.CoordinatorCreateWorkstream(grant, "duplicate-name", "implementation", objective); err == nil {
		t.Fatal("a different request created a second workstream with the same name")
	}
	second, err := s.CoordinatorCreateWorkstream(grant, "lane-b", "Verification", "Verify the fixture")
	if err != nil {
		t.Fatal(err)
	}
	start, err := s.CoordinatorAdmitTaskInWorkstream(grant, "work-a", "bounded implementation", "TEST", "worker", nil, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if replay, err := s.CoordinatorAdmitTaskInWorkstream(grant, "work-a", "bounded implementation", "TEST", core.RoleImplementation, nil, first.ID); err != nil || !reflect.DeepEqual(replay, start) {
		t.Fatalf("grouped task replay = %+v, %v", replay, err)
	}
	if _, err := s.CoordinatorAdmitTaskInWorkstream(grant, "work-a", "bounded implementation", "TEST", "worker", nil, second.ID); err == nil {
		t.Fatal("task admission replay reassigned existing workstream membership")
	}
	if _, err := s.CoordinatorAdmitTask(grant, "work-a", "bounded implementation", "TEST", "worker", nil); err == nil {
		t.Fatal("task admission replay removed existing workstream membership")
	}
	if _, err := s.CoordinatorAdmitTaskInWorkstream(grant, "follow-up", "dependent fixture work", "TEST", core.RoleImplementation, []string{start.ID}, first.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.EnrollSessionForProjectRole("fixture-worker", grant.ProjectID, core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	a, err := s.Claim(start.ID, "fixture-worker", start.Version)
	if err != nil {
		t.Fatal(err)
	}
	assertWorkstreamCounts(t, s, grant, first.ID, map[string]int{core.Assigned: 1, core.Pending: 1})
	if _, err := s.Checkpoint(a, "fixture handoff"); err != nil {
		t.Fatal(err)
	}
	evidence, err := s.SubmitEvidence(a, "TEST", "OBSERVED", "sha256:fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Accept(a, evidence); err != nil {
		t.Fatal(err)
	}
	assertWorkstreamCounts(t, s, grant, first.ID, map[string]int{core.Accepted: 1, core.Ready: 1})
	assertWorkstreamCounts(t, s, grant, second.ID, map[string]int{})
	var events, directives int
	if err := s.db.QueryRow(`SELECT (SELECT count(*) FROM events WHERE kind='WORKSTREAM_CREATED'),
		(SELECT count(*) FROM outbox WHERE kind='TASK_DIRECTIVE')`).Scan(&events, &directives); err != nil || events != 2 || directives != 0 {
		t.Fatalf("workstream creation changed audit/dispatch counts: %d/%d, %v", events, directives, err)
	}
}

func TestCoordinatorWorkstreamReadbackAndMembershipAreExactMissionScoped(t *testing.T) {
	s, firstGrant, ungrouped := sessionAuthorityFixture(t)
	for i := 0; i < coordinatorWorkstreamLimit+2; i++ {
		name := fmt.Sprintf("Lane-%02d", i)
		stream, err := s.CoordinatorCreateWorkstream(firstGrant, name, name, "Scoped fixture lane")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE workstreams SET created_at=? WHERE id=?`, fmt.Sprintf("2026-12-09T00:00:%02dZ", i), stream.ID); err != nil {
			t.Fatal(err)
		}
	}
	peerMission, _, err := s.AdmitProjectTask(firstGrant.ProjectID, "unrelated same-project mission", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	peerGrant, err := s.IssueCoordinatorGrant(firstGrant.ProjectID, peerMission.MissionID, firstGrant.SessionID, firstGrant.Version, 2)
	if err != nil {
		t.Fatal(err)
	}
	peer, err := s.CoordinatorCreateWorkstream(peerGrant, "peer", "Lane-11", "A separate mission can use the same name")
	if err != nil {
		t.Fatal(err)
	}
	foreignMission, _ := coordinatorMissionFixture(t, s, "other", "other-coordinator")
	foreignGrant, err := s.IssueCoordinatorGrant("other", foreignMission.MissionID, "other-coordinator", 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := s.CoordinatorCreateWorkstream(foreignGrant, "foreign", "Other project lane", "Scoped fixture lane")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinatorWorkstreams(firstGrant); err == nil {
		t.Fatal("stale grant listed workstreams after replacement")
	}
	current, err := s.IssueCoordinatorGrant(firstGrant.ProjectID, firstGrant.MissionID, firstGrant.SessionID, peerGrant.Version, 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, outOfScope := range []Workstream{peer, foreign} {
		if _, err := s.CoordinatorAdmitTaskInWorkstream(current, "cross-scope", "out-of-scope work", "TEST", core.RoleImplementation, nil, outOfScope.ID); err == nil {
			t.Fatal("admitted task to a workstream outside the granted mission")
		}
		for _, missionID := range []string{current.MissionID, outOfScope.MissionID} {
			if _, err := s.db.Exec(`INSERT INTO task_workstreams(task_id,mission_id,workstream_id) VALUES(?,?,?)`,
				ungrouped.ID, missionID, outOfScope.ID); err == nil {
				t.Fatal("foreign key allowed task and workstream membership across missions")
			}
		}
	}
	reopened, err := OpenReadOnly(s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	listing, err := reopened.CoordinatorWorkstreams(current)
	if err != nil || !listing.Truncated || len(listing.Items) != coordinatorWorkstreamLimit {
		t.Fatalf("bounded mission workstreams = %+v, %v", listing, err)
	}
	for i, stream := range listing.Items {
		name := fmt.Sprintf("Lane-%02d", coordinatorWorkstreamLimit+1-i)
		if stream.ProjectID != current.ProjectID || stream.MissionID != current.MissionID || stream.Name != name || stream.TotalTasks != 0 {
			t.Fatalf("incorrect scoped workstream at %d: %+v", i, stream)
		}
	}
}

func TestCoordinatorWorkstreamAdmissionPreservesLegacyReplay(t *testing.T) {
	s, grant, _ := sessionAuthorityFixture(t)
	const objective = "legacy objective"
	_, task, err := s.AdmitTaskForMission(grant.ProjectID, grant.MissionID, objective, "TEST", core.RoleImplementation, nil)
	if err != nil {
		t.Fatal(err)
	}
	const legacyPayload = `{"objective":"legacy objective","prerequisites":null,"required_gate":"TEST","role":"implementation"}`
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(legacyPayload)))
	scope := "coordinator_task_admit/" + Marshal([]string{grant.ProjectID, grant.MissionID})
	if _, err := s.db.Exec(`INSERT INTO idempotency(scope,request_id,payload_hash,response,created_at)
		VALUES(?,'legacy-request',?,?,'legacy')`, scope, digest, Marshal(task)); err != nil {
		t.Fatal(err)
	}
	if replay, err := s.CoordinatorAdmitTask(grant, "legacy-request", objective, "TEST", "worker", nil); err != nil || !reflect.DeepEqual(replay, task) {
		t.Fatalf("original method legacy replay = %+v, %v", replay, err)
	}
	if replay, err := s.CoordinatorAdmitTaskInWorkstream(grant, "legacy-request", objective, "TEST", "worker", nil, ""); err != nil || !reflect.DeepEqual(replay, task) {
		t.Fatalf("optional empty workstream legacy replay = %+v, %v", replay, err)
	}
	lane, err := s.CoordinatorCreateWorkstream(grant, "new-lane", "Workstream", "Scoped workstream fixture")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinatorAdmitTaskInWorkstream(grant, "legacy-request", objective, "TEST", "worker", nil, lane.ID); err == nil {
		t.Fatal("new workstream membership changed a legacy request")
	}
	assertWorkstreamCounts(t, s, grant, lane.ID, map[string]int{})
}

func assertWorkstreamCounts(t *testing.T, s *Store, grant CoordinatorGrant, workstreamID string, want map[string]int) {
	t.Helper()
	listing, err := s.CoordinatorWorkstreams(grant)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range listing.Items {
		if item.ID != workstreamID {
			continue
		}
		var total int
		for _, count := range want {
			total += count
		}
		if item.TotalTasks != total || !reflect.DeepEqual(item.TaskCounts, want) {
			t.Fatalf("workstream counts = %d/%+v; want %d/%+v", item.TotalTasks, item.TaskCounts, total, want)
		}
		return
	}
	t.Fatal("workstream not found in the granted mission")
}
