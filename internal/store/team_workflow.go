package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"

	"agent-harness/internal/core"
)

const teamStageLimit = 12
const teamDefinitionBytes = 32768

// TEST team stages are admitted only with a cooperative acceptance route.
// Keep that constraint after grant replacement or a later provision request.
const teamAllowsNativeDispatch = `NOT (t.required_gate='TEST' AND EXISTS(SELECT 1 FROM team_stage_tasks st WHERE st.task_id=t.id))`

func requireTeamNativeDispatch(tx *sql.Tx, taskID string) error {
	var allowed bool
	if err := tx.QueryRow(`SELECT `+teamAllowsNativeDispatch+` FROM tasks t WHERE t.id=?`, taskID).Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return errors.New("workflow TEST stage requires the cooperative acceptance route")
	}
	return nil
}

var workflowKey = regexp.MustCompile(`^[a-z][a-z0-9-]{0,47}$`)

type TeamStage struct {
	ID                   string              `json:"id"`
	Objective            string              `json:"objective"`
	Role                 string              `json:"role"`
	Gate                 string              `json:"gate"`
	Prerequisites        []string            `json:"prerequisites,omitempty"`
	Artifact             *TeamStageArtifact  `json:"artifact,omitempty"`
	AgentDefinition      *AgentDefinitionRef `json:"agent_definition,omitempty"`
	MaxReviewRepairs     int                 `json:"max_review_repairs,omitempty"`
	FreshWorkspace       string              `json:"fresh_workspace,omitempty"`
	RequiredShare        string              `json:"required_share,omitempty"`
	AcceptedArtifactFrom string              `json:"accepted_artifact_from,omitempty"`
}

type TeamStageArtifact = committedArtifactPolicy

func validTeamArtifactAdmissionGrant(grant CoordinatorGrant) bool {
	return !grant.AllowTeamArtifactAdmission || (!grant.InitializeMission && grant.ArtifactGitExecutable != "" &&
		!grant.WorkspaceCleanupOnly() && !grant.WriterArchiveRecoveryOnly())
}

func (stage TeamStage) validateGate() error {
	switch stage.FreshWorkspace {
	case "":
	case "GIT_WORKTREE":
		if stage.Role != core.RoleImplementation || stage.Gate != CommittedArtifactGate {
			return errors.New("a fresh Git worktree stage requires an implementation profile and committed artifact policy")
		}
	case "ARTIFACT_DIRECTORY":
		if stage.Role != core.RoleImplementation || stage.RequiredShare != "DELIVERABLE" || stage.Gate != IndependentReviewGate {
			return errors.New("a fresh artifact directory stage requires a writer and a shared deliverable")
		}
	case "READ_ONLY_SNAPSHOT":
		if stage.Role != core.RoleReviewer || stage.Gate != IndependentReviewGate {
			return errors.New("a fresh snapshot stage requires a reviewer")
		}
	default:
		return errors.New("unsupported fresh workflow workspace")
	}
	if stage.FreshWorkspace != "" && (stage.AgentDefinition == nil || stage.MaxReviewRepairs != 0) {
		return errors.New("a fresh workspace stage requires a pinned profile and excludes legacy review repair")
	}
	if stage.RequiredShare != "" && !((stage.RequiredShare == "DELIVERABLE" && stage.FreshWorkspace == "ARTIFACT_DIRECTORY") ||
		(stage.RequiredShare == "REVIEW_REPORT" && stage.FreshWorkspace == "READ_ONLY_SNAPSHOT")) {
		return errors.New("workflow share requirement does not match the fresh workspace")
	}
	if stage.MaxReviewRepairs != 0 && (stage.MaxReviewRepairs != 1 || stage.Role != core.RoleReviewer || stage.Gate != IndependentReviewGate) {
		return errors.New("one review repair may be enabled for an INDEPENDENT_REVIEW reviewer stage")
	}
	switch stage.Gate {
	case CommittedArtifactGate:
		if stage.Artifact == nil {
			return errCommittedArtifactPolicyRequired
		}
		if stage.Artifact.OpenEnded != nil && stage.FreshWorkspace != "GIT_WORKTREE" {
			return errors.New("open-ended Git stages require the fresh managed worktree route")
		}
		return stage.Artifact.validate()
	case "TEST", IndependentReviewGate:
		if stage.Artifact != nil {
			return errors.New("artifact policy requires COMMITTED_ARTIFACT")
		}
		return nil
	default:
		return errors.New("unsupported team workflow gate")
	}
}

type TeamDefinition struct {
	Name    string      `json:"name"`
	Version int         `json:"version"`
	Stages  []TeamStage `json:"stages"`
}

type TeamStageTask struct {
	StageID string `json:"stage_id"`
	TaskID  string `json:"task_id"`
	State   string `json:"state"`
	Version int    `json:"version"`
}

type TeamInstance struct {
	ID                string          `json:"team_id"`
	Name              string          `json:"name"`
	MissionID         string          `json:"mission_id"`
	DefinitionName    string          `json:"definition_name"`
	DefinitionVersion int             `json:"definition_version"`
	WorkstreamID      string          `json:"workstream_id,omitempty"`
	Objective         string          `json:"objective"`
	Lifecycle         TeamLifecycle   `json:"lifecycle"`
	Stages            []TeamStageTask `json:"stages"`
}

// OrderTeamStages validates and orders the workflow using its declared prerequisites.
func OrderTeamStages(stages []TeamStage) ([]TeamStage, error) {
	if len(stages) == 0 || len(stages) > teamStageLimit {
		return nil, errors.New("team definition requires 1 through 12 stages")
	}
	known := map[string]bool{}
	for _, stage := range stages {
		if !workflowKey.MatchString(stage.ID) || known[stage.ID] {
			return nil, errors.New("team stages require unique lowercase identifiers")
		}
		known[stage.ID] = true
		if err := validateBlockerText("stage objective", stage.Objective, 400); err != nil {
			return nil, err
		}
		switch stage.Role {
		case core.RoleImplementation, core.RoleReviewer:
		default:
			return nil, errors.New("workflow role must be implementation or reviewer")
		}
		if err := stage.validateGate(); err != nil {
			return nil, fmt.Errorf("workflow stage %s: %w", stage.ID, err)
		}
	}
	for _, stage := range stages {
		seen := map[string]bool{}
		if len(stage.Prerequisites) >= len(stages) {
			return nil, errors.New("too many prerequisites for workflow stage")
		}
		for _, prerequisite := range stage.Prerequisites {
			if !known[prerequisite] || seen[prerequisite] || prerequisite == stage.ID {
				return nil, errors.New("workflow prerequisite is unknown, duplicated, or self-referential")
			}
			seen[prerequisite] = true
		}
		if stage.AcceptedArtifactFrom != "" && (stage.FreshWorkspace != "READ_ONLY_SNAPSHOT" ||
			!seen[stage.AcceptedArtifactFrom] || !slices.ContainsFunc(stages, func(source TeamStage) bool {
			return source.ID == stage.AcceptedArtifactFrom && source.Gate == CommittedArtifactGate
		})) {
			return nil, errors.New("accepted artifact review requires a fresh snapshot and a direct committed artifact prerequisite")
		}
	}
	ordered := make([]TeamStage, 0, len(stages))
	emitted := map[string]bool{}
	for len(ordered) < len(stages) {
		before := len(ordered)
		for _, stage := range stages {
			if emitted[stage.ID] || slices.ContainsFunc(stage.Prerequisites, func(id string) bool { return !emitted[id] }) {
				continue
			}
			ordered = append(ordered, stage)
			emitted[stage.ID] = true
		}
		if len(ordered) == before {
			return nil, errors.New("workflow dependencies contain a cycle")
		}
	}
	return ordered, nil
}

// CoordinatorPublishTeamDefinition appends one project-local definition revision.
// A definition chooses existing task roles and gates within the current grant.
func (s *Store) CoordinatorPublishTeamDefinition(grant CoordinatorGrant, name string, expectedVersion int, stages []TeamStage) (TeamDefinition, error) {
	if !workflowKey.MatchString(name) || expectedVersion < 0 || expectedVersion == math.MaxInt {
		return TeamDefinition{}, errors.New("team publication requires a lowercase name and valid expected version")
	}
	if _, err := OrderTeamStages(stages); err != nil {
		return TeamDefinition{}, err
	}
	body := Marshal(stages)
	if len(body) > teamDefinitionBytes {
		return TeamDefinition{}, errors.New("encoded team workflow exceeds 32 KiB")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return TeamDefinition{}, err
	}
	defer tx.Rollback()
	mission, err := requireCoordinatorGrant(tx, grant)
	if err != nil {
		return TeamDefinition{}, err
	}
	for _, stage := range stages {
		if err := grant.authorizeOpenEndedGit(stage.Artifact); err != nil {
			return TeamDefinition{}, fmt.Errorf("workflow stage %s: %w", stage.ID, err)
		}
		if _, err := stageAgentRequiresFreshRuntime(tx, mission.ProjectID, stage); err != nil {
			return TeamDefinition{}, fmt.Errorf("workflow stage %s: %w", stage.ID, err)
		}
	}
	var latest int
	if err := tx.QueryRow(`SELECT coalesce(max(version),0) FROM team_definitions WHERE project_id=? AND name=?`, mission.ProjectID, name).Scan(&latest); err != nil {
		return TeamDefinition{}, err
	}
	if latest == expectedVersion+1 {
		var prior string
		if err := tx.QueryRow(`SELECT definition FROM team_definitions WHERE project_id=? AND name=? AND version=?`, mission.ProjectID, name, latest).Scan(&prior); err != nil {
			return TeamDefinition{}, err
		}
		if prior == body {
			return TeamDefinition{Name: name, Version: latest, Stages: stages}, nil
		}
	}
	if latest != expectedVersion {
		return TeamDefinition{}, core.ErrStaleVersion
	}
	if _, err := tx.Exec(`INSERT INTO team_definitions(project_id,name,version,definition) VALUES(?,?,?,?)`, mission.ProjectID, name, latest+1, body); err != nil {
		return TeamDefinition{}, err
	}
	if err := insertMissionEvent(tx, mission.MissionID, "TEAM_DEFINITION_PUBLISHED", map[string]any{
		"name": name, "version": latest + 1, "grant_version": grant.Version,
	}); err != nil {
		return TeamDefinition{}, err
	}
	if err := tx.Commit(); err != nil {
		return TeamDefinition{}, err
	}
	return TeamDefinition{Name: name, Version: latest + 1, Stages: stages}, nil
}

func readTeamDefinition(tx *sql.Tx, projectID, name string, version int) (TeamDefinition, error) {
	result := TeamDefinition{Name: name, Version: version}
	var body sql.NullString
	err := tx.QueryRow(`SELECT CASE WHEN length(CAST(definition AS BLOB))<=? THEN definition END
		FROM team_definitions WHERE project_id=? AND name=? AND version=?`, teamDefinitionBytes, projectID, name, version).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return TeamDefinition{}, errors.New("team definition version is not registered in this project")
	}
	if err != nil {
		return TeamDefinition{}, err
	}
	if !body.Valid || json.Unmarshal([]byte(body.String), &result.Stages) != nil || Marshal(result.Stages) != body.String {
		return TeamDefinition{}, errors.New("stored team definition is invalid")
	}
	return result, nil
}

func readTaskTeamStage(tx *sql.Tx, taskID string) (*TeamStage, string, error) {
	var projectID, name, stageID, role, gate string
	var version int
	var sameScope bool
	err := tx.QueryRow(`SELECT m.project_id,i.definition_name,i.definition_version,st.stage_id,t.required_role,t.required_gate,
		i.project_id=m.project_id AND i.mission_id=t.mission_id
		FROM team_stage_tasks st JOIN team_instances i ON i.id=st.team_id
		JOIN tasks t ON t.id=st.task_id JOIN missions m ON m.id=t.mission_id WHERE st.task_id=?`, taskID).
		Scan(&projectID, &name, &version, &stageID, &role, &gate, &sameScope)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	if !sameScope {
		return nil, "", errors.New("assignment team is outside its project or mission")
	}
	team, err := readTeamDefinition(tx, projectID, name, version)
	if err != nil {
		return nil, "", err
	}
	for _, stage := range team.Stages {
		if stage.ID == stageID {
			if stage.Role != role || stage.Gate != gate {
				return nil, "", errors.New("assignment workflow stage does not match the task role or gate")
			}
			return &stage, projectID, nil
		}
	}
	return nil, "", errors.New("assignment workflow stage is missing from its pinned definition")
}

type TeamInstanceInput struct {
	Name              string   `json:"name"`
	DefinitionName    string   `json:"definition_name"`
	DefinitionVersion int      `json:"definition_version"`
	WorkstreamID      string   `json:"workstream_id,omitempty"`
	Objective         string   `json:"objective"`
	Prerequisites     []string `json:"prerequisites,omitempty"`
}

// CoordinatorInstantiateTeam expands all stages in a single admission
// transaction. Prerequisites outside the template apply to its root stages.
func (s *Store) CoordinatorInstantiateTeam(grant CoordinatorGrant, requestID string, input TeamInstanceInput) (TeamInstance, error) {
	if err := validateCoordinatorIdentifier("request", requestID); err != nil {
		return TeamInstance{}, err
	}
	if !workflowKey.MatchString(input.Name) || !workflowKey.MatchString(input.DefinitionName) || input.DefinitionVersion < 1 {
		return TeamInstance{}, errors.New("team instantiation requires lowercase names and an exact definition version")
	}
	if err := validateBlockerText("team objective", input.Objective, 400); err != nil {
		return TeamInstance{}, err
	}
	if len(input.Prerequisites) > 16 {
		return TeamInstance{}, errors.New("team instantiation accepts at most 16 external prerequisites")
	}
	input.Prerequisites = slices.Clone(input.Prerequisites)
	slices.Sort(input.Prerequisites)
	if len(input.Prerequisites) == 0 {
		input.Prerequisites = nil
	}
	if input.WorkstreamID != "" {
		if err := validateCoordinatorIdentifier("workstream", input.WorkstreamID); err != nil {
			return TeamInstance{}, err
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return TeamInstance{}, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return TeamInstance{}, err
	}
	var id, previous string
	body := Marshal(input)
	err = tx.QueryRow(`SELECT id,input FROM team_instances WHERE project_id=? AND mission_id=? AND request_id=?`,
		grant.ProjectID, grant.MissionID, requestID).Scan(&id, &previous)
	if err == nil {
		if previous != body {
			return TeamInstance{}, errors.New("team request is already bound to different inputs")
		}
		return readTeamInstance(tx, grant, id)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return TeamInstance{}, err
	}
	mission, err := requireCoordinatorGrant(tx, grant)
	if err != nil {
		return TeamInstance{}, err
	}
	definition, err := readTeamDefinition(tx, mission.ProjectID, input.DefinitionName, input.DefinitionVersion)
	if err != nil {
		return TeamInstance{}, err
	}
	ordered, err := OrderTeamStages(definition.Stages)
	if err != nil {
		return TeamInstance{}, err
	}
	for _, stage := range ordered {
		if stage.MaxReviewRepairs > 0 && !requiresDelegatedNativeTask(grant, stage.Role) {
			return TeamInstance{}, fmt.Errorf("workflow stage %s requires delegated native reviewer dispatch for review repair", stage.ID)
		}
		if stage.Gate == "TEST" && requiresDelegatedNativeTask(grant, stage.Role) {
			return TeamInstance{}, fmt.Errorf("workflow stage %s uses TEST without an independent acceptance route for native worker evidence", stage.ID)
		}
		if stage.Gate == CommittedArtifactGate {
			if !grant.AllowTeamArtifactAdmission {
				return TeamInstance{}, errors.New("coordinator grant does not delegate team artifact admission")
			}
			if err := grant.authorizeOpenEndedGit(stage.Artifact); err != nil {
				return TeamInstance{}, err
			}
			if err := validateArtifactGitExecutable(grant.ArtifactGitExecutable); err != nil {
				return TeamInstance{}, err
			}
			if grant.WorkspaceWriters && stage.Role == core.RoleImplementation && !grant.AllowWorkspaceCapture {
				return TeamInstance{}, errors.New("managed implementation artifact stages require delegated workspace capture")
			}
		}
	}
	id = core.NewID()
	if _, err := tx.Exec(`INSERT INTO team_instances(id,project_id,mission_id,name,definition_name,definition_version,workstream_id,request_id,input)
		VALUES(?,?,?,?,?,?,nullif(?,''),?,?)`, id, mission.ProjectID, mission.MissionID, input.Name, input.DefinitionName,
		input.DefinitionVersion, input.WorkstreamID, requestID, body); err != nil {
		return TeamInstance{}, err
	}
	tasks := make(map[string]string, len(ordered))
	for _, stage := range ordered {
		requiresFresh, err := stageAgentRequiresFreshRuntime(tx, mission.ProjectID, stage)
		if err != nil {
			return TeamInstance{}, fmt.Errorf("workflow stage %s: %w", stage.ID, err)
		}
		deps := input.Prerequisites
		if len(stage.Prerequisites) > 0 {
			deps = make([]string, 0, len(stage.Prerequisites))
			for _, prerequisite := range stage.Prerequisites {
				deps = append(deps, tasks[prerequisite])
			}
		}
		task := core.Task{ID: core.NewID(), MissionID: mission.MissionID, Objective: input.Objective + ". " + stage.Objective,
			Version: 1, RequiredGate: stage.Gate, RequiredRole: stage.Role, Dependencies: deps, NativeRequired: requiresFresh}
		if err := admitCoordinatorTask(tx, mission, grant, &task, input.WorkstreamID); err != nil {
			return TeamInstance{}, fmt.Errorf("admit workflow stage %s: %w", stage.ID, err)
		}
		if stage.Artifact != nil {
			if err := insertCommittedArtifactPolicy(tx, task.ID, committedArtifactPolicy(*stage.Artifact)); err != nil {
				return TeamInstance{}, err
			}
		}
		if _, err := tx.Exec(`INSERT INTO team_stage_tasks(team_id,stage_id,task_id) VALUES(?,?,?)`, id, stage.ID, task.ID); err != nil {
			return TeamInstance{}, err
		}
		tasks[stage.ID] = task.ID
	}
	if err := insertMissionEvent(tx, mission.MissionID, "TEAM_INSTANTIATED", map[string]any{
		"team_id": id, "definition_name": input.DefinitionName, "definition_version": input.DefinitionVersion,
		"workstream_id": input.WorkstreamID, "grant_version": grant.Version, "request_id": requestID,
	}); err != nil {
		return TeamInstance{}, err
	}
	result, err := readTeamInstance(tx, grant, id)
	if err != nil {
		return TeamInstance{}, err
	}
	if err := tx.Commit(); err != nil {
		return TeamInstance{}, err
	}
	return result, nil
}

func readTeamInstance(tx *sql.Tx, grant CoordinatorGrant, id string) (TeamInstance, error) {
	result := TeamInstance{ID: id, MissionID: grant.MissionID}
	err := tx.QueryRow(`SELECT i.name,i.definition_name,i.definition_version,coalesce(i.workstream_id,''),json_extract(i.input,'$.objective'),
		coalesce(l.state,'ACTIVE'),coalesce(l.version,0)
		FROM team_instances i LEFT JOIN team_lifecycle l ON l.team_id=i.id WHERE i.id=? AND i.project_id=? AND i.mission_id=?`, id, grant.ProjectID, grant.MissionID).
		Scan(&result.Name, &result.DefinitionName, &result.DefinitionVersion, &result.WorkstreamID, &result.Objective, &result.Lifecycle.State, &result.Lifecycle.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return TeamInstance{}, errors.New("team instance is not registered in the delegated mission")
	}
	if err != nil {
		return TeamInstance{}, err
	}
	rows, err := tx.Query(`SELECT st.stage_id,t.id,t.state,t.version FROM team_stage_tasks st
		JOIN tasks t ON t.id=st.task_id AND t.mission_id=? WHERE st.team_id=? ORDER BY st.stage_id LIMIT ?`, grant.MissionID, id, teamStageLimit+1)
	if err != nil {
		return TeamInstance{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var stage TeamStageTask
		if err := rows.Scan(&stage.StageID, &stage.TaskID, &stage.State, &stage.Version); err != nil {
			return TeamInstance{}, err
		}
		result.Stages = append(result.Stages, stage)
	}
	if len(result.Stages) == 0 || len(result.Stages) > teamStageLimit {
		return TeamInstance{}, errors.New("team instance stage membership is invalid")
	}
	return result, rows.Err()
}

type TeamInventory struct {
	Definitions []TeamDefinitionVersion `json:"definitions"`
	Teams       []TeamInstance          `json:"teams"`
	Truncated   bool                    `json:"truncated"`
}

type TeamDefinitionVersion struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
}

func (s *Store) CoordinatorTeamDefinition(grant CoordinatorGrant, name string, version int) (TeamDefinition, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return TeamDefinition{}, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return TeamDefinition{}, err
	}
	return readTeamDefinition(tx, grant.ProjectID, name, version)
}

func (s *Store) CoordinatorTeams(grant CoordinatorGrant) (TeamInventory, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return TeamInventory{}, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return TeamInventory{}, err
	}
	const limit = 12
	result := TeamInventory{Definitions: []TeamDefinitionVersion{}, Teams: []TeamInstance{}}
	defs, err := tx.Query(`SELECT name,max(version) FROM team_definitions WHERE project_id=? GROUP BY name ORDER BY name LIMIT ?`,
		grant.ProjectID, limit+1)
	if err != nil {
		return TeamInventory{}, err
	}
	defer defs.Close()
	for defs.Next() {
		if len(result.Definitions) == limit {
			result.Truncated = true
			break
		}
		var item TeamDefinitionVersion
		if err := defs.Scan(&item.Name, &item.Version); err != nil {
			return TeamInventory{}, err
		}
		result.Definitions = append(result.Definitions, item)
	}
	if err := defs.Err(); err != nil {
		return TeamInventory{}, err
	}
	if err := defs.Close(); err != nil {
		return TeamInventory{}, err
	}
	rows, err := tx.Query(`SELECT id FROM team_instances WHERE project_id=? AND mission_id=? ORDER BY rowid DESC LIMIT ?`,
		grant.ProjectID, grant.MissionID, limit+1)
	if err != nil {
		return TeamInventory{}, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		if len(ids) == limit {
			result.Truncated = true
			break
		}
		var id string
		if err := rows.Scan(&id); err != nil {
			return TeamInventory{}, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return TeamInventory{}, err
	}
	if err := rows.Close(); err != nil {
		return TeamInventory{}, err
	}
	for _, id := range ids {
		item, err := readTeamInstance(tx, grant, id)
		if err != nil {
			return TeamInventory{}, err
		}
		result.Teams = append(result.Teams, item)
	}
	return result, nil
}
