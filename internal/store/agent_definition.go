package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"

	"agent-harness/internal/core"
)

type AgentDefinitionRef struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
}

type AgentDefinitionInput struct {
	Description  string              `json:"description"`
	Instructions string              `json:"instructions"`
	Role         string              `json:"role"`
	Runtime      core.ProfileRuntime `json:"runtime,omitzero"`
	Capabilities string              `json:"capabilities,omitempty"`
	Outputs      string              `json:"outputs,omitempty"`
}

type AgentDefinition struct {
	AgentDefinitionRef
	AgentDefinitionInput
}

// Filter fresh-only work before ranking legacy routes so it cannot mask a peer.
const noRequiredFreshRuntime = `NOT EXISTS(
	SELECT 1 FROM capture_repairs repair WHERE repair.task_id=t.id
) AND NOT EXISTS(
	SELECT 1 FROM task_profile_pins p JOIN agent_definitions a
		ON a.project_id=p.project_id AND a.name=p.name AND a.version=p.version
	WHERE p.task_id=t.id AND p.project_id=m.project_id
	AND (a.runtime_requirements<>'{}' OR t.required_gate='COMMITTED_ARTIFACT')
) AND NOT EXISTS(
	SELECT 1 FROM team_stage_tasks st JOIN team_instances i ON i.id=st.team_id
	JOIN team_definitions d ON d.project_id=i.project_id AND d.name=i.definition_name AND d.version=i.definition_version
	JOIN json_each(d.definition) stage ON json_extract(stage.value,'$.id')=st.stage_id
	JOIN agent_definitions a ON a.project_id=i.project_id
		AND a.name=json_extract(stage.value,'$.agent_definition.name')
		AND a.version=json_extract(stage.value,'$.agent_definition.version')
	WHERE st.task_id=t.id AND i.project_id=m.project_id AND i.mission_id=m.id
	AND (a.runtime_requirements<>'{}' OR json_extract(stage.value,'$.fresh_workspace') IN ('GIT_WORKTREE','ARTIFACT_DIRECTORY','READ_ONLY_SNAPSHOT'))
)`

func (input AgentDefinitionInput) validate() error {
	if input.Role != core.RoleImplementation && input.Role != core.RoleReviewer {
		return errors.New("agent definition role must be implementation or reviewer")
	}
	if err := validateBlockerText("agent description", input.Description, 240); err != nil {
		return err
	}
	if !input.Runtime.Valid() {
		return errors.New("agent runtime requirements must be bounded provider, model, or reasoning identifiers")
	}
	if input.Capabilities != "" {
		if err := validateBlockerText("agent capabilities", input.Capabilities, 240); err != nil {
			return err
		}
	}
	if input.Outputs != "" {
		if err := validateBlockerText("agent outputs", input.Outputs, 640); err != nil {
			return err
		}
	}
	return validateBlockerText("agent instructions", input.Instructions, 1600)
}

func (input AgentDefinitionInput) validateExecutionGate(gate string) error {
	if input.Runtime == (core.ProfileRuntime{}) ||
		(input.Role == core.RoleReviewer && gate == IndependentReviewGate) ||
		(input.Role == core.RoleImplementation && (gate == CommittedArtifactGate || gate == IndependentReviewGate)) {
		return nil
	}
	return errors.New("agent runtime requirements need a supported fresh execution gate")
}

func readAgentDefinition(tx *sql.Tx, projectID string, ref AgentDefinitionRef) (AgentDefinition, error) {
	if !workflowKey.MatchString(ref.Name) || ref.Version < 1 {
		return AgentDefinition{}, errors.New("agent definition requires a lowercase name and exact version")
	}
	definition := AgentDefinition{AgentDefinitionRef: ref}
	var runtime string
	err := tx.QueryRow(`SELECT role,CASE WHEN length(CAST(description AS BLOB))<=240 THEN description END,
		CASE WHEN length(CAST(instructions AS BLOB))<=1600 THEN instructions END,
		CASE WHEN length(CAST(runtime_requirements AS BLOB))<=512 THEN runtime_requirements END,
		CASE WHEN length(CAST(capabilities AS BLOB))<=240 THEN capabilities END,
		CASE WHEN length(CAST(outputs AS BLOB))<=640 THEN outputs END
		FROM agent_definitions WHERE project_id=? AND name=? AND version=?`, projectID, ref.Name, ref.Version).
		Scan(&definition.Role, &definition.Description, &definition.Instructions, &runtime, &definition.Capabilities, &definition.Outputs)
	if errors.Is(err, sql.ErrNoRows) {
		return AgentDefinition{}, errors.New("agent definition version is not registered in this project")
	}
	if err != nil || json.Unmarshal([]byte(runtime), &definition.Runtime) != nil || definition.AgentDefinitionInput.validate() != nil {
		return AgentDefinition{}, errors.New("stored agent definition is invalid or unavailable")
	}
	return definition, nil
}

// CoordinatorPublishAgentDefinition appends behavior context. Role is a
// compatibility check on the existing admission path and grants no authority.
func (s *Store) CoordinatorPublishAgentDefinition(grant CoordinatorGrant, name string, expectedVersion int, input AgentDefinitionInput) (AgentDefinition, error) {
	if !workflowKey.MatchString(name) || expectedVersion < 0 || expectedVersion == math.MaxInt {
		return AgentDefinition{}, errors.New("agent publication requires a lowercase name and valid expected version")
	}
	if err := input.validate(); err != nil {
		return AgentDefinition{}, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return AgentDefinition{}, err
	}
	defer tx.Rollback()
	mission, err := requireCoordinatorGrant(tx, grant)
	if err != nil {
		return AgentDefinition{}, err
	}
	var latest int
	if err := tx.QueryRow(`SELECT coalesce(max(version),0) FROM agent_definitions WHERE project_id=? AND name=?`,
		mission.ProjectID, name).Scan(&latest); err != nil {
		return AgentDefinition{}, err
	}
	ref := AgentDefinitionRef{Name: name, Version: expectedVersion + 1}
	if latest == ref.Version {
		prior, err := readAgentDefinition(tx, mission.ProjectID, ref)
		if err != nil {
			return AgentDefinition{}, err
		}
		if prior.AgentDefinitionInput == input {
			return prior, nil
		}
	}
	if latest != expectedVersion {
		return AgentDefinition{}, core.ErrStaleVersion
	}
	if _, err := tx.Exec(`INSERT INTO agent_definitions(project_id,name,version,description,instructions,role,runtime_requirements,capabilities,outputs)
		VALUES(?,?,?,?,?,?,?,?,?)`, mission.ProjectID, ref.Name, ref.Version, input.Description, input.Instructions, input.Role,
		Marshal(input.Runtime), input.Capabilities, input.Outputs); err != nil {
		return AgentDefinition{}, err
	}
	if err := insertMissionEvent(tx, mission.MissionID, "AGENT_DEFINITION_PUBLISHED", map[string]any{
		"name": ref.Name, "version": ref.Version, "role": input.Role, "grant_version": grant.Version,
	}); err != nil {
		return AgentDefinition{}, err
	}
	if err := tx.Commit(); err != nil {
		return AgentDefinition{}, err
	}
	return AgentDefinition{AgentDefinitionRef: ref, AgentDefinitionInput: input}, nil
}

func (s *Store) CoordinatorAgentDefinition(grant CoordinatorGrant, ref AgentDefinitionRef) (AgentDefinition, error) {
	if grant.WriterArchiveRecoveryOnly() || grant.WorkspaceCleanupOnly() {
		return AgentDefinition{}, errors.New("recovery and cleanup grants do not authorize agent definition reads")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return AgentDefinition{}, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return AgentDefinition{}, err
	}
	return readAgentDefinition(tx, grant.ProjectID, ref)
}

type AgentDefinitionInventory struct {
	Definitions []AgentDefinitionRef `json:"definitions"`
	NextAfter   string               `json:"next_after,omitempty"`
}

func (s *Store) CoordinatorAgentDefinitions(grant CoordinatorGrant, after string) (AgentDefinitionInventory, error) {
	const limit = 24
	result := AgentDefinitionInventory{Definitions: []AgentDefinitionRef{}}
	if grant.WriterArchiveRecoveryOnly() || grant.WorkspaceCleanupOnly() {
		return result, errors.New("recovery and cleanup grants do not authorize agent definition reads")
	}
	if after != "" && !workflowKey.MatchString(after) {
		return result, errors.New("agent definition cursor must be a lowercase definition name")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return result, err
	}
	rows, err := tx.Query(`SELECT name,max(version) FROM agent_definitions WHERE project_id=? AND name>?
		GROUP BY name ORDER BY name LIMIT ?`, grant.ProjectID, after, limit+1)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(result.Definitions) == limit {
			result.NextAfter = result.Definitions[limit-1].Name
			break
		}
		var ref AgentDefinitionRef
		if err := rows.Scan(&ref.Name, &ref.Version); err != nil {
			return result, err
		}
		result.Definitions = append(result.Definitions, ref)
	}
	return result, rows.Err()
}

func stageAgentRequiresFreshRuntime(tx *sql.Tx, projectID string, stage TeamStage) (bool, error) {
	if stage.AgentDefinition == nil {
		return false, nil
	}
	definition, err := readAgentDefinition(tx, projectID, *stage.AgentDefinition)
	if err != nil {
		return false, err
	}
	if definition.Role != stage.Role {
		return false, errors.New("agent definition is incompatible with the workflow stage role")
	}
	requiresFresh := stage.FreshWorkspace != "" || definition.Runtime != (core.ProfileRuntime{})
	if requiresFresh && stage.MaxReviewRepairs != 0 {
		return false, errors.New("agent runtime requirements are unavailable with snapshot review repair")
	}
	return requiresFresh, definition.validateExecutionGate(stage.Gate)
}

func readTaskAgentDefinition(tx *sql.Tx, taskID string) (*AgentDefinition, error) {
	stage, projectID, err := readTaskTeamStage(tx, taskID)
	if err != nil {
		return nil, err
	}
	var ref *AgentDefinitionRef
	var role string
	if stage != nil {
		ref, role = stage.AgentDefinition, stage.Role
	} else {
		var pin AgentDefinitionRef
		err := tx.QueryRow(`SELECT p.name,p.version,m.project_id,t.required_role FROM task_profile_pins p
			JOIN tasks t ON t.id=p.task_id JOIN missions m ON m.id=t.mission_id AND m.project_id=p.project_id
			WHERE p.task_id=?`, taskID).Scan(&pin.Name, &pin.Version, &projectID, &role)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		ref = &pin
	}
	if ref == nil {
		return nil, nil
	}
	definition, err := readAgentDefinition(tx, projectID, *ref)
	if err != nil {
		return nil, err
	}
	if definition.Role != role {
		return nil, errors.New("assignment agent definition does not match the task role")
	}
	return &definition, nil
}

// CooperativeAgentDefinition supplies context only while the claim identifies
// a live assignment. A historical claim replay can still return its receipt.
func (s *Store) CooperativeAgentDefinition(projectID string, assignment core.Assignment) (*AgentDefinition, error) {
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := assignmentTaskState(tx, projectID, assignment); err != nil {
		return nil, err
	}
	definition, err := readTaskAgentDefinition(tx, assignment.TaskID)
	if err != nil || definition == nil {
		return nil, err
	}
	native, err := requiresNativeVerification(tx, assignment)
	if err != nil {
		return nil, err
	}
	if native {
		return nil, errors.New("agent definition requires the exact native delivery receipt")
	}
	return definition, nil
}
