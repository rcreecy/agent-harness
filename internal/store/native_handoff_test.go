package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestNativeHandoffRollsBackAndReplaysAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "handoff.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	const project, worker, queue = "lab", "worker", "queue-1"
	digest := strings.Repeat("a", 64)
	_, task, err := s.AdmitCommittedArtifactTask(project, "", "bounded task", core.RoleImplementation, "fixture.txt", digest, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnrollSessionForProjectRole(worker, project, core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	a, outbox, _, err := s.ClaimAndQueueTaskDirective(task.ID, worker, project, task.Version, "claim")
	if err != nil {
		t.Fatal(err)
	}
	h := NativeHandoff{ProjectID: project, Assignment: a, OutboxID: outbox, QueueID: queue, Receipt: "sha256:receipt",
		Payload: "reviewed the fixture", Kind: "TEST", Outcome: "PASS", Digest: "sha256:claim"}
	if _, err := s.CompleteNativeHandoff(h); err == nil {
		t.Fatal("handoff accepted before native queue acknowledgement")
	}
	if err := s.SetOutboxSubmittedUnknown(outbox, queue); err != nil {
		t.Fatal(err)
	}
	const peerProject, peerSession = "other-project", "task_complete_native_handoff"
	_, peer, err := s.AdmitProjectTask(peerProject, "Unrelated peer task", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnrollSessionForProject(peerSession, peerProject); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimIdempotentForProject(peer.ID, peerProject, peerSession, peer.Version, outbox); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER fail_handoff_evidence BEFORE INSERT ON evidence BEGIN SELECT RAISE(ABORT, 'injected evidence failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CompleteNativeHandoff(h); err == nil {
		t.Fatal("handoff succeeded despite failed evidence insertion")
	}
	if status, err := s.DirectiveStatus(project, a, outbox); err != nil || status["state"] != "SUBMITTED_UNKNOWN" {
		t.Fatalf("failed handoff changed receipt: %+v, %v", status, err)
	}
	if state, err := s.AssignmentTaskState(project, a); err != nil || state != core.Assigned {
		t.Fatalf("failed handoff changed task state: %s, %v", state, err)
	}
	if _, err := s.db.Exec(`DROP TRIGGER fail_handoff_evidence`); err != nil {
		t.Fatal(err)
	}
	result, err := s.CompleteNativeHandoff(h)
	if err != nil {
		t.Fatal(err)
	}
	legacy := struct {
		ProjectID                                                  string
		Assignment                                                 core.Assignment
		OutboxID, QueueID, Receipt, Payload, Kind, Outcome, Digest string
	}{h.ProjectID, h.Assignment, h.OutboxID, h.QueueID, h.Receipt, h.Payload, h.Kind, h.Outcome, h.Digest}
	legacy.Assignment.State = ""
	legacyJSON, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	legacyHash := sha256.Sum256(legacyJSON)
	var actualHash string
	if err := s.db.QueryRow(`SELECT payload_hash FROM native_handoffs WHERE outbox_id=?`, outbox).Scan(&actualHash); err != nil || actualHash != hex.EncodeToString(legacyHash[:]) {
		t.Fatalf("digest-only replay hash changed from the prior wire format: %s, %v", actualHash, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if replay, err := s.CompleteNativeHandoff(h); err != nil || !reflect.DeepEqual(result, replay) {
		t.Fatalf("handoff replay=%v, %v; want %v", replay, err, result)
	}
	for _, kind := range []string{"DIRECTIVE_DELIVERY_OBSERVED", "CHECKPOINT_HANDOFF", "EVIDENCE_SUBMITTED"} {
		var count int
		if err := s.db.QueryRow(`SELECT count(*) FROM events WHERE kind=? AND assignment_id=?`, kind, a.ID).Scan(&count); err != nil || count != 1 {
			t.Fatalf("%s event count=%d, %v", kind, count, err)
		}
	}
	target, err := s.CommittedArtifactTarget(project, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcceptCommittedArtifact(target, CommittedArtifactObservation{Revision: strings.Repeat("b", 40),
		Path: target.Path, SHA256: digest, Size: 1}, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if replay, err := s.CompleteNativeHandoff(h); err != nil || !reflect.DeepEqual(result, replay) {
		t.Fatalf("independent acceptance prevented historical handoff replay=%v, %v", replay, err)
	}
	if err := s.RetireSession(project, worker); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CompleteNativeHandoff(h); err == nil {
		t.Fatal("retired session replayed a combined handoff")
	}
}
