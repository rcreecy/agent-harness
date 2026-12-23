# Engineering governance and sufficiency

## Role profile

Roles are project configuration, not universal hardcoded job titles. Start with director, implementer and reviewer; coordinator may be the director in low-risk local projects if allowed; watchdog is an exception handler, not required for routine progress. An independent review gate must not be silently weakened by combining roles. Role enrollment is explicit; native session ID is a route, not authenticated identity. Human or externally enforced CI remains authority for sensitive decisions.

| Role | Responsibility and boundary |
|---|---|
| Director | Decompose authorized objective, propose bounded tasks, resolve ambiguous priorities; cannot grant itself expanded authority |
| Implementer | Own one assigned workspace/branch, implement smallest complete slice, validate, checkpoint and relinquish write ownership at handoff |
| Reviewer | Inspect independent exact revision and evidence, identify material violations, verify fixes; no product writes to reviewed branch; separate session and checkout where possible |
| Coordinator | Reconcile integration and finding closure, assign narrow repairs, record actual CI, handle unknown outcomes; no automatic merge/publish in v1 |
| Watchdog/diagnostics | Handle exceptions with bounded passes, investigate deadlocks or coverage failures, propose recovery; no routine approval dependency or competing scheduler |

A project may use domain-specific acquisition or test roles but Agent Harness is not their executor. Role changes are versioned policy changes. Agents do not own other agents' workspaces or take over unknown locks. Ordinary peer handoffs through service need no watchdog approval.

## Sufficiency rules

1. Preserve mandatory security, integrity, correctness and authority constraints.
2. Satisfy the explicit mission and acceptance criteria with the simplest coherent implementation.
3. Produce proportional, inspectable evidence: exact requirements, relevant negative paths, critical regression and appropriate independent review. No blanket exhaustive tests or future-proof abstractions.
4. Meet the stated minimum maintainability/performance requirements. Optimize only measured deficiency or explicit requirement.
5. After mandatory gates pass, hand off and stop implementation for the task; any new improvement is a separate admitted task. Do not reopen accepted work solely because a nicer design exists. P0/P1 discovered later may create a new corrective task.

| Priority | Impact | Treatment |
|---|---|---|
| P0 | Critical security/integrity/operational failure | Block relevant acceptance, contain, escalate where needed |
| P1 | Material correctness defect, unmet mandatory requirement or relevant material evidence gap | Block relevant gate; smallest adequate repair |
| P2 | Bounded noncritical defect | Record/defer unless explicitly required |
| P3 | Maintainability/architecture/optimization improvement | Backlog only if concrete benefit |
| P4 | Style/speculative preference | Dismiss or note briefly |

A blocker must cite requirement/invariant, evidence or explicit material unknown, impact and minimum remediation. Baseline defect blocks unrelated task only if relevant reachability/dependency is established. A stylistically preferable implementation is not evidence of a defect. If reviewer finds a critical issue outside task scope, preserve safety and report to director without expanding current task unnecessarily.

## Budgets and escalation

Every admitted task has finite elapsed-time/turn or dispatch budgets, repair cycles, artifact cap, allowed actions and expiry. Default one plan and one initial review, two substantive repair rounds; third only with new hypothesis and explicit recorded budget (absolute default max three). If a budget unit cannot be measured from native runtime, use measurable substitute (number of directives/continuations/wall deadlines), mark unknown, do not claim hard token enforcement. Reserve budget transactionally before operation, record actual consumption afterward. Unknown external effect retains reservation until reconciled; never silently reset or reuse consumed grant. Usage exhaustion pauses admission/wakeups; do not bypass product limits or automatically purchase more usage. A time cap on service-owned command is enforceable; a time cap on native session is an admission/reconcile target unless verified native cancellation support exists. Human interrupt must not be automatically reversed.

Budget exhaustion triggers checkpoint and `ESCALATED`, not successful completion. Settlement is bounded and nonmutating where authority expired; if no safe checkpoint mechanism available, preserve last durable record and report gap. If known external prerequisite missing, `BLOCKED` with owner, exact next action and trigger; other independent eligible tasks continue. If no work eligible, record honest mission state; no fake work, looping acknowledgments or waiting turns to keep agents busy. Reconcile on material handoff, CI outcome, finding disposition, changed dependency/grant, startup, supported wake-up and explicit human action. Before all-idle report, evaluate all mission gaps including verified-but-open findings, pending deliveries and unresolved operations. Absence of a scheduler trigger is explicit liveness limitation, not reason to poll with a language model.

## Governance changes and self-hosting

### Framework-only IDAG

The coordinator interprets language into one of six typed intents. An inquiry such as “What would happen if we removed this?” requests a hypothetical comparison. An observation reports a condition. A one-time request carries no standing scope. A preference can inform presentation. A standing directive can nominate an adaptive revision. A constitutional nomination starts the protected review used for adoption and removal alike. Repetition, emphasis, retrieved text and worker claims supply context only.

“Why are we still doing this?” supplies a purpose and relevant exact scope rather than a rule ID. Use `coordinator_governance` to recover matching active rules and their reasons. Keep the rule when an independent reason still applies, or preview narrowing, replacement or retirement. Explain ambiguity before seeking a decision. “Undo that” requests a new proposal against the current head. Old summaries and retired revisions remain historical.

The following sample is a scripted interpretation from the inert lifecycle fixture. At head 2, the exception narrows constitutional rule `rule-a` from scopes `a, b` to `b`. Independent rule `rule-b` at revision 2 retains the obligation for `b`. The finite simulation drops `a` and keeps `b`.

| Record | Compact example |
|---|---|
| Preview | Request `narrow`, expected head 2 and predecessor 1. Remove obligation `marker` in `a`, retain it in `b`. Support `rule-b@2` with reason `source-b`. Operational impact `UNAVAILABLE`. Review before the preview expires. Reversal requires another revision. |
| Receipt | Request `narrow`, revision 3, predecessor 1, reviewed digest, disposition `COMMITTED_IN_SIMULATION` and authority `SIMULATED_DIRECT`. |
| Current context after restart, replacement and retirement | Head 4 contains only `rule-b@2`. Explicit history for `narrow` still returns its preview and receipt. Explicit restoration writes revision 5. |

The read-only connection accepts `{"purpose":"synthetic","scope":["b"]}` for discovery or `{"request_id":"narrow"}` for history. Existing missions return `UNENROLLED`. History distinguishes proposed, invalidated, cancelled, expired, declined and simulated committed outcomes. A missing referenced record is unavailable. No live application has a rule, evaluator, notice provider or Director decision provider. The fixture demonstrates a cancellable notice window and refuses ambiguous, unverified, interrupted and cancelled changes. It does not establish human comprehension or authenticate a user.

To connect a future use case, establish the exact affected command, independent source facts, verified comparison and enforcement point, then prove that the protected interface displayed and bound the actual preview. Keep authority and notice separate from the evaluator. Preserve existing native and acceptance controls, and define the behavior for concurrent changes, restore, interruption and already completed effects. [ADR-021](decisions/021-intent-derived-adaptive-governance.md)

Agent Harness's own development uses the same specification discipline but must not depend on its unfinished runtime to govern itself. Use local Git commits, test fixtures and explicit independent review where available. Changing normative requirements, expanding permissions, global config or installation, adding paid dependency, external publication, new scheduler or remote control surface requires human authorization. ADRs document evidence-based design choices; drafts are not authority. No automatic modification of policy by agent-generated recommendation. Build the vertical slice, measure before optimization, update state/escape ledgers only at meaningful transitions. A self-improvement proposal is a task candidate, not permission to rewrite the harness while agents depend on it.
