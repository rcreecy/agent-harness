# Autonomous control plane acceptance ledger

This ledger tracks the operator's completion goal. [VERIFICATION](../VERIFICATION.md) defines the underlying AH and V gates. [STATE](STATE.md) preserves earlier observations and their scope. A passing fixture or a historical single native wake does not pass an operational scenario. Use PASS only when the complete operation sequence is observed and the evidence is available for review.

## Baseline

- Source: `c580a6239290bd42060c67d38db4589dbd8e1f56`. The workspace also has a pre-existing untracked executable. Verification uses a fresh build when a binary is required.
- Windows amd64 with Go 1.27.4 and installed Codex CLI 0.174.0-alpha.17. `go test ./... -count=1` passed all eight test packages at baseline. `codex login status` reported ChatGPT sign-in. No credential inspection.
- `codex app-server generate-json-schema` emits thread start/read/resume/archive, goal get/set/clear, turn start/interrupt, and lifecycle notification schemas without experimental opt-in. The CLI labels app-server experimental. The installed runtime was tested through isolated stdio. [NC-01](NATIVE-CONTROL-PROBE.md) · [App-server protocol](https://developers.openai.com/codex/app-server)
- Historical evidence includes a disposable native queue/scheduler wake, MCP discovery, a hook producer, and operator-supplied iPhone evidence for disposable MCP supervision. The 2026-12-08 scheduler readback reached `completed_unknown` / `turn_start_unknown`. Keep the existing scheduler adapter and its default disabled behavior. The historical live project is outside current scope.
- The native Goal in the development chat tracks this engineering mission. Its status does not confer authority on the harness under development or pass a worker Goal test.

## Capability matrix

| Domain | AH / V | Baseline implementation and evidence class | Remaining acceptance |
|---|---|---|---|
| 5.1 Coordinator interface | AH-008 / V-04, V-14 | Partial. `project_status` discovers the configured project and reads scoped state without IDs. Bounded recovery and cross-project denial pass in the local executable and store fixtures. | Confirm native Desktop readback, bind privileges to authorized context and move routine mutations into the coordinator path. Run A, C, G, M. |
| 5.2 Identity and lifecycle | AH-003, AH-005, AH-016 / V-05, V-08, V-14 | Partial. `internal/store` persists enrollment, role, session and generation. Claims reject role mismatches. Provisioning is external; cooperative registration is a caller claim. | Verify native session provenance. Establish scoped provisioning, suspend/resume, replacement and retirement, stale-session reconciliation and authorization. |
| 5.3 Work management | AH-003, AH-004, AH-005, AH-010 / V-05, V-07–10, V-17–18 | Partial. Task/mission and assignment transactions, idempotent claim, checkpoints and required evidence exist. Dependency admission, restart and transactional release pass local tests. | Scoped concurrency and resource accounting, review predicates and progress with peer work outstanding. |
| 5.4 Runtime and Goals | AH-001, AH-006, AH-011 / V-01–02, V-11–12, V-19–20 | Partial. NC-01 observed real native thread creation, paused Goal persistence, activation-triggered turn, exact interruption and restart. A Goal pause left the turn active. No authenticated inference or harness-owned Goal integration. | Establish Desktop event visibility, request and approval semantics, productive goal continuation and reconciliation. Keep queue/scheduler until equivalence is demonstrated. |
| 5.5 Liveness | AH-005, AH-011–013 / V-09–10, V-19–24 | Partial. Durable decisions, existing scheduler adapter, explicit unknown dispositions, writer heartbeat fixture. Recurring wake limited to coordinator and time-bounded. | Route eligible work during independent activity or blockers. Observe event-triggered continuation and recovery across real turn boundaries; test delayed/lost events and pending approvals. |
| 5.6 Dependencies and deadlocks | AH-004, AH-013 / V-07, V-23 | Partial. Existing tasks in one mission form an append-only DAG. Dependencies are enforced before claim. Mission continuation selects independent READY work with a blocked peer in a local fixture. | Add a supported blocker transition and escalation, account for slow active/verification lanes, and demonstrate native concurrent forward progress. |
| 5.7 State and recovery | AH-003, AH-005, AH-017 / V-06, V-09–10, V-28 | Partial. SQLite, backup/restore, restart-before-receipt fixture, outbox quarantine and operator recovery. | Real interruption during dispatch and coordinator/harness replacement. Reconcile exact writer and native runtime state without duplicate execution. |
| 5.8 Context continuity | AH-007 / V-13 | Partial. Bounded checkpoints and assignment records. Existing warm-up instructions assume known bindings. | Replacement coordinator and worker reconstruct obligations from project-scoped view. Verify compaction or replacement without preserving raw transcripts in the harness. |
| 5.9 Resource governance | AH-004, AH-013, AH-019 / V-07, V-24, V-30 | Partial. Pass-size and scheduler-period bounds. Mission dispatch and repair budget fields are unpersisted. | Persist policy, enforce simultaneous assignment and retry budgets transactionally, prioritize work and present observed runtime usage where available. |
| 5.10 Observability | AH-006, AH-008, AH-009, AH-014 / V-11–16, V-25, V-29 | Partial. Task-oriented status, bounded observation metadata, read-only CLI reconciliation, writer diagnostics and finding ledger. | Project/workstream/session view from chat; distinguish observations from inferred and stale state; expose dependency, approval and recovery causes. |
| 5.11 Authority | AH-005, AH-009–010, AH-015–016 / V-08, V-14–17, V-26–27 | Defective beyond the verified AH-ESC-001/002/003 repairs. Worker evidence can satisfy its own cooperative acceptance. Provisional role and thread ID remain caller claims; normal native queue requires explicit enrollment. | Separate worker claims from protected acceptance. Fence heartbeat, receipt, revocation, canaries and scheduler effects. Validate all authorization failures in J. |
| 5.12 Portability | AH-002, AH-012, AH-020 / V-03, V-21, V-31 | Partial. General Go/SQLite core and nativequeue/scheduler packages. Historical bridge and production records are outside this mission. | Repeat installation, operation and recovery against an isolated arbitrary project, with exact revision review. |

## Operational scenario ledger

| Scenario | Status | Evidence and observed sequence to date | Outstanding demonstration / intervention |
|---|---|---|---|
| A Initialize | Partial | Prior disposable CLI bootstrap → native MCP discovery, in STATE. | One coordinator chat → objective → provision or attach → assign → run. Earlier flow required shell bootstrap and session binding. |
| B Parallel workstreams | Pending | Assignment replay and role routing fixtures. | Three concurrent native workstreams with distinct ownership and forward progress. |
| C Dynamic orchestration | Pending | CLI pause fencing fixtures. | Change priorities, add a lane, change capacity and suspend/resume during active native execution from chat. |
| D Continue | Partial | Local continuation → dispatch decision or complete; native scheduler → single coordinator wake. | Multiple task and turn boundaries with eligible work and without an operator wake. |
| E Blocker isolation | Partial | Fixture BLOCKED branch → independent task admitted → continuation selected only the independent READY task. Dependency state survives restart; task status lists prerequisite states. | Report blocker via supported operation, show unaffected native branches continue, and recover on the precise prerequisite. |
| F Worker interruption | Partial | Fixture quarantine → increment generation → return task to READY after explicit recovery. | Native interruption → observation → exact-writer reconciliation → bounded recovery or replacement. |
| G Coordinator replacement | Partial | Read-only reopen and fresh executable MCP call recovered the same project and work states without project/task/session arguments. The disposable authenticated CLI run did not confirm the new MCP read; see R-031. | Fresh native coordinator reconstructs decisions and active work and resumes after authorized identity binding. |
| H Harness restart | Partial | Restart-after-claim and backup/restore fixtures; prior scheduler adapter restart. | Restart during outstanding native work and prove no duplicate effect. |
| I Independent review | Defective | Local evidence gating by kind/outcome/assurance; exact-revision finding fixtures. | Worker claim cannot pass a protected gate; independent reviewer and verifier, integration and durable exact-revision outcome. |
| J Security | Partial | Baseline stale-claim and invalid project/role fixtures. New local regression tests show checkpoint/evidence/acceptance reject a foreign assignment or retired session, and ID-less/null-ID claims leave the task READY. Independent source review covers that bounded repair. | Exercise authenticated caller context for privileged mutations, conflicting work and escalation attempts. Scope model is trusted local. |
| K Exhaustion | Partial | Local unknown-outbox pause and no-blind-resend fixtures. | Runtime-unavailable and budget-limited outcomes with retry accounting and recoverable state. |
| L Sustained run | Pending | Earlier bounded endurance sample does not include this operational mix. | At least 30 lifecycle transitions across real turns, dependency, review, interruption, recovery, completion, intervention log. |
| M Full coordinator workflow | Pending | Earlier steps used internal tools or operator CLI. | Exercise initialize through report in one chat and record any allowed prerequisites/approvals and workflow deficiencies. |

## Next gates

1. Enforce configured capacity and idle worker selection at the claim boundary.
2. Add protected review and complete the native dispatch revocation, receipt and recovery gates.
3. Establish a supported coordinator-specific authority binding and run the connected Desktop recovery probe with native approval.
