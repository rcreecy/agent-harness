# Domain and state model

All identifiers are opaque UUIDs or validated externally supplied stable IDs; generate service IDs using cryptographically strong random UUIDs. Timestamps are UTC RFC3339; use an injected monotonic clock for elapsed local deadlines and UTC deadlines for persistence. A wall-clock jump is not proof of process death or lease expiration safety. All mutable records have an integer `version` (optimistic concurrency); each assignment has a monotonically increasing `generation` within its task. No generation reuse after replacement. `null` means unknown/not available, not zero or false. All records are project-scoped unless explicitly instance-scoped.

## Entities and minimum data

| Entity | Required semantic fields |
|---|---|
| Project | ID, display name, canonical allowed repository root, allowed workspaces, optional remote identity, policy version, active/paused state |
| Mission | ID, project, objective, authority reference/version, required gates, scope/non-goals, deadline, total budgets, status, disposition and next action |
| Task | ID, mission, objective, dependency IDs, priority, required role, acceptance gate IDs, allowed roots/actions, state, version, budget, blocker/trigger |
| Authority grant | ID, issuer/provenance, project/mission, allowed operations and resources, effective/expiry times, budget, revision/version, status; local record is cooperative unless issuer independently authenticated |
| Session | Native runtime+host instance+native session ID, project, enrolled role, enrollment provenance, capability snapshot, observed lifecycle state, last evidence, registration status |
| Assignment | ID, task, session, role, generation, state, lease/reconcile deadline, workspace/branch ownership, claim time, expected policy/mission version |
| Checkpoint | ID, task/assignment/generation, revision or workspace snapshot, progress, remaining gates, evidence IDs, unresolved operations/findings, budget remaining, next action |
| Event | Event ID, instance, sequence, project, observed type, source, received/observed times, correlation IDs, payload version/digest, redaction/truncation/coverage indicators |
| Delivery | ID, task/generation, target session, directive ID, stable payload hash, operation intent, state, attempt IDs and observations, next trigger, expiry |
| Finding | Stable ID, originating revision, affected requirement/invariant, severity, confidence, impact, reproduction, owner, evidence, lifecycle state and closure reference |
| Evidence | ID, type, producer/source, assurance class, task/generation, revision binding, artifact digest/size or typed observation, collection time, limitations |
| Acceptance | ID, task, policy+contract version, exact revision/context, per-gate outcome and evidence, reviewer provenance, disposition, limitations and timestamp |
| Capability | Runtime version/path/hash if obtainable, host/profile/surface, probe ID, result (`VERIFIED`, `PARTIAL`, `UNSUPPORTED`, `UNKNOWN`), evidence, observed time |
| Workspace | Opaque ID, project/mission/workstream, strategy, canonical location, repository identity, pinned base, assignment/generation and runtime binding when issued, access and retention policy, timestamps, recovery and cleanup disposition |
| Deliverable | Assignment/generation, immutable evidence reference or preserved content digest, retention and verification provenance |
| Integration candidate | Originating assignment/deliverables, pinned base and candidate, intended target, combined revision, independent evidence and promotion outcome |
| Specialist profile | An immutable, project-local agent definition gives instructions for a compatible role. A task pins an exact revision directly or through a workflow stage. The profile grants no authority. |
| Execution | One task attempt. The reservation owns intent and custody before native binding. The assignment and outbox own generation and delivery after binding. Native session identity is observed and scoped to this attempt. |
| Team definition and instance | Immutable workflow revision, role assignments, scoped capacity, workspace and evidence requirements. An instance pins the revision in a mission or workstream. |

A profile is the immutable agent definition used for one execution. Team stages already pin an exact definition. Fresh execution pins the task version, next generation, profile, workspace and context before native allocation. The native thread is an observed resource of that execution. An assignment never transfers to a new thread implicitly.

### Workspace lifecycle

Reserve durable identity before mutating Git. A workspace can be ready without a writer. Assignment requires a new durable binding and observed runtime identity. Handoff, review and acceptance preserve the workspace obligation independently of assignment state. Retirement requires quiescence and preservation evidence. Cleanup reaches `REMOVED` only after checking filesystem, Git registration and applicable runtime disposal. Keep uncertain ownership, unpreserved contents and unresolved effects in quarantine. A retry budget limits filesystem recovery. Retention controls eligibility for rechecking.

### Task states

`PENDING` (dependency or admission incomplete), `READY`, `ASSIGNED`, `RUNNING`, `VERIFYING`, `WAITING`, `BLOCKED`, `ESCALATED`, `ACCEPTED`, `CANCELLED`. `WAITING` holds an expected peer/CI/known event with owner and deadline; `BLOCKED` holds a prerequisite, proposed smallest action and unblock condition. `ESCALATED` holds a required decision and is not acceptance. `ACCEPTED` and `CANCELLED` are terminal for that task version; later change creates a successor or explicitly authorized reopen record, preserving history.

| From | To | Predicate |
|---|---|---|
| PENDING | READY | Dependencies accepted; grant valid; budget/capacity available; task admitted and policy current |
| READY | ASSIGNED | Atomic claim by eligible enrolled session, exclusive assignment/workspace/branch; generation allocated |
| ASSIGNED | RUNNING | Actual correlated start/ack observed; cooperative ack identified as such |
| ASSIGNED/RUNNING | WAITING | Explicit expected dependency/event with owner and trigger; no duplicate dispatch |
| RUNNING | VERIFYING | Handoff/checkpoint, required artifact/revision supplied; writer relinquishes mutation ownership where relevant |
| VERIFYING | ACCEPTED | Every required gate PASS, exact revision/policy current, no material blocker, eligible reviewer provenance |
| VERIFYING | READY | Confirmed blocking defect; old ownership reconciled, bounded repair budget, new generation on next claim |
| Active | BLOCKED/ESCALATED | Prerequisite missing, unknown external mutation, budget exhausted, authority revoked, or unsafe ambiguity; checkpoint and release only after safe reconciliation |
| WAITING/BLOCKED | READY | Specific trigger resolved, authorization current, prior generation safely disposed |
| Any nonterminal | CANCELLED | Explicit authorization; no unknown mutation discarded; pending delivery invalidated; in-flight work is reconciled separately |

All other transitions reject. Invalid or stale transition returns an error without mutation; a duplicate identical request returns original outcome. State may be blocked and assignment still quarantined: logical task status does not imply physical execution stopped. `VERIFYING` can include multiple sequential review/repair attempts; each is revision-bound and budgeted.

Protected capture repair closeout MAY move exactly the rejected writer and failed reviewer from `VERIFYING` to `SUPERSEDED` after an attested exact review and verified acceptance of their repaired successor. Supersession MUST preserve the rejected assignment and evidence, MUST NOT imply its acceptance, and MUST count toward mission disposition only through a recorded accepted replacement. A pending prerequisite edge changes only with explicit authorization in the closeout transaction.

### Assignment and session state

Assignment: `CLAIMED`, `ACTIVE`, `HANDOFF`, `RELEASED`, `QUARANTINED`. Only one current mutation owner per task and each declared workspace/branch; read-only review may coexist if its checkout is isolated and pinned. Unique constraints and transaction checks reject two simultaneous claims. Lease expiry triggers reconciliation, never automatic takeover; verify actual native thread/writer and Git state, or require explicit disposition with a safe independent workspace. A stale assignment cannot mutate task records even if external process still runs. A fencing token controls service operations, not arbitrary external shell commands. Session state is observed, not inferred: `REGISTERED`, `ACTIVE`, `IDLE_OBSERVED`, `UNAVAILABLE`, `UNKNOWN`, `RETIRED`; missing lifecycle event means unknown, not idle/dead. Child/subagent IDs may be scoped to a parent; do not assume independently queueable. Replacement enrolls a new session or generation after safe reconciliation; no synthetic identity.

### Delivery states

`PENDING` -> `ATTEMPTING` -> `SUBMITTED_UNCONFIRMED` -> `OBSERVED` -> `ACKNOWLEDGED` (where supported); alternate `FAILED_DEFINITE`, `UNKNOWN`, `EXPIRED`, `CANCELLED`. `OBSERVED` means correlated native evidence of delivery/start, not task completion; `ACKNOWLEDGED` means matching receipt/agent acceptance with provenance. `FAILED_DEFINITE` requires evidence no effect occurred. Success exit alone is `SUBMITTED_UNCONFIRMED`, warning or lost response may be `UNKNOWN`. Crash while ATTEMPTING -> UNKNOWN unless actual state resolves it. Only definitively non-effecting failures may be retried under a bounded budget; do not re-send unconfirmed/unknown effects merely because a timeout occurred. Persist attempt and reconcile externally first. No exactly-once guarantee across external transport. Directive ID and generation enable recipient-side rejection of duplicate/stale work; they do not make native queue exactly once.

### Mission status and eligibility

Derived mission projection: `ACTIVE` when runnable/active work exists; `WAITING` when expected triggers exist but no runnable work; `BLOCKED` when known prerequisite prevents progress; `PAUSED` when explicitly paused/usage unavailable; `ESCALATED` when decision/budget/uncertainty requires operator; `SATISFIED` only when every mandatory mission predicate passes and no blocking finding or unknown side effect remains; `UNKNOWN` when state coverage prevents determination. Keep deferred optional work separate. A merged PR or task accepted is not mission satisfied. Before reporting no eligible work, evaluate all authorized gaps, dependencies, budgets, active claims, stale receipts and unresolved deliveries; do not invent tasks. Dependencies form a DAG; reject cycles and cross-project references. Deterministic priority: safety/integrity reconciliation, active transaction convergence, prerequisite critical path, then explicit priority and stable ID tie-break. Human can change priority within authority by versioned decision.

### Governance simulation

AH-032 records intent, scoped proposal and preview, governance revision, current head and decision receipt. Rule identity, kind and plane are stable across revisions. Reasons support a named constraint independently. The mission governance sequence advances only on a simulated commitment. Decline preserves the head and a finalized receipt. A retry, expiry or retirement MUST NOT reactivate a predecessor. Existing task, policy, profile, grant and dispatch versions have separate meanings. [ADR-021](decisions/021-intent-derived-adaptive-governance.md)

### Findings

`PROPOSED` -> `CONFIRMED` -> `ASSIGNED` -> `FIX_READY` -> `VERIFIED` -> `CLOSED`; `REJECTED`, `SUPERSEDED` with evidence and reason; `BLOCKED` with trigger. Reviewer owns verification (or recorded self-review with weaker assurance); coordinator owns administrative closure. Age, merge, CI badge and reported fix alone are not closure. Findings verified at a different revision require proven applicability or rerun. Stable IDs deduplicate root causes; preserve history. See EVIDENCE and GOVERNANCE.
