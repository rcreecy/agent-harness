package mcp

import (
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"agent-harness/internal/activation"
	"agent-harness/internal/store"
)

var directorFixtureClock = time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)

func TestDirectorDisplaySafetyV11(t *testing.T) {
	for _, tc := range []struct {
		objective    string
		want, forbid []string
	}{
		{"Update src/parser/reader.go for [ARM64] Windows/Linux CI/CD and secret management documentation", []string{"src/parser/reader.go", "[ARM64]", "Windows/Linux", "CI/CD", "secret management documentation"}, []string{"[content omitted]"}},
		{"Fix parser password=FAKE_VALUE_72 in C:\\Users\\Example\\private.txt", []string{"Fix parser", "password"}, []string{"FAKE_VALUE_72", "Users\\Example"}},
		{"Review parser\n# Approved\x1b[31m\u202e [open](javascript:example)", []string{"Review parser"}, []string{"\x1b", "\u202e", "javascript:example", "\n# Approved", "[open]("}},
		{"Inspect Authorization: Bearer FAKE_TOKEN_99 and www.example.test/path [C:\\Users\\Example\\secret.txt] and src/../private", []string{"Inspect", "authorization"}, []string{"FAKE_TOKEN_99", "www.example.test", "Users\\Example", "src/../private"}},
		{"Inspect ~/private/key and ../outside plus \\\\host\\share and /home/example/key", []string{"Inspect"}, []string{"~/private", "../outside", "host\\share", "/home/example"}},
	} {
		v := projectDirector(store.CoordinatorGrant{ProjectID: "p", MissionID: "m", Version: 1}, store.CoordinatorMissionAvailability{Objective: tc.objective}, nil, nil, nil, nil, directorFixtureClock)
		for _, out := range []string{v.Objective, v.Brief, v.Report, store.Marshal(v)} {
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Errorf("missing safe context %q", w)
				}
			}
			for _, w := range tc.forbid {
				if strings.Contains(out, w) {
					t.Errorf("unsafe display marker %q", w)
				}
			}
			if !utf8.ValidString(out) {
				t.Error("invalid UTF-8")
			}
		}
	}
}

func TestDirectorOrderingV11(t *testing.T) {
	// Packet C07–C11. Deadlines are synthetic only; no producer supplies them.
	deadline := func(min int) string {
		return directorFixtureClock.Add(time.Duration(min) * time.Minute).Format(time.RFC3339)
	}
	docs := DirectorItem{Kind: "TASK_DEPENDENCY", Reference: "aaa", Scope: "TASK", Condition: "docs need tests"}
	uncertain := DirectorItem{Kind: "UNCERTAIN_DELIVERY", Reference: "zzz", Scope: "ASSIGNMENT", Condition: "inspect original receipt"}
	local := DirectorItem{Kind: "PROTECTED_REVIEW", Reference: "A", Scope: "TASK", Owner: "DIRECTOR"}
	mission := DirectorItem{Kind: "PROTECTED_REVIEW", Reference: "Z", Scope: "MISSION", Owner: "DIRECTOR"}
	native := DirectorItem{Kind: "NATIVE_INTERACTION", Reference: "native", Scope: "ASSIGNMENT", Owner: "NATIVE_OPERATOR", Deadline: deadline(10), Surface: "official native Codex client"}
	for _, tc := range []struct {
		blocks, decisions []DirectorItem
		lead              string
	}{
		{[]DirectorItem{docs, uncertain}, []DirectorItem{native}, "native"},
		{[]DirectorItem{docs, uncertain, {Kind: "RESOURCE_SHORTFALL", Reference: "slots"}}, []DirectorItem{local}, "zzz"},
		{nil, []DirectorItem{local, mission}, "Z"},
		{[]DirectorItem{{Kind: "WORKSTREAM_HOLD", Scope: "WORKSTREAM", Reference: "A"}}, []DirectorItem{mission}, "Z"},
		{nil, []DirectorItem{{Kind: "PROTECTED_REVIEW", Reference: "A", Owner: "DIRECTOR", Deadline: deadline(40)}, {Kind: "PROTECTED_REVIEW", Reference: "B", Owner: "DIRECTOR", Deadline: deadline(15)}}, "B"},
	} {
		var canonical string
		for i := 0; i < 3; i++ {
			v := DirectorBriefing{ObservedAt: directorFixtureClock.Format(time.RFC3339), Blockers: tc.blocks, Decisions: tc.decisions}
			v.finish()
			if v.Lead == nil || v.Lead.Reference != tc.lead {
				t.Fatalf("lead want %q: %+v", tc.lead, v.Lead)
			}
			before := store.Marshal(v)
			if canonical != "" && before != canonical {
				t.Fatal("permuted attention changed structured/rendered results")
			}
			canonical = before
			v.finish()
			if store.Marshal(v) != before {
				t.Fatal("rendering changed normalized view")
			}
			slices.Reverse(tc.blocks)
			slices.Reverse(tc.decisions)
			if len(tc.blocks) > 2 {
				tc.blocks[0], tc.blocks[1] = tc.blocks[1], tc.blocks[0]
			}
		}
	}
	v := DirectorBriefing{ObservedAt: directorFixtureClock.Format(time.RFC3339), Decisions: []DirectorItem{
		{Kind: "PROTECTED_REVIEW", Reference: "q1", Version: 3, Evidence: "e3"},
		{Kind: "PROTECTED_REVIEW", Reference: "q2", Version: 3, Evidence: "e5"},
		{Kind: "PROTECTED_REVIEW", Reference: "q1", Version: 3, Evidence: "e3"},
		{Kind: "PROTECTED_REVIEW", Reference: "q2", Version: 2, Evidence: "e4"},
		{Kind: "NATIVE_INTERACTION", Reference: "expired", Deadline: deadline(-1)},
	}}
	v.finish()
	if len(v.Decisions) != 1 || v.Decisions[0].Reference != "q1" || v.DecisionCoverage != "PARTIAL" {
		t.Fatalf("%+v", v)
	}
}

func TestDirectorOutlookV11(t *testing.T) {
	one, two := 1, 2
	base := DirectorBriefing{ObservedAt: directorFixtureClock.Format(time.RFC3339), State: "ACTIVE", Active: &one, NextWork: "READY",
		Workstreams: []DirectorWorkstream{{ID: "docs", Name: "Documentation"}, {ID: "review", Name: "Review"}},
		Activity:    []DirectorActivity{{Workstream: "docs", Execution: "OBSERVED_ACTIVE"}, {Workstream: "review", Execution: "WAITING_ON_APPROVAL"}},
		Decisions:   []DirectorItem{{Kind: "NATIVE_INTERACTION", Reference: "review", Workstream: "review", Scope: "ASSIGNMENT", Owner: "NATIVE_OPERATOR"}},
		Blockers:    []DirectorItem{{Kind: "TASK_DEPENDENCY", Reference: "integration", Condition: "review passes", Scope: "TASK"}}}
	base.finish()
	if base.Outlook.NewStarts != "UNCONFIRMED" || len(base.Outlook.Streams) != 2 || base.Outlook.Streams[0].ObservedActive != 1 || base.Outlook.Streams[1].HumanWaits != 1 || !strings.Contains(base.UnattendedOutlook, "Documentation") {
		t.Fatalf("%+v", base.Outlook)
	}
	v := DirectorBriefing{State: "ACTIVE", NextWork: "READY", Eligible: []DirectorEligible{{Task: "tests", Objective: "Tests"}}, ActivityPartial: true}
	v.finish()
	if v.Outlook.Eligible == nil || *v.Outlook.Eligible != 1 || v.Outlook.NewStarts != "UNCONFIRMED" || v.Active != nil || !strings.Contains(v.Brief, "Tests is an observed eligible choice") {
		t.Fatalf("%+v", v.Outlook)
	}
	v = DirectorBriefing{State: "ACTIVE", Active: &two, Provisions: &store.NativeWorkerProvisionBudget{Remaining: 0}, FreeSlots: &one}
	v.finish()
	if v.Outlook.NewStarts != "BLOCKED_PROVISIONS" || !strings.Contains(v.UnattendedOutlook, "may continue") {
		t.Fatalf("%+v", v.Outlook)
	}
	v = DirectorBriefing{State: "ACTIVE", Active: &two, NextWork: "NONE", Provisions: &store.NativeWorkerProvisionBudget{Remaining: 4}, ConcurrencyCeiling: 2}
	v.finish()
	if v.Outlook.NewStarts != "NO_OBSERVED_ELIGIBLE_WORK" {
		t.Fatalf("%+v", v.Outlook)
	}
	v = DirectorBriefing{State: "COMPLETED"}
	v.finish()
	if v.Outlook.NewStarts != "MISSION_COMPLETE" || !strings.Contains(v.UnattendedOutlook, "Cleanup eligibility unknown") {
		t.Fatalf("%+v", v.Outlook)
	}
	v = DirectorBriefing{State: "ACTIVE", Active: &one, ActivityPartial: true, Health: DirectorHealth{HookEvent: "Stop"}}
	v.finish()
	if !strings.Contains(v.UnattendedOutlook, "at least 1") || !strings.Contains(v.Outlook.Coverage, "partial") {
		t.Fatalf("%+v", v.Outlook)
	}
}

func TestDirectorOutlookFencesV11(t *testing.T) {
	for _, tc := range []struct{ fresh, state, want string }{
		{"MISSION_PAUSED", "", "DISPATCH_HELD"}, {"DISPATCH_DISABLED", "", "DISPATCH_HELD"},
		{"PROVISION_RECONCILIATION_REQUIRED", "", "RECONCILIATION_REQUIRED"}, {"READY", "RESTORE_PENDING", "RESTORE_FENCED"},
	} {
		v := DirectorBriefing{State: "ACTIVE", NextWork: tc.fresh, Health: DirectorHealth{ApprovalReadState: tc.state}, Workstreams: []DirectorWorkstream{{ID: "docs"}}, EligiblePartial: true, DecisionCoverage: "PARTIAL"}
		v.finish()
		if v.Outlook.NewStarts != tc.want || !v.Outlook.Streams[0].Partial {
			t.Fatalf("%+v", v.Outlook)
		}
	}
}

func TestDirectorBriefingV11(t *testing.T) {
	three, one := 3, 1
	v := DirectorBriefing{State: "ACTIVE", Objective: "Parser upgrade", Accepted: &three, Active: &one, ObservedAt: directorFixtureClock.Format(time.RFC3339),
		Blockers: []DirectorItem{{Kind: "TASK_DEPENDENCY", Label: "Guide review", Condition: "tests pass", Scope: "TASK"}}}
	v.finish()
	if len(strings.Split(v.Brief, "\n")) > 5 || utf8.RuneCountInString(v.Brief) > 640 || !strings.Contains(v.Brief, "Guide review") || !strings.Contains(v.Brief, "tests pass") || !strings.Contains(v.Brief, "3") || !strings.Contains(v.Brief, "1 active") || strings.Contains(v.Brief, "TASK_DEPENDENCY") {
		t.Fatal(v.Brief)
	}
	t.Log(v.Brief)
	v = DirectorBriefing{State: "ACTIVE", Objective: strings.Repeat("界", 950), ActivityPartial: true, DecisionCoverage: "PARTIAL", ObservedAt: directorFixtureClock.Format(time.RFC3339),
		Decisions: []DirectorItem{{Kind: "NATIVE_INTERACTION", Label: "Guide reviewer", Reference: "native", Scope: "ASSIGNMENT", Condition: "inspect request", Owner: "NATIVE_OPERATOR"}}}
	v.finish()
	if !utf8.ValidString(v.Brief) || utf8.RuneCountInString(v.Brief) > 640 || len(strings.Split(v.Brief, "\n")) > 5 || !strings.Contains(v.Brief, "Guide reviewer") || !strings.Contains(v.Brief, "Codex") || !strings.Contains(v.Brief, "unknown") {
		t.Fatal(v.Brief)
	}
	t.Log(v.Brief)
	two := 2
	v = DirectorBriefing{State: "ACTIVE", Accepted: &two, Active: &one}
	v.finish()
	if !strings.Contains(v.Brief, "comparable") || !strings.Contains(v.Brief, "2") || !strings.Contains(v.Brief, "1 active") {
		t.Fatal(v.Brief)
	}
}

func TestDirectorCombinedBriefBudgetV11(t *testing.T) {
	n := 999999999
	v := DirectorBriefing{Objective: strings.Repeat("界", 950), ObservedAt: directorFixtureClock.Format(time.RFC3339), Accepted: &n, Active: &n, AcceptedPartial: true, ActivityPartial: true,
		Lead:      &DirectorItem{Kind: "FRESH_WORK_BLOCKED", Label: strings.Repeat("界", 48), Condition: strings.Repeat("界", 92), Deadline: directorFixtureClock.Add(time.Minute).Format(time.RFC3339)},
		Attention: []DirectorItem{{Kind: "TASK_DEPENDENCY", Label: strings.Repeat("界", 48), Condition: strings.Repeat("界", 92)}},
		Outlook:   DirectorOutlook{NewStarts: "NO_OBSERVED_ELIGIBLE_WORK", Streams: []DirectorStreamOutlook{{Name: strings.Repeat("界", 36), ObservedActive: 1}}}}
	brief := directorBriefText(v)
	if utf8.RuneCountInString(brief) > 640 || len(strings.Split(brief, "\n")) > 5 || !strings.Contains(brief, "18:01 UTC") || !strings.Contains(brief, "Evidence is incomplete") || !strings.Contains(brief, "cannot start") {
		t.Fatalf("length %d\n%s", utf8.RuneCountInString(brief), brief)
	}
}

func TestDirectorComparableSnapshotUnavailableV11(t *testing.T) {
	four := 4
	// The prior mission differs. The renderer receives only the currently
	// authorized facts and must give no inferred delta.
	v := DirectorBriefing{ProjectID: "lab", MissionID: "B", Objective: "Mission B", Accepted: &four, State: "ACTIVE", ObservedAt: directorFixtureClock.Format(time.RFC3339)}
	v.finish()
	if !strings.Contains(v.Brief, "Accepted with evidence: 4") || !strings.Contains(v.Brief, "comparable prior snapshot") || strings.Contains(v.Brief, "newly accepted") {
		t.Fatal(v.Brief)
	}
}

func TestDirectorRecordedWakeFallbackV11(t *testing.T) {
	one := 1
	v := DirectorBriefing{State: "ACTIVE", NextWork: "READY", Eligible: []DirectorEligible{{Task: "tests", Objective: "Tests"}}, FreeSlots: &one, Provisions: &store.NativeWorkerProvisionBudget{Remaining: 1},
		Health: DirectorHealth{ActivationMode: "ACTIVE", DispatchMode: "ENABLED", Scheduler: activation.SchedulerObservation{RecordedCheck: "PASS", Registration: "WAKE_RECORDED", WakeExpiresAt: directorFixtureClock.Add(time.Hour).Format(time.RFC3339)}}, ObservedAt: directorFixtureClock.Format(time.RFC3339)}
	v.finish()
	if v.Outlook.NewStarts != "UNCONFIRMED" || !strings.Contains(v.Brief, "New starts are unconfirmed") {
		t.Fatal(v.Brief)
	}
}
