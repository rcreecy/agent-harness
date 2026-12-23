package mcp

import (
	"crypto/sha256"
	"fmt"
	"strings"

	"agent-harness/internal/store"
)

// A conversation draft is advisory. It does not persist a mission or enlarge
// a grant. The existing coordinator_director_plan supplies estimates.
func projectDraftKind(exploring bool, outcome, scopeChoice string, hasExisting bool) string {
	if exploring {
		return "DISCUSSING"
	}
	if strings.TrimSpace(outcome) == "" {
		return "CLARIFY_OUTCOME"
	}
	switch scopeChoice {
	case "new":
		return "NEW_MISSION_DRAFT"
	case "amend":
		if hasExisting {
			return "AMENDMENT_DRAFT"
		}
		return "AMENDMENT_UNAVAILABLE"
	}
	if hasExisting {
		return "CLARIFY_SCOPE"
	}
	return "NEW_MISSION_DRAFT"
}

type projectIntent struct {
	Project            string
	Mission            string
	GrantVersion       int
	MembershipRevision int
	MissionVersion     int
	PolicyVersion      int
	Epoch              int
	TopicRevision      int
	Operation          string
	Request            string
	ExpectedVersion    int
	Objective          string
	Workstream         string
	Held               bool
	Concurrency        int
}

type projectIntentContext struct {
	Workstreams        []DirectorWorkstream
	Grant              store.CoordinatorGrant
	Mission            store.CoordinatorMissionAvailability
	Epoch              store.ApprovalReadState
	Focus              ProjectFocus
	ConcurrencyLimit   int
	ConcurrencyVersion int
}

type projectIntentPreview struct {
	Status      string
	Reason      string
	Route       string
	Before      string
	After       string
	Fingerprint string
}

// This preflight is not authority. It is used in isolated fixture adapters;
// no production MCP tool accepts or executes this proposal type.
func previewProjectIntent(p projectIntent, c projectIntentContext) projectIntentPreview {
	v := projectIntentPreview{Status: "AWAITING_AUTHORITY", Route: "Existing protected operator procedure"}
	if !c.Grant.Active || p.Project != c.Grant.ProjectID || p.Mission != c.Grant.MissionID || p.GrantVersion != c.Grant.Version {
		v.Reason = "Target or current delegation is unavailable."
		return v
	}
	if p.MissionVersion != c.Mission.Version || p.PolicyVersion != c.Mission.PolicyVersion || p.Epoch != c.Epoch.Generation ||
		p.MembershipRevision != c.Focus.MembershipRevision || p.TopicRevision != c.Focus.TopicRevision || c.Focus.Project != p.Project || c.Focus.Topic != p.Mission ||
		c.Focus.ScopeRevision != p.GrantVersion || c.Focus.Epoch != p.Epoch {
		v.Status = "REFRESH_REQUIRED"
		v.Reason = "Mission, policy, scope or topic changed; preview current intent."
		if p.MissionVersion != c.Mission.Version {
			v.Reason = fmt.Sprintf("Mission version changed from %d to %d; preview current intent.", p.MissionVersion, c.Mission.Version)
		}
		return v
	}
	if c.Epoch.Status == "RESTORE_PENDING" {
		v.Reason = "Restore reconciliation must complete first."
		return v
	}
	if (p.Operation == "AMEND_OBJECTIVE" || p.Operation == "INITIALIZE_MISSION") && (strings.TrimSpace(p.Objective) == "" || directorText(p.Objective) != strings.TrimSpace(p.Objective)) {
		v.Status = "REFRESH_REQUIRED"
		v.Reason = "Objective requires complete safe inspection before an effect can be proposed."
		return v
	}
	if p.Request == "" {
		v.Reason = "Original request identity is missing."
		return v
	}
	switch p.Operation {
	case "INITIALIZE_MISSION":
		if !c.Grant.InitializeMission || !c.Mission.InitializationPending {
			v.Reason = "An authorized empty mission slot is required."
			return v
		}
		v.Before = "Empty delegated mission"
		v.After = directorText(p.Objective)
		v.Route = "Existing coordinator_initialize"
	case "AMEND_OBJECTIVE":
		v.Before = directorText(c.Mission.Objective)
		v.After = directorText(p.Objective)
		if v.Before != strings.TrimSpace(c.Mission.Objective) {
			v.Status = "REFRESH_REQUIRED"
			v.Reason = "Existing objective needs complete safe inspection before an exact amendment preview."
			return v
		}
		if !c.Grant.AllowObjectiveAmendment || !c.Mission.MutationsAvailable {
			v.Reason = "Current delegation does not permit objective amendment."
			return v
		}
		if p.ExpectedVersion != c.Mission.Version {
			v.Status = "REFRESH_REQUIRED"
			v.Reason = "Objective version changed."
			return v
		}
		v.Route = "Existing coordinator_amend_objective"
	case "HOLD_WORKSTREAM":
		if !c.Mission.MutationsAvailable || p.Workstream == "" {
			v.Reason = "Current scoped workstream authority is required."
			return v
		}
		var target *DirectorWorkstream
		for _, w := range c.Workstreams {
			if w.ID == p.Workstream {
				copy := w
				target = &copy
				break
			}
		}
		if target == nil {
			v.Reason = "Workstream is not visible in current scoped read."
			return v
		}
		if target.HoldVersion != p.ExpectedVersion {
			v.Status = "REFRESH_REQUIRED"
			v.Reason = "Workstream hold version changed."
			return v
		}
		name := directorText(target.Name)
		if name == "" || name != target.Name {
			v.Status = "REFRESH_REQUIRED"
			v.Reason = "Workstream label requires exact safe inspection."
			return v
		}
		v.Before = fmt.Sprintf("%s: new dispatch held=%t, hold version %d.", name, target.Held, target.HoldVersion)
		v.After = fmt.Sprintf("%s: new dispatch held=%t; in-flight work retains its slot.", name, p.Held)
		v.Route = "Existing coordinator_workstream_set_hold"
	case "SET_CONCURRENCY":
		v.Before = fmt.Sprintf("Current limit %d; grant ceiling %d", c.ConcurrencyLimit, c.Grant.MaxConcurrency)
		v.After = fmt.Sprintf("Requested limit %d (change %+d)", p.Concurrency, p.Concurrency-c.ConcurrencyLimit)
		if p.Concurrency < 1 || p.Concurrency > c.Grant.MaxConcurrency || !c.Mission.MutationsAvailable {
			v.Reason = "The grant owner must authorize any ceiling increase."
			return v
		}
		if p.ExpectedVersion != c.ConcurrencyVersion {
			v.Status = "REFRESH_REQUIRED"
			v.Reason = "Concurrency policy version changed."
			return v
		}
		v.Route = "Existing coordinator_set_concurrency"
	case "NEW_MISSION":
		v.Reason = "Simultaneous project mission admission authority is unavailable; establish an authorized mission slot."
		return v
	case "NATIVE_APPROVAL":
		v.Route = "Official native Codex client"
		v.Reason = "Only native human interaction can resolve the request."
		return v
	case "PROTECTED_REVIEW":
		v.Route = "Existing protected review authority"
		v.Reason = "Exact independent acceptance is required."
		return v
	default:
		v.Reason = "No supported current operation path."
		return v
	}
	v.Status = "READY_FOR_EXISTING_AUTHORITY_CHECK"
	v.Reason = "Preview only. The exact operation must independently validate current authority and versions."
	v.Fingerprint = fmt.Sprintf("%x", sha256.Sum256([]byte(store.Marshal(p))))
	return v
}

// Confirmation matches a single displayed set of material terms. It carries
// no authenticated user identity, permission or action endpoint.
func confirmProjectIntent(choices []projectIntent, displayedFingerprint string, c projectIntentContext) projectIntentPreview {
	if len(choices) != 1 {
		return projectIntentPreview{Status: "REFRESH_REQUIRED", Reason: "Select exactly one current proposal."}
	}
	v := previewProjectIntent(choices[0], c)
	if v.Status == "READY_FOR_EXISTING_AUTHORITY_CHECK" && (displayedFingerprint == "" || v.Fingerprint != displayedFingerprint) {
		return projectIntentPreview{Status: "REFRESH_REQUIRED", Reason: "The displayed proposal does not match current terms."}
	}
	return v
}

type projectBatchPreview struct {
	Status  string
	Reason  string
	Entries []projectIntentPreview
}

// Existing scoped operations have individual transactions. Do not imply
// rollback across several separate effects.
func previewProjectBatch(choices []projectIntent, c projectIntentContext, allOrNothing bool) projectBatchPreview {
	if len(choices) > 1 && allOrNothing {
		return projectBatchPreview{Status: "ATOMIC_BATCH_UNAVAILABLE", Reason: "No authorized atomic batch route; leave all requested changes untouched."}
	}
	v := projectBatchPreview{Status: "INDIVIDUAL_AUTHORITY_CHECKS", Reason: "Each independent change needs its own current authority and observed result."}
	for _, p := range choices {
		v.Entries = append(v.Entries, previewProjectIntent(p, c))
	}
	return v
}
