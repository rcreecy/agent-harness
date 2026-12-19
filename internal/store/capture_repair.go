package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"agent-harness/internal/core"
)

type CaptureRepairInput struct {
	ReservationID   string `json:"reservation_id"`
	EvidenceID      string `json:"evidence_id"`
	ExpectedVersion int    `json:"expected_version"`
	Revision        string `json:"rejected_revision"`
	ReportSHA256    string `json:"report_sha256"`
	ExpectedSHA256  string `json:"repaired_sha256"`
	OpenEnded       bool   `json:"open_ended,omitempty"`
	Reason          string `json:"reason"`
}

type CaptureRepairContext struct {
	DirectiveSnapshotCapture
	Revision     string `json:"rejected_revision"`
	EvidenceID   string `json:"evidence_id"`
	ReportSHA256 string `json:"report_sha256"`
	FindingID    string `json:"finding_id"`
	Reason       string `json:"reason"`
}

type CaptureRepair struct {
	TaskID   string               `json:"task_id"`
	Profile  AgentDefinitionRef   `json:"agent_definition"`
	Rejected CaptureRepairContext `json:"capture_repair"`
}

// AuthorizeCaptureRepairWithLockHeld admits one fresh repair from an exact
// failed review under the current grant. Caller verifies the preserved Git
// input while holding the dispatch lock. The original handoffs remain gated.
func (s *Store) AuthorizeCaptureRepairWithLockHeld(grant CoordinatorGrant, input CaptureRepairInput,
	verify func(Workspace, WorkspaceArtifactCapture) error,
) (CaptureRepair, error) {
	var result CaptureRepair
	if validateBoundedIdentifier("review reservation", input.ReservationID) != nil ||
		validateBoundedIdentifier("review evidence", input.EvidenceID) != nil || input.ExpectedVersion < 1 ||
		!reviewRevisionPattern.MatchString(input.Revision) || !reviewDigestPattern.MatchString(input.ReportSHA256) ||
		(input.OpenEnded && input.ExpectedSHA256 != "") ||
		(!input.OpenEnded && !reviewDigestPattern.MatchString(input.ExpectedSHA256)) || verify == nil {
		return result, errors.New("capture repair requires exact settled review, candidate and selected output policy")
	}
	if err := validateBlockerText("capture repair reason", input.Reason, 400); err != nil {
		return result, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	mission, err := requireCoordinatorGrant(tx, grant)
	if err != nil {
		return result, err
	}
	if !validWorkspaceWriterGrant(grant) || !grant.AllowWorkspaceCapture || grant.WorkspacePrepareRoot == "" ||
		(input.OpenEnded && !grant.AllowOpenEndedGit) {
		return result, errors.New("capture repair requires managed worktree and capture authority")
	}
	var prior string
	err = tx.QueryRow(`SELECT r.task_id,r.request FROM capture_repairs r JOIN tasks t ON t.id=r.task_id
		WHERE r.evidence_id=? AND t.mission_id=?`, input.EvidenceID, mission.MissionID).Scan(&result.TaskID, &prior)
	if err == nil {
		if prior != Marshal(input) {
			return CaptureRepair{}, errors.New("capture repair evidence already authorized a different request")
		}
		context, err := readCaptureRepairContext(tx, result.TaskID)
		if err != nil || context == nil {
			return CaptureRepair{}, errors.New("stored capture repair context is unavailable")
		}
		profile, err := readTaskAgentDefinition(tx, result.TaskID)
		if err != nil || profile == nil {
			return CaptureRepair{}, errors.New("stored capture repair profile is unavailable")
		}
		result.Rejected, result.Profile = *context, profile.AgentDefinitionRef
		return result, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return CaptureRepair{}, err
	}
	review, err := readFailedCaptureReviewSettlement(tx, grant, input.ReservationID, input.EvidenceID)
	if err != nil {
		return result, err
	}
	if review.SettledTurnID == "" || review.Workspace.BaseRevision != input.Revision || review.ReportSHA256 != input.ReportSHA256 {
		return result, errors.New("capture repair must match the settled report and rejected revision")
	}
	if err := requireCoordinatorDispatch(tx, grant, review.Assignment.TaskID); err != nil {
		return result, err
	}
	var reviewVersion int
	if err := tx.QueryRow(`SELECT version FROM tasks WHERE id=?`, review.Assignment.TaskID).Scan(&reviewVersion); err != nil {
		return result, err
	}
	if reviewVersion != input.ExpectedVersion {
		return result, core.ErrStaleVersion
	}
	workspace, capture, err := captureSnapshotSource(tx, grant, review.Capture.SourceWorkspaceID)
	if err != nil {
		return result, err
	}
	source, err := readCommittedArtifactTarget(tx, mission.ProjectID, mission.MissionID, capture.TaskID)
	if err != nil || !capture.MatchesTarget(source) || capture.Revision != input.Revision ||
		input.OpenEnded != (capture.ScopeJSON != "") || capture.SHA256 == input.ExpectedSHA256 || workspace.BaseRevision != grant.WorkspacePrepareBase {
		return result, errors.New("capture repair requires the current rejected handoff and changed output under its original base")
	}
	policy := committedArtifactPolicy{Path: capture.Path, ExpectedSHA256: input.ExpectedSHA256}
	objective := "Repair the captured artifact using the pinned capture_repair context. Read the rejected file from its exact Git revision and path and confirm its SHA-256. "
	if input.OpenEnded {
		scope, err := ParseOpenEndedGitScope(capture.ScopeJSON)
		if err != nil {
			return result, err
		}
		policy.OpenEnded = &scope
		if err := grant.authorizeOpenEndedGit(&policy); err != nil {
			return result, err
		}
		objective = "Repair the behavior within the original pinned Git scope. Use capture_repair to inspect the rejected revision and measured files. Report the remediation and submit an UNKNOWN COMMITTED_ARTIFACT handoff without an output digest. "
	}
	if err := requireCoordinatorDispatch(tx, grant, capture.TaskID); err != nil {
		return result, err
	}
	if _, err := settledCaptureWriter(tx, grant, capture); err != nil {
		return result, err
	}
	var spent bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM capture_repairs WHERE source_workspace_id=? OR task_id=?)`,
		workspace.ID, source.TaskID).Scan(&spent); err != nil || spent {
		return result, errors.New("the capture repair budget has been spent")
	}
	profile, err := readTaskAgentDefinition(tx, capture.TaskID)
	if err != nil || profile == nil || profile.Role != core.RoleImplementation {
		return result, errors.New("capture repair requires the original implementation profile")
	}
	if err := verify(workspace, capture); err != nil {
		return result, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result.Rejected = CaptureRepairContext{DirectiveSnapshotCapture: review.Capture, Revision: capture.Revision,
		EvidenceID: input.EvidenceID, ReportSHA256: input.ReportSHA256, FindingID: core.NewID(), Reason: input.Reason}
	result.Profile = profile.AgentDefinitionRef
	task := core.Task{ID: core.NewID(), MissionID: mission.MissionID, Version: 1, NativeRequired: true,
		RequiredRole: core.RoleImplementation, RequiredGate: CommittedArtifactGate,
		Objective: objective + input.Reason}
	if policy.OpenEnded != nil {
		for _, check := range policy.OpenEnded.Checks {
			for _, peer := range check.PeerTasks {
				binding, err := readReviewPeerBinding(tx, capture.TaskID, peer, true)
				if err != nil {
					return result, err
				}
				task.Dependencies = append(task.Dependencies, binding.TaskID)
			}
		}
		slices.Sort(task.Dependencies)
		task.Dependencies = slices.Compact(task.Dependencies)
	}
	if err := admitCoordinatorTask(tx, mission, grant, &task, workspace.WorkstreamID); err != nil {
		return CaptureRepair{}, err
	}
	result.TaskID = task.ID
	if err := insertCommittedArtifactPolicy(tx, task.ID, policy); err != nil {
		return CaptureRepair{}, err
	}
	if _, err := tx.Exec(`INSERT INTO task_profile_pins(task_id,project_id,name,version) VALUES(?,?,?,?)`,
		task.ID, mission.ProjectID, result.Profile.Name, result.Profile.Version); err != nil {
		return CaptureRepair{}, err
	}
	if _, err := tx.Exec(`INSERT INTO findings(id,project_id,task_id,source_revision,invariant,impact,confidence,status,version,created_at,updated_at)
		VALUES(?,?,?,?,?,'P1','high','OPEN',1,?,?)`, result.Rejected.FindingID, mission.ProjectID, capture.TaskID, capture.Revision, input.Reason, now, now); err != nil {
		return CaptureRepair{}, err
	}
	if _, err := tx.Exec(`INSERT INTO capture_repairs(source_workspace_id,evidence_id,task_id,finding_id,request,context) VALUES(?,?,?,?,?,?)`,
		workspace.ID, input.EvidenceID, task.ID, result.Rejected.FindingID, Marshal(input), Marshal(result.Rejected)); err != nil {
		return CaptureRepair{}, err
	}
	if err := insertMissionEvent(tx, mission.MissionID, "CAPTURE_REPAIR_AUTHORIZED", map[string]any{
		"task_id": task.ID, "finding_id": result.Rejected.FindingID, "review_evidence_id": input.EvidenceID,
		"source_workspace_id": workspace.ID, "rejected_revision": capture.Revision, "grant_version": grant.Version, "authority_source": "operator_cli",
	}); err != nil {
		return CaptureRepair{}, err
	}
	if err := tx.Commit(); err != nil {
		return CaptureRepair{}, err
	}
	return result, nil
}

// CaptureRepairSource identifies the Git input to recheck before allocating
// a fresh repair worker. A normal writer task has no capture repair source.
func (s *Store) CaptureRepairSource(grant CoordinatorGrant, task string) (Workspace, WorkspaceArtifactCapture, bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return Workspace{}, WorkspaceArtifactCapture{}, false, err
	}
	defer tx.Rollback()
	context, err := readCaptureRepairContext(tx, task)
	if err != nil || context == nil {
		return Workspace{}, WorkspaceArtifactCapture{}, false, err
	}
	if err := requireCoordinatorDispatch(tx, grant, task); err != nil {
		return Workspace{}, WorkspaceArtifactCapture{}, false, err
	}
	w, capture, err := captureRepairSource(tx, grant, *context)
	return w, capture, err == nil, err
}

func captureRepairSource(tx *sql.Tx, grant CoordinatorGrant, context CaptureRepairContext) (Workspace, WorkspaceArtifactCapture, error) {
	w, capture, err := captureSnapshotSource(tx, grant, context.SourceWorkspaceID)
	if err != nil || capture.Revision != context.Revision || capture.TaskID != context.SourceTaskID ||
		capture.Path != context.Path || capture.SHA256 != context.SHA256 || capture.ScopeJSON != context.OpenEndedScope ||
		capture.MeasurementJSON != context.OpenEndedMeasurement || w.BaseRevision != grant.WorkspacePrepareBase {
		return Workspace{}, WorkspaceArtifactCapture{}, errors.New("repair input no longer matches the preserved rejected candidate")
	}
	return w, capture, nil
}

func readCaptureRepairContext(tx *sql.Tx, task string) (*CaptureRepairContext, error) {
	var installed bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='capture_repairs' AND type='table')`).Scan(&installed); err != nil || !installed {
		return nil, err
	}
	var raw string
	err := tx.QueryRow(`SELECT CASE WHEN length(CAST(context AS BLOB))<=16384 THEN context END FROM capture_repairs WHERE task_id=?`, task).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	var context CaptureRepairContext
	if err != nil || json.Unmarshal([]byte(raw), &context) != nil || !reviewRevisionPattern.MatchString(context.Revision) ||
		!reviewDigestPattern.MatchString(context.ReportSHA256) || !reviewDigestPattern.MatchString(context.SHA256) ||
		validateBlockerText("capture repair reason", context.Reason, 400) != nil {
		return nil, errors.New("stored capture repair context is invalid")
	}
	if context.OpenEndedScope != "" {
		capture := WorkspaceArtifactCapture{ScopeJSON: context.OpenEndedScope, MeasurementJSON: context.OpenEndedMeasurement,
			Revision: context.Revision, SHA256: context.SHA256}
		if _, err := capture.OpenEndedMeasurement(); err != nil || context.Path != "" {
			return nil, errors.New("stored capture repair has invalid measured file identities")
		}
	} else if (committedArtifactPolicy{Path: context.Path, ExpectedSHA256: context.SHA256}).validate() != nil {
		return nil, errors.New("stored capture repair context is invalid")
	}
	return &context, nil
}
