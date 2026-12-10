package store

import (
	"fmt"
	"testing"
)

func TestCoordinatorPendingWorkspaceCleanupIsBoundedAndScoped(t *testing.T) {
	f, grant := makeDispatchBatchFixture(t)
	grant.AllowWorkspaceCleanup = true
	grant = issueNativeWorkerFixture(t, f.db, grant)
	for i, entry := range []struct {
		strategy, state string
		attempts        int
	}{
		{"SCRATCH_DIRECTORY", "CLEANUP_PENDING", 1},
		{"ARTIFACT_DIRECTORY", "CLEANUP_PENDING", 1},
		{"READ_ONLY_SNAPSHOT", "CLEANUP_PENDING", 1},
		{"GIT_WORKTREE", "CLEANUP_PENDING", 0},
		{"GIT_WORKTREE", "READY", 1},
		{"GIT_WORKTREE", "CLEANUP_RETRY", 1},
		{"GIT_WORKTREE", "CLEANUP_RETRY", 1},
		{"GIT_WORKTREE", "CLEANUP_RETRY", 1},
		{"GIT_WORKTREE", "CLEANUP_PENDING", 1},
		{"GIT_WORKTREE", "CLEANUP_PENDING", 1},
		{"GIT_WORKTREE", "CLEANUP_PENDING", 1},
	} {
		id := fmt.Sprintf("workspace-%02d", i)
		if _, err := f.db.db.Exec(`INSERT INTO workspaces(id,project_id,mission_id,strategy,repository,directory,base_revision,state,version,
			cleanup_attempts,created_at,updated_at,request_id) VALUES(?,?,?,?, 'repo',?,'base',?,7,?,'fixture','fixture',?)`,
			id, grant.ProjectID, grant.MissionID, entry.strategy, id, entry.state, entry.attempts, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.db.db.Exec(`INSERT INTO workspace_retention_pins(workspace_id) VALUES('workspace-05')`); err != nil {
		t.Fatal(err)
	}
	items, more, err := f.db.CoordinatorPendingWorkspaceCleanup(grant)
	if err != nil || !more || len(items) != 4 {
		t.Fatalf("pending cleanup was not bounded: %+v, %t, %v", items, more, err)
	}
	for i, item := range items {
		if item != (WorkspaceCleanupCandidate{ID: fmt.Sprintf("workspace-%02d", i+6), Version: 7}) {
			t.Fatalf("pending cleanup admitted a pinned or unauthorized item: %+v", items)
		}
	}
	_ = issueNativeWorkerFixture(t, f.db, grant)
	if _, _, err := f.db.CoordinatorPendingWorkspaceCleanup(grant); err == nil {
		t.Fatal("displaced grant selected a pending cleanup")
	}
}

func TestPreservedCleanupPassPinsTargetsAndPagesPastFailures(t *testing.T) {
	f, grant := makeDispatchBatchFixture(t)
	grant.AllowWorkspaceCleanup = true
	grant = issueNativeWorkerFixture(t, f.db, grant)
	for i, state := range []string{"READY", "CLEANUP_PENDING", "READY"} {
		id := fmt.Sprintf("fixture-%d", i+1)
		for _, row := range []struct {
			query string
			args  []any
		}{
			{`INSERT INTO workspaces(id,project_id,mission_id,strategy,repository,directory,base_revision,admin_id,state,version,created_at,updated_at,request_id)
			 VALUES(?,?,?,'GIT_WORKTREE','repo',?,'base',?,?,7,'fixture','fixture',?)`, []any{id, grant.ProjectID, grant.MissionID, id, id, state, id}},
			{`INSERT INTO tasks(id,mission_id,objective,state,version,generation,required_gate,required_role,created_at)
			 VALUES(?,?,'fixture','ACCEPTED',4,1,'COMMITTED_ARTIFACT','implementation','fixture')`, []any{id, grant.MissionID}},
			{`INSERT INTO assignments(id,task_id,session_id,generation,state,created_at) VALUES(?,?,?,1,'RELEASED','fixture')`, []any{id, id, id}},
			{`INSERT INTO native_worker_provisions(id,project_id,mission_id,grant_version,coordinator_session_id,request_id,role,state,native_session_id,created_at)
			 VALUES(?,?,?,?,?,?,'implementation','OBSERVED',?,'fixture')`, []any{id, grant.ProjectID, grant.MissionID, grant.Version, grant.SessionID, id, id}},
			{`INSERT INTO workspace_candidates(workspace_id,revision,git_ref,state,created_at) VALUES(?,'rev',?,'PRESERVED','fixture')`, []any{id, id}},
			{`INSERT INTO workspace_artifact_captures(workspace_id,task_id,assignment_id,generation,task_version,path,sha256) VALUES(?,?,?,1,3,'path','sha')`, []any{id, id, id}},
			{`INSERT INTO workspace_native_writers(workspace_id,reservation_id,task_id,requested_version,task_version,assignment_id) VALUES(?,?,?,1,1,?)`, []any{id, id, id, id}},
			{`INSERT INTO writable_worker_retirements(reservation_id,requested_at,finished_at) VALUES(?,'fixture','fixture')`, []any{id}},
		} {
			if _, err := f.db.db.Exec(row.query, row.args...); err != nil {
				t.Fatalf("seed %s: %v", row.query, err)
			}
		}
	}
	if _, err := f.db.db.Exec(`INSERT INTO workspace_retention_pins(workspace_id) VALUES('fixture-3')`); err != nil {
		t.Fatal(err)
	}
	first, more, err := f.db.ReservePreservedCleanupPass(grant, "first", 1, "")
	if err != nil || !more || len(first) != 1 || first[0].ID != "fixture-1" {
		t.Fatalf("initial pass: %+v, %t, %v", first, more, err)
	}
	second, more, err := f.db.ReservePreservedCleanupPass(grant, "second", 1, first[0].ID)
	if err != nil || more || len(second) != 1 || second[0].ID != "fixture-2" {
		t.Fatalf("page did not pass unchanged work or skip pin: %+v, %t, %v", second, more, err)
	}
	if _, err := f.db.db.Exec(`UPDATE workspaces SET state='REMOVED',version=8 WHERE id='fixture-1'`); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	for i := range 9 {
		if _, err := f.db.db.Exec(`INSERT INTO workspace_cleanup_passes SELECT project_id,mission_id,coordinator_session_id,grant_version,
			?,item_limit,after_workspace_id,json_object('bad',json_extract(items,'$[0]')),truncated
			FROM workspace_cleanup_passes WHERE request_id='second'`, fmt.Sprintf("corrupt-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.db.db.Exec(`INSERT INTO workspace_cleanup_passes SELECT project_id,mission_id,coordinator_session_id,grant_version,
		'oversized',item_limit,after_workspace_id,items||char(0)||hex(zeroblob(4096)),truncated
		FROM workspace_cleanup_passes WHERE request_id='second'`); err != nil {
		t.Fatal(err)
	}
	if requests, more, err := f.db.CoordinatorUnsettledWorkspaceCleanupPasses(grant); err != nil || more || len(requests) != 1 ||
		requests[0] != (UnsettledWorkspaceCleanupPass{RequestID: "second", Limit: 1, After: first[0].ID}) {
		t.Fatalf("reopen did not recover exact unsettled cleanup arguments: %+v, %t, %v", requests, more, err)
	}
	if replay, more, err := f.db.ReservePreservedCleanupPass(grant, "first", 1, ""); err != nil || !more || len(replay) != 1 || replay[0] != first[0] {
		t.Fatalf("replayed pass selected another workspace: %+v, %t, %v", replay, more, err)
	}
	if _, _, err := f.db.ReservePreservedCleanupPass(grant, "first", 2, ""); err == nil {
		t.Fatal("pass accepted a changed limit")
	}
	if _, err := f.db.db.Exec(`UPDATE workspace_cleanup_passes SET items='[]',truncated=1 WHERE request_id='second'`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.db.ReservePreservedCleanupPass(grant, "second", 1, first[0].ID); err == nil {
		t.Fatal("cleanup pass accepted malformed persisted cursor data")
	}
	replacement := issueNativeWorkerFixture(t, f.db, grant)
	if _, _, err := f.db.CoordinatorUnsettledWorkspaceCleanupPasses(grant); err == nil {
		t.Fatal("displaced grant read unsettled cleanup requests")
	}
	if requests, more, err := f.db.CoordinatorUnsettledWorkspaceCleanupPasses(replacement); err != nil || more || len(requests) != 0 {
		t.Fatalf("replacement read prior grant's replay arguments: %+v, %t, %v", requests, more, err)
	}
	if _, _, err := f.db.ReservePreservedCleanupPass(grant, "first", 1, ""); err == nil {
		t.Fatal("displaced grant replayed a cleanup pass")
	}
	if _, _, err := f.db.ReservePreservedCleanupPass(replacement, "first", 1, ""); err == nil {
		t.Fatal("replacement silently reused an existing cleanup request for different work")
	}
	if items, _, err := f.db.ReservePreservedCleanupPass(replacement, "fresh", 1, ""); err != nil || len(items) != 1 || items[0].ID != "fixture-2" {
		t.Fatalf("current grant did not select currently outstanding work: %+v, %v", items, err)
	}
}
