package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
)

const approvalAuditLimit = 64

// ApprovalAuditEntry is deliberately a metadata-only projection. No command,
// file content, native request ID, endpoint, or operator response is exposed.
type ApprovalAuditEntry struct {
	TaskVersion          int                `json:"task_version"`
	AssignmentGeneration int                `json:"assignment_generation"`
	ReservationID        string             `json:"reservation_id"`
	TurnID               string             `json:"turn_id"`
	Profile              AgentDefinitionRef `json:"profile"`
	RequestKey           string             `json:"request_key"`
	TaskID               string             `json:"task_id"`
	AssignmentID         string             `json:"assignment_id"`
	Category             string             `json:"category"`
	State                string             `json:"state"`
	EvidenceClass        string             `json:"evidence_class"`
	ObservedAt           string             `json:"observed_at"`
	GrantVersion         int                `json:"grant_version"`
	DispatchGeneration   int                `json:"dispatch_generation"`
	Revision             int                `json:"revision"`
}

type ApprovalAudit struct {
	Entries   []ApprovalAuditEntry `json:"entries"`
	Truncated bool                 `json:"truncated"`
}

// RecordApprovalFixture preserves read-only protocol observations for isolated
// qualification. No production ingress exists until a native client is qualified.
// Even a clear event never establishes a human decision or execution result.
func (s *Store) RecordApprovalFixture(grant CoordinatorGrant, reservation string, expectedGeneration int, frame nativecontrol.ApprovalFrame) error {
	if frame.Event != "REQUEST_OBSERVED" && frame.Event != "RESOLVED_OBSERVED" && frame.Event != "OBSERVATION_LOST" {
		return errors.New("unsupported approval audit event")
	}
	if frame.RequestID == "" || len(frame.RequestID) > 130 || !validApprovalDigest(frame.PayloadSHA256) || !validApprovalDigest(frame.EnvelopeSHA256) {
		return errors.New("invalid approval observation identity")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	mission, err := requireCoordinatorGrantBinding(tx, grant)
	if err != nil {
		return err
	}
	generation, err := readDispatchGeneration(tx)
	if err != nil {
		return err
	}
	if generation != expectedGeneration {
		return core.ErrStaleVersion
	}
	pending, _, err := readRestoreCustody(tx)
	if err != nil {
		return err
	}
	var mode string
	if err := tx.QueryRow(`SELECT value FROM runtime_state WHERE key='dispatch_mode'`).Scan(&mode); err != nil {
		return err
	}
	if pending || mode != "ENABLED" || mission.status != core.MissionActive {
		return errors.New("approval observation is fenced by pause or restore")
	}
	target, err := readFreshRecoveryTarget(tx, grant, reservation)
	if err != nil {
		return err
	}
	if target.StartedTurnID == "" || target.Assignment.SessionID != frame.ThreadID || target.Assignment.State != "ACTIVE" && target.Assignment.State != "CLAIMED" {
		return errors.New("approval observation requires exact live fresh assignment")
	}
	if frame.Event != "RESOLVED_OBSERVED" && (frame.TurnID != target.StartedTurnID || frame.ItemID == "") {
		return errors.New("approval observation does not match the original turn")
	}
	var taskVersion int
	if err := tx.QueryRow(`SELECT version FROM tasks WHERE id=?`, target.Assignment.TaskID).Scan(&taskVersion); err != nil {
		return err
	}
	var manifestBody, manifestDigest string
	if err := tx.QueryRow(`SELECT CASE WHEN length(CAST(manifest AS BLOB)) BETWEEN 1 AND ? THEN manifest ELSE '' END,CASE WHEN length(digest)=71 THEN digest ELSE '' END FROM fresh_writer_contexts WHERE reservation_id=?`, maxFreshExecutionManifestBytes, reservation).Scan(&manifestBody, &manifestDigest); err != nil {
		return err
	}
	manifest, err := decodeFreshExecutionManifest(manifestBody, manifestDigest)
	if err != nil || manifest.TaskID != target.Assignment.TaskID || manifest.Generation != target.Assignment.Generation || manifest.Context.AgentDefinition.Role != target.Role {
		return errors.New("approval observation requires exact pinned profile")
	}
	profile := manifest.Context.AgentDefinition.AgentDefinitionRef
	if !workflowKey.MatchString(profile.Name) || profile.Version < 1 {
		return errors.New("invalid approval profile pin")
	}
	route := approvalHash(Marshal([]string{grant.NativeSocket, target.Profile, target.Workspace.ID, target.Workspace.Directory, target.Workspace.AdminID, target.Digest, manifestDigest}))
	key := approvalHash(Marshal([]string{grant.ProjectID, grant.MissionID, reservation, target.Assignment.ID, target.StartedTurnID, frame.RequestID}))
	var revision, oldGrant, oldGeneration, oldTaskVersion, oldWorkspaceVersion int
	var oldPayload, oldEnvelope, oldCategory, oldState, oldRoute, oldItem, oldApproval string
	err = tx.QueryRow(`SELECT revision,grant_version,dispatch_generation,task_version,workspace_version,payload_sha256,envelope_sha256,category,state,route_sha256,item_id,approval_id
	 FROM native_approval_audit WHERE request_key=? ORDER BY revision DESC LIMIT 1`, key).Scan(&revision, &oldGrant, &oldGeneration, &oldTaskVersion, &oldWorkspaceVersion, &oldPayload, &oldEnvelope, &oldCategory, &oldState, &oldRoute, &oldItem, &oldApproval)
	state, category := frame.Event, frame.Category
	if err == nil {
		if oldGrant != grant.Version || oldGeneration != generation || oldTaskVersion != taskVersion || oldWorkspaceVersion != target.Workspace.Version || oldRoute != route {
			return errors.New("prior approval observation belongs to a displaced context")
		}
		if oldState == "RESOLVED_OBSERVED" || oldState == "CONFLICT_OBSERVED" {
			return errors.New("approval observation is no longer pending")
		}
		category = oldCategory
		if frame.Event != "RESOLVED_OBSERVED" {
			if oldPayload != frame.PayloadSHA256 || oldItem != frame.ItemID || oldApproval != frame.ApprovalID || oldCategory != frame.Category {
				state = "CONFLICT_OBSERVED"
			} else if frame.Event == "OBSERVATION_LOST" {
				if oldState == "OBSERVATION_LOST" {
					return nil
				}
			} else if oldEnvelope == frame.EnvelopeSHA256 && oldState != "OBSERVATION_LOST" {
				return nil
			} else {
				state = "REPLAY_OBSERVED"
			}
		} else {
			frame.ItemID, frame.ApprovalID = oldItem, oldApproval
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	} else if frame.Event != "REQUEST_OBSERVED" {
		return errors.New("no matching observed native request")
	}
	if category != "COMMAND" && category != "FILE_CHANGE" && category != "UNSUPPORTED" {
		return errors.New("invalid approval category")
	}
	if revision >= approvalAuditLimit {
		return errors.New("approval observation audit bound reached")
	}
	var count int
	if err := tx.QueryRow(`SELECT count(*) FROM native_approval_audit WHERE project_id=? AND mission_id=?`, grant.ProjectID, grant.MissionID).Scan(&count); err != nil {
		return err
	}
	if count >= 1024 {
		return errors.New("mission approval observation audit bound reached")
	}
	_, err = tx.Exec(`INSERT INTO native_approval_audit(request_key,revision,project_id,mission_id,task_id,task_version,assignment_id,assignment_generation,reservation_id,workspace_id,workspace_version,grant_version,dispatch_generation,outbox_id,thread_id,turn_id,request_id,item_id,approval_id,category,state,profile_name,profile_version,manifest_digest,evidence_class,route_sha256,payload_sha256,envelope_sha256,native_started_at_ms,observed_at)
	 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, key, revision+1, grant.ProjectID, grant.MissionID, target.Assignment.TaskID, taskVersion, target.Assignment.ID, target.Assignment.Generation, reservation, target.Workspace.ID, target.Workspace.Version, grant.Version, generation, target.OutboxID, frame.ThreadID, target.StartedTurnID, frame.RequestID, frame.ItemID, frame.ApprovalID, category, state, profile.Name, profile.Version, manifestDigest, "FIXTURE", route, frame.PayloadSHA256, frame.EnvelopeSHA256, frame.StartedAtMS, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return err
	}
	return tx.Commit()
}

func validApprovalDigest(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == sha256.Size && hex.EncodeToString(decoded) == value
}
func approvalHash(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

func (s *Store) CoordinatorApprovalAudit(grant CoordinatorGrant) (ApprovalAudit, error) {
	view := ApprovalAudit{Entries: []ApprovalAuditEntry{}}
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return view, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return view, err
	}
	if grant.WorkspaceCleanupOnly() || grant.WriterArchiveRecoveryOnly() {
		return view, errors.New("approval audit requires a mission read grant")
	}
	rows, err := tx.Query(`SELECT request_key,task_id,assignment_id,category,state,observed_at,grant_version,dispatch_generation,revision,task_version,assignment_generation,reservation_id,turn_id,profile_name,profile_version,evidence_class FROM native_approval_audit WHERE project_id=? AND mission_id=? ORDER BY observed_at DESC,request_key,revision DESC LIMIT ?`, grant.ProjectID, grant.MissionID, approvalAuditLimit+1)
	if err != nil {
		return view, err
	}
	defer rows.Close()
	for rows.Next() {
		var entry ApprovalAuditEntry
		if err := rows.Scan(&entry.RequestKey, &entry.TaskID, &entry.AssignmentID, &entry.Category, &entry.State, &entry.ObservedAt, &entry.GrantVersion, &entry.DispatchGeneration, &entry.Revision, &entry.TaskVersion, &entry.AssignmentGeneration, &entry.ReservationID, &entry.TurnID, &entry.Profile.Name, &entry.Profile.Version, &entry.EvidenceClass); err != nil {
			return ApprovalAudit{}, err
		}
		if len(view.Entries) == approvalAuditLimit {
			view.Truncated = true
			break
		}
		if _, err := time.Parse(time.RFC3339Nano, entry.ObservedAt); err != nil {
			return ApprovalAudit{}, errors.New("invalid approval audit record")
		}
		if !validApprovalDigest(entry.RequestKey) || entry.EvidenceClass != "FIXTURE" || entry.TaskVersion < 1 || entry.AssignmentGeneration < 1 || entry.Profile.Version < 1 || !workflowKey.MatchString(entry.Profile.Name) || validateCoordinatorIdentifier("task", entry.TaskID) != nil || validateCoordinatorIdentifier("assignment", entry.AssignmentID) != nil || validateCoordinatorIdentifier("reservation", entry.ReservationID) != nil || validateCoordinatorIdentifier("turn", entry.TurnID) != nil || entry.Revision < 1 || entry.GrantVersion < 1 || entry.DispatchGeneration < 1 || (entry.Category != "COMMAND" && entry.Category != "FILE_CHANGE" && entry.Category != "UNSUPPORTED") {
			return ApprovalAudit{}, errors.New("invalid approval audit record")
		}
		switch entry.State {
		case "REQUEST_OBSERVED", "REPLAY_OBSERVED", "RESOLVED_OBSERVED", "CONFLICT_OBSERVED", "OBSERVATION_LOST":
		default:
			return ApprovalAudit{}, errors.New("invalid approval audit record")
		}

		view.Entries = append(view.Entries, entry)
	}
	return view, rows.Err()
}

// ApprovalReadState fences the new inbox's *native observation* independently
// from access to durable metadata. Restored copies can read their audit only.
type ApprovalReadState struct {
	Generation int
	Status     string
	Available  bool
}

func (s *Store) CoordinatorApprovalReadState(grant CoordinatorGrant) (ApprovalReadState, error) {
	var state ApprovalReadState
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return state, err
	}
	defer tx.Rollback()
	mission, err := requireCoordinatorGrantBinding(tx, grant)
	if err != nil {
		return state, err
	}
	if grant.WorkspaceCleanupOnly() || grant.WriterArchiveRecoveryOnly() {
		return state, errors.New("approval observation requires a mission read grant")
	}
	state.Generation, err = readDispatchGeneration(tx)
	if err != nil {
		return state, err
	}
	pending, _, err := readRestoreCustody(tx)
	if err != nil {
		return state, err
	}
	var mode string
	if err := tx.QueryRow(`SELECT value FROM runtime_state WHERE key='dispatch_mode'`).Scan(&mode); err != nil {
		return state, err
	}
	switch {
	case pending:
		state.Status = "RESTORE_PENDING"
	case mode != "ENABLED":
		state.Status = "DISPATCH_PAUSED_OR_UNCONFIRMED"
	case mission.status != core.MissionActive:
		state.Status = "MISSION_NOT_ACTIVE"
	default:
		state.Status = "OBSERVATION_AVAILABLE"
		state.Available = true
	}
	return state, nil
}
