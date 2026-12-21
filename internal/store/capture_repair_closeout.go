package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"agent-harness/internal/core"
)

type CaptureRepairCloseoutInput struct {
	TaskID                    string `json:"repair_task_id"`
	WorkspaceID               string `json:"workspace_id"`
	ExpectedVersion           int    `json:"expected_version"`
	Revision                  string `json:"revision"`
	FindingVersion            int    `json:"finding_version"`
	RebindDependents          bool   `json:"rebind_dependents,omitempty"`
	RequiredIntegrationTarget string `json:"required_integration_target,omitempty"`
}

type CaptureRepairCloseout struct {
	CaptureRepairCloseoutInput
	EvidenceID              string `json:"acceptance_evidence_id"`
	FindingID               string `json:"finding_id"`
	SourceTaskID            string `json:"superseded_source_task_id"`
	ReviewTaskID            string `json:"superseded_review_task_id"`
	ReboundEdges            int    `json:"rebound_dependency_edges,omitempty"`
	ReviewIntegrationTarget string `json:"review_integration_target,omitempty"`
}

// CloseCaptureRepairWithLockHeld records verified acceptance of the repaired
// capture and a distinct disposition of the rejected handoffs.
func (s *Store) CloseCaptureRepairWithLockHeld(grant CoordinatorGrant, input CaptureRepairCloseoutInput,
	observe func(Workspace, WorkspaceArtifactCapture) (CommittedArtifactObservation, error), verifyOld func(FreshRecoveryTarget) error,
	protectOpenEnded func(WorkspaceArtifactCapture, WorkspaceArtifactCapture, func(func() error) (CaptureRepairCloseout, error)) (CaptureRepairCloseout, error),
) (CaptureRepairCloseout, error) {
	var result CaptureRepairCloseout
	if validateTaskBlockerTarget(grant.ProjectID, input.TaskID, input.ExpectedVersion) != nil ||
		validateBoundedIdentifier("repair workspace", input.WorkspaceID) != nil || input.FindingVersion < 1 ||
		!reviewRevisionPattern.MatchString(input.Revision) || observe == nil || verifyOld == nil || !grant.AllowWorkspaceCapture {
		return result, errors.New("repair closeout requires current versions, exact capture and Git observation")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return result, err
	}
	if grant.WorkspaceCleanupOnly() || grant.WriterArchiveRecoveryOnly() {
		return result, errors.New("maintenance grant does not authorize repair closeout")
	}
	if input.RequiredIntegrationTarget != "" && (!input.RebindDependents || !grant.AllowIntegrationAccept || grant.IntegrationRecipeSHA256 == "" ||
		!IsIntegrationPreparationRef(input.RequiredIntegrationTarget) || input.RequiredIntegrationTarget != grant.IntegrationTarget) {
		return result, errors.New("required validator integration must match the current delegated target and rebind decision")
	}
	var request, response string
	err = tx.QueryRow(`SELECT c.request,c.response FROM capture_repair_closeouts c JOIN tasks t ON t.id=c.task_id
		WHERE c.task_id=? AND t.mission_id=?`, input.TaskID, grant.MissionID).Scan(&request, &response)
	if err == nil {
		if request != Marshal(input) || json.Unmarshal([]byte(response), &result) != nil {
			return result, errors.New("capture repair is already closed with a different decision")
		}
		return result, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return result, err
	}
	if err := requireCoordinatorArtifactVerification(tx, grant); err != nil {
		return result, err
	}
	if err := ensureDispatchEnabled(tx); err != nil {
		return result, err
	}
	repair, err := readCaptureRepairContext(tx, input.TaskID)
	if err != nil || repair == nil {
		return result, errors.New("repair closeout requires an authorized capture repair")
	}
	var prior CaptureRepairInput
	if err := tx.QueryRow(`SELECT request FROM capture_repairs WHERE task_id=? AND source_workspace_id=? AND evidence_id=? AND finding_id=?`,
		input.TaskID, repair.SourceWorkspaceID, repair.EvidenceID, repair.FindingID).Scan(&request); err != nil ||
		json.Unmarshal([]byte(request), &prior) != nil {
		return result, errors.New("capture repair has no exact source authorization")
	}
	review, err := readFailedCaptureReviewSettlement(tx, grant, prior.ReservationID, prior.EvidenceID)
	if err != nil || review.SettledTurnID == "" || review.Capture != repair.DirectiveSnapshotCapture ||
		review.ReportSHA256 != repair.ReportSHA256 || review.Workspace.BaseRevision != repair.Revision {
		return result, errors.New("repair closeout requires the original settled failed review")
	}
	_, source, err := captureRepairSource(tx, grant, *repair)
	if err != nil {
		return result, err
	}
	original, err := settledCaptureWriter(tx, grant, source)
	if err != nil {
		return result, err
	}
	var originalReservation string
	if err := tx.QueryRow(`SELECT reservation_id FROM workspace_native_writers WHERE workspace_id=? AND assignment_id=?`,
		source.WorkspaceID, original.Assignment.ID).Scan(&originalReservation); err != nil {
		return result, err
	}
	freshOriginal, err := readFreshRecoveryTarget(tx, grant, originalReservation)
	if err != nil {
		return result, err
	}
	workspace, corrected, err := captureSnapshotSource(tx, grant, input.WorkspaceID)
	if err != nil || corrected.TaskID != input.TaskID || corrected.Revision != input.Revision ||
		corrected.Revision == source.Revision || corrected.Path != source.Path || corrected.ScopeJSON != source.ScopeJSON ||
		workspace.BaseRevision != grant.WorkspacePrepareBase {
		return result, errors.New("repair closeout requires the exact changed capture at the granted base")
	}
	if prior.OpenEnded {
		old, oldErr := source.OpenEndedMeasurement()
		next, nextErr := corrected.OpenEndedMeasurement()
		if !grant.AllowOpenEndedGit || oldErr != nil || nextErr != nil || openEndedDigest(old.Files) == openEndedDigest(next.Files) {
			return result, errors.New("open-ended repair requires changed measured contents under its original scope")
		}
	} else if corrected.ScopeJSON != "" || corrected.SHA256 != prior.ExpectedSHA256 {
		return result, errors.New("repair closeout requires the original known-answer digest")
	}
	var state string
	var version, generation int
	if err := tx.QueryRow(`SELECT state,version,generation FROM tasks WHERE id=? AND mission_id=? AND required_gate='COMMITTED_ARTIFACT'`,
		input.TaskID, grant.MissionID).Scan(&state, &version, &generation); err != nil {
		return result, err
	}
	if version != input.ExpectedVersion || generation != corrected.Generation {
		return result, core.ErrStaleVersion
	}
	proof := CommittedArtifactVerificationTarget{ProjectID: grant.ProjectID, MissionID: grant.MissionID, TaskID: input.TaskID,
		Assignment: core.Assignment{ID: corrected.AssignmentID, Generation: corrected.Generation}, OpenEndedScope: corrected.ScopeJSON}
	if err := requireCapturedArtifactReview(tx, proof); err != nil {
		return result, err
	}
	correctedReview, archived, err := acceptedCaptureRepairReviewer(tx, grant, corrected)
	if err != nil {
		return result, err
	}
	checks := []FreshRecoveryTarget{freshOriginal, review.FreshRecoveryTarget}
	if !archived {
		checks = append(checks, correctedReview)
	}
	for _, old := range checks {
		if err := verifyOld(old); err != nil {
			return result, err
		}
	}
	if !archived {
		// Closeout has just established quiescence of the accepted reviewer
		// on its exact original turn. Keep that proof with the disposition.
		settled, err := tx.Exec(`UPDATE fresh_writer_contexts SET settled_turn_id=?
			WHERE reservation_id=? AND generation=? AND started_turn_id=? AND (settled_turn_id IS NULL OR settled_turn_id=?)`,
			correctedReview.StartedTurnID, correctedReview.ReservationID, correctedReview.Assignment.Generation,
			correctedReview.StartedTurnID, correctedReview.StartedTurnID)
		if err != nil {
			return result, err
		}
		if n, err := settled.RowsAffected(); err != nil || n != 1 {
			return result, errors.New("corrected reviewer settlement changed before repair closeout")
		}
	}
	observation, err := observe(workspace, corrected)
	if err != nil {
		return result, err
	}
	if observation.Revision != corrected.Revision || observation.Path != corrected.Path || observation.SHA256 != corrected.SHA256 {
		return result, errors.New("Git observation does not match the exact corrected capture")
	}
	finish := func(confirm func() error) (CaptureRepairCloseout, error) {
		switch state {
		case core.Verifying:
			target, err := settledCaptureWriter(tx, grant, corrected)
			if err != nil {
				return result, err
			}
			if prior.OpenEnded {
				measured, measurementErr := corrected.OpenEndedMeasurement()
				if measurementErr != nil || observation.Size != measured.totalBytes() {
					return result, errors.New("repair observation differs from the measured files")
				}
				if err := requireUnusedOpenEndedPromotion(tx, grant, corrected); err != nil {
					return result, err
				}
				result.EvidenceID, err = recordArtifactVerification(tx, target, observation, &grant)
			} else {
				result.EvidenceID, err = recordVerifiedCommittedArtifactAcceptance(tx, target, observation, &grant)
			}
			if err != nil {
				return result, err
			}
		case core.Accepted:
			acceptance, err := readTaskAcceptance(tx, input.TaskID, generation, CommittedArtifactGate)
			if err != nil || acceptance.Status != "RECORDED" || acceptance.Revision != observation.Revision {
				return result, errors.New("existing repair acceptance does not match the corrected capture")
			}
			result.EvidenceID = acceptance.EvidenceID
		default:
			return result, errors.New("repair closeout requires a verifiable or accepted repair handoff")
		}
		result.CaptureRepairCloseoutInput = input
		result.FindingID, result.SourceTaskID, result.ReviewTaskID = repair.FindingID, source.TaskID, review.Assignment.TaskID
		now := time.Now().UTC().Format(time.RFC3339Nano)
		result.ReboundEdges, err = rebindCaptureRepairDependents(tx, result, correctedReview.Assignment.TaskID, now)
		if err != nil {
			return result, err
		}
		if result.ReboundEdges > 0 {
			var targets int
			if err := tx.QueryRow(`SELECT count(DISTINCT target_ref),COALESCE(min(target_ref),'') FROM integration_candidates
				WHERE project_id=? AND mission_id=? AND state='REJECTED'
					AND ((left_workspace=? AND left_revision=?) OR (right_workspace=? AND right_revision=?))`,
				grant.ProjectID, grant.MissionID, source.WorkspaceID, source.Revision,
				source.WorkspaceID, source.Revision).Scan(&targets, &result.ReviewIntegrationTarget); err != nil {
				return result, err
			}
			if targets > 1 {
				return result, errors.New("repair closeout has multiple rejected integration targets")
			}
		}
		if input.RequiredIntegrationTarget != "" {
			if !prior.OpenEnded || result.ReboundEdges == 0 || (result.ReviewIntegrationTarget != "" && result.ReviewIntegrationTarget != input.RequiredIntegrationTarget) {
				return result, errors.New("required validator integration conflicts with the rebound task or original target")
			}
			var boundValidator bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM team_stage_tasks producer JOIN team_stage_tasks review ON review.team_id=producer.team_id
				JOIN team_instances i ON i.id=producer.team_id AND i.project_id=? AND i.mission_id=?
				JOIN team_definitions def ON def.project_id=i.project_id AND def.name=i.definition_name AND def.version=i.definition_version
				JOIN json_each(def.definition) stage ON json_extract(stage.value,'$.id')=review.stage_id
				JOIN tasks t ON t.id=review.task_id AND t.mission_id=i.mission_id AND t.required_role='reviewer' AND t.required_gate=?
				JOIN task_dependencies d ON d.task_id=t.id AND d.prerequisite_id=?
				WHERE producer.task_id=? AND json_extract(stage.value,'$.accepted_artifact_from')=producer.stage_id)`,
				grant.ProjectID, grant.MissionID, IndependentReviewGate, input.TaskID, result.SourceTaskID).Scan(&boundValidator); err != nil {
				return result, err
			}
			if !boundValidator {
				return result, errors.New("required integration needs an exact rebound accepted-artifact validator of the repaired producer")
			}
			result.ReviewIntegrationTarget = input.RequiredIntegrationTarget
		}
		ref := "revision=" + corrected.Revision + ";applies_to=" + source.Revision + ";ref=" + result.EvidenceID + ";assurance=OBSERVED"
		update, err := tx.Exec(`UPDATE findings SET status='DISPOSED',disposition='VERIFIED',evidence=?,version=version+1,updated_at=?
			WHERE id=? AND project_id=? AND task_id=? AND source_revision=? AND status='OPEN' AND version=?`,
			ref, now, repair.FindingID, grant.ProjectID, source.TaskID, source.Revision, input.FindingVersion)
		if err != nil {
			return result, err
		}
		if count, err := update.RowsAffected(); err != nil || count != 1 {
			return result, errors.New("repair finding version or provenance changed")
		}
		for _, old := range []core.Assignment{original.Assignment, review.Assignment} {
			if err := supersedeCaptureHandoff(tx, old, result, now); err != nil {
				return result, err
			}
		}
		if _, err := tx.Exec(`INSERT INTO capture_repair_closeouts(task_id,source_task_id,review_task_id,request,response) VALUES(?,?,?,?,?)`,
			input.TaskID, result.SourceTaskID, result.ReviewTaskID, Marshal(input), Marshal(result)); err != nil {
			return result, err
		}
		if err := insertMissionEvent(tx, grant.MissionID, "CAPTURE_REPAIR_CLOSED", map[string]any{
			"project_id": grant.ProjectID, "grant_version": grant.Version, "authority_source": "operator_cli", "result": result,
		}); err != nil {
			return result, err
		}
		if confirm != nil {
			if err := confirm(); err != nil {
				return result, err
			}
		}
		return result, tx.Commit()
	}
	if prior.OpenEnded {
		if protectOpenEnded == nil {
			return result, errors.New("open-ended repair closeout requires held preserved refs")
		}
		return protectOpenEnded(source, corrected, finish)
	}
	return finish(nil)
}

func rebindCaptureRepairDependents(tx *sql.Tx, closeout CaptureRepairCloseout, revisedReview, now string) (int, error) {
	var count int
	if err := tx.QueryRow(`SELECT count(*) FROM task_dependencies WHERE prerequisite_id IN (?,?)`,
		closeout.SourceTaskID, closeout.ReviewTaskID).Scan(&count); err != nil || count == 0 {
		return 0, err
	}
	if !closeout.RebindDependents {
		return 0, errors.New("repair closeout requires explicit approval to rebind dependent tasks")
	}
	for _, pair := range [][2]string{{closeout.SourceTaskID, closeout.TaskID}, {closeout.ReviewTaskID, revisedReview}} {
		var unsafe bool
		if err := tx.QueryRow(`WITH RECURSIVE upstream(id) AS (
			SELECT ?1 UNION SELECT d.prerequisite_id FROM task_dependencies d JOIN upstream u ON d.task_id=u.id
		) SELECT EXISTS(SELECT 1 FROM task_dependencies d JOIN tasks t ON t.id=d.task_id
			WHERE prerequisite_id=?2 AND (t.state<>'PENDING' OR t.id IN (SELECT id FROM upstream)))`, pair[1], pair[0]).Scan(&unsafe); err != nil {
			return 0, err
		}
		if unsafe {
			return 0, errors.New("only pending dependents can be rebound without creating a cycle")
		}
		if _, err := tx.Exec(`INSERT INTO task_dependencies(task_id,prerequisite_id)
			SELECT task_id,? FROM task_dependencies WHERE prerequisite_id=? ON CONFLICT DO NOTHING`, pair[1], pair[0]); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(`DELETE FROM task_dependencies WHERE prerequisite_id=?`, pair[0]); err != nil {
			return 0, err
		}
	}
	// Release only after both replacements so a dependent of both tasks
	// observes one coherent prerequisite set.
	for _, accepted := range []string{closeout.TaskID, revisedReview} {
		if err := releaseReadyDependents(tx, accepted, now); err != nil {
			return 0, err
		}
	}
	return count, nil
}

func acceptedCaptureRepairReviewer(tx *sql.Tx, grant CoordinatorGrant, capture WorkspaceArtifactCapture) (FreshRecoveryTarget, bool, error) {
	var target FreshRecoveryTarget
	var workspace, socket string
	var archived, controlsPending bool
	var matches int
	err := tx.QueryRow(`SELECT r.reservation_id,r.workspace_id,r.socket_path,r.profile_path,r.archived,
		a.id,a.task_id,a.session_id,a.generation,f.started_turn_id,f.outbox_id,count(*) OVER(),
		EXISTS(SELECT 1 FROM native_turn_interrupts i WHERE i.project_id=p.project_id AND i.session_id=p.native_session_id AND `+openNativeInterrupts+`)
		FROM coordinator_capture_snapshot_requests sr JOIN workspace_native_reviewers r
			ON r.workspace_id=sr.workspace_id AND r.task_id=sr.review_task_id
		JOIN native_worker_provisions p ON p.id=r.reservation_id AND p.project_id=sr.project_id AND p.mission_id=sr.mission_id
		JOIN assignments a ON a.id=r.assignment_id AND a.task_id=r.task_id AND a.session_id=p.native_session_id AND a.state='RELEASED'
		JOIN tasks t ON t.id=a.task_id AND t.generation=a.generation AND t.state='ACCEPTED'
		JOIN fresh_writer_contexts f ON f.reservation_id=p.id AND f.generation=a.generation
		JOIN workspaces w ON w.id=r.workspace_id AND w.base_revision=?
		WHERE sr.source_workspace_id=? AND sr.project_id=? AND sr.mission_id=? AND p.role='reviewer' AND p.state='OBSERVED'
		AND (r.archived=0 OR EXISTS(SELECT 1 FROM snapshot_reviewer_archive_attempts ar WHERE ar.reservation_id=r.reservation_id))`,
		capture.Revision, capture.WorkspaceID, grant.ProjectID, grant.MissionID).Scan(&target.ReservationID, &workspace, &socket, &target.Profile,
		&archived, &target.Assignment.ID, &target.Assignment.TaskID, &target.Assignment.SessionID, &target.Assignment.Generation,
		&target.StartedTurnID, &target.OutboxID, &matches, &controlsPending)
	if err != nil || matches != 1 || socket != grant.NativeSocket || target.Profile != grant.SnapshotReviewerProfile || controlsPending {
		return target, false, errors.New("closeout requires the exact accepted corrected review on its original runtime")
	}
	directive, state, err := readDirectiveBinding(tx, target.OutboxID)
	if err != nil || !directive.matches(grant.ProjectID, target.Assignment) ||
		state != "DELIVERED" || directive.ReceiptKind != "native_turn" || directive.QueuedMessageID != target.StartedTurnID {
		return target, false, errors.New("closeout requires the corrected review's exact delivery receipt")
	}
	goal, err := unresolvedNativeGoalEffect(tx, grant.ProjectID, grant.MissionID, target.Assignment.SessionID)
	if err != nil || goal {
		return target, false, errors.New("closeout requires resolved corrected reviewer controls")
	}
	target.Workspace, err = readScopedWorkspace(tx, workspaceColumns, grant, workspace)
	target.Role = core.RoleReviewer
	return target, archived, err
}

func settledCaptureWriter(tx *sql.Tx, grant CoordinatorGrant, capture WorkspaceArtifactCapture) (CommittedArtifactVerificationTarget, error) {
	var empty CommittedArtifactVerificationTarget
	target, err := readCommittedArtifactTarget(tx, grant.ProjectID, grant.MissionID, capture.TaskID)
	if err != nil || !capture.MatchesTarget(target) {
		return empty, errors.New("closeout requires the exact preserved writer handoff")
	}
	var reservation, settled string
	if err := tx.QueryRow(`SELECT w.reservation_id,f.settled_turn_id FROM workspace_native_writers w
		JOIN fresh_writer_contexts f ON f.reservation_id=w.reservation_id
		WHERE w.workspace_id=? AND w.assignment_id=? AND f.settled_turn_id=f.started_turn_id`,
		capture.WorkspaceID, target.Assignment.ID).Scan(&reservation, &settled); err != nil {
		return empty, errors.New("closeout requires the original fresh writer's settled turn")
	}
	fresh, err := readFreshRecoveryTarget(tx, grant, reservation)
	if err != nil || fresh.Assignment.ID != target.Assignment.ID || fresh.StartedTurnID != settled || fresh.DeliveryState != "DELIVERED" {
		return empty, errors.New("closeout could not recover the exact settled writer route")
	}
	var interrupted bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM native_turn_interrupts i
		WHERE i.project_id=? AND i.session_id=? AND `+openNativeInterrupts+`)`, grant.ProjectID, fresh.Assignment.SessionID).Scan(&interrupted); err != nil {
		return empty, err
	}
	goal, err := unresolvedNativeGoalEffect(tx, grant.ProjectID, grant.MissionID, fresh.Assignment.SessionID)
	if err != nil || interrupted || goal {
		return empty, errors.New("closeout requires resolved writer controls")
	}
	return target, nil
}

func supersedeCaptureHandoff(tx *sql.Tx, assignment core.Assignment, closeout CaptureRepairCloseout, now string) error {
	for _, change := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE assignments SET state='RELEASED' WHERE id=? AND task_id=? AND generation=? AND state='HANDOFF'`,
			[]any{assignment.ID, assignment.TaskID, assignment.Generation}},
		{`UPDATE tasks SET state='SUPERSEDED',version=version+1 WHERE id=? AND generation=? AND state='VERIFYING'`,
			[]any{assignment.TaskID, assignment.Generation}},
	} {
		result, err := tx.Exec(change.sql, change.args...)
		if err != nil {
			return err
		}
		if count, err := result.RowsAffected(); err != nil || count != 1 {
			return core.ErrStaleGeneration
		}
	}
	if _, err := tx.Exec(`UPDATE assignment_writers SET state='RELEASED',last_seen_at=? WHERE assignment_id=?`, now, assignment.ID); err != nil {
		return err
	}
	return recordEffect(tx, "TASK_SUPERSEDED", assignment.TaskID, assignment.ID, assignment.Generation, Marshal(closeout), now)
}
