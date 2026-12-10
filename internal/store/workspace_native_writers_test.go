package store

import (
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestWorkspaceWriterUncertaintyAndGrantRotationFence(t *testing.T) {
	f := newWorkerHoldFixture(t)
	grant := f.grant
	grant.WorkspaceWriters = true
	grant.WritableCodexProfile = filepath.Join(t.TempDir(), "private-profile")
	grant.ArtifactGitExecutable = grant.CodexExecutable
	grant = issueNativeWorkerFixture(t, f.db, grant)
	prepare := func(request string) (Workspace, core.Task) {
		t.Helper()
		_, task, err := f.db.AdmitTaskForMission(grant.ProjectID, grant.MissionID, request, "TEST", core.RoleImplementation, nil)
		if err != nil {
			t.Fatal(err)
		}
		w, err := f.db.ReserveWorktree(grant.ProjectID, grant.MissionID, "", "repo", "pool", strings.Repeat("a", 40), request)
		if err != nil {
			t.Fatal(err)
		}
		w, err = f.db.TransitionWorkspace(w, "PROVISIONING", "", "")
		if err != nil {
			t.Fatal(err)
		}
		w, err = f.db.TransitionWorkspace(w, "READY", w.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		return w, task
	}
	first, firstTask := prepare("first")
	peer, peerTask := prepare("peer")
	pending, err := f.db.ReserveWorkspaceWriter(grant, "first", first.ID, firstTask.ID, firstTask.Version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.FinishNativeWorker(grant, pending.ID, NativeWorkerUnknown, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ReserveWorkspaceWriter(grant, "first-again", first.ID, firstTask.ID, firstTask.Version); err == nil {
		t.Fatal("uncertain writer allowed a new effect for the same workspace")
	}
	reservation, err := f.db.ReserveWorkspaceWriter(grant, "peer", peer.ID, peerTask.ID, peerTask.Version)
	if err != nil {
		t.Fatal(err)
	}
	const nativePeer = "ac0a93e2-7765-7062-85f5-969c8e486a4b"
	if _, err := f.db.FinishNativeWorker(grant, reservation.ID, NativeWorkerObserved, nativePeer); err != nil {
		t.Fatal(err)
	}
	pools, err := f.db.MissionRuntimePools(grant, "route")
	if err != nil || len(pools) != 1 || len(pools[0]) != 1 || pools[0][0] != nativePeer {
		t.Fatalf("uncertainty blocked peer routing or selected wrong task: %v, %v", pools, err)
	}
	if _, err := f.db.TransitionWorkspace(first, "CLEANUP_PENDING", first.AdminID, ""); err == nil {
		t.Fatal("uncertain writer exposed workspace to cleanup")
	}
	legacy := grant
	legacy.WorkspaceWriters = false
	legacy.MaxConcurrency = 1
	legacy = issueNativeWorkerFixture(t, f.db, legacy)
	if _, err := f.db.ReserveNativeWorker(legacy, "legacy", core.RoleImplementation); err == nil {
		t.Fatal("legacy grant opened a primary checkout writer over an outstanding workspace obligation")
	}
	if _, _, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(grant, peerTask.ID, nativePeer, peerTask.Version, "stale-route"); err == nil {
		t.Fatal("displaced workspace grant dispatched after rotation")
	}
}
