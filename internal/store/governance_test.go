package store

import (
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/idag"
)

func membershipEffect(before, after []idag.Rule) (idag.Effect, error) {
	contains := func(rules []idag.Rule, token string) bool {
		return slices.ContainsFunc(rules, func(r idag.Rule) bool {
			return r.State == idag.Active && r.Constraint == "marker" && slices.Contains(r.Scope, token)
		})
	}
	return fixtureComparison("membership-v1", before, after, contains), nil
}

func independentReasonEffect(before, after []idag.Rule) (idag.Effect, error) {
	supported := func(rules []idag.Rule, token string) bool {
		for _, r := range rules {
			if r.State != idag.Active || r.Kind != "OBLIGATION" || !slices.Contains(r.Scope, token) {
				continue
			}
			for _, reason := range r.Reasons {
				if reason == "source-a" || reason == "source-b" {
					return true
				}
			}
		}
		return false
	}
	return fixtureComparison("independent-reasons-v1", before, after, supported), nil
}

func fixtureComparison(name string, before, after []idag.Rule, matches func([]idag.Rule, string) bool) idag.Effect {
	e := idag.Effect{Evaluator: name, Coverage: "finite-fixture"}
	for _, token := range []string{"a", "b"} {
		switch old, next := matches(before, token), matches(after, token); {
		case old == next:
			e.Unchanged = append(e.Unchanged, token)
		case next:
			e.Added = append(e.Added, token)
		default:
			e.Removed = append(e.Removed, token)
		}
	}
	return e
}

// Authority and notice fixtures have no dependency on the semantic fixtures.
type governanceFixture struct {
	t         *testing.T
	lifecycle governanceLifecycle
	now       time.Time
	decisions map[string]idag.Decision
	notices   map[string]idag.Notice
}

func newGovernanceFixture(t *testing.T, s *Store, evaluate idag.Evaluate) *governanceFixture {
	t.Helper()
	f := &governanceFixture{t: t, now: time.Now().UTC().Truncate(time.Second),
		decisions: map[string]idag.Decision{}, notices: map[string]idag.Notice{}}
	f.lifecycle = governanceLifecycle{store: s, evaluate: evaluate,
		verifyDecision: func(_ idag.Preview, d idag.Decision) bool { return reflect.DeepEqual(f.decisions[d.Evidence], d) },
		verifyNotice:   func(_ idag.Preview, n idag.Notice) bool { return reflect.DeepEqual(f.notices[n.Evidence], n) },
	}
	return f
}

func (f *governanceFixture) propose(g CoordinatorGrant, key string, p idag.Proposal) (idag.Preview, string) {
	f.t.Helper()
	preview, digest, err := f.lifecycle.propose(g, key, p, f.now)
	if err != nil {
		f.t.Fatal(key, err)
	}
	return preview, digest
}

func (f *governanceFixture) direct(key, digest string) idag.Decision {
	d := idag.Decision{Mode: "DIRECT", Outcome: "APPROVE", Actor: "independent-director-fixture",
		Evidence: "decision-" + key, ReviewEvidence: "review-" + key, PreviewDigest: digest, Expires: f.now.Add(time.Hour)}
	f.decisions[d.Evidence] = d
	return d
}

func (f *governanceFixture) commit(g CoordinatorGrant, key string, d idag.Decision, want int64) governanceReceipt {
	f.t.Helper()
	got, head, err := f.lifecycle.decide(g, key, d, f.now)
	if err != nil || head != want {
		f.t.Fatalf("%s: receipt=%+v head=%d want=%d err=%v", key, got, head, want, err)
	}
	return got
}

func (f *governanceFixture) reject(g CoordinatorGrant, key string, d idag.Decision) {
	f.t.Helper()
	if _, _, err := f.lifecycle.decide(g, key, d, f.now); err == nil {
		f.t.Fatal("accepted ineligible governance decision", key)
	}
}

func (f *governanceFixture) view(g CoordinatorGrant, args GovernanceReadInput) GovernanceView {
	f.t.Helper()
	view, err := f.lifecycle.store.CoordinatorGovernance(g, args)
	if err != nil {
		f.t.Fatal(err)
	}
	return view
}

func proposalForGovernance(now time.Time, head, predecessor int64, action, id, plane string, scopes, reasons []string) idag.Proposal {
	kind := "STANDING_DIRECTIVE"
	if plane == idag.Constitutional {
		kind = "CONSTITUTIONAL_NOMINATION"
	}
	return idag.Proposal{Head: head, Predecessor: predecessor, Action: action, Expires: now.Add(time.Hour),
		Intent: idag.Intent{Kind: kind, Source: "source-" + id, Outcome: "synthetic comparison only", Reason: "explicit test interpretation",
			Purpose: "synthetic", Scope: []string{"a", "b"}},
		Rule: idag.Rule{ID: id, Plane: plane, Kind: "OBLIGATION", Scope: scopes, Constraint: "marker", Purpose: "synthetic", Reasons: reasons, State: idag.Active}}
}

func TestGovernanceLifecycleAndRestart(t *testing.T) {
	for name, evaluate := range map[string]idag.Evaluate{"membership": membershipEffect, "reasons": independentReasonEffect, "zero bindings": nil} {
		t.Run(name, func(t *testing.T) {
			s, grant, task := sessionAuthorityFixture(t)
			f := newGovernanceFixture(t, s, evaluate)
			before, err := s.StatusForProject(task.ID, grant.ProjectID)
			if err != nil {
				t.Fatal(err)
			}
			if view := f.view(grant, GovernanceReadInput{}); view.State != "UNENROLLED" || view.OperationalImpact != "UNAVAILABLE" {
				t.Fatal(view)
			}
			if err := f.lifecycle.initialize(grant); err != nil {
				t.Fatal(err)
			}
			if f.view(grant, GovernanceReadInput{}).State != "EMPTY_SIMULATION" {
				t.Fatal("initialized scope indistinguishable from absent scope")
			}
			rule := proposalForGovernance(f.now, 0, 0, "ADOPT", "rule-a", idag.Constitutional, []string{"a", "b"}, []string{"source-a"})
			inquiry := rule
			inquiry.Intent.Kind = "INQUIRY"
			pv, digest := f.propose(grant, "question", inquiry)
			f.reject(grant, "question", f.direct("question", digest))
			if pv.Next == "" || f.view(grant, GovernanceReadInput{}).Head != 0 {
				t.Fatal("question changed the head")
			}
			pv, digest = f.propose(grant, "genesis", rule)
			if (evaluate == nil) != (pv.Simulation == nil) || pv.OperationalImpact != "UNAVAILABLE" || len(pv.Added) != 2 {
				t.Fatal(pv)
			}
			f.reject(grant, "genesis", idag.Decision{Mode: "DIRECT", Outcome: "APPROVE", PreviewDigest: digest})
			decision := f.direct("genesis", digest)
			got := f.commit(grant, "genesis", decision, 1)
			if got.Disposition != idag.Simulated {
				t.Fatal(got)
			}
			support := proposalForGovernance(f.now, 1, 0, "ADOPT", "rule-b", idag.Adaptive, []string{"b"}, []string{"source-b"})
			pv, digest = f.propose(grant, "support", support)
			if len(pv.Added) != 0 || pv.Simulation != nil && len(pv.Simulation.Added) != 0 {
				t.Fatal("independent support changed an already effective constraint", pv)
			}
			f.commit(grant, "support", f.direct("support", digest), 2)
			if v := f.view(grant, GovernanceReadInput{Purpose: "synthetic", Scope: []string{"b"}, Limit: 1}); len(v.Current) != 1 ||
				v.NextAfterRule != "rule-a" || !slices.Contains(v.Choices, "RETIRE") {
				t.Fatal("purpose discovery or pagination failed", v)
			}
			if v := f.view(grant, GovernanceReadInput{Purpose: "synthetic", Scope: []string{"b"}, AfterRule: "rule-a"}); len(v.Current) != 1 ||
				v.Current[0].Rule.ID != "rule-b" {
				t.Fatal("pagination did not return the independent rule", v)
			}

			path := s.path
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			f.lifecycle.store = s
			if err := s.EnrollSessionForProject("replacement", grant.ProjectID); err != nil {
				t.Fatal(err)
			}
			replacement, err := s.IssueCoordinatorGrant(grant.ProjectID, grant.MissionID, "replacement", grant.Version, 1)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.CoordinatorGovernance(grant, GovernanceReadInput{}); !errors.Is(err, core.ErrStaleVersion) {
				t.Fatalf("displaced grant %v", err)
			}
			f.reject(grant, "genesis", decision)
			if replay := f.commit(replacement, "genesis", decision, 2); replay != got {
				t.Fatal("exact replay changed", replay)
			}
			narrow := rule
			narrow.Head, narrow.Predecessor, narrow.Action = 2, 1, "EXCEPTION"
			narrow.Rule.Scope = []string{"b"}
			pv, digest = f.propose(replacement, "narrow", narrow)
			if len(pv.SupportingRevisions) != 1 || pv.SupportingRevisions[0].RuleID != "rule-b" ||
				pv.SupportingRevisions[0].Revision != 2 || !slices.Equal(pv.SupportingRevisions[0].Reasons, []string{"source-b"}) ||
				len(pv.Removed) != 1 || pv.Removed[0].Scope != "a" ||
				(pv.Simulation != nil && (!slices.Equal(pv.Simulation.Removed, []string{"a"}) || !slices.Equal(pv.Simulation.Unchanged, []string{"b"}))) {
				t.Fatal("failed to explain removal and retained independent protection", pv)
			}
			f.commit(replacement, "narrow", f.direct("narrow", digest), 3)
			retire := narrow
			retire.Head, retire.Predecessor, retire.Action, retire.Rule.State = 3, 3, "REPEAL", "RETIRED"
			pv, digest = f.propose(replacement, "retire", retire)
			f.reject(replacement, "retire", idag.Decision{Mode: "DIRECT", Outcome: "APPROVE", PreviewDigest: digest})
			if len(pv.Removed) != 0 || pv.Simulation != nil && len(pv.Simulation.Removed) != 0 {
				t.Fatal("retirement incorrectly removed independently supported protection", pv)
			}
			f.commit(replacement, "retire", f.direct("retire", digest), 4)
			if context := f.view(replacement, GovernanceReadInput{}); len(context.Current) != 1 || context.Current[0].Rule.ID != "rule-b" {
				t.Fatal("retired rule in fresh context", context)
			}
			history := f.view(replacement, GovernanceReadInput{RequestID: "genesis"})
			if history.History.Receipt == nil || *history.History.Receipt != got || history.Head != 4 {
				t.Fatal("historical explanation unavailable", history)
			}
			change := f.view(replacement, GovernanceReadInput{RequestID: "narrow"})
			if change.History == nil || change.History.Receipt == nil || change.History.Receipt.Predecessor != got.Sequence ||
				change.History.Preview.Proposal.Intent.Reason != "explicit test interpretation" ||
				change.History.Preview.Proposal.Rule.ID != history.History.Preview.Proposal.Rule.ID || change.Head != 4 {
				t.Fatal("X09: historical reason, predecessor or current head not preserved")
			}
			restore := retire
			restore.Head, restore.Predecessor, restore.Action, restore.Rule.State = 4, 4, "RESTORE", idag.Active
			_, digest = f.propose(replacement, "restore", restore)
			f.commit(replacement, "restore", f.direct("restore", digest), 5)
			if context := f.view(replacement, GovernanceReadInput{}); len(context.Current) != 2 || context.Current[0].Sequence != 5 {
				t.Fatal("restoration did not append an exact new revision", context)
			}
			after, err := s.StatusForProject(task.ID, grant.ProjectID)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatal("governance rewrote the task", before, after, err)
			}
			var provisions int
			if err := s.db.QueryRow(`SELECT count(*) FROM native_worker_provisions`).Scan(&provisions); err != nil || provisions != 0 {
				t.Fatal("governance caused native provisions", provisions, err)
			}
			if _, err := s.db.Exec(`DELETE FROM governance_receipts WHERE request_id='genesis'`); err != nil {
				t.Fatal(err)
			}
			if _, err := s.CoordinatorGovernance(replacement, GovernanceReadInput{RequestID: "genesis"}); !errors.Is(err, errGovernanceUnavailable) {
				t.Fatal("missing historical receipt appeared undecided", err)
			}
			t.Logf("preview %s; receipt %s; post-restart head %d", pv.Summary, got.Disposition, history.Head)
		})
	}
}

func TestGovernanceDelegatedAdaptationAndNotice(t *testing.T) {
	s, grant, task := sessionAuthorityFixture(t)
	f := newGovernanceFixture(t, s, independentReasonEffect)
	if err := f.lifecycle.initialize(grant); err != nil {
		t.Fatal(err)
	}
	// Governance reads from its own committed records even when the graph is unavailable.
	if _, err := s.db.Exec(`DROP TABLE task_dependencies`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinatorTaskNeighborhood(grant, TaskNeighborhoodInput{TaskID: task.ID}); err == nil {
		t.Fatal("graph did not exercise its unavailable path")
	}
	rule := proposalForGovernance(f.now, 0, 0, "ADOPT", "adaptive-a", idag.Adaptive, []string{"a", "b"}, []string{"source-a", "source-b"})
	_, digest := f.propose(grant, "adopt", rule)
	f.commit(grant, "adopt", f.direct("adopt", digest), 1)
	revised := rule
	revised.Head, revised.Predecessor, revised.Action, revised.Rule.Reasons = 1, 1, "REVISE", []string{"source-b"}
	pv, digest := f.propose(grant, "cancel", revised)
	if len(pv.Removed) != 0 || len(pv.Simulation.Removed) != 0 {
		t.Fatal("a surviving reason lost the obligation", pv)
	}
	delegate := func(key, digest string) idag.Decision {
		d := f.direct(key, digest)
		d.Mode = "DELEGATED"
		d.Delegation = &idag.Delegation{ID: "once", Project: grant.ProjectID, Mission: grant.MissionID,
			Epoch: pv.Epoch, Rule: rule.Rule.ID, Constraint: "marker", Scope: []string{"a", "b"}, Actions: []string{"REVISE"},
			Expires: f.now.Add(30 * time.Minute), MaxChanges: 1}
		f.decisions[d.Evidence] = d
		return d
	}
	publish := func(key, digest, status string, until time.Time) {
		t.Helper()
		n := idag.Notice{PreviewDigest: digest, Evidence: "notice-" + key + "-" + status, Status: status, CancelUntil: until}
		f.notices[n.Evidence] = n
		if err := f.lifecycle.notice(grant, key, n, f.now); err != nil {
			t.Fatal(err)
		}
	}
	d := delegate("cancel", digest)
	f.reject(grant, "cancel", d)
	until := f.now.Add(time.Minute)
	publish("cancel", digest, "VISIBLE", until)
	f.reject(grant, "cancel", d)
	publish("cancel", digest, "CANCELLED", until)
	f.now = until
	f.reject(grant, "cancel", d)
	if h := f.view(grant, GovernanceReadInput{RequestID: "cancel"}).History; h.Disposition != "CANCELLED" || h.Receipt != nil {
		t.Fatal("cancelled notice was not distinct", h)
	}
	_, digest = f.propose(grant, "interrupted", revised)
	d = delegate("interrupted", digest)
	publish("interrupted", digest, "INTERRUPTED", f.now.Add(time.Minute))
	f.now = f.now.Add(time.Minute)
	f.reject(grant, "interrupted", d)
	_, digest = f.propose(grant, "apply", revised)
	d = delegate("apply", digest)
	until = f.now.Add(time.Minute)
	publish("apply", digest, "VISIBLE", until)
	replace := revised
	replace.Rule.Constraint = "alternate"
	_, replacementDigest := f.propose(grant, "outside-constraint", replace)
	replacementDecision := delegate("outside-constraint", replacementDigest)
	publish("outside-constraint", replacementDigest, "VISIBLE", until)
	_, otherDigest := f.propose(grant, "alias", revised)
	if digest == otherDigest {
		t.Fatal("distinct request keys share an approval digest")
	}
	copied := f.notices["notice-apply-VISIBLE"]
	if err := f.lifecycle.notice(grant, "alias", copied, f.now); err == nil {
		t.Fatal("notice reused for a different request")
	}
	f.now = until
	f.reject(grant, "outside-constraint", replacementDecision)
	visible := f.notices["notice-apply-VISIBLE"]
	delete(f.notices, visible.Evidence)
	f.reject(grant, "apply", d)
	f.notices[visible.Evidence] = visible
	f.reject(grant, "alias", d)
	delete(f.decisions, d.Evidence)
	f.reject(grant, "apply", d)
	f.decisions[d.Evidence] = d
	outside := d
	scope := *d.Delegation
	scope.Scope = []string{"b"}
	outside.Delegation = &scope
	f.decisions[d.Evidence] = outside
	f.reject(grant, "apply", outside)
	f.decisions[d.Evidence] = d
	f.commit(grant, "apply", d, 2)
	revised.Head, revised.Predecessor, revised.Rule.Reasons = 2, 2, []string{"source-a"}
	_, digest = f.propose(grant, "over-budget", revised)
	d = delegate("over-budget", digest)
	until = f.now.Add(time.Minute)
	publish("over-budget", digest, "VISIBLE", until)
	f.now = until
	f.reject(grant, "over-budget", d)
	if v := f.view(grant, GovernanceReadInput{}); v.Head != 2 || len(v.Current) != 1 ||
		!slices.Equal(v.Current[0].Rule.Reasons, []string{"source-b"}) {
		t.Fatal("effective governance changed after denial", v)
	}
}

func TestGovernanceCommitFencesAndRollback(t *testing.T) {
	s, grant, _ := sessionAuthorityFixture(t)
	mode := "original"
	f := newGovernanceFixture(t, s, func(_, _ []idag.Rule) (idag.Effect, error) {
		return idag.Effect{Evaluator: mode, Coverage: "limited", Unknown: []string{"a"}}, nil
	})
	if err := f.lifecycle.initialize(grant); err != nil {
		t.Fatal(err)
	}
	rule := proposalForGovernance(f.now, 0, 0, "ADOPT", "protect", idag.Constitutional, []string{"a"}, []string{"source-a"})
	pv, digest := f.propose(grant, "first", rule)
	if pv.Simulation == nil || !slices.Equal(pv.Simulation.Unknown, []string{"a"}) {
		t.Fatal("unknown simulated effect not exposed")
	}
	d := f.direct("first", digest)
	mode = "changed"
	f.reject(grant, "first", d)
	mode = "original"
	for _, trigger := range []string{
		`CREATE TRIGGER test_fault BEFORE INSERT ON governance_receipts BEGIN SELECT RAISE(IGNORE); END`,
		`CREATE TRIGGER test_fault BEFORE INSERT ON events WHEN NEW.kind='GOVERNANCE_DECISION_RECORDED' BEGIN SELECT RAISE(ABORT,'test'); END`,
	} {
		if _, err := s.db.Exec(trigger); err != nil {
			t.Fatal(err)
		}
		f.reject(grant, "first", d)
		if v := f.view(grant, GovernanceReadInput{}); v.Head != 0 || len(v.Current) != 0 {
			t.Fatal("failed atomic write leaked a revision", v)
		}
		if _, err := s.db.Exec(`DROP TRIGGER test_fault`); err != nil {
			t.Fatal(err)
		}
	}
	self := d
	self.Actor = grant.SessionID
	f.decisions[d.Evidence] = self
	f.reject(grant, "first", self)
	expired := d
	expired.Expires = f.now
	f.decisions[d.Evidence] = expired
	f.reject(grant, "first", expired)
	delegated := d
	delegated.Mode = "DELEGATED"
	delegated.Delegation = &idag.Delegation{ID: "attempt", Rule: rule.Rule.ID, MaxChanges: 1, Project: grant.ProjectID,
		Mission: grant.MissionID, Epoch: pv.Epoch, Scope: rule.Intent.Scope, Actions: []string{"ADOPT"}, Expires: f.now.Add(time.Minute)}
	f.decisions[d.Evidence] = delegated
	f.reject(grant, "first", delegated)
	f.decisions[d.Evidence] = d
	other := rule
	other.Rule.ID = "another"
	_, otherDigest := f.propose(grant, "second", other)
	second := f.direct("second", otherDigest)
	copyStore, err := Open(s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer copyStore.Close()
	secondWriter := f.lifecycle
	secondWriter.store = copyStore
	var workers sync.WaitGroup
	results := make(chan error, 2)
	for _, entry := range []struct {
		writer governanceLifecycle
		key    string
		input  idag.Decision
	}{{f.lifecycle, "first", d}, {secondWriter, "second", second}} {
		workers.Add(1)
		go func() {
			defer workers.Done()
			_, _, err := entry.writer.decide(grant, entry.key, entry.input, f.now)
			results <- err
		}()
	}
	workers.Wait()
	if a, b := <-results, <-results; (a == nil) == (b == nil) {
		t.Fatal("competing writes did not produce exactly one commit", a, b)
	}
	v := f.view(grant, GovernanceReadInput{})
	if v.Head != 1 || len(v.Current) != 1 {
		t.Fatal("concurrent head and revision mismatch", v)
	}
	conflict := proposalForGovernance(f.now, 1, 0, "ADOPT", "conflict", idag.Adaptive, []string{"a"}, []string{"source-b"})
	conflict.Rule.Kind = "PERMISSION"
	if _, _, err := f.lifecycle.propose(grant, "conflict", conflict, f.now); err == nil {
		t.Fatal("conflicting scope was accepted")
	}
	changed := d
	key := v.Current[0].Request
	if key == "second" {
		changed = second
	}
	changed.ReviewEvidence = "substitute"
	f.reject(grant, key, changed)
	if _, _, err := f.lifecycle.propose(grant, "first", other, f.now); err == nil {
		t.Fatal("request reused with changed proposal")
	}
}

func TestGovernanceRestoreAndHistoricalDispositions(t *testing.T) {
	s, grant, _ := sessionAuthorityFixture(t)
	f := newGovernanceFixture(t, s, nil)
	if err := f.lifecycle.initialize(grant); err != nil {
		t.Fatal(err)
	}
	rule := proposalForGovernance(f.now, 0, 0, "ADOPT", "rule", idag.Adaptive, []string{"a"}, []string{"source-a"})
	_, digest := f.propose(grant, "decline", rule)
	d := f.direct("decline", digest)
	d.Outcome = "DECLINE"
	f.decisions[d.Evidence] = d
	f.commit(grant, "decline", d, 0)
	if v := f.view(grant, GovernanceReadInput{RequestID: "decline"}); v.History.Disposition != "DECLINED" {
		t.Fatal(v)
	}
	if _, _, err := f.lifecycle.propose(grant, "repeat", rule, f.now); err == nil {
		t.Fatal("unchanged declined proposal was presented again")
	}
	rule.Intent.Reason = "corrected interpretation"
	pending, digest := f.propose(grant, "pending", rule)
	d = f.direct("pending", digest)
	if v := f.view(grant, GovernanceReadInput{RequestID: "pending"}); v.History.Disposition != "PROPOSED" || v.Head != 0 {
		t.Fatal(v)
	}
	rule.Intent.Reason = "elapsed proposal"
	rule.Expires = f.now.Add(-time.Nanosecond)
	// Use a historical clock only for the expiry fixture.
	earlier := f.now.Add(-time.Minute)
	if _, _, err := f.lifecycle.propose(grant, "expired", rule, earlier); err != nil {
		t.Fatal(err)
	}
	if v := f.view(grant, GovernanceReadInput{RequestID: "expired"}); v.History.Disposition != "EXPIRED" {
		t.Fatal(v)
	}
	dir := t.TempDir()
	backup, restored := filepath.Join(dir, "backup.db"), filepath.Join(dir, "restored.db")
	if err := s.Backup(backup); err != nil {
		t.Fatal(err)
	}
	if err := Restore(backup, restored); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(restored)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	f.lifecycle.store = reopened
	f.reject(grant, "pending", d)
	if v := f.view(grant, GovernanceReadInput{RequestID: "pending"}); v.History.Disposition != "INVALIDATED" || v.History.Preview.Epoch != pending.Epoch {
		t.Fatal("restore failed to preserve history and invalidate pending authority", v)
	}
	if _, err := reopened.db.Exec(`DELETE FROM governance_receipts WHERE request_id='decline'`); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.CoordinatorGovernance(grant, GovernanceReadInput{RequestID: "decline"}); !errors.Is(err, errGovernanceUnavailable) {
		t.Fatal("missing decline receipt appeared undecided", err)
	}
	if _, err := reopened.db.Exec(`UPDATE governance_scopes SET sequence=2`); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.CoordinatorGovernance(grant, GovernanceReadInput{}); !errors.Is(err, errGovernanceUnavailable) {
		t.Fatalf("broken scope appeared empty: %v", err)
	}
}

func TestGovernanceConstitutionalChangesUseOneProcedure(t *testing.T) {
	s, grant, _ := sessionAuthorityFixture(t)
	f := newGovernanceFixture(t, s, nil)
	if err := f.lifecycle.initialize(grant); err != nil {
		t.Fatal(err)
	}
	base := proposalForGovernance(f.now, 0, 0, "ADOPT", "invariant", idag.Constitutional, []string{"a"}, []string{"source-a"})
	for i, change := range []struct {
		key, action, state string
		scope              []string
	}{
		{"adopt", "ADOPT", idag.Active, []string{"a"}},
		{"strengthen", "REVISE", idag.Active, []string{"a", "b"}},
		{"relax", "REVISE", idag.Active, []string{"a"}},
		{"suspend", "SUSPEND", "SUSPENDED", []string{"a"}},
		{"repeal", "REPEAL", "RETIRED", []string{"a"}},
		{"restore", "RESTORE", idag.Active, []string{"a"}},
	} {
		p := base
		p.Head, p.Predecessor, p.Action, p.Rule.State, p.Rule.Scope = int64(i), int64(i), change.action, change.state, change.scope
		pv, hash := f.propose(grant, change.key, p)
		f.reject(grant, change.key, idag.Decision{Mode: "DIRECT", Outcome: "APPROVE", PreviewDigest: hash})
		if head := f.view(grant, GovernanceReadInput{}).Head; head != int64(i) {
			t.Fatal("unratified change advanced head", change.key, head)
		}
		d := f.direct(change.key, hash)
		f.commit(grant, change.key, d, int64(i+1))
		if pv.OperationalImpact != "UNAVAILABLE" || pv.EffectiveTerm != "UNTIL_EXPLICIT_REVISION" {
			t.Fatal("preview mislabeled the simulation duration", pv)
		}
	}
	shortcut := base
	shortcut.Action, shortcut.Head, shortcut.Predecessor = "IMPORT", 6, 6
	if _, _, err := f.lifecycle.propose(grant, "import", shortcut, f.now); err == nil {
		t.Fatal("constitutional import shortcut admitted")
	}
	edited := base.Rule
	edited.Constraint = "substitute"
	if _, err := s.db.Exec(`UPDATE governance_revisions SET body=? WHERE sequence=6`, Marshal(edited)); err != nil {
		t.Fatal(err)
	}
	probe := base
	probe.Head, probe.Predecessor, probe.Action, probe.Rule.State = 6, 6, "SUSPEND", "SUSPENDED"
	if _, _, err := f.lifecycle.propose(grant, "corrupt-basis", probe, f.now); !errors.Is(err, errGovernanceUnavailable) {
		t.Fatalf("corrupt current evidence produced a preview: %v", err)
	}
}
