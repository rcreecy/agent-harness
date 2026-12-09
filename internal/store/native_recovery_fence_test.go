package store

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestNativeRecoveryFenceRejectsLegacyReadyAfterReconciliationOrAcknowledgment(t *testing.T) {
	for _, state := range []string{"UNKNOWN", "RECONCILED_UNKNOWN", "DELIVERED"} {
		t.Run(state, func(t *testing.T) {
			s, err := Open(filepath.Join(t.TempDir(), "legacy-recovery.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			const project, worker = "lab", "coordinator"
			if err := s.EnrollSessionForProject(worker, project); err != nil {
				t.Fatal(err)
			}
			m, task, err := s.AdmitProjectTask(project, "interrupted native task", "TEST")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.SetTaskPriority(project, task.ID, task.Version, 10); err != nil {
				t.Fatal(err)
			}
			a, outbox, _, err := s.ClaimAndQueueTaskDirective(task.ID, worker, project, task.Version+1, "interrupted")
			if err != nil {
				t.Fatal(err)
			}
			switch state {
			case "DELIVERED":
				if err := s.SetOutboxSubmittedUnknown(outbox, "simulated-message"); err != nil {
					t.Fatal(err)
				}
				if _, err := s.AcknowledgeDirectiveDelivery(project, task.ID, a.ID, a.Generation, worker, outbox,
					"simulated-message", "sha256:fixture", "delivery-ack"); err != nil {
					t.Fatal(err)
				}
			case "UNKNOWN", "RECONCILED_UNKNOWN":
				if err := s.SetOutboxState(outbox, "UNKNOWN"); err != nil {
					t.Fatal(err)
				}
			}
			if state == "RECONCILED_UNKNOWN" {
				if _, err := s.ReconcileUnknownOutbox(project, outbox, "effect-disposition", "operator records unknown delivery"); err != nil {
					t.Fatal(err)
				}
			}
			result, err := s.RecoverStaleAssignment(project, task.ID, a.Generation, "operator confirms stopped writer")
			want := nativeRecoveryEffect{OutboxID: outbox, State: state, AssignmentID: a.ID, Generation: a.Generation}
			if err != nil || result["state"] != core.Blocked || result["native_effect"] != want || result["unknown_outbox"] != 0 {
				t.Fatalf("recovery = %+v, %v; expected hold for %+v", result, err, want)
			}

			// Reproduce a database left by the previous implementation, which
			// kept the same assignment quarantine but persisted READY without a hold.
			if _, err := s.db.Exec(`DELETE FROM task_blockers WHERE task_id=?`, task.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`UPDATE tasks SET state='READY' WHERE id=?`, task.ID); err != nil {
				t.Fatal(err)
			}
			_, peer, err := s.AdmitTaskForMission(project, m.MissionID, "unrelated eligible task", "TEST", core.RoleCoordinator, nil)
			if err != nil {
				t.Fatal(err)
			}
			for name, ready := range map[string]func() ([]core.Task, error){
				"project": func() ([]core.Task, error) { return s.ReadyTasks(project, 1) },
				"mission": func() ([]core.Task, error) { return s.ReadyTasksForMission(project, m.MissionID, 1) },
				"session": func() ([]core.Task, error) { return s.ReadyTasksForSession(project, worker, 1) },
				"native":  func() ([]core.Task, error) { return s.ReadyNativeTasks(project, m.MissionID, "", worker, 1) },
			} {
				tasks, err := ready()
				if err != nil || len(tasks) != 1 || tasks[0].ID != peer.ID {
					t.Fatalf("%s ready candidates = %+v, %v; want only %s", name, tasks, err, peer.ID)
				}
			}
			version := result["version"].(int)
			if _, err := s.ClaimIdempotentForProject(task.ID, project, worker, version, "legacy-cooperative"); !errors.Is(err, errNativeRepairRequired) {
				t.Fatalf("legacy cooperative claim = %v", err)
			}
			if _, _, _, err := s.ClaimAndQueueTaskDirective(task.ID, worker, project, version, "legacy-native"); !errors.Is(err, errNativeRepairRequired) {
				t.Fatalf("legacy native claim = %v", err)
			}
			if _, err := s.BlockTask(project, task.ID, version, "OPERATOR", "legacy row", "inspect task"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.UnblockTask(project, task.ID, version+1, "cannot grant native repair authority"); !errors.Is(err, errNativeRepairRequired) {
				t.Fatalf("legacy generic unblock = %v", err)
			}
		})
	}
}

func TestTaskAcceptanceChecksUnresolvedDirectivesAcrossGenerations(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "legacy-acceptance.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const project = "lab"
	for _, worker := range []string{"old", "replacement", "peer"} {
		if err := s.EnrollSessionForProject(worker, project); err != nil {
			t.Fatal(err)
		}
	}
	m, task, err := s.AdmitProjectTask(project, "legacy interrupted work", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	_, dependent, err := s.AdmitTaskForMission(project, m.MissionID, "wait for acceptance", "TEST", core.RoleCoordinator, []string{task.ID})
	if err != nil {
		t.Fatal(err)
	}
	old, outbox, _, err := s.ClaimAndQueueTaskDirective(task.ID, "old", project, task.Version, "old-claim")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecoverStaleAssignment(project, task.ID, old.Generation, "operator confirms stopped writer"); err != nil {
		t.Fatal(err)
	}
	// Recreate a replacement already in flight when upgrading from legacy.
	replacement := core.Assignment{ID: core.NewID(), TaskID: task.ID, Generation: old.Generation + 1, SessionID: "replacement", State: "CLAIMED"}
	if _, err := s.db.Exec(`INSERT INTO assignments(id,task_id,session_id,generation,state,created_at) VALUES(?,?,?,?,?,'fixture')`,
		replacement.ID, replacement.TaskID, replacement.SessionID, replacement.Generation, replacement.State); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE tasks SET state='ASSIGNED',version=version+1,generation=? WHERE id=?`, replacement.Generation, task.ID); err != nil {
		t.Fatal(err)
	}
	_, peer, err := s.AdmitTaskForMission(project, m.MissionID, "independent task", "TEST", core.RoleCoordinator, nil)
	if err != nil {
		t.Fatal(err)
	}
	peerAssignment, err := s.ClaimIdempotentForProject(peer.ID, project, "peer", peer.Version, "unrelated-claim")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CheckpointForSession(project, replacement, `{"fixture":"replacement result"}`); err != nil {
		t.Fatal(err)
	}
	evidence, err := s.SubmitEvidenceForSession(project, replacement, "TEST", "OBSERVED", "PASS", "sha256:fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AcceptForSession(project, replacement, evidence); err == nil || !strings.Contains(err.Error(), "unresolved native directive") {
		t.Fatalf("unresolved previous generation did not block acceptance: %v", err)
	}
	if status, err := s.StatusForProject(dependent.ID, project); err != nil || status["state"] != core.Pending {
		t.Fatalf("dependent released before acceptance: %+v, %v", status, err)
	}
	if _, err := s.CheckpointForSession(project, peerAssignment, `{"fixture":"independent result"}`); err != nil {
		t.Fatal(err)
	}
	peerEvidence, err := s.SubmitEvidenceForSession(project, peerAssignment, "TEST", "OBSERVED", "PASS", "sha256:peer-fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AcceptForSession(project, peerAssignment, peerEvidence); err != nil {
		t.Fatalf("unrelated task's unresolved directive blocked acceptance: %v", err)
	}
	if _, err := s.ReconcileUnknownOutbox(project, outbox, "disposition", "operator records uncertainty"); err != nil {
		t.Fatal(err)
	}
	if err := s.AcceptForSession(project, replacement, evidence); !errors.Is(err, errNativeRepairRequired) {
		t.Fatalf("generic reconciliation authorized acceptance of replacement work: %v", err)
	}
	if status, err := s.StatusForProject(dependent.ID, project); err != nil || status["state"] != core.Pending {
		t.Fatalf("generic reconciliation released a dependent without repair clearance: %+v, %v", status, err)
	}
}

func TestNativeRecoveryFenceRejectsHistoricalCooperativeClaimReplay(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "legacy-claim-replay.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const project, worker, request = "lab", "coordinator", "claim-once"
	if err := s.EnrollSessionForProject(worker, project); err != nil {
		t.Fatal(err)
	}
	_, task, err := s.AdmitProjectTask(project, "interrupted while holding legacy directive", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.ClaimIdempotentForProject(task.ID, project, worker, task.Version, request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.QueueTaskDirective(a, project); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecoverStaleAssignment(project, task.ID, a.Generation, "operator confirms stopped writer"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimIdempotentForProject(task.ID, project, worker, task.Version, request); !errors.Is(err, errNativeRepairRequired) {
		t.Fatalf("cooperative replay returned old authority after native recovery: %v", err)
	}
}
