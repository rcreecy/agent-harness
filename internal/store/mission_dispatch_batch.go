package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"agent-harness/internal/core"
)

const batchSlotPrefix = "capacity-slot/"

func IsDispatchBatchSlot(request string) bool { return strings.HasPrefix(request, batchSlotPrefix) }

func (s *Store) OwnsDispatchBatchSlot(project, mission, request string) (bool, error) {
	if !IsDispatchBatchSlot(request) {
		return false, nil
	}
	var owned bool
	err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM mission_dispatch_batches
		WHERE project_id=? AND mission_id=? AND ? GLOB ('capacity-slot/'||nonce||'/[1-4]'))`, project, mission, request).Scan(&owned)
	return owned, err
}

type MissionDispatchBatch struct {
	RequestID        string           `json:"request_id"`
	MissionID        string           `json:"mission_id"`
	Limit            int              `json:"limit"`
	Results          []map[string]any `json:"results"`
	StopReason       string           `json:"stop_reason,omitempty"`
	nonce            string
	artifactEvidence string
}

func (b MissionDispatchBatch) NextSlot() string {
	return fmt.Sprintf("%s%s/%d", batchSlotPrefix, b.nonce, len(b.Results)+1)
}

func (s *Store) WithDispatchBatchLock(grant CoordinatorGrant, request string, fn func() error) error {
	return withDispatchProjectionLock(s.path+"/dispatch-batch/"+grant.MissionID+"/"+request, fn)
}

func (s *Store) ReserveDispatchBatch(grant CoordinatorGrant, request string, limit int) (MissionDispatchBatch, error) {
	return s.reserveDispatchBatch(grant, request, limit, "")
}

func (s *Store) ReserveArtifactDispatchBatch(grant CoordinatorGrant, evidenceID string, limit int) (MissionDispatchBatch, error) {
	if err := validateCoordinatorIdentifier("evidence", evidenceID); err != nil {
		return MissionDispatchBatch{}, err
	}
	return s.reserveDispatchBatch(grant, ArtifactCapacityRequestID(evidenceID), limit, evidenceID)
}

func (s *Store) ReserveReviewDispatchBatch(grant CoordinatorGrant, evidenceID string) (MissionDispatchBatch, error) {
	if err := validateCoordinatorIdentifier("evidence", evidenceID); err != nil {
		return MissionDispatchBatch{}, err
	}
	return s.reserveDispatchBatch(grant, ReviewCapacityRequestID(evidenceID), grant.MaxConcurrency, evidenceID)
}

func (s *Store) reserveDispatchBatch(grant CoordinatorGrant, request string, limit int, evidenceID string) (MissionDispatchBatch, error) {
	if !grant.WorkspaceWriters || limit < 1 || limit > grant.MaxConcurrency || IsDispatchBatchSlot(request) {
		return MissionDispatchBatch{}, errors.New("capacity fill requires a managed workspace grant, external request ID and limit within delegation")
	}
	if err := validateCoordinatorIdentifier("request", request); err != nil {
		return MissionDispatchBatch{}, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return MissionDispatchBatch{}, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return MissionDispatchBatch{}, err
	}
	if evidenceID != "" && isReviewCapacityRequest(request) {
		if err := reviewCapacityAuthorized(tx, grant, request, evidenceID); err != nil {
			return MissionDispatchBatch{}, err
		}
	} else if evidenceID != "" {
		if err := artifactCapacityAuthorized(tx, grant, request, limit, evidenceID); err != nil {
			return MissionDispatchBatch{}, err
		}
	}
	batch, err := readDispatchBatch(tx, grant, request)
	if err == nil {
		if batch.Limit != limit || batch.artifactEvidence != evidenceID {
			return MissionDispatchBatch{}, errors.New("capacity request already has a different limit")
		}
		return batch, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return MissionDispatchBatch{}, err
	}
	if evidenceID == "" && (IsArtifactCapacityRequest(request) || isReviewCapacityRequest(request)) {
		return MissionDispatchBatch{}, errors.New("capacity namespace is reserved for accepted continuation")
	}
	if err := requireCoordinatorDispatch(tx, grant, ""); err != nil {
		mission, bindingErr := requireCoordinatorGrantBinding(tx, grant)
		if evidenceID == "" || bindingErr != nil || mission.status != core.MissionCompleted {
			return MissionDispatchBatch{}, err
		}
	}
	batch = MissionDispatchBatch{RequestID: request, MissionID: grant.MissionID, Limit: limit,
		nonce: core.NewID(), Results: make([]map[string]any, 0, limit), artifactEvidence: evidenceID}
	_, err = tx.Exec(`INSERT INTO mission_dispatch_batches(project_id,mission_id,request_id,coordinator_session_id,
		grant_version,nonce,slot_limit,results,created_at,artifact_evidence_id) VALUES(?,?,?,?,?,?,?,'[]',?,NULLIF(?,''))`,
		grant.ProjectID, grant.MissionID, request, grant.SessionID, grant.Version, batch.nonce, limit, time.Now().UTC().Format(time.RFC3339Nano), evidenceID)
	if err != nil {
		return MissionDispatchBatch{}, err
	}
	return batch, tx.Commit()
}

func readDispatchBatch(tx *sql.Tx, grant CoordinatorGrant, request string) (MissionDispatchBatch, error) {
	b := MissionDispatchBatch{RequestID: request, MissionID: grant.MissionID}
	var owner, raw string
	var version int
	err := tx.QueryRow(`SELECT coordinator_session_id,grant_version,nonce,slot_limit,results,stop_reason,COALESCE(artifact_evidence_id,'')
		FROM mission_dispatch_batches WHERE project_id=? AND mission_id=? AND request_id=?`,
		grant.ProjectID, grant.MissionID, request).Scan(&owner, &version, &b.nonce, &b.Limit, &raw, &b.StopReason, &b.artifactEvidence)
	if err != nil {
		return MissionDispatchBatch{}, err
	}
	if owner != grant.SessionID || version != grant.Version {
		return MissionDispatchBatch{}, errors.New("capacity request belongs to a different coordinator grant")
	}
	if b.Limit < 1 || b.Limit > instanceConcurrencyLimit || len(raw) > 128<<10 ||
		json.Unmarshal([]byte(raw), &b.Results) != nil || b.Results == nil || len(b.Results) > b.Limit {
		return MissionDispatchBatch{}, errors.New("invalid stored capacity result")
	}
	return b, nil
}

// ResolveStoppedDispatchBatchSlot recovers a terminal, fenced or superseded
// slot without creating a continuation or directive.
func (s *Store) ResolveStoppedDispatchBatchSlot(grant CoordinatorGrant, batch MissionDispatchBatch) (map[string]any, string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	mission, err := requireCoordinatorGrantBinding(tx, grant)
	if err != nil {
		return nil, "", err
	}
	terminal := mission.status == core.MissionCompleted
	current, err := readDispatchBatch(tx, grant, batch.RequestID)
	if err != nil || current.nonce != batch.nonce || current.NextSlot() != batch.NextSlot() || current.StopReason != "" {
		return nil, "", errors.New("capacity batch changed before terminal recovery")
	}
	slot := current.NextSlot()
	var decision map[string]any
	stop := "MISSION_DECISION"
	var raw string
	err = tx.QueryRow(`SELECT response FROM idempotency WHERE scope=? AND request_id=? AND payload_hash=?
		AND length(CAST(response AS BLOB))<=16384`, "mission_continue/"+grant.MissionID, slot,
		hashMissionContinuation(grant.ProjectID, grant.MissionID)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		if !terminal {
			return nil, "", nil
		}
		decision = map[string]any{"project_id": grant.ProjectID, "mission_id": grant.MissionID,
			"mission_state": core.MissionCompleted, "action": "COMPLETE", "reason": "mission completed before this capacity slot"}
	} else {
		if err != nil {
			return nil, "", err
		}
		if json.Unmarshal([]byte(raw), &decision) != nil || decision["coordinator_session"] != grant.SessionID ||
			decision["project_id"] != grant.ProjectID || decision["mission_id"] != grant.MissionID {
			return nil, "", errors.New("terminal capacity slot decision is outside its authorized binding")
		}
		if decision["action"] == "DISPATCH" && decision["dispatch"] == nil {
			linked, err := recoverMissionDispatch(tx, grant.ProjectID, MissionDispatch{
				MissionID: grant.MissionID, RequestID: slot, Coordinator: grant.SessionID,
			})
			if err != nil {
				return nil, "", err
			}
			if linked == nil {
				if terminal {
					decision["action"], decision["reason"] = "COMPLETE", "mission completed before the capacity slot was linked"
				} else {
					recorded, err := readMissionDispatchDecision(tx, grant.ProjectID, grant.MissionID, slot)
					if err != nil {
						return nil, "", err
					}
					if recorded.Finalized {
						return nil, "", errors.New("continuation has no unfinished dispatch decision")
					}
					var epoch int
					if err := tx.QueryRow(`SELECT dispatch_epoch FROM missions WHERE id=? AND project_id=?`, grant.MissionID, grant.ProjectID).Scan(&epoch); err != nil {
						return nil, "", err
					}
					if mission.status != core.MissionPaused && recorded.DispatchEpoch == epoch {
						var version int
						err := tx.QueryRow(`SELECT version FROM tasks WHERE id=? AND mission_id=?`,
							recorded.TaskID, grant.MissionID).Scan(&version)
						if err != nil {
							return nil, "", err
						}
						reason := ""
						if version > recorded.TaskVersion {
							reason = "TASK_VERSION_CHANGED"
						} else {
							policy, err := readTaskDispatchPolicyVersions(tx, grant.MissionID, recorded.TaskID)
							if err != nil {
								return nil, "", err
							}
							if policy != recorded.PolicyVersions {
								reason = "TASK_DISPATCH_POLICY_CHANGED"
							}
						}
						if reason == "" {
							return nil, "", nil
						}
						// This request has no linked delivery and its exact selected
						// version can no longer be claimed. A later slot can reselect.
						decision["dispatch"] = map[string]any{"project_id": grant.ProjectID, "mission_id": grant.MissionID,
							"mode": "ACTIVE", "limit": 1, "considered": 1, "results": []map[string]any{{
								"task_id": recorded.TaskID, "state": "SKIPPED", "reason": reason,
							}}}
						stop = ""
					} else {
						decision["action"], decision["reason"] = "WAIT", "mission dispatch changed before the capacity slot was linked"
					}
				}
			} else {
				if !terminal {
					return nil, "", nil
				}
				decision["dispatch"] = map[string]any{"project_id": grant.ProjectID, "mission_id": grant.MissionID,
					"mode": "ACTIVE", "limit": 1, "considered": 1, "results": []map[string]any{linked}}
			}
		} else if !terminal {
			return nil, "", nil
		}
	}
	return map[string]any{"ok": true, "operation": "mission_continue", "decision": decision}, stop, nil
}

func (s *Store) RecordDispatchBatchSlot(grant CoordinatorGrant, batch MissionDispatchBatch, outcome map[string]any, stop string) (MissionDispatchBatch, error) {
	if batch.StopReason != "" || len(batch.Results) >= batch.Limit {
		return MissionDispatchBatch{}, errors.New("capacity batch is already terminal")
	}
	before := Marshal(batch.Results)
	batch.Results = append(batch.Results, outcome)
	if stop == "" && len(batch.Results) == batch.Limit {
		stop = "LIMIT_REACHED"
	}
	batch.StopReason = stop
	results := Marshal(batch.Results)
	if len(results) > 128<<10 {
		return MissionDispatchBatch{}, errors.New("capacity batch exceeded its response bound")
	}
	result, err := s.db.Exec(`UPDATE mission_dispatch_batches SET results=?,stop_reason=?
		WHERE project_id=? AND mission_id=? AND request_id=? AND coordinator_session_id=? AND grant_version=?
		AND nonce=? AND stop_reason='' AND results=?`, results, stop, grant.ProjectID, grant.MissionID,
		batch.RequestID, grant.SessionID, grant.Version, batch.nonce, before)
	if err != nil {
		return MissionDispatchBatch{}, err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return MissionDispatchBatch{}, errors.New("capacity batch changed before recording the slot")
	}
	return batch, nil
}

type UnfinishedCapacityRequest struct {
	RequestID string `json:"request_id"`
	Limit     int    `json:"limit"`
}

func (s *Store) CoordinatorUnfinishedCapacityRequests(grant CoordinatorGrant) ([]UnfinishedCapacityRequest, bool, error) {
	const maximum = 8
	tx, err := s.db.Begin()
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return nil, false, err
	}
	rows, err := tx.Query(`SELECT request_id,slot_limit FROM mission_dispatch_batches
		WHERE project_id=? AND mission_id=? AND coordinator_session_id=? AND grant_version=? AND stop_reason='' AND artifact_evidence_id IS NULL
		ORDER BY created_at,request_id LIMIT ?`, grant.ProjectID, grant.MissionID, grant.SessionID, grant.Version, maximum+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var requests []UnfinishedCapacityRequest
	for rows.Next() {
		if len(requests) == maximum {
			return requests, true, nil
		}
		var request UnfinishedCapacityRequest
		if err := rows.Scan(&request.RequestID, &request.Limit); err != nil {
			return nil, false, err
		}
		requests = append(requests, request)
	}
	return requests, false, rows.Err()
}
