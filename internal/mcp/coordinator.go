package mcp

import (
	"bytes"
	"encoding/json"
	"errors"

	"agent-harness/internal/store"
)

func coordinatorReadTool(name string) bool {
	return name == "project_status" || name == "status_get" || name == "task_get" || name == "knowledge_query"
}

func (s *Server) coordinatorTools() []interface{} {
	available := []interface{}{
		map[string]interface{}{
			"name":        "coordinator_context",
			"description": "Read this connection's delegated mission, grant version, and operation availability.",
			"inputSchema": objectSchemaRequired(map[string]string{}),
		},
	}
	if s.Store.ValidateCoordinatorGrant(*s.Coordinator) != nil {
		return available
	}
	admitSchema := objectSchemaRequired(map[string]string{
		"request_id": "string", "objective": "string", "required_gate": "string", "role": "string",
	}, "request_id", "objective", "required_gate", "role")
	admitSchema["properties"].(map[string]interface{})["prerequisites"] = map[string]interface{}{
		"type": "array", "items": map[string]string{"type": "string"}, "maxItems": 32,
	}
	available = append(available,
		map[string]interface{}{
			"name": "coordinator_task_admit", "description": "Admit a bounded task to the delegated mission. A ready task becomes eligible for existing dispatch policy. Requires a durable request ID.",
			"inputSchema": admitSchema,
		},
		map[string]interface{}{
			"name": "coordinator_set_concurrency", "description": "Set the limit for future project assignments within the operator-granted ceiling. Existing owners remain assigned.",
			"inputSchema": objectSchemaRequired(map[string]string{
				"expected_version": "integer", "limit": "integer",
			}, "expected_version", "limit"),
		},
	)
	if s.Coordinator.CodexExecutable != "" && s.DispatchMission != nil {
		available = append(available, map[string]interface{}{
			"name":        "coordinator_reconcile",
			"description": "Reconcile the delegated mission and submit at most one eligible native directive when current activation and policy permit. Use the same request ID to recover an uncertain result.",
			"inputSchema": objectSchemaRequired(map[string]string{"request_id": "string"}, "request_id"),
		})
	}
	return available
}

func (s *Server) callCoordinatorTool(name string, raw json.RawMessage) (interface{}, error) {
	if s.Coordinator == nil || s.Coordinator.ProjectID != s.Project {
		return nil, errors.New("coordinator control is unavailable on this connection")
	}
	grant := *s.Coordinator
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var result any
	switch name {
	case "coordinator_context":
		var args struct{}
		if err := decoder.Decode(&args); err != nil {
			return nil, errors.New("coordinator_context takes no arguments")
		}
		available := s.Store.ValidateCoordinatorGrant(grant) == nil
		result = map[string]any{
			"project_id": grant.ProjectID, "mission_id": grant.MissionID, "grant_version": grant.Version,
			"available": available, "max_concurrency": grant.MaxConcurrency, "authority_source": "operator_delegated_workspace",
			"dispatch_delegated": available && grant.CodexExecutable != "" && s.DispatchMission != nil,
		}
	case "coordinator_task_admit":
		var args struct {
			RequestID     string   `json:"request_id"`
			Objective     string   `json:"objective"`
			RequiredGate  string   `json:"required_gate"`
			Role          string   `json:"role"`
			Prerequisites []string `json:"prerequisites"`
		}
		if err := decoder.Decode(&args); err != nil {
			return nil, errors.New("invalid coordinator task arguments")
		}
		task, err := s.Store.CoordinatorAdmitTask(grant, args.RequestID, args.Objective, args.RequiredGate, args.Role, args.Prerequisites)
		if err != nil {
			return nil, err
		}
		result = map[string]any{
			"task_id": task.ID, "mission_id": task.MissionID, "objective": task.Objective,
			"required_gate": task.RequiredGate, "required_role": task.RequiredRole,
			"prerequisites": task.Dependencies, "admitted_state": task.State, "admitted_version": task.Version,
		}
	case "coordinator_set_concurrency":
		var args struct {
			ExpectedVersion int `json:"expected_version"`
			Limit           int `json:"limit"`
		}
		if err := decoder.Decode(&args); err != nil {
			return nil, errors.New("invalid coordinator concurrency arguments")
		}
		policy, err := s.Store.CoordinatorSetConcurrency(grant, args.ExpectedVersion, args.Limit)
		if err != nil {
			return nil, err
		}
		result = policy
	case "coordinator_reconcile":
		if grant.CodexExecutable == "" || s.DispatchMission == nil {
			return nil, errors.New("native dispatch is unavailable on this coordinator connection")
		}
		var args struct {
			RequestID string `json:"request_id"`
		}
		if err := decoder.Decode(&args); err != nil || args.RequestID == "" {
			return nil, errors.New("coordinator_reconcile requires a request ID")
		}
		outcome, err := s.DispatchMission(args.RequestID)
		if err != nil {
			return nil, err
		}
		result = outcome
	default:
		return nil, errors.New("unknown coordinator operation")
	}
	return map[string]interface{}{"content": []interface{}{map[string]interface{}{"type": "text", "text": store.Marshal(result)}}, "isError": false}, nil
}
