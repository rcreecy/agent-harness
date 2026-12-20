package mcp

import (
	"strings"
	"testing"

	"agent-harness/internal/store"
)

func TestDirectorRecoveryChainV11(t *testing.T) {
	r := DirectorRecovery{Task: "review", Assignment: "a", Generation: 3, OriginalTurn: "turn", Receipt: "EXACT_RECEIPT_VERIFIED", Handoff: "UNCONFIRMED"}
	finalizeDirectorRecovery(&r, nil)
	if r.Acceptance != "UNCONFIRMED" || r.Capture != "UNCONFIRMED" || !strings.Contains(r.LastConfirmed, "Exact original receipt") || !strings.Contains(r.NextCheck, "handoff") || !strings.Contains(r.Summary, "No retry") {
		t.Fatalf("%+v", r)
	}
	t.Log(r.Summary)
	r = DirectorRecovery{Task: "A", Assignment: "a3", Generation: 3, CapturedRevision: "b", Capture: "PRESERVED_RECORD", TaskState: "ACCEPTED", Handoff: "RECORDED_CLAIM", Receipt: "RECORDED"}
	finalizeDirectorRecovery(&r, []DirectorEvidence{{Task: "A", Generation: 2, Revision: "a", Evidence: "old"}})
	if r.Acceptance != "UNCONFIRMED" || !strings.Contains(r.NextCheck, "matching") {
		t.Fatalf("%+v", r)
	}
	r = DirectorRecovery{Task: "A", Assignment: "a3", Generation: 3, Workspace: "w", Handoff: "RECORDED_CLAIM", Cleanup: "BLOCKED_PROOF_UNCONFIRMED"}
	capture := store.WorkspaceArtifactCapture{WorkspaceCandidate: store.WorkspaceCandidate{WorkspaceID: "w", Revision: "b", State: "PRESERVED"}, TaskID: "A", AssignmentID: "a3", Generation: 3, TaskVersion: 7}
	if !applyDirectorCapture(&r, capture) {
		t.Fatal("exact capture refused")
	}
	finalizeDirectorRecovery(&r, nil)
	if r.Capture != "PRESERVED_RECORD" || r.Acceptance != "UNCONFIRMED" || !strings.Contains(r.Summary, "cleanup proof") || !strings.Contains(r.Summary, "No retry") {
		t.Fatalf("%+v", r)
	}
	t.Log(r.Summary)
	r.TaskState = "ACCEPTED"
	finalizeDirectorRecovery(&r, []DirectorEvidence{{Task: "A", Generation: 3, Revision: "b", Evidence: "evidence"}})
	if r.Acceptance != "RECORDED_EXACT_ACCEPTANCE" || r.AcceptanceEvidence != "evidence" || r.Verification != "UNCONFIRMED" {
		t.Fatalf("%+v", r)
	}
	capture.Generation = 2
	if applyDirectorCapture(&r, capture) {
		t.Fatal("stale capture joined")
	}
}

func TestDirectorRecoveryWindowV11(t *testing.T) {
	v := DirectorBriefing{ProjectID: "p", MissionID: "m"}
	addDirectorRecovery(&v, nil, []store.NativeWorkerRequest{
		{NativeWorkerReservation: store.NativeWorkerReservation{ID: "r7", RequestID: "original", ProjectID: "p", MissionID: "m", State: "UNKNOWN"}},
		{NativeWorkerReservation: store.NativeWorkerReservation{ID: "foreign", RequestID: "FOREIGN_94", ProjectID: "p", MissionID: "foreign", State: "UNKNOWN"}},
	}, true)
	v.finish()
	if len(v.Recovery) != 1 || v.Recovery[0].Delivery != "UNKNOWN" || !strings.Contains(v.Recovery[0].Summary, "No retry") || strings.Contains(store.Marshal(v), "FOREIGN_94") {
		t.Fatalf("scoped recovery failed")
	}
	if !strings.Contains(strings.Join(v.Limitations, " "), "cannot establish historical expiry or disposition") {
		t.Fatal("bounded history certainty")
	}
}
