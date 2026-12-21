# Verification and acceptance

Test the smallest complete slice first. Every result records exact source revision (or dirty snapshot), command, runtime/host, inputs, actual output/exit, fixture vs empirical class, evidence reference and limitation. Never invent test counts or describe a static review as execution. CI does not use paid model calls, subscription credentials or live scheduler configuration. Tests are deterministic by default with fake clock/transport and inert process fixtures; actual native integration has a separate opt-in suite.

The [control plane acceptance ledger](development/CONTROL-PLANE-ACCEPTANCE.md) maps the additional operator capability domains and operational scenarios A–M to these gates.

## Requirement traceability

| Requirement | Verification IDs | Minimum evidence |
|---|---|---|
| AH-001 | V-01, V-02 | Native ChatGPT auth mode and Desktop/Remote lab observation |
| AH-002 | V-03, V-04 | Native Windows build, local runtime/IPC, no listener or WSL dependency |
| AH-003 | V-05, V-06 | Durable state and migration/restart tests |
| AH-004 | V-07, V-08 | DAG/admission, atomic ownership, version and budgets |
| AH-005 | V-08, V-09, V-10 | Race, replay, crash and uncertain-outcome tests |
| AH-006 | V-11, V-12 | Actual scoped hooks, correlation and coverage/degradation |
| AH-007 | V-13 | Checkpoint and real/fixture-separated context recovery |
| AH-008 | V-04, V-14 | MCP contracts, scoped mutation rejection and error bounds |
| AH-009 | V-15, V-16 | Evidence provenance/integrity and redaction/bounds |
| AH-010 | V-17, V-18 | Deterministic per-gate and sufficiency behavior |
| AH-011 | V-19, V-20 | Native queue active/idle/unavailable, unknown delivery reconciliation |
| AH-012 | V-21, V-22 | Existing scheduler source review and isolated runtime tests |
| AH-013 | V-23, V-24 | All-idle scenarios, bounded reconciliation and failure recovery |
| AH-014 | V-25 | Finding state and closure lifecycle |
| AH-015 | V-26 | Exact revision/CI semantics and independence distinction |
| AH-016 | V-14, V-16, V-27 | IPC/path/project scope, no claim of same-user hostile isolation |
| AH-017 | V-06, V-10, V-28 | Restart, backup/restore, storage/degraded mode |
| AH-018 | V-02, V-29 | Connected Desktop supervision, concise status |
| AH-019 | V-18, V-24, V-30 | Stop on sufficiency and measurable progress |
| AH-020 | V-03, V-31 | Build/check commands, dependency review, independent review, regression ledger |
| AH-021 | V-CONCURRENT-01, V-CLEANUP-02–05 | Pinned independent workspaces, observed native write destinations and classified obligations |
| AH-022 | V-CLEANUP-01–05 | 100 lifecycles, crash recovery, preservation, residual audit and foreign-workspace safety |
| AH-023 | V-CONCURRENT-01–05, V-ENDURANCE-01 | Productive peer execution and scoped authority/recovery, independently observed |
| AH-024 | V-INTEGRATION-01–02 | Semantic conflict, stale target and exact remediation verification |
| AH-025 | V-TEAM-01–04 | Versioned reusable organizations, cross-team work and permission negatives |
| AH-026 | V-END-TO-END-01, V-ENDURANCE-01 | Single connected coordinator, actual elapsed/usage measures, interventions and final obligations |
| AH-027 | DR-01–05 | Connected Desktop mission management, coordinator replacement, continuation, accurate status and headless delivery |
| AH-028 | EX-01–07, EX-09–11, PR-01–04, MG-01–03 | Observed fresh native execution, immutable context, safe replay, policy fences and mixed-mode recovery |
| AH-029 | EX-08, EX-12, TM-05–06 | Capacity-one progress through preserved handoff to a fresh reviewer, exact integration safeguards, budget and cleanup evidence |
| AH-030 | TM-01–06, PR-02–04 | Exact workflow and profile versions, software review and repair, writing and editorial verification |
| AH-031 | G01–G06, G10 | Scoped committed task projection, evidence provenance, deterministic caps, rollback isolation and unchanged admission and recovery |
| AH-033 | AP-01–02 and observation portions of AP-06, AP-09–15, AP-17, AP-20, AP-24–25 | Isolated typed framing, scoped fixture audit, explicit unknowns, passive presentation, current-grant read and restore fence. Native-response and actual installed/signed-in qualification remain open. |
| AH-032 | F01–F09 | Framework-only governance, symmetric authority, independent reasons, notice and replay fences, scoped recovery, two synthetic effect models and zero live bindings |

Record respecification gate outcomes in the [task-first acceptance ledger](development/CONTROL-PLANE-ACCEPTANCE.md#task-first-execution). Native launch, productive handoff, independent acceptance and connected supervision require distinct observations.

**DR-05.** In a disposable connected Desktop mission, submit one outcome and grant bounded execution authority. Observe a fresh writer and independent reviewer complete their routine handoffs through the private runtime, with exact revisions and receipts. Continue into an eligible downstream stage and retire workers through the coordinator. The acceptance run MUST record zero worker terminals and zero routine per-worker Director actions. Rotate the approved grant in the same linked Desktop workspace and verify that calls stop until the coordinator reads its new context and that calls stamped with the displaced grant still fail after refresh or reconnect. Verify that the coordinator recovers prior work through its original references. A separate negative case MUST surface an operation that exceeds the grant through the coordinator, with a bounded decision or a blocked outcome. Verify that native permissions and revision-bound independent acceptance still hold. Record material decisions and routine actions separately. Attended terminal diagnostics provide evidence for their specific native gates only.

## Test cases (normative behavior)

| ID | Scenario and pass criterion |
|---|---|
| V-01 | Documented `codex login status` shows ChatGPT sign-in on target host; no token access, API key or fallback. Native subscription usage observed where available; if unobservable, do not certify accounting. |
| V-02 | A disposable connected Codex Desktop chat starts or continues and shows matching scoped MCP or hook status. Preserve actual iPhone Remote observations as supplemental evidence. |
| V-03 | Reproducible Go build/test/vet on Windows, pinned dependencies/checksums; verify no WSL required. Record compiler/OS version; optional Linux portability not gate. |
| V-04 | One local runtime, second instance refused, unauthorized OS user/remote pipe rejected where feasible; no TCP listener; stdio MCP framing works; process cleanup limited to owned children. |
| V-05 | Create project/mission/task/assignment/evidence; restart and recover same records/generations; unknown fields/versions and invalid IDs rejected. |
| V-06 | Migrate known old schema transactionally, verify rollback on injected failure; backup/restore into new root with correct record/artifact hashes; restored dispatch paused. |
| V-07 | Missing dependency, cycle, cross-project reference, expired/revoked grant, budget exhaustion and invalid predicate rejected; independent eligible task still admitted. |
| V-08 | Concurrent claim requests produce one writer; stale version/generation cannot mutate; duplicate identical request replay returns same response; changed payload under same key conflicts. |
| V-09 | Inject crash before commit, after commit/before send, during external send and after send/before receipt; no lost admitted task; uncertain external effect not duplicated; preserve reservation. |
| V-10 | Lease timeout, clock jump, absent hook, process unavailable and unknown writer do not authorize takeover; recover only after safe disposition; pause on storage failure. |
| V-11 | Actual scoped SessionStart/Stop and supported events correlated to intended native thread; no unregistered session affected; version/schema mismatch degrades safely. |
| V-12 | Duplicate/out-of-order events, missing tool result, malformed/oversize event, unavailable service and concurrent hooks -> bounded, explicit coverage state, no unsafe approval/continuation. |
| V-13 | Persist checkpoint, replace session and perform supported compaction if available; rehydrate constraints/evidence/unknowns without raw transcript, <=4 KiB or safe fallback. Real compaction separate from fixture. |
| V-14 | MCP reads scoped project; stale generation/unauthorized mutation/cross-project/invalid payload denied; replay and bounded response; if caller identity not established, read-only or documented cooperative mode. |
| V-15 | Claimed test result cannot satisfy independent gate; exact digest and producer/assurance preserved; dirty snapshot not falsely labeled commit; missing/tampered artifact invalidates. |
| V-16 | Oversize simultaneous outputs, artifact/instance quota, redaction sentinel, malformed and path escape inputs -> bounded storage/diagnostics, no secrets in logs or prompt; required evidence gap surfaced. |
| V-17 | Required gate FAIL/UNKNOWN, stale policy/revision, unresolved P0/P1 blocks acceptance; all current required PASS leads one terminal acceptance; duplicate acceptance no side effect. |
| V-18 | P2/P3 improvement cannot block when not required; acceptance triggers handoff and no further dispatch; budget exhaustion with failed gate escalates, not accepts. Stop continuation bounded and disabled on outage. |
| V-19 | Actual queue to explicitly enrolled active/idle/unloaded disposable native thread (as supported); record command result vs correlated observed turn; warning-success and unavailable cases not falsely confirmed. |
| V-20 | Duplicate intent, queue timeout/lost response, stale/expired directive, human interrupt, native resume failure; no blind resend or auto-resume. A fresh receipt wait MUST retain the live original assignment and reject stale scope or a restore fence. Prove the read observes an exact delayed receipt without holding database locks or changing delivery, then the original handoff path remains available. Fixture and actual observations separate. |
| V-21 | Locate existing scheduler, record version/source/interface, review safety/lifecycle tests and isolated namespace; do not modify existing jobs or infer behavior. Missing source -> explicit blocker. |
| V-22 | Actual isolated scheduler trigger fires and is observed, duplicates coalesce, cancel/expiry/restart/missed trigger verified, unavailable target handled, no pre-existing job changes; no competing timer. |
| V-23 | One task complete while another eligible -> dispatch/reconcile; peer waiting while independent work ready -> progress; all genuinely blocked -> exact trigger; no actionable work -> no wake/busywork. |
| V-24 | Duplicate event/scheduler trigger and overlapping reconciliation -> one bounded pass, capacity/backpressure; failed delivery remains tracked; expired pause/revocation stops new work; no infinite retries. |
| V-25 | Stable finding IDs, independent proof of fix at revision, verified-but-open closure, rejected/superseded reasoning; CI/merge/age alone not closure. |
| V-26 | Test fixture PR exact base/head, actual run/job identity; stale approval invalidated on either change, skipped/missing jobs not PASS, same-account role marker not authenticated independent authority; actual read-only external probe only if authorized. |
| V-27 | Windows path traversal, case/drive-relative/UNC/device/ADS/reparse point cases, explicit root checks, permissions, no arbitrary commands or raw secret collection. Review same-user limitations. |
| V-28 | DB/IPC restart, corruption/disk-full fixture, backup restore, orphan artifact and stale outbox reconciliation; no destructive repair or loss of referenced evidence. |
| V-29 | A compact report in connected Codex Desktop accurately reflects blockers, coverage, scheduler, delivery and evidence. Unknown values are shown as unknown. |
| V-30 | Collect actual metrics for matched lab work; compare baseline where available. Demonstrate no additional remediation for nonblocking issue after acceptance; report sample and confounders. |
| V-31 | Independent code review of exact source; build/test/vet, dependency/license and secret scan as available; regression for each confirmed blocking defect; no false assurance from unavailable scanners or self-review. |

## Initial measurable targets (proposals, not observed)

| Metric | Lab target / measurement |
|---|---|
| Duplicate task assignment | 0 in at least 100 concurrent-claim/replay fixture trials |
| Unreconciled unknown external effect blindly retried | 0 across crash injection suite |
| Lost committed task/acceptance after restart | 0 in deterministic crash/restart suite |
| Unauthorized service mutations accepted | 0 in negative contract suite |
| Verified-ready task stranded beyond next approved trigger + 60 s | 0 in lab, conditional on healthy native target/scheduler; report failures separately |
| Hook bridge p95 | <=250 ms over at least 100 inert events on CMDCNTR; hard timeout per native event |
| Acceptance-to-handoff | Within next bounded reconcile pass; no extra optimization dispatch |
| Unattended endurance | 24 h inert event/trigger test without duplicate effects or unbounded growth; real model task endurance only with explicit time/usage authority |

Do not optimize the targets by lowering assurance. Test semantic correctness, negative paths and release scope; defer speculative coverage or stress beyond current requirement. If a proposed performance target is not met, establish user-visible impact and evidence before expanding design; mandatory safety/functional gates are not waived. Record tests not run and reason. Independent review requirement cannot be manufactured with another model prompt if actual isolation/provenance is absent.
