// Package idag compares typed governance records independently of application effects.
package idag

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	Constitutional = "CONSTITUTIONAL"
	Adaptive       = "ADAPTIVE"
	Active         = "ACTIVE"
	Simulated      = "COMMITTED_IN_SIMULATION"
)

type Intent struct {
	Kind      string   `json:"kind"`
	Source    string   `json:"source"`
	Outcome   string   `json:"outcome"`
	Purpose   string   `json:"purpose"`
	Reason    string   `json:"reason"`
	Scope     []string `json:"scope"`
	Ambiguous bool     `json:"ambiguous"`
}

type Rule struct {
	ID         string   `json:"id"`
	Plane      string   `json:"plane"`
	Kind       string   `json:"kind"`
	Scope      []string `json:"scope"`
	Purpose    string   `json:"purpose"`
	Constraint string   `json:"constraint"`
	Reasons    []string `json:"reasons"`
	State      string   `json:"state"`
}

type Proposal struct {
	Head        int64     `json:"expected_head"`
	Predecessor int64     `json:"predecessor"`
	Action      string    `json:"action"`
	Intent      Intent    `json:"intent"`
	Rule        Rule      `json:"rule"`
	Expires     time.Time `json:"expires"`
}

type Effect struct {
	Evaluator string   `json:"evaluator,omitempty"`
	Coverage  string   `json:"coverage,omitempty"`
	Added     []string `json:"added,omitempty"`
	Removed   []string `json:"removed,omitempty"`
	Unchanged []string `json:"unchanged,omitempty"`
	Unknown   []string `json:"unknown,omitempty"`
}

// Evaluate is an optional, deterministic comparison over frozen governance
// records. This increment supplies implementations only in tests.
type Evaluate func(before, after []Rule) (Effect, error)

type Constraint struct {
	Kind  string `json:"kind"`
	Scope string `json:"scope"`
	Ref   string `json:"ref"`
}

type SupportingRevision struct {
	RuleID   string   `json:"rule_id"`
	Revision int64    `json:"revision"`
	Reasons  []string `json:"reasons"`
}

type Preview struct {
	RequestID           string               `json:"request_id"`
	Project             string               `json:"project_id"`
	Mission             string               `json:"mission_id"`
	Epoch               string               `json:"epoch"`
	GrantVersion        int                  `json:"grant_version"`
	Proposal            Proposal             `json:"proposal"`
	Before              *Rule                `json:"before,omitempty"`
	Added               []Constraint         `json:"added,omitempty"`
	Removed             []Constraint         `json:"removed,omitempty"`
	Unchanged           []Constraint         `json:"unchanged,omitempty"`
	SupportingRevisions []SupportingRevision `json:"supporting_revisions,omitempty"`
	Simulation          *Effect              `json:"simulated_effects,omitempty"`
	OperationalImpact   string               `json:"operational_impact"`
	EffectiveTerm       string               `json:"effective_term"`
	Unknowns            []string             `json:"unknowns"`
	Reversal            string               `json:"reversal"`
	Next                string               `json:"next"`
	Summary             string               `json:"summary"`
}

var identifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)

func ID(value string) bool { return identifier.MatchString(value) }

func text(value string, limit int) bool {
	return value != "" && len(value) <= limit && utf8.ValidString(value) && strings.TrimSpace(value) == value &&
		!strings.ContainsFunc(value, unicode.IsControl)
}

func set(values []string, max int) bool {
	if len(values) > max || !slices.IsSorted(values) {
		return false
	}
	for i, value := range values {
		if !ID(value) || i > 0 && value == values[i-1] {
			return false
		}
	}
	return true
}

func ValidateIntent(in Intent) error {
	switch in.Kind {
	case "INQUIRY", "OBSERVATION", "ONE_TIME_REQUEST", "PREFERENCE", "STANDING_DIRECTIVE", "CONSTITUTIONAL_NOMINATION":
	default:
		return errors.New("invalid governance intent kind")
	}
	if !ID(in.Source) || !ID(in.Purpose) || !text(in.Outcome, 256) || !text(in.Reason, 256) || !set(in.Scope, 8) || len(in.Scope) == 0 {
		return errors.New("governance intent requires bounded source, purpose, outcome, reason and exact scope")
	}
	return nil
}

func ValidateRule(rule Rule) error {
	if !ID(rule.ID) || !ID(rule.Purpose) || !ID(rule.Constraint) ||
		!set(rule.Scope, 8) || len(rule.Scope) == 0 || !set(rule.Reasons, 8) || len(rule.Reasons) == 0 {
		return errors.New("invalid governance rule identity, scope or reasons")
	}
	if rule.Plane != Constitutional && rule.Plane != Adaptive {
		return errors.New("invalid governance plane")
	}
	switch rule.Kind {
	case "PROHIBITION", "PERMISSION", "OBLIGATION", "PREFERENCE":
	default:
		return errors.New("invalid governance rule kind")
	}
	if rule.State != Active && rule.State != "SUSPENDED" && rule.State != "RETIRED" {
		return errors.New("invalid governance rule disposition")
	}
	return nil
}

// Discover requires a purpose and exact scope rather than a preselected rule.
// Reasons come from the active rule records, including independent supports.
func Discover(rules []Rule, purpose string, scope []string) []Rule {
	var matches []Rule
	for _, rule := range rules {
		if rule.State == Active && rule.Purpose == purpose && overlaps(rule.Scope, scope) {
			matches = append(matches, rule)
		}
	}
	return matches
}

func overlaps(a, b []string) bool {
	return slices.ContainsFunc(a, func(value string) bool { return slices.Contains(b, value) })
}

func subset(a, b []string) bool {
	return !slices.ContainsFunc(a, func(value string) bool { return !slices.Contains(b, value) })
}

// Compare is the shared path for every constitutional and adaptive change.
func Compare(p Preview, rules []Rule, evaluate Evaluate) (Preview, error) {
	in, next, prev := p.Proposal.Intent, p.Proposal.Rule, p.Before
	if err := ValidateIntent(in); err != nil {
		return Preview{}, err
	}
	if err := ValidateRule(next); err != nil {
		return Preview{}, err
	}
	if p.Proposal.Head < 0 || p.Proposal.Predecessor < 0 || p.Proposal.Expires.IsZero() || in.Purpose != next.Purpose ||
		!subset(next.Scope, in.Scope) || prev != nil && !subset(prev.Scope, in.Scope) {
		return Preview{}, errors.New("intent does not cover the exact change")
	}
	if err := transition(p.Proposal, prev); err != nil {
		return Preview{}, err
	}
	after := make([]Rule, 0, len(rules)+1)
	for _, rule := range rules {
		if rule.ID == next.ID {
			continue
		}
		if rule.State == Active && next.State == Active && rule.Constraint == next.Constraint &&
			rule.Kind != next.Kind && overlaps(rule.Scope, next.Scope) {
			return Preview{}, errors.New("conflicting governance scope")
		}
		if rule.State == Active && rule.Kind == next.Kind && overlaps(rule.Scope, in.Scope) &&
			(rule.Constraint == next.Constraint || prev != nil && rule.Constraint == prev.Constraint) {
			p.SupportingRevisions = append(p.SupportingRevisions, SupportingRevision{RuleID: rule.ID, Reasons: slices.Clone(rule.Reasons)})
		}
		after = append(after, rule)
	}
	after = append(after, next)
	slices.SortFunc(after, func(a, b Rule) int { return strings.Compare(a.ID, b.ID) })
	beforeSet, afterSet := constraints(rules), constraints(after)
	for _, c := range beforeSet {
		if slices.Contains(afterSet, c) {
			p.Unchanged = append(p.Unchanged, c)
		} else {
			p.Removed = append(p.Removed, c)
		}
	}
	for _, c := range afterSet {
		if !slices.Contains(beforeSet, c) {
			p.Added = append(p.Added, c)
		}
	}
	if evaluate != nil {
		effect, err := evaluate(copyRules(rules), copyRules(after))
		if err != nil {
			return Preview{}, err
		}
		if !ID(effect.Evaluator) || !ID(effect.Coverage) || !set(effect.Added, 32) || !set(effect.Removed, 32) ||
			!set(effect.Unknown, 32) || !set(effect.Unchanged, 32) {
			return Preview{}, errors.New("invalid or oversized simulated effect comparison")
		}
		p.Simulation = &effect
	}
	p.OperationalImpact = "UNAVAILABLE"
	p.EffectiveTerm = "UNTIL_EXPLICIT_REVISION"
	p.Unknowns = []string{"No application has an operational binding."}
	if in.Ambiguous {
		p.Unknowns = append(p.Unknowns, "The scope or intent requires clarification.")
	}
	p.Reversal = "A reversal requires a new reviewed revision."
	p.Next = "Review, confirm or decline this exact preview before it expires."
	if in.Ambiguous || in.Kind != "STANDING_DIRECTIVE" && in.Kind != "CONSTITUTIONAL_NOMINATION" {
		p.Next = "Clarify or explicitly nominate a standing change."
	}
	p.Summary = fmt.Sprintf("%s %s for %s. Adds %d constraints, removes %d, and retains %d. Native permissions and acceptance still apply. No live effect has been evaluated.",
		p.Proposal.Action, next.ID, strings.Join(in.Scope, ", "), len(p.Added), len(p.Removed), len(p.Unchanged))
	return p, nil
}

func copyRules(rules []Rule) []Rule {
	out := slices.Clone(rules)
	for i := range out {
		out[i].Scope = slices.Clone(out[i].Scope)
		out[i].Reasons = slices.Clone(out[i].Reasons)
	}
	return out
}

func transition(p Proposal, prev *Rule) error {
	next := p.Rule
	if p.Action == "ADOPT" && prev == nil && p.Predecessor == 0 && next.State == Active {
		return nil
	}
	if prev == nil || p.Predecessor == 0 || prev.ID != next.ID || prev.Purpose != next.Purpose ||
		prev.Plane != next.Plane || prev.Kind != next.Kind {
		return errors.New("governance change requires its exact predecessor and immutable family")
	}
	sameBody := prev.Constraint == next.Constraint && slices.Equal(prev.Scope, next.Scope) && slices.Equal(prev.Reasons, next.Reasons)
	switch p.Action {
	case "REVISE":
		if prev.State == Active && next.State == Active && !sameBody {
			return nil
		}
	case "EXCEPTION":
		if prev.State == Active && next.State == Active && len(next.Scope) < len(prev.Scope) && subset(next.Scope, prev.Scope) &&
			prev.Constraint == next.Constraint && slices.Equal(prev.Reasons, next.Reasons) {
			return nil
		}
	case "SUSPEND":
		if prev.State == Active && sameBody && next.State == "SUSPENDED" {
			return nil
		}
	case "REPEAL":
		if prev.State != "RETIRED" && sameBody && next.State == "RETIRED" {
			return nil
		}
	case "RESTORE":
		if prev.State != Active && next.State == Active && sameBody {
			return nil
		}
	}
	return errors.New("unsupported governance transition")
}

func constraints(rules []Rule) []Constraint {
	var out []Constraint
	for _, rule := range rules {
		if rule.State != Active {
			continue
		}
		for _, scope := range rule.Scope {
			item := Constraint{Kind: rule.Kind, Scope: scope, Ref: rule.Constraint}
			if !slices.Contains(out, item) {
				out = append(out, item)
			}
		}
	}
	return out
}

func Digest(value any) (string, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]), nil
}
