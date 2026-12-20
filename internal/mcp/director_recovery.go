package mcp

import (
	"strings"

	"agent-harness/internal/activation"
	"agent-harness/internal/store"
)

type directorRecoveryObservation struct {
	Capture    store.WorkspaceArtifactCapture
	Cleanup    string
	Obligation string
}

// These store entry points validate and read existing records only. In
// particular, CaptureReplay does not execute a replay or inspect Git bytes.
func (s *Server) readDirectorRecoveryEvidence(grant store.CoordinatorGrant, inventory *activation.NativeAssignmentInventory) map[string]directorRecoveryObservation {
	out := map[string]directorRecoveryObservation{}
	for _, a := range inventoryAssignments(inventory) {
		if a.WorkspaceID == "" || a.AssignmentID == "" || a.Generation < 1 {
			continue
		}
		var obs directorRecoveryObservation
		if grant.AllowWorkspaceCapture {
			if c, found, err := s.Store.CoordinatorWorkspaceCaptureRecord(grant, a.WorkspaceID, a.TaskID, a.AssignmentID, a.Generation); err == nil && found {
				obs.Capture = c
			}
		}
		if w, obligation, c, err := s.Store.CoordinatorWorkspaceCleanup(grant, a.WorkspaceID); err == nil && w.ID == a.WorkspaceID {
			obs.Obligation = obligation
			switch {
			case w.State == "REMOVED":
				obs.Cleanup = "REMOVAL_RECORDED"
			case obligation == "RETAINED_USED_WRITER_WORKSPACE":
				if c.State == "PRESERVED" && c.TaskID == a.TaskID && c.AssignmentID == a.AssignmentID && c.Generation == a.Generation {
					if grant.AllowWorkspaceCapture {
						obs.Capture = c
					}
					obs.Cleanup = "PROOF_RECORDED"
				} else {
					obs.Cleanup = "BLOCKED_PROOF_UNCONFIRMED"
				}
			case obligation != "":
				obs.Cleanup = "BLOCKED_OBLIGATION"
			}
		}
		out[a.ReservationID] = obs
	}
	return out
}

func applyDirectorCapture(r *DirectorRecovery, c store.WorkspaceArtifactCapture) bool {
	if r.Workspace == "" || r.Workspace != c.WorkspaceID || r.Task != c.TaskID || r.Assignment == "" || r.Assignment != c.AssignmentID ||
		r.Generation < 1 || r.Generation != c.Generation || c.TaskVersion < 1 || c.Revision == "" {
		return false
	}
	r.CapturedRevision = c.Revision
	r.CaptureTaskVersion = c.TaskVersion
	r.Capture = "CAPTURE_PENDING"
	if c.State == "PRESERVED" {
		r.Capture = "PRESERVED_RECORD"
	}
	return true
}

// Interpret only an exact scoped capture and acceptance reference. A later
// observation must not fill an earlier unobserved prerequisite.
func finalizeDirectorRecovery(r *DirectorRecovery, evidence []DirectorEvidence) {
	if r.Receipt == "" {
		r.Receipt = "UNCONFIRMED"
	}
	if r.Handoff == "" {
		r.Handoff = "UNCONFIRMED"
	}
	if r.Capture == "" {
		r.Capture = "UNCONFIRMED"
	}
	if r.Verification == "" {
		r.Verification = "UNCONFIRMED"
	}
	if r.Cleanup == "" {
		r.Cleanup = "UNKNOWN"
	}
	r.Acceptance = "UNCONFIRMED"
	r.AcceptanceEvidence = ""
	var text []string
	switch r.Receipt {
	case "EXACT_RECEIPT_VERIFIED":
		r.LastConfirmed = "Exact original receipt verified in the scoped record"
		r.NextCheck = "Inspect the original handoff and terminal turn record."
		text = append(text, "Exact original receipt verified.")
	case "RECORDED":
		r.LastConfirmed = "Recorded original turn identity"
		r.NextCheck = "Inspect the original receipt and handoff binding."
		text = append(text, "Original turn identity recorded; exact receipt verification unconfirmed.")
	default:
		r.NextCheck = "Inspect the original request, reservation and receipt; retain uncertainty and custody."
		text = append(text, "Original receipt unconfirmed.")
	}
	switch r.Handoff {
	case "RECORDED_CLAIM":
		r.LastConfirmed = "Recorded handoff claim"
		r.NextCheck = "Inspect exact capture and matching independent verification evidence."
		text = append(text, "Handoff claim recorded.")
	case "MISSING":
		r.NextCheck = "Inspect original terminal turn and recorded handoff. Retain custody."
		text = append(text, "Handoff missing.")
	default:
		text = append(text, "Handoff unconfirmed.")
	}
	if r.NativeState == "WAITING_ON_APPROVAL" || r.NativeState == "WAITING_ON_USER_INPUT" {
		text = append(text, "Recorded native wait requires exact current request inspection.")
	}
	if r.Capture == "PRESERVED_RECORD" {
		r.LastConfirmed = "Exact custody capture record preserved"
		r.NextCheck = "Inspect matching independent verification and protected acceptance for this revision."
		text = append(text, "Exact custody capture recorded; bytes not reverified by this read.")
	}
	if r.Capture == "CAPTURE_PENDING" {
		text = append(text, "Capture pending; preservation unconfirmed.")
	}
	if r.TaskState == "ACCEPTED" && r.CapturedRevision != "" && r.Capture == "PRESERVED_RECORD" {
		for _, e := range evidence {
			if e.Task == r.Task && e.Generation == r.Generation && e.Revision == r.CapturedRevision && e.Evidence != "" {
				if r.AcceptanceEvidence != "" && r.AcceptanceEvidence != e.Evidence {
					r.AcceptanceEvidence = ""
					break
				}
				r.AcceptanceEvidence = e.Evidence
			}
		}
	}
	if r.AcceptanceEvidence != "" {
		r.Acceptance = "RECORDED_EXACT_ACCEPTANCE"
		r.LastConfirmed = "Exact protected acceptance reference recorded"
		r.NextCheck = "Inspect current cleanup proof and required retirement disposition."
		text = append(text, "Matching protected acceptance reference recorded.")
	} else {
		text = append(text, "Acceptance unconfirmed for this assignment and revision.")
	}
	if r.Verification == "UNCONFIRMED" {
		text = append(text, "Named verification remains unconfirmed by this read.")
	}
	switch r.Cleanup {
	case "BLOCKED_PROOF_UNCONFIRMED", "BLOCKED_OBLIGATION":
		r.NextCheck = "Inspect current custody and cleanup proof; retain evidence."
		text = append(text, "Retain custody; cleanup proof or disposition is outstanding.")
	case "PROOF_RECORDED":
		text = append(text, "Durable cleanup proof recorded; current execution eligibility and removal unconfirmed.")
	case "REMOVAL_RECORDED":
		text = append(text, "Workspace removal recorded; physical absence not reobserved.")
	default:
		text = append(text, "Cleanup eligibility unknown.")
	}
	text = append(text, "No retry or recovery action performed.")
	r.Summary = strings.Join(text, " ")
}
