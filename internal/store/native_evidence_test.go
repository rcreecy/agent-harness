package store

import (
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestNativeWorkerEvidenceCannotAcceptNamedGateOrReleaseDependent(t *testing.T) {
	for _, gate := range []string{"CANARY", "TEST"} {
		t.Run(gate, func(t *testing.T) {
			s, task, a, outbox := nativeEvidenceFixture(t, gate)
			_, dependent, err := s.AdmitTaskForMission("lab", task.MissionID, "wait for verified native work", "TEST", core.RoleCoordinator, []string{task.ID})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.SetOutboxSubmittedUnknown(outbox, "fixture-message"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.AcknowledgeDirectiveDelivery("lab", task.ID, a.ID, a.Generation, a.SessionID, outbox,
				"fixture-message", "sha256:fixture-receipt", "receipt"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.CheckpointForSession("lab", a, `{"fixture":"claimed result"}`); err != nil {
				t.Fatal(err)
			}
			id, assurance, err := s.SubmitWorkerEvidence("lab", a, gate, "OBSERVED", "PASS", "sha256:worker-report")
			if err != nil || assurance != "CLAIM" {
				t.Fatalf("worker-requested observed assurance = %q/%q, %v", id, assurance, err)
			}
			var stored, source string
			if err := s.db.QueryRow(`SELECT assurance,source FROM evidence WHERE id=?`, id).Scan(&stored, &source); err != nil || stored != assurance || source != "WORKER" {
				t.Fatalf("durable worker evidence = %q/%q, %v", stored, source, err)
			}
			if err := s.AcceptForSession("lab", a, id); err == nil || !strings.Contains(err.Error(), "independent verification") {
				t.Fatalf("worker claim committed its own task: %v", err)
			}
			// A pre-upgrade row may already label a worker report OBSERVED.
			legacy := core.NewID()
			if _, err := s.db.Exec(`INSERT INTO evidence(id,task_id,assignment_id,generation,kind,assurance,outcome,digest,created_at)
				VALUES(?,?,?,?,?,'OBSERVED','PASS','sha256:legacy-worker-report','fixture')`, legacy, a.TaskID, a.ID, a.Generation, gate); err != nil {
				t.Fatal(err)
			}
			if err := s.AcceptForSession("lab", a, legacy); err == nil || !strings.Contains(err.Error(), "independent verification") {
				t.Fatalf("legacy native worker observation committed acceptance: %v", err)
			}
			if err := s.Accept(a, legacy); err == nil {
				t.Fatal("unscoped acceptance treated unknown legacy provenance as a trusted local observation")
			}
			if status, err := s.StatusForProject(dependent.ID, "lab"); err != nil || status["state"] != core.Pending {
				t.Fatalf("dependent advanced on worker evidence: %+v, %v", status, err)
			}
			verified, err := s.SubmitEvidence(a, gate, "OBSERVED", "sha256:deterministic-local-fixture")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Accept(a, verified); err != nil {
				t.Fatalf("trusted local fixture observation could not accept: %v", err)
			}
			if status, err := s.StatusForProject(dependent.ID, "lab"); err != nil || status["state"] != core.Ready {
				t.Fatalf("dependent did not advance on verified evidence: %+v, %v", status, err)
			}
		})
	}
}

func TestNativeWorkerEvidenceKeepsClaimAcrossDirectiveDispositions(t *testing.T) {
	s, _, a, outbox := nativeEvidenceFixture(t, "TEST")
	for _, state := range []string{"PENDING", "SUBMITTED_UNKNOWN", "UNKNOWN", "DELIVERED_UNKNOWN", "DELIVERED", "FAILED_DEFINITE", "RECONCILED_UNKNOWN"} {
		if _, err := s.db.Exec(`UPDATE outbox SET state=? WHERE id=?`, state, outbox); err != nil {
			t.Fatal(err)
		}
		for _, requested := range []string{"OBSERVED", "FIXTURE", "CLAIM"} {
			id, effective, err := s.SubmitWorkerEvidence("lab", a, "TEST", requested, "PASS", "sha256:fixture")
			if err != nil || id == "" || effective != "CLAIM" {
				t.Fatalf("%s with %s request = %q/%q, %v", state, requested, id, effective, err)
			}
		}
	}
	if _, _, err := s.SubmitWorkerEvidence("lab", a, "TEST", "INDEPENDENT", "PASS", "sha256:fixture"); err == nil {
		t.Fatal("native evidence accepted an invalid requested assurance")
	}
}

func nativeEvidenceFixture(t *testing.T, gate string) (*Store, core.Task, core.Assignment, string) {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "worker-evidence.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.EnrollSessionForProject("worker", "lab"); err != nil {
		t.Fatal(err)
	}
	_, task, err := s.AdmitProjectTask("lab", "native evidence fixture", gate)
	if err != nil {
		t.Fatal(err)
	}
	a, outbox, _, err := s.ClaimAndQueueTaskDirective(task.ID, "worker", "lab", task.Version, "native-delivery")
	if err != nil {
		t.Fatal(err)
	}
	return s, task, a, outbox
}
