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

Agent Harness's own development uses the same specification discipline but must not depend on its unfinished runtime to govern itself. Use local Git commits, test fixtures and explicit independent review where available. Changing normative requirements, expanding permissions, global config or installation, adding paid dependency, external publication, new scheduler or remote control surface requires human authorization. ADRs document evidence-based design choices; drafts are not authority. No automatic modification of policy by agent-generated recommendation. Build the vertical slice, measure before optimization, update state/escape ledgers only at meaningful transitions. A self-improvement proposal is a task candidate, not permission to rewrite the harness while agents depend on it.
