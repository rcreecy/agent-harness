package mcp

import (
	"errors"
	"fmt"
	"strings"

	"agent-harness/internal/store"
)

type directorPlanInput struct {
	Outcome            string `json:"outcome"`
	Exclusions         string `json:"exclusions"`
	SuccessCriteria    string `json:"success_criteria"`
	Deliverables       string `json:"deliverables"`
	TeamName           string `json:"team_name,omitempty"`
	TeamVersion        int    `json:"team_version,omitempty"`
	OrdinaryWorkspaces *int   `json:"ordinary_workspaces"`
	RepairAllowance    *int   `json:"repair_allowance"`
	RepairWorkspaces   *int   `json:"repair_workspaces"`
	CaptureSnapshots   *int   `json:"capture_snapshots"`
	ExecutionSlots     *int   `json:"execution_slots"`
	Provisions         *int   `json:"provisions"`
}

type directorPlanStage struct {
	Deliverable       string                    `json:"deliverable,omitempty"`
	WorkspaceStrategy string                    `json:"workspace_strategy,omitempty"`
	ID                string                    `json:"id"`
	Role              string                    `json:"role"`
	Profile           *store.AgentDefinitionRef `json:"profile"`
	Prerequisites     []string                  `json:"prerequisites,omitempty"`
	Gate              string                    `json:"gate"`
	RepairAllowance   int                       `json:"repair_allowance"`
}

type DirectorProvisionEstimate struct {
	Base       *int   `json:"base_estimate"`
	Contingent int    `json:"contingent_estimate"`
	Assumption string `json:"assumption"`
}

type DirectorPlanAlternative struct {
	Capacity   store.CapacityPlan `json:"capacity"`
	Waves      int                `json:"conditional_waves"`
	Status     string             `json:"status"`
	Assumption string             `json:"assumption"`
}

type DirectorPlan struct {
	ProvisionEstimate      DirectorProvisionEstimate    `json:"provision_estimate"`
	Alternative            *DirectorPlanAlternative     `json:"alternative,omitempty"`
	AlternativeUnavailable string                       `json:"alternative_unavailable,omitempty"`
	Proposals              []DirectorProposal           `json:"proposals,omitempty"`
	SchemaVersion          int                          `json:"schema_version"`
	ProjectID              string                       `json:"project_id"`
	MissionID              string                       `json:"mission_id"`
	GrantVersion           int                          `json:"grant_version"`
	MissionVersion         int                          `json:"mission_version"`
	Outcome                string                       `json:"outcome"`
	Exclusions             string                       `json:"exclusions"`
	SuccessCriteria        string                       `json:"success_criteria"`
	Deliverables           string                       `json:"deliverables"`
	Team                   *store.TeamDefinitionVersion `json:"team,omitempty"`
	Stages                 []directorPlanStage          `json:"stages,omitempty"`
	Capacity               store.CapacityPlan           `json:"capacity"`
	DelegationCeiling      int                          `json:"delegation_ceiling"`
	RequestedIncrease      int                          `json:"requested_concurrency_increase"`
	Fit                    string                       `json:"fit"`
	Assumptions            []string                     `json:"assumptions"`
	RepairAllowance        int                          `json:"repair_allowance"`
	DependencyOrder        []string                     `json:"dependency_order"`
	ReservedActions        []string                     `json:"reserved_actions"`
	Summary                string                       `json:"summary"`
}

func (in directorPlanInput) demand() (store.CapacityDemand, error) {
	for _, s := range []string{in.Outcome, in.Exclusions, in.SuccessCriteria, in.Deliverables} {
		if strings.TrimSpace(s) == "" || len(s) > 2048 {
			return store.CapacityDemand{}, errors.New("draft requires bounded outcome, exclusions, deliverables and success criteria")
		}
	}
	if (in.TeamName == "") != (in.TeamVersion == 0) || in.TeamVersion < 0 {
		return store.CapacityDemand{}, errors.New("select an exact team name and version")
	}
	for _, n := range []*int{in.OrdinaryWorkspaces, in.RepairWorkspaces, in.CaptureSnapshots, in.ExecutionSlots, in.Provisions, in.RepairAllowance} {
		if n == nil || *n < 0 || *n > store.MaxNativeWorkerProvisionAttempts {
			return store.CapacityDemand{}, errors.New("all bounded capacity estimates and repair allowance are required")
		}
	}
	return store.CapacityDemand{OrdinaryWorkspaces: *in.OrdinaryWorkspaces, RepairWorkspaces: *in.RepairWorkspaces, CaptureSnapshots: *in.CaptureSnapshots, ExecutionSlots: *in.ExecutionSlots, Provisions: *in.Provisions}, nil
}

func projectDirectorPlan(grant store.CoordinatorGrant, mission store.CoordinatorMissionAvailability, in directorPlanInput, team *store.TeamDefinition, capacity store.CapacityPlan) DirectorPlan {
	p := DirectorPlan{SchemaVersion: 1, ProjectID: grant.ProjectID, MissionID: grant.MissionID, GrantVersion: grant.Version, MissionVersion: mission.Version,
		Outcome: directorText(in.Outcome), Exclusions: directorText(in.Exclusions), SuccessCriteria: directorText(in.SuccessCriteria), Deliverables: directorText(in.Deliverables),
		Capacity: capacity, DelegationCeiling: grant.MaxConcurrency, RequestedIncrease: max(0, capacity.Demand.ExecutionSlots-grant.MaxConcurrency), Fit: "FITS_STATED_COUNTS",
		Assumptions:     []string{"Demand is a caller estimate, including repair and independent review. Counts do not establish eligibility or actual independence.", "Independent exact-revision review remains required. No allocation or reservation occurred."},
		ReservedActions: []string{"Task admission and provision", "Grant and capacity changes", "Native permission decisions", "Protected acceptance and promotion"}}
	if in.RepairAllowance != nil {
		p.RepairAllowance = *in.RepairAllowance
	}
	if team != nil {
		p.Team = &store.TeamDefinitionVersion{Name: team.Name, Version: team.Version}
		for _, s := range team.Stages {
			p.DependencyOrder = append(p.DependencyOrder, s.ID)
			p.Stages = append(p.Stages, directorPlanStage{ID: s.ID, Deliverable: directorText(s.Objective), WorkspaceStrategy: s.FreshWorkspace, Role: s.Role, Profile: s.AgentDefinition, Prerequisites: s.Prerequisites, Gate: s.Gate, RepairAllowance: s.MaxReviewRepairs})
		}
	} else {
		p.Assumptions = append(p.Assumptions, "Team and profile pins remain to be selected; dependency order is a draft.")
		p.DependencyOrder = []string{"Implementation", "Independent review", "Integrated verification if required", "Protected acceptance"}
	}
	if len(capacity.Shortfalls) > 0 || p.RequestedIncrease > 0 {
		p.Fit = "CONSTRAINED"
	}
	p.Summary = fmt.Sprintf("Draft only. %d execution %s requested; %d available. %d %s estimated; %d available.", capacity.Demand.ExecutionSlots, plural(capacity.Demand.ExecutionSlots, "slot", "slots"), capacity.ExecutionSlots.Remaining, capacity.Demand.Provisions, plural(capacity.Demand.Provisions, "provision", "provisions"), capacity.Provisions.Remaining)
	if short := capacity.Demand.Provisions - capacity.Provisions.Remaining; short > 0 {
		p.Summary += fmt.Sprintf(" Provision shortfall: %d. Staggering starts cannot cover the total budget.", short)
	}
	if p.RequestedIncrease > 0 {
		p.Summary += fmt.Sprintf(" Requested concurrency exceeds delegated ceiling by %d; use the existing protected authority route.", p.RequestedIncrease)
	}
	if p.RepairAllowance > 0 {
		p.ProvisionEstimate = DirectorProvisionEstimate{Contingent: 2 * p.RepairAllowance, Assumption: "Estimate assumes one fresh repair worker and one independent re-review per allowed repair; confirm actual routes."}
		if base := capacity.Demand.Provisions - p.ProvisionEstimate.Contingent; base >= 0 {
			p.ProvisionEstimate.Base = &base
			p.Summary += fmt.Sprintf(" Under the stated repair assumption, %d base plus %d contingent provisions equals %d.", base, p.ProvisionEstimate.Contingent, capacity.Demand.Provisions)
		} else {
			p.Fit = "CONSTRAINED"
			p.Assumptions = append(p.Assumptions, "Total provision estimate cannot cover even the stated repair contingency; recompute the draft.")
		}
	} else {
		n := capacity.Demand.Provisions
		p.ProvisionEstimate = DirectorProvisionEstimate{Base: &n, Assumption: "No repair allowance was included in this estimate."}
	}
	p.Proposals = planProposals(capacity)
	return p
}

func (s *Server) readDirectorPlan(grant store.CoordinatorGrant, in directorPlanInput) (DirectorPlan, error) {
	before, err := s.Store.CoordinatorMissionAvailability(grant)
	if err != nil || grant.WorkspaceCleanupOnly() || grant.WriterArchiveRecoveryOnly() {
		return DirectorPlan{}, errors.New("draft planning context unavailable")
	}
	demand, err := in.demand()
	if err != nil {
		return DirectorPlan{}, err
	}
	var team *store.TeamDefinition
	if in.TeamName != "" {
		def, err := s.Store.CoordinatorTeamDefinition(grant, in.TeamName, in.TeamVersion)
		if err != nil {
			return DirectorPlan{}, errors.New("selected team definition unavailable")
		}
		def.Stages, err = store.OrderTeamStages(def.Stages)
		if err != nil {
			return DirectorPlan{}, errors.New("selected team definition cannot be ordered")
		}
		team = &def
	}
	capacity, err := s.Store.CoordinatorCapacityPlan(grant, demand)
	if err != nil {
		return DirectorPlan{}, errors.New("capacity forecast unavailable")
	}
	// Verify one lower-peak alternative without changing cumulative demand,
	// dependencies, retained workspace demand or acceptance requirements.
	var alternative *DirectorPlanAlternative
	alternativeUnavailable := ""
	if slots := capacity.ExecutionSlots.Remaining; slots > 0 && slots < demand.ExecutionSlots {
		waves := (demand.ExecutionSlots + slots - 1) / slots
		alternativeDemand := demand
		alternativeDemand.ExecutionSlots = slots
		check, err := s.Store.CoordinatorCapacityPlan(grant, alternativeDemand)
		if err != nil || check.Ordinary != capacity.Ordinary || check.CaptureSnapshots != capacity.CaptureSnapshots ||
			check.ExecutionSlots != capacity.ExecutionSlots || check.Provisions != capacity.Provisions || check.CompletedRetentionCharges != capacity.CompletedRetentionCharges {
			alternativeUnavailable = "Capacity observation changed or alternative check unavailable; refresh before comparing."
		} else {
			status := "FITS_STATED_COUNTS"
			if len(check.Shortfalls) > 0 {
				status = "CONSTRAINED"
			}
			alternative = &DirectorPlanAlternative{Capacity: check, Waves: waves, Status: status, Assumption: "Only if work is independent; same total provisions, retained resource estimates and review gates. No allocation or guarantee."}
		}
	}
	after, err := s.Store.CoordinatorMissionAvailability(grant)
	if err != nil || before != after {
		return DirectorPlan{}, errors.New("draft context changed; refresh coordinator context")
	}
	p := projectDirectorPlan(grant, before, in, team, capacity)
	if alternative != nil && p.RepairAllowance > 0 && p.ProvisionEstimate.Base == nil {
		alternative.Status = "CONSTRAINED"
		alternative.Assumption += " Total demand still cannot cover declared repair contingency."
	}
	p.Alternative = alternative
	p.AlternativeUnavailable = alternativeUnavailable
	if alternative != nil {
		p.Summary += fmt.Sprintf(" Conditional alternative: %d waves at peak %d, with %d total provisions unchanged.", alternative.Waves, alternative.Capacity.Demand.ExecutionSlots, alternative.Capacity.Demand.Provisions)
	}
	return p, nil
}
