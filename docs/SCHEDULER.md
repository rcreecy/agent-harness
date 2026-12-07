# Reuse existing standalone scheduler — no Symphony

The user reports that a simple scheduler was already built by a separate Codex agent on CMDCNTR for generic thread wake-ups, primarily to close the watchdog's liveness gap. Its exact name/path, source, interface, process owner, persistence, test results and deployed behavior are not available in this specification. Treat the existence as user-reported and the implementation as unverified. **Do not write another scheduler, integrate Symphony, modify the existing live scheduler, or assume any command below describes it.**

## Discovery and review gate (M0)

1. Locate existing component using read-only targeted discovery in user-owned development/tooling directories, relevant local documentation, executable metadata and scheduler-specific configuration identifiers. Avoid broad disk search, secret stores and unrelated transcripts. Do not access or wake winbin-mcp sessions. If source cannot be found, record precise missing path/interface and continue manual-mode core development.
2. Record canonical source path, revision or source digest, build/runtime version, license/ownership, supported invocation/inspection/cancel semantics, persistence, process/lock identity, namespace, time handling and error semantics. Review relevant source and tests; do not execute unreviewed code. Distinguish source claims, actual test evidence and live state.
3. Check for arbitrary shell/command injection, mutable targets, secret leakage, unauthorized schedule creation, duplicate dispatch, unbounded retry, time-zone/clock jumps, replay across restarts, PID reuse, stale locks, cancellation race, orphaned jobs, multiple supervisors, resource bounds and role/project isolation.
4. Establish whether it can execute a fixed local callback, wake an existing native Codex thread, or only perform one of those. Confirm supported native wake-up behavior, including whether an unloaded session can resume and what delivery observation exists. Do not infer success from schedule registration or queue exit code.
5. Use a disposable namespace and inert target, never alter existing jobs; validate scheduled trigger, duplicate trigger, expiration, cancel, restart, missed/late trigger, unavailable target, concurrency, failure/timeout and actual observed delivery. If safe isolated testing is not possible, leave adapter disabled and request the smallest additional authority.

## Adapter semantic contract (Agent Harness-owned, not assumed scheduler API)

```
inspectCapabilities() -> verified/partial/unsupported/unknown + source/test refs
ensureWake(trigger: TriggerSpec) -> registration reference | failure/unknown
inspectWake(registrationRef) -> actual state/last observation | unknown
cancelWake(registrationRef, expectedGeneration) -> observed disposition | unknown
```

`TriggerSpec`: instance namespace, project/mission ID, trigger ID (stable), generation, earliest UTC due time, expiration UTC, bounded retry/missed-run policy, target type and approved fixed target reference. No arbitrary commands, free-form agent prompts or external secrets supplied to the scheduler. Implement only supported methods; absent cancel/inspect makes autonomous use unsafe unless equivalent verified controls exist. Adapter records scheduler's actual registration IDs; no collisions with existing jobs. Schedule registration/removal is an external side effect: write intent before invocation, reconcile readback after; ambiguous results never blindly repeat.

### Integration preference

- **Preferred if supported:** scheduler invokes a fixed Agent Harness reconcile entrypoint carrying only a validated trigger ID. Agent Harness evaluates current eligibility and creates native delivery intents; the scheduler does not choose task or agent.
- **If scheduler only wakes native sessions:** use one explicitly enrolled disposable coordinator/control thread as the temporal entrypoint. Wake text is a fixed reconcile directive with opaque trigger ID; that thread calls the scoped MCP reconcile operation. The service validates generation, expiry and duplicate trigger, then owns admission/dispatch. Do not let scheduler also send task execution directives independently. If this route cannot prove observation, cancellation and bounded execution, disable it.
- **If neither is supported:** manual CLI/MCP reconcile and material hook/agent events only. State clearly that all-idle automatic wake-up is not guaranteed. No replacement scheduler or time-loop in Agent Harness without a new user decision.

### Liveness and duplication

One temporal authority: existing scheduler. One task-dispatch authority: Agent Harness. No parallel native agent heartbeat, second timer daemon or task dispatch loop for same project. A reconcile request may occur from multiple triggers, but a unique `(instance, trigger_id, generation)` and transactional per-project reconciliation claim coalesce duplicates. Each pass finite; no callback waits for agent completion. A later material event or authorized future trigger starts a new pass. Internal request timeouts, leases and budget clocks are not a new scheduler; they are evaluated at reconciliation boundaries. The service may process committed events/outbox in its bounded active event loop, but must not independently initiate periodic work.

Initial proposed lab profile: one wake-up per explicitly approved reconcile deadline, or a bounded recurring schedule only if existing scheduler supports expiry/cancel and one-shot equivalent is unavailable. A 5-minute liveness check interval is an initial test proposal, not an installed configuration. Do not send heartbeats for active productive sessions, settled tasks, paused projects, expired/revoked authority, or known external blocker absent changed prerequisite. Coalesce missed triggers after downtime; do not replay an accumulated backlog. Keep trigger generations and tombstones through restart. The scheduler may be unable to wake a fully stopped host/daemon; report this explicitly. Agent Harness must not claim remote machine power recovery.

## Reuse acceptance

A source-level audit plus actual isolated tests must establish: safe target selection, distinct namespace, observed due trigger, no duplicate task execution on repeat, bounded retry, expiry, cancellation, restart recovery, unknown outcome behavior, no effects on pre-existing jobs, actual native thread observation when applicable. Record failures and remediation proposals; a minor adapter is permitted, changes to existing scheduler's implementation or active config require separate authorization. Do not hide scheduler shortcomings behind simulated tests. If reuse gate fails, M3 automatic-wake capability remains blocked; other milestones can proceed independently.
