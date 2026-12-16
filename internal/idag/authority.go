package idag

import (
	"errors"
	"slices"
	"time"
)

type Decision struct {
	Mode           string      `json:"mode"`
	Outcome        string      `json:"outcome"`
	Actor          string      `json:"actor"`
	Evidence       string      `json:"authority_evidence"`
	PreviewDigest  string      `json:"preview_sha256"`
	ReviewEvidence string      `json:"review_evidence"`
	Expires        time.Time   `json:"expires"`
	Delegation     *Delegation `json:"delegation,omitempty"`
}

// Delegation describes independently established authority for one family.
// MaxChanges bounds all commits under the same evidence ID across grants.
type Delegation struct {
	ID         string    `json:"id"`
	Project    string    `json:"project_id"`
	Mission    string    `json:"mission_id"`
	Epoch      string    `json:"epoch"`
	Rule       string    `json:"rule"`
	Constraint string    `json:"constraint"`
	Scope      []string  `json:"scope"`
	Actions    []string  `json:"actions"`
	Expires    time.Time `json:"expires"`
	MaxChanges int       `json:"max_changes"`
}

type Notice struct {
	PreviewDigest string    `json:"preview_sha256"`
	Evidence      string    `json:"notice_evidence"`
	Status        string    `json:"status"`
	CancelUntil   time.Time `json:"cancel_until"`
}

// Authorize validates a decision after the caller verifies its protected
// provenance. The framework supplies no production decision provider.
func Authorize(p Preview, digest, proposer string, d Decision, notice Notice, used int, now time.Time) error {
	if !ID(d.Actor) || !ID(d.Evidence) || !ID(d.ReviewEvidence) || d.Actor == proposer ||
		d.PreviewDigest != digest || !now.Before(d.Expires) || !now.Before(p.Proposal.Expires) {
		return errors.New("missing, stale or self-ratified governance decision")
	}
	if d.Outcome != "APPROVE" && d.Outcome != "DECLINE" {
		return errors.New("invalid governance decision")
	}
	in, rule := p.Proposal.Intent, p.Proposal.Rule
	if d.Outcome == "APPROVE" && (in.Ambiguous || rule.Plane == Constitutional && in.Kind != "CONSTITUTIONAL_NOMINATION" ||
		rule.Plane == Adaptive && in.Kind != "STANDING_DIRECTIVE") {
		return errors.New("typed intent does not nominate a binding change")
	}
	if d.Mode == "DIRECT" && d.Delegation == nil {
		return nil
	}
	if d.Mode != "DELEGATED" || d.Outcome != "APPROVE" || rule.Plane != Adaptive || d.Delegation == nil || p.Before == nil {
		return errors.New("protected direct decision required")
	}
	g := d.Delegation
	if !ID(g.ID) || g.Project != p.Project || g.Mission != p.Mission || g.Epoch != p.Epoch || g.Rule != rule.ID ||
		g.Constraint != p.Before.Constraint || g.Constraint != rule.Constraint ||
		!set(g.Scope, 8) || !subset(in.Scope, g.Scope) || !set(g.Actions, 8) || !slices.Contains(g.Actions, p.Proposal.Action) ||
		g.MaxChanges < 1 || g.MaxChanges > 16 || used >= g.MaxChanges || !now.Before(g.Expires) {
		return errors.New("governance change exceeds current delegation")
	}
	if notice.Status != "VISIBLE" || notice.PreviewDigest != digest || !ID(notice.Evidence) ||
		notice.CancelUntil.IsZero() || now.Before(notice.CancelUntil) || !notice.CancelUntil.Before(g.Expires) {
		return errors.New("verified notice and cancellation window required")
	}
	return nil
}
