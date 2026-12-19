package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"

	"agent-harness/internal/core"
	"agent-harness/internal/nativequeue"
)

type freshExecutionManifest struct {
	TaskID      string               `json:"task_id"`
	TaskVersion int                  `json:"task_version"`
	Generation  int                  `json:"generation"`
	Context     DirectiveTaskContext `json:"task_context"`
}

const maxFreshExecutionManifestBytes = 32 * 1024

func (s *Store) ReplayFreshWriter(grant CoordinatorGrant, request, workspace, task string, version int) (NativeWorkerReservation, bool, error) {
	return s.replayWorkspaceWriter(grant, request, workspace, task, version, true)
}

func (g CoordinatorGrant) FreshWriterDelegated() bool {
	return validWorkspaceWriterGrant(g) && (g.AllowWorkspaceCapture || g.AllowArtifactWorkspace)
}

func (s *Store) ReserveFreshWriter(grant CoordinatorGrant, request, workspace, task string, version int) (NativeWorkerReservation, error) {
	if !grant.FreshWriterDelegated() || version < 1 ||
		validateCoordinatorIdentifier("workspace", workspace) != nil || validateCoordinatorIdentifier("task", task) != nil {
		return NativeWorkerReservation{}, errors.New("fresh writer requires managed artifact delegation, task and version")
	}
	return s.reserveNativeWorker(grant, request, core.RoleImplementation, workspace, task, version, true)
}

func requireExecutionRequestMode(tx *sql.Tx, reservation string, freshWriter bool) error {
	var fresh bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM fresh_writer_contexts WHERE reservation_id=?)`, reservation).Scan(&fresh); err != nil {
		return err
	}
	if fresh != freshWriter {
		return errors.New("native provisioning request belongs to a different execution mode")
	}
	return nil
}

func reserveFreshExecutionContext(tx *sql.Tx, grant CoordinatorGrant, reservation, workspace, task, role string, version int) error {
	if err := requireCoordinatorDispatch(tx, grant, task); err != nil {
		return err
	}
	if err := requireNativeRepairClearance(tx, task); err != nil {
		return err
	}
	if err := requireAssignmentCapacity(tx, grant.ProjectID, ""); err != nil {
		return err
	}
	manifest := freshExecutionManifest{TaskID: task, TaskVersion: version}
	execution := DirectiveExecutionContext{Version: 1}
	var state, missionState, strategy string
	var incomplete bool
	if err := tx.QueryRow(`SELECT t.state,t.generation+1,m.status,m.objective,m.policy_version,
		w.strategy,w.directory,w.base_revision,COALESCE(w.workstream_id,''),COALESCE(i.definition_name,''),COALESCE(i.definition_version,0),
		EXISTS(SELECT 1 FROM task_dependencies d JOIN tasks p ON p.id=d.prerequisite_id WHERE d.task_id=t.id AND p.state<>'ACCEPTED')
		FROM tasks t JOIN missions m ON m.id=t.mission_id JOIN workspaces w ON w.mission_id=m.id
		LEFT JOIN team_stage_tasks st ON st.task_id=t.id LEFT JOIN team_instances i ON i.id=st.team_id
		WHERE t.id=? AND t.version=? AND w.id=?`, task, version, workspace).
		Scan(&state, &manifest.Generation, &missionState, &execution.Mission, &execution.PolicyVersion,
			&strategy, &execution.Workspace, &execution.BaseRevision, &execution.WorkstreamID,
			&execution.Workflow, &execution.WorkflowVersion, &incomplete); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("fresh execution requires an exact task version and workspace")
		}
		return err
	}
	if state != core.Ready || incomplete || (missionState != core.MissionActive && missionState != core.MissionBlocked) {
		return errors.New("fresh execution requires a READY task with accepted prerequisites")
	}
	context, stage, err := readFreshTaskInputs(tx, task, role)
	if err != nil {
		return err
	}
	if stage != nil && stage.FreshWorkspace != "" && stage.FreshWorkspace != strategy {
		return errors.New("fresh execution workspace does not match the pinned workflow stage")
	}
	switch role {
	case core.RoleImplementation:
		switch strategy {
		case "GIT_WORKTREE":
			if !grant.AllowWorkspaceCapture || context.RequiredGate != CommittedArtifactGate || context.Artifact == nil {
				return errors.New("fresh Git writer requires capture delegation and a committed artifact policy")
			}
			if context.Artifact.OpenEnded != nil && (!grant.AllowOpenEndedGit ||
				execution.BaseRevision != context.Artifact.OpenEnded.BaseRevision ||
				grant.WorkspacePrepareBase != execution.BaseRevision ||
				filepath.Dir(execution.Workspace) != grant.WorkspacePrepareRoot) {
				return errors.New("open-ended Git launch requires its delegated base and managed pool")
			}
		case "ARTIFACT_DIRECTORY":
			if !directoryWorkspaceInGrant(grant, Workspace{Strategy: strategy, Directory: execution.Workspace}) ||
				context.RequiredGate != IndependentReviewGate || execution.BaseRevision != "" {
				return errors.New("fresh directory writer requires the delegated artifact pool and independent review gate")
			}
			context.DeliverablePath = DirectoryDeliverableName
		default:
			return errors.New("fresh writer requires an eligible worktree or artifact directory")
		}
		if context.CaptureRepair != nil {
			source, _, err := captureRepairSource(tx, grant, *context.CaptureRepair)
			if err != nil {
				return err
			}
			if execution.BaseRevision != source.BaseRevision || filepath.Dir(execution.Workspace) != grant.WorkspacePrepareRoot {
				return errors.New("capture repair requires a worktree at the rejected candidate's approved base and pool")
			}
		}
	case core.RoleReviewer:
		if strategy != "READ_ONLY_SNAPSHOT" || context.RequiredGate != IndependentReviewGate || !reviewRevisionPattern.MatchString(execution.BaseRevision) {
			return errors.New("fresh reviewer requires an eligible revision snapshot and independent review gate")
		}
		revision, _, _, err := freshReviewArtifactRevision(tx, task, stage)
		if err != nil {
			return err
		}
		if revision != "" && execution.BaseRevision != revision {
			return errors.New("fresh review snapshot must match the accepted artifact revision")
		}
		context.ReviewRepair, err = readReviewRepairContext(tx, task, manifest.Generation)
		if err != nil {
			return err
		}
		if repair := context.ReviewRepair; repair != nil && repair.SnapshotID != "" &&
			(repair.SnapshotID != workspace || repair.Revision != execution.BaseRevision) {
			return errors.New("capture access retry requires the original reviewer snapshot")
		}
		context.SnapshotRevision = execution.BaseRevision
		context.SnapshotCapture, err = readDirectiveSnapshotCapture(tx, workspace, task)
		if err != nil {
			return err
		}
		context.ReviewBasis, err = readSnapshotReviewBasis(tx, task, context)
		if err != nil {
			return err
		}
	default:
		return errors.New("unsupported fresh execution role")
	}
	context.WorkspaceStrategy = strategy
	context.Execution = &execution
	manifest.Context = context
	body, err := encodeFreshExecutionManifest(manifest)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO fresh_writer_contexts(reservation_id,generation,manifest,digest) VALUES(?,?,?,?)`,
		reservation, manifest.Generation, string(body), freshExecutionDigest(body))
	return err
}

var errFreshReviewArtifactUnavailable = errors.New("fresh review requires its exact accepted artifact revision")

type repairIntegrationRequired struct {
	taskID    string
	targetRef string
}

func (e *repairIntegrationRequired) Error() string { return errFreshReviewArtifactUnavailable.Error() }
func (e *repairIntegrationRequired) Unwrap() error { return errFreshReviewArtifactUnavailable }

func freshReviewArtifactRevision(tx *sql.Tx, task string, stage *TeamStage) (revision, sourceTask string, sourceGeneration int, err error) {
	if stage == nil || stage.AcceptedArtifactFrom == "" {
		return "", "", 0, nil
	}
	var original, prerequisite, repairEvidence, integrationTarget string
	var generation int
	err = tx.QueryRow(`SELECT original.id,p.id,p.generation,COALESCE(json_extract(repair.response,'$.acceptance_evidence_id'),''),
		COALESCE(json_extract(repair.response,'$.review_integration_target'),'')
		FROM team_stage_tasks review
		JOIN team_stage_tasks producer ON producer.team_id=review.team_id AND producer.stage_id=?
		JOIN tasks t ON t.id=review.task_id
		JOIN tasks original ON original.id=producer.task_id AND original.mission_id=t.mission_id
		LEFT JOIN capture_repair_closeouts repair ON repair.source_task_id=original.id AND original.state='SUPERSEDED'
			AND json_extract(repair.request,'$.rebind_dependents')=1 AND json_extract(repair.response,'$.rebound_dependency_edges')>0
		JOIN tasks p ON p.id=COALESCE(repair.task_id,original.id) AND p.mission_id=t.mission_id
		JOIN task_dependencies d ON d.task_id=t.id AND d.prerequisite_id=p.id
		WHERE review.task_id=? AND p.state='ACCEPTED' AND p.required_gate=?`,
		stage.AcceptedArtifactFrom, task, CommittedArtifactGate).Scan(&original, &prerequisite, &generation, &repairEvidence, &integrationTarget)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", 0, errFreshReviewArtifactUnavailable
	}
	if err != nil {
		return "", "", 0, err
	}
	acceptance, err := readTaskAcceptance(tx, prerequisite, generation, CommittedArtifactGate)
	if err != nil {
		return "", "", 0, err
	}
	if acceptance.Status != "RECORDED" || !reviewRevisionPattern.MatchString(acceptance.Revision) {
		return "", "", 0, errFreshReviewArtifactUnavailable
	}
	revision = acceptance.Revision
	if original != prerequisite {
		if acceptance.EvidenceID != repairEvidence {
			return "", "", 0, errFreshReviewArtifactUnavailable
		}
		if integrationTarget != "" {
			revision, err = reboundValidatorIntegrationRevision(tx, integrationTarget, prerequisite, acceptance)
			if err != nil {
				return "", "", 0, err
			}
		}
	}
	return revision, prerequisite, generation, nil
}

// A rejected integration on the original handoff leaves the workflow's
// validator waiting for a promoted replacement on the same local target.
func reboundValidatorIntegrationRevision(tx *sql.Tx, target, repair string, acceptance taskAcceptance) (string, error) {
	var revision sql.NullString
	var matches int
	err := tx.QueryRow(`SELECT count(*),max(i.candidate_revision) FROM workspace_artifact_captures c
			JOIN tasks t ON t.id=c.task_id AND t.generation=c.generation
			JOIN missions m ON m.id=t.mission_id
			JOIN workspace_candidates w ON w.workspace_id=c.workspace_id AND w.revision=?3 AND w.state='PRESERVED'
			JOIN integration_candidates i ON i.project_id=m.project_id AND i.mission_id=m.id AND i.state='PROMOTED'
				AND i.target_ref=?1
			JOIN integration_acceptances a ON a.candidate_id=i.id AND a.verification_evidence=i.evidence
			WHERE t.id=?2 AND i.evidence<>''
				AND ((i.left_workspace=c.workspace_id AND i.left_revision=w.revision AND a.left_evidence=?4)
				OR (i.right_workspace=c.workspace_id AND i.right_revision=w.revision AND a.right_repair_evidence=?4))`,
		target, repair, acceptance.Revision, acceptance.EvidenceID).Scan(&matches, &revision)
	if err != nil {
		return "", err
	}
	if matches == 0 {
		return "", &repairIntegrationRequired{taskID: repair, targetRef: target}
	}
	if matches != 1 || !reviewRevisionPattern.MatchString(revision.String) {
		return "", errFreshReviewArtifactUnavailable
	}
	return revision.String, nil
}

var errFreshInputsUnavailable = errors.New("fresh execution requires a compatible pinned profile and bounded prerequisites")
var errFreshShareUnavailable = errors.New("workflow prerequisite lacks its required shared output")
var errFreshContextTooLarge = errors.New("fresh execution context exceeds 32 KiB")

func encodeFreshExecutionManifest(manifest freshExecutionManifest) ([]byte, error) {
	body, err := json.Marshal(manifest)
	if err == nil && len(body) > maxFreshExecutionManifestBytes {
		return nil, errFreshContextTooLarge
	}
	return body, err
}

func readFreshTaskInputs(tx *sql.Tx, task, role string) (DirectiveTaskContext, *TeamStage, error) {
	context, err := readDirectiveTaskContext(tx, task)
	if err != nil {
		return context, nil, err
	}
	if context.AgentDefinition == nil || context.AgentDefinition.Role != role || context.PrereqsTruncated {
		return context, nil, errFreshInputsUnavailable
	}
	stage, _, err := readTaskTeamStage(tx, task)
	if err != nil || stage == nil || stage.FreshWorkspace == "" {
		return context, stage, err
	}
	for _, input := range context.Prerequisites {
		producer, _, err := readTaskTeamStage(tx, input.TaskID)
		if err != nil {
			return context, stage, err
		}
		if producer != nil && ((producer.RequiredShare == "DELIVERABLE" && input.Deliverable == nil) ||
			(producer.RequiredShare == "REVIEW_REPORT" && (input.Review == nil || !input.Review.Shared))) {
			return context, stage, errFreshShareUnavailable
		}
	}
	return context, stage, nil
}

func freshExecutionDigest(body []byte) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256(body))
}

// FreshExecutionRuntime returns the requirements from the immutable launch
// snapshot. Publishing a newer profile cannot change this reservation.
func (s *Store) FreshExecutionRuntime(grant CoordinatorGrant, reservationID string) (core.ProfileRuntime, error) {
	var body, digest string
	if err := s.db.QueryRow(`SELECT f.manifest,f.digest FROM fresh_writer_contexts f
		JOIN native_worker_provisions p ON p.id=f.reservation_id
		WHERE p.id=? AND p.project_id=? AND p.mission_id=? AND p.grant_version=? AND p.coordinator_session_id=?`,
		reservationID, grant.ProjectID, grant.MissionID, grant.Version, grant.SessionID).Scan(&body, &digest); err != nil {
		return core.ProfileRuntime{}, err
	}
	manifest, err := decodeFreshExecutionManifest(body, digest)
	if err != nil {
		return core.ProfileRuntime{}, err
	}
	return manifest.Context.AgentDefinition.Runtime, nil
}

// FreshObservedRuntime returns the effective selectors reported at allocation.
// An older unclaimed allocation may lack an observation entirely.
func (s *Store) FreshObservedRuntime(grant CoordinatorGrant, reservationID string) (*core.ProfileRuntime, error) {
	var raw sql.NullString
	if err := s.db.QueryRow(`SELECT f.observed_runtime FROM fresh_writer_contexts f
		JOIN native_worker_provisions p ON p.id=f.reservation_id
		WHERE p.id=? AND p.project_id=? AND p.mission_id=? AND p.grant_version=? AND p.coordinator_session_id=?`,
		reservationID, grant.ProjectID, grant.MissionID, grant.Version, grant.SessionID).Scan(&raw); err != nil {
		return nil, err
	}
	return decodeObservedRuntime(raw)
}

func requireFreshExecutionClaim(tx *sql.Tx, project, session, task string, version, generation int, reservation string) error {
	var bound, body, digest string
	var observed sql.NullString
	var matches bool
	err := tx.QueryRow(`SELECT f.reservation_id, COALESCE(w.task_id,r.task_id)=? AND COALESCE(w.requested_version,r.requested_version)=?
		AND f.generation=? AND f.outbox_id IS NULL,f.manifest,f.digest,f.observed_runtime
		FROM fresh_writer_contexts f JOIN native_worker_provisions p ON p.id=f.reservation_id
		LEFT JOIN workspace_native_writers w ON w.reservation_id=p.id
		LEFT JOIN workspace_native_reviewers r ON r.reservation_id=p.id
		WHERE p.project_id=? AND p.native_session_id=?`,
		task, version, generation, project, session).Scan(&bound, &matches, &body, &digest, &observed)
	if errors.Is(err, sql.ErrNoRows) && reservation == "" {
		return requireLegacyRuntimeProfile(tx, task)
	}
	if err != nil || reservation == "" || reservation != bound || !matches {
		return errors.New("fresh worker requires its original reserved execution")
	}
	manifest, err := decodeFreshExecutionManifest(body, digest)
	if err != nil || manifest.TaskID != task || manifest.TaskVersion != version || manifest.Generation != generation {
		return errors.New("fresh execution context does not match the claimed task version and generation")
	}
	if expected := manifest.Context.AgentDefinition.Runtime; expected != (core.ProfileRuntime{}) {
		runtime, err := decodeObservedRuntime(observed)
		if err != nil || runtime == nil || !expected.Matches(*runtime) {
			return errors.New("fresh worker has no observed runtime satisfying the pinned profile")
		}
	}
	return nil
}

func requireLegacyRuntimeProfile(tx *sql.Tx, taskID string) error {
	var repair bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM capture_repairs WHERE task_id=?)`, taskID).Scan(&repair); err != nil {
		return err
	}
	if repair {
		return errors.New("capture repair requires a fresh execution")
	}
	stage, _, err := readTaskTeamStage(tx, taskID)
	if err != nil {
		return err
	}
	if stage != nil && stage.FreshWorkspace != "" {
		return errors.New("workflow stage requires its pinned fresh workspace")
	}
	profile, err := readTaskAgentDefinition(tx, taskID)
	if err != nil {
		return err
	}
	if profile != nil && profile.Runtime != (core.ProfileRuntime{}) {
		return errors.New("task profile requires a fresh execution with runtime readback")
	}
	if profile != nil && stage == nil {
		var gate string
		if err := tx.QueryRow(`SELECT required_gate FROM tasks WHERE id=?`, taskID).Scan(&gate); err != nil {
			return err
		}
		if gate == CommittedArtifactGate {
			return errors.New("pinned committed artifact task requires a fresh Git execution")
		}
	}
	return nil
}

func decodeObservedRuntime(raw sql.NullString) (*core.ProfileRuntime, error) {
	if !raw.Valid {
		return nil, nil
	}
	var runtime core.ProfileRuntime
	if len(raw.String) > 512 || json.Unmarshal([]byte(raw.String), &runtime) != nil ||
		!runtime.Valid() || runtime == (core.ProfileRuntime{}) {
		return nil, errors.New("stored native runtime observation is invalid")
	}
	return &runtime, nil
}

// ClaimFreshExecution commits assignment, outbox and exact first-send intent
// together. The renderer must only construct the directive bytes.
func (s *Store) ClaimFreshExecution(grant CoordinatorGrant, reservation NativeWorkerReservation, task string, version int,
	render func(core.Assignment, string, string, bool) string,
) (core.Assignment, string, string, error) {
	if reservation.ID == "" || render == nil {
		return core.Assignment{}, "", "", errors.New("fresh claim requires a reservation and first-directive renderer")
	}
	return s.claimAndQueueNativeExecution(task, reservation.NativeSessionID, grant.ProjectID, version, reservation.RequestID, &grant, nil, reservation.ID, render)
}

// FreshAllocationUnclaimed checks the durable preclaim boundary. Native
// quiescence and current workspace authority are checked by the launcher.
func (s *Store) FreshAllocationUnclaimed(grant CoordinatorGrant, reservation NativeWorkerReservation) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err := requireNativeWorkerGrant(tx, grant); err != nil {
		return false, err
	}
	return freshAllocationUnclaimed(tx, grant, reservation)
}

func freshAllocationUnclaimed(tx *sql.Tx, grant CoordinatorGrant, reservation NativeWorkerReservation) (bool, error) {
	var unused bool
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM native_worker_provisions p
		JOIN fresh_writer_contexts f ON f.reservation_id=p.id
		JOIN sessions s ON s.id=p.native_session_id AND s.project_id=p.project_id AND s.role=p.role
		WHERE p.id=?1 AND p.project_id=?2 AND p.mission_id=?3 AND p.grant_version=?4 AND p.coordinator_session_id=?5
		AND p.native_session_id=?6 AND p.state='OBSERVED' AND s.status='ENROLLED'
		AND f.outbox_id IS NULL AND f.start_directive_digest IS NULL AND f.started_turn_id IS NULL AND f.settled_turn_id IS NULL
		AND `+noUnresolvedNativeGoalForRoute+` AND `+noUnresolvedNativeInterruptForRoute+`
		AND NOT EXISTS(SELECT 1 FROM assignments a WHERE a.session_id=p.native_session_id)
		AND NOT EXISTS(SELECT 1 FROM writable_worker_retirements r WHERE r.reservation_id=p.id)
		AND NOT EXISTS(SELECT 1 FROM snapshot_reviewer_archive_attempts r WHERE r.reservation_id=p.id))`,
		reservation.ID, grant.ProjectID, grant.MissionID, grant.Version, grant.SessionID, reservation.NativeSessionID).Scan(&unused)
	return unused, err
}

type FreshUnclaimedLaunch struct {
	TaskID          string `json:"task_id"`
	ExpectedVersion int    `json:"expected_version"`
	ResumeUnclaimed bool   `json:"resume_unclaimed,omitempty"`
}

// readUnclaimedFreshLaunch supplies the original launch bindings. The resume
// hint covers durable eligibility only. The launch checks native custody.
func readUnclaimedFreshLaunch(tx *sql.Tx, grant CoordinatorGrant, mission coordinatorMissionRecord,
	reservation NativeWorkerReservation,
) (*FreshUnclaimedLaunch, error) {
	var launch FreshUnclaimedLaunch
	var task core.Task
	var taskGeneration, recordedGeneration int
	var workspace Workspace
	var body, digest, socket, profile string
	var observed sql.NullString
	var available bool
	err := tx.QueryRow(`SELECT COALESCE(ww.task_id,sr.task_id),COALESCE(ww.requested_version,sr.requested_version),
		t.state,t.version,t.generation,w.state,w.strategy,w.directory,w.base_revision,COALESCE(w.workstream_id,''),
		CASE WHEN length(CAST(f.manifest AS BLOB))<=?5 THEN f.manifest ELSE '' END,f.digest,f.generation,f.observed_runtime,
		COALESCE(wr.socket_path,sr.socket_path,''),COALESCE(wr.profile_path,sr.profile_path,''),
		(`+noDispatchHold+` AND NOT EXISTS(SELECT 1 FROM task_dependencies d JOIN tasks p ON p.id=d.prerequisite_id
			WHERE d.task_id=t.id AND (p.state<>'ACCEPTED' OR p.mission_id<>t.mission_id)))
		FROM fresh_writer_contexts f
		LEFT JOIN workspace_native_writers ww ON ww.reservation_id=f.reservation_id
		LEFT JOIN workspace_writer_runtime_routes wr ON wr.reservation_id=ww.reservation_id
		LEFT JOIN workspace_native_reviewers sr ON sr.reservation_id=f.reservation_id AND sr.archived=0
		JOIN tasks t ON t.id=COALESCE(ww.task_id,sr.task_id) AND t.mission_id=?2 AND t.required_role=?6
		JOIN workspaces w ON w.id=COALESCE(ww.workspace_id,sr.workspace_id) AND w.id=?3 AND w.mission_id=?2 AND w.project_id=?4
		WHERE f.reservation_id=?1 AND f.outbox_id IS NULL AND f.start_directive_digest IS NULL
		AND NOT EXISTS(SELECT 1 FROM writable_worker_retirements r WHERE r.reservation_id=f.reservation_id AND r.finished_at IS NOT NULL)`,
		reservation.ID, grant.MissionID, reservation.WorkspaceID, grant.ProjectID, maxFreshExecutionManifestBytes, reservation.Role).
		Scan(&launch.TaskID, &launch.ExpectedVersion, &task.State, &task.Version, &taskGeneration, &workspace.State,
			&workspace.Strategy, &workspace.Directory, &workspace.BaseRevision, &workspace.WorkstreamID, &body, &digest, &recordedGeneration, &observed, &socket, &profile, &available)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	manifest, err := decodeFreshExecutionManifest(body, digest)
	if err != nil || manifest.TaskID != launch.TaskID || manifest.TaskVersion != launch.ExpectedVersion || manifest.Generation != recordedGeneration ||
		manifest.Context.AgentDefinition.Role != reservation.Role {
		return nil, nil
	}
	if reservation.GrantVersion != grant.Version || reservation.CoordinatorSessionID != grant.SessionID ||
		reservation.State != NativeWorkerObserved || grant.NativeSocket == "" || socket != grant.NativeSocket ||
		(mission.status != core.MissionActive && mission.status != core.MissionBlocked) ||
		task.State != core.Ready || task.Version != launch.ExpectedVersion || taskGeneration+1 != manifest.Generation || !available ||
		workspace.State != "READY" || workspace.Strategy != manifest.Context.WorkspaceStrategy ||
		workspace.Directory != manifest.Context.Execution.Workspace || workspace.BaseRevision != manifest.Context.Execution.BaseRevision ||
		workspace.WorkstreamID != manifest.Context.Execution.WorkstreamID {
		return &launch, nil
	}
	switch workspace.Strategy {
	case "GIT_WORKTREE":
		available = grant.FreshWriterDelegated() && grant.AllowWorkspaceCapture && profile == grant.WritableCodexProfile
	case "ARTIFACT_DIRECTORY":
		available = grant.FreshWriterDelegated() && directoryWorkspaceInGrant(grant, workspace) && profile == grant.WritableCodexProfile
	case "READ_ONLY_SNAPSHOT":
		available = grant.SnapshotReviewerProfile != "" && profile == grant.SnapshotReviewerProfile
	default:
		available = false
	}
	if !available || ensureDispatchEnabled(tx) != nil ||
		requireWorkerDispatchAvailable(tx, grant.ProjectID, reservation.NativeSessionID) != nil ||
		requireAssignmentCapacityExcept(tx, grant.ProjectID, reservation.NativeSessionID, reservation.ID) != nil {
		return &launch, nil
	}
	runtime, err := decodeObservedRuntime(observed)
	if err != nil || runtime == nil || runtime.Provider == "" || !manifest.Context.AgentDefinition.Runtime.Matches(*runtime) {
		return &launch, nil
	}
	launch.ResumeUnclaimed, err = freshAllocationUnclaimed(tx, grant, reservation)
	return &launch, err
}

func (s *Store) FreshExecutionReadback(grant CoordinatorGrant, reservation NativeWorkerReservation) (map[string]any, error) {
	var digest string
	var outbox, assignment sql.NullString
	var startedTurn, settledTurn, observedRuntime sql.NullString
	var generation int
	err := s.db.QueryRow(`SELECT f.digest,f.outbox_id,COALESCE(w.assignment_id,r.assignment_id),f.generation,f.started_turn_id,
		f.settled_turn_id,f.observed_runtime FROM fresh_writer_contexts f
		JOIN native_worker_provisions p ON p.id=f.reservation_id
		LEFT JOIN workspace_native_writers w ON w.reservation_id=p.id
		LEFT JOIN workspace_native_reviewers r ON r.reservation_id=p.id
		WHERE p.id=? AND p.project_id=? AND p.mission_id=?`, reservation.ID, grant.ProjectID, grant.MissionID).
		Scan(&digest, &outbox, &assignment, &generation, &startedTurn, &settledTurn, &observedRuntime)
	if err != nil {
		return nil, err
	}
	result := map[string]any{"reservation": reservation, "context_digest": digest, "generation": generation}
	runtime, err := decodeObservedRuntime(observedRuntime)
	if err != nil {
		return nil, err
	}
	if runtime != nil {
		result["observed_runtime"] = runtime
	}
	if !outbox.Valid {
		if reservation.State != NativeWorkerFailedDefinite {
			result["next"] = "Reconcile the original native allocation before any replacement"
		}
		if reservation.State == NativeWorkerObserved && reservation.GrantVersion == grant.Version {
			unclaimed, err := s.FreshAllocationUnclaimed(grant, reservation)
			if err != nil {
				return nil, err
			}
			if unclaimed {
				result["unclaimed_allocation"] = true
				result["next"] = "Use resume_unclaimed with the original launch inputs to check and resume this allocation"
			}
		}
		return result, nil
	}
	var task string
	if err := s.db.QueryRow(`SELECT task_id FROM assignments WHERE id=?`, assignment.String).Scan(&task); err != nil {
		return nil, err
	}
	delivery, err := s.HistoricalDirectiveStatus(grant.ProjectID, core.Assignment{
		ID: assignment.String, TaskID: task, Generation: generation, SessionID: reservation.NativeSessionID,
	}, outbox.String)
	if err != nil {
		return nil, err
	}
	result["delivery"] = delivery
	if startedTurn.Valid {
		result["started_turn_id"] = startedTurn.String
	} else if delivery["state"] == "UNKNOWN" || delivery["state"] == "PENDING" {
		result["next"] = "Reconcile the original native launch before any replacement"
	}
	if settledTurn.Valid {
		result["settled_turn_id"] = settledTurn.String
	}
	return result, nil
}

// RecordFreshExecutionStart atomically records the observed first turn and its
// receipt. Existing worker tools use queued_message_id as the receipt argument
// for both transports. The fresh native turn is identified separately.
func (s *Store) RecordFreshExecutionStart(reservationID, outboxID, turnID string) error {
	if !nativequeue.ValidThreadID(turnID) || turnID == "00000000-0000-0000-0000-000000000000" {
		return errors.New("fresh submission requires an exact native turn identity")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.Exec(`UPDATE fresh_writer_contexts SET started_turn_id=?
		WHERE reservation_id=? AND outbox_id=? AND started_turn_id IS NULL`, turnID, reservationID, outboxID)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errors.New("fresh native turn does not match the durable submission")
	}
	if err := recordOutboxSubmission(tx, outboxID, turnID, true, "PENDING"); err != nil {
		return err
	}
	return tx.Commit()
}

// FreshWriterSettlementPending reports whether capture replay may settle a
// live handoff. The actuator must verify current capture authority.
func (s *Store) FreshWriterSettlementPending(grant CoordinatorGrant, capture WorkspaceArtifactCapture) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return false, err
	}
	return freshCaptureNeedsSettlement(tx, grant.ProjectID, grant.MissionID, capture.WorkspaceID, capture.AssignmentID, capture.Generation, true)
}

func freshCaptureNeedsSettlement(tx *sql.Tx, project, mission, workspace, assignment string, generation int, handoffOnly bool) (bool, error) {
	var pending bool
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM fresh_writer_contexts f
		JOIN native_worker_provisions p ON p.id=f.reservation_id
		JOIN workspace_native_writers w ON w.reservation_id=p.id
		JOIN assignments a ON a.id=w.assignment_id
		WHERE w.workspace_id=? AND a.id=? AND a.generation=? AND p.project_id=? AND p.mission_id=?
		AND (?=0 OR a.state='HANDOFF')
		AND (f.generation<>a.generation OR f.started_turn_id IS NULL OR f.settled_turn_id IS NOT f.started_turn_id))`,
		workspace, assignment, generation, project, mission, handoffOnly).Scan(&pending)
	return pending, err
}

func readWorkerDirectiveContext(tx *sql.Tx, a core.Assignment, outbox string) (DirectiveTaskContext, error) {
	var body, digest string
	var generation int
	err := tx.QueryRow(`SELECT manifest,digest,generation FROM fresh_writer_contexts WHERE outbox_id=?`,
		outbox).Scan(&body, &digest, &generation)
	if errors.Is(err, sql.ErrNoRows) {
		return readDirectiveTaskContext(tx, a.TaskID)
	}
	if err != nil {
		return DirectiveTaskContext{}, err
	}
	manifest, err := decodeFreshExecutionManifest(body, digest)
	if err != nil || generation != a.Generation ||
		manifest.TaskID != a.TaskID || manifest.Generation != a.Generation {
		return DirectiveTaskContext{}, errors.New("fresh execution context failed integrity or scope validation")
	}
	return manifest.Context, nil
}

func decodeFreshExecutionManifest(body, digest string) (freshExecutionManifest, error) {
	var manifest freshExecutionManifest
	if len(body) > maxFreshExecutionManifestBytes || freshExecutionDigest([]byte(body)) != digest ||
		json.Unmarshal([]byte(body), &manifest) != nil || manifest.Context.Execution == nil || manifest.Context.Execution.Version != 1 ||
		manifest.Context.AgentDefinition == nil || manifest.Context.AgentDefinition.AgentDefinitionInput.validate() != nil {
		return manifest, errors.New("fresh execution context failed integrity or profile validation")
	}
	return manifest, nil
}
