# Interface contracts v1

These are product interfaces to implement, not claims about existing Codex or scheduler commands. Exact flags and schema names may be refined by a reviewed compatibility decision; semantics and requirement IDs remain. Use versioned JSON with UTF-8, bounded reads, strict field validation, deterministic ordering, UTC timestamps, and opaque IDs. Reject unknown required-version fields/operations; additive optional fields may be tolerated on read with explicit version support. No arbitrary code or command strings in agent-facing mutation endpoints.

## Common envelope

```
request: { schema_version: 1, request_id: UUID, operation: string,
           project_id: UUID, expected_version: integer|null,
           assignment_id: UUID|null, generation: integer|null,
           payload: object }
response: { schema_version: 1, request_id: UUID, ok: boolean,
            result: object|null, error: {code,message,retryable}|null,
            event_id: UUID|null, state_version: integer|null }
```

Transport supplies its observed caller/session binding separately from payload; supplied role/thread/user fields are assertions, not authentication. For unenrolled or ambiguous callers, deny mutation, permit only explicitly scoped public-to-that-instance diagnostic output. Mutations require expected version where applicable and assignment generation for assignment-owned work. Replaying same `(caller scope, request_id)` and canonical payload returns stored outcome; same key/different payload rejects `CONFLICT`. Use standard JSON canonicalization or hash stored canonical normalized fields; test order-independent equality. Persist idempotency, state transition, event and outbox in a single transaction. Queries may return cursor and bounded results; cursors scoped to operation/project. Never return other project data by default.

### Error codes

`INVALID_ARGUMENT`, `UNSUPPORTED_VERSION`, `NOT_ENROLLED`, `FORBIDDEN`, `NOT_FOUND`, `CONFLICT`, `STALE_GENERATION`, `STALE_VERSION`, `DEPENDENCY_UNMET`, `BUDGET_EXHAUSTED`, `CAPABILITY_UNVERIFIED`, `EVIDENCE_GAP`, `UNKNOWN_OUTCOME`, `UNAVAILABLE`, `RESOURCE_LIMIT`, `INTERNAL`. `retryable` true only if the operation was definitively not applied or replay is idempotent under the same request ID. A lost reply does not prove non-effect. Error messages redact credentials and private payloads. CLI exit 0 indicates successful command/record read, not acceptance or native delivery. Distinguish a blocked task from transport failure in result data.

## CLI (minimum surface by milestone)

| Command | Semantics |
|---|---|
| `agent-harness doctor --json` | Read-only environment/capability status; never print secrets |
| `agent-harness serve --instance lab` | Foreground local runtime, single instance lock; no network listener |
| `agent-harness status --project <id> --json` | Compact mission/task/session/delivery/evidence-gap snapshot |
| `agent-harness project register --config <file>` | Local operator-controlled registration; verify roots, policy and uniqueness; no global enrollment |
| `agent-harness mission admit --file <file>` | Validate explicit contract, dependency DAG, finite grants and budgets; no authority inferred from file alone |
| `agent-harness task admit --project <id> --objective <text> --gate <id> --confirm` | Admit a standalone task or use `--mission <id>` to append to an existing open mission. Repeat `--depends-on <task-id>` for existing tasks in that mission. The task remains PENDING until all prerequisites are accepted. |
| `agent-harness task block|unblock --project <id> --task <id> --expected-version <version> --confirm` | Block an unassigned task with a cause, detail and unblock condition. Unblock on recorded resolution and evaluate the current prerequisites. |
| `agent-harness task prioritize --project <id> --task <id> --expected-version <version> --priority <number> --confirm` | Change a pending or ready task's priority. Higher priorities are selected first among eligible work. |
| `agent-harness policy get --project <id>` | Read configured concurrency and policy version. |
| `agent-harness policy set-concurrency --project <id> --expected-version <version> --limit <1-4> --confirm` | Change the limit for future assignment claims. A lower limit preserves existing owners. |
| `agent-harness coordinator status|enable|revoke --project-root <path>` | Inspect, issue, or revoke explicit delegation. Enable takes one existing mission, a concurrency ceiling, the current grant version, and confirmation. Revoke takes the current grant version and confirmation. |
| `agent-harness session native-status --project-root <path> --session <uuid> --socket <path>` | Read exact native thread and Goal state through an explicitly supplied local socket. Require project enrollment and matching runtime workspace. |
| `agent-harness session enroll ...` | Explicit operator enrollment of observed native session and allowed role; reconcile actual runtime identity before use |
| `session_register` | Cooperative provisional session/role registration; never authenticates identity or grants production trust |
| `agent-harness reconcile --project <id> --trigger <id>` | Bounded idempotent pass; no new grant; manual or verified scheduler-triggered |
| `agent-harness task recover ... --confirm` | Explicit recovery of a confirmed-stopped stale assignment. Quarantine the current owner and increment the task version. Cooperative-only work becomes READY. Native work with prior delivery remains BLOCKED pending specific repair evidence. |
| `agent-harness task archive-interrupted-writer --project-root <root> --outbox <id> --turn <id> --confirm-exclusive-runtime-custody` | Operator recovery for an exact quarantined managed writer. Requires paused dispatch, a settled directive and an observed interrupted turn. Verifies the pinned private runtime and exact terminal activity before archive, then independently reads back archive and the same interrupted turn. Replays the same reservation after lost response. Retains the workspace, assignment and delivery history. |
| `agent-harness task repair-native ... --confirm` | Authorize one new assignment generation for an exact quarantined, native-routed task under paused dispatch. Requires installed project, current task version, prior generation and directive ID, a settled directive and an operator disposition. A managed worktree writer must first have a verified repair archive for that directive. Replay reads the same authorization. Dispatch, prior delivery history and the acceptance gate are independently controlled. |
| `agent-harness task admit-artifact --project-root <root> --objective <text> --path <Git-path> --sha256 <digest> --confirm` | Admit a task with an immutable `COMMITTED_ARTIFACT` policy for one exact repository-relative path and expected raw SHA-256. Supports the usual mission, role and prerequisites. |
| `agent-harness task prepare-artifact --project-root <root> --task <id> --expected-version <version> --base <HEAD> --git <absolute-exe> --confirm` | Operator-only preparation for a quiescent writer’s current handoff. Reads the admitted file and checks its exact bytes. Creates a one-path candidate in the local Git object store and returns its ID. The command leaves refs and the normal index unchanged and grants no acceptance or dispatch authority. |
| `task prepare-artifact ... --workspace <id>` | Capture the current handoff’s admitted bytes from a locked managed worktree at its pinned base. The operator attests source custody. Preserve the exact one-file candidate under the workspace’s dedicated local ref and record task, assignment, generation and digest. Replay the original inputs after interrupted confirmation. |
| `workspace retire --id <workspace-id> --git <absolute-exe> --confirm` | For an archived managed writer's used worktree, requires the exact accepted preserved capture, a matching direct candidate ref, original index and administrative state, and a bounded inventory of all files and their verified local Git blobs. Retains the candidate and history. Use `workspace reconcile` for an interrupted removal. |
| `agent-harness workspace prepare --project-root <root> --workspace-root <local-dir> --mission <id> --request-id <stable-id> --base <revision> --git <absolute-exe> --confirm` | On Windows, reserve and create a pinned detached Git worktree for a never-assigned workspace. Supports optional `--workstream`. Exact repeat recovers the existing workspace. |
| `agent-harness workspace list --project-root <root>` | Read up to 32 outstanding workspaces with quarantine/retry first, with a truncation indicator. |
| `agent-harness workspace preserve-candidate --project-root <root> --id <workspace> --revision <detached-HEAD> --git <absolute-exe> --confirm` | Pin one exact descendant commit to the workspace’s local `refs/agent-harness/candidates/<id>`. Record intent before writing the ref and independently confirm the direct ref. Repeat exact inputs after a lost reply. Candidate preservation carries no acceptance, merge, remote mutation or cleanup authority. |
| `integration prepare --mission <id> --request-id <id> --left <workspace> [--right <workspace>] --target <ref> --base <oid> --confirm` | One or two exact preserved workspaces of the same mission and pinned target base. For one input, preserves the existing descendant commit under a durable Harness ref. For two inputs, uses installed Git to detect conflict or construct a combined commit under that ref. Repeat the preparation request to recover an interrupted finalization. |
| `integration verify --id <id> --revision <oid> --evidence <reference> --pass|--fail --confirm` | Record an operator-attested independent check of the exact combined commit. A failing check is retained as rejected. A passing check requires the target to remain at its pinned base. |
| `integration check --id <id> --revision <oid> --codex <absolute-exe> --recipe-exe <absolute-exe> --recipe-exe-sha256 <digest> --recipe-arg <arg> --snapshot-root <directory> --confirm --confirm-snapshot-custody` | Run an operator-approved trusted local verifier in an unsigned Windows MXC App Server. The read-only recipe receives the exact candidate as `AGENT_HARNESS_CHECK_SNAPSHOT`. Exit 0 passes, `--failure-exit-code` denotes a semantic failure, and other outcomes leave the candidate ready. Stores the exact revision, recipe and executable digests, terminal exit and elapsed time atomically with the verdict. |
| `integration reconcile-check --id <id> --revision <oid> --confirm --confirm-check-quiescence` | Clear the exact unresolved check after operator-attested runtime quiescence and independently observed absence of the recorded snapshot. Leaves candidate verdict and evidence unchanged. |
| `integration promote --id <id> --target <ref> --base <oid> --revision <oid> --confirm --confirm-exclusive-git-custody` | Conditional local promotion to an unchecked-out `refs/heads/agent-harness/<name>` branch only. Requires independent verification. A pending effect at the original base can be disposed through explicit `integration abandon-promotion` with the same exact identities and an evidence reference. |
| `agent-harness workspace preview\|retire\|reconcile --project-root <root> --id <workspace> --git <absolute-exe>` | Inspect, retire, or reconcile one durable workspace. Retirement and destructive retry require a current `--confirm` as the operator’s attestation of exclusive Harness custody. Reconciliation can record an already-observed removal without it. |
| `agent-harness task verify-artifact --project-root <root> --task <id> --expected-version <version> --revision <HEAD> --git <absolute-exe> --confirm` | Observe the regular blob at the admitted path using the approved local Git executable. Accept the current handoff and release dependent work only if the immutable digest and current acceptance checks pass. |
| `agent-harness task writer-status ...` | Read-only assignment writer identity/process correlation; missing or stale identity remains UNKNOWN and never authorizes recovery |
| `agent-harness outbox reconcile ... --confirm` | Explicit operator disposition for an unresolved effect. Records `RECONCILED_UNKNOWN` and preserves its prior state. The disposition supplies neither a delivery receipt nor native repair clearance. |
| `agent-harness hook <event>` | Read documented hook input from stdin, bounded parse, validate and emit event; return native documented response shape; no arbitrary command execution |
| `agent-harness mcp --project <id>` | stdio MCP server with local IPC client; scoped to explicit project, no TCP |
| `agent-harness backup/restore ...` | Explicit local operator workflow, verify backup and dry-run restore; destructive restore requires authorization |
| `agent-harness scheduler inspect` | Report discovered adapter capability, schedules created by this instance only; no live job mutation |

`doctor` and `status` must not start threads or perform side effects beyond unavoidable local diagnostics. Host config generation is a preview; do not automatically install hooks/plugins or alter active config. Implement only commands needed by a milestone; later commands may be absent rather than stubbed as working.

## Agent-facing MCP tools

Use protocol-compatible names such as `mission_get` (not arbitrary punctuation) and verify actual installed MCP naming. Minimal first slice: status, mission_get, task_get, task_checkpoint, evidence_submit, acceptance_evaluate, blocker_report. The bounded `mission_continue` tool evaluates one durable continuation decision and is idempotent by request ID; it never creates work or retries unknown delivery. Other tools introduced only when their milestone requires them. MCP responses bounded and typed. Mutation methods validate scope/generation and grant; explicit operator enrollment/admission/policy changes are not exposed as agent tools.

| Tool | Effect | Input and output semantics |
|---|---|---|
| `project_status` | Read | No arguments. Uses the MCP instance's configured project. Returns bounded mission, task, live assignment, registration and recent task event summaries, plus task counts and local dispatch mode. Each list reports row/byte truncation and records flag omitted oversized fields. Registration and assignment fields describe stored state. Shared MCP omits native session and assignment IDs. |
| `coordinator_context` | Read, delegated connection | No arguments. Returns the configured project and mission, grant version, ceiling and current availability, including a bounded summary of that mission’s outstanding workspaces. |
| `coordinator_provision_workspace_writer` | Mutate, explicit managed-worktree grant | Stable request ID, workspace ID, task ID, and expected task version. Reserves one worktree and one task before native provisioning. Only a confirmed persistent native identity can route the one assignment. Exact replay reads the existing reservation. |
| `coordinator_task_admit` | Mutate, delegated connection | Bounded objective, required gate, role, request ID and optional same-mission prerequisites. Validates the current grant. Identical replay returns the original task under a current grant for that mission. |
| `coordinator_set_concurrency` | Mutate, delegated connection | Expected policy version and limit within the current grant ceiling. Applies to future assignments. |
| `coordinator_reconcile` | Mutate, explicit native delegation | Request ID. With verified ACTIVE activation, select and submit at most one eligible directive within the granted mission. Replay an interrupted linked request to recover its exact persisted delivery state without another submission. `coordinator_context` lists up to eight linked unfinished requests for the current project, mission, and enrolled coordinator session, including prior grant versions for that same binding. |
| `coordinator_fill_capacity` | Mutate, explicit managed-worktree native delegation | Stable request ID and maximum slots within the grant ceiling. Recheck authority, mission state, and assignment capacity per slot. Each slot has its own durable decision and outbox. Exact same-grant replay resumes interrupted bookkeeping without resending linked attempts. `coordinator_context` lists up to eight unfinished capacity requests for that grant. |
| `coordinator_set_mission_paused` | Mutate, explicit native delegation | Current mission version and `paused` boolean. Pause fences new claims and prelaunch retries for the granted mission. Active turns and existing assignments retain ownership. Resume allows fresh reconciliation subject to the instance fence. |
| `coordinator_worker_dispatch_hold` | Read, explicit private dispatch delegation | Current provisioning reservation ID for an enrolled reviewer or the grant's isolated writer. Returns durable hold state and version. |
| `coordinator_set_worker_dispatch_hold` | Mutate, explicit private dispatch delegation | Reservation ID, expected hold version and `held` boolean. A hold fences fresh claims and prelaunch retries without changing current assignment ownership or native execution. |
| `coordinator_retire_reviewer` | Mutate, explicit private runtime delegation | Reservation ID from the current grant. Requires the exact idle reviewer, paused or absent Goal, confirmed latest-turn disposition, and settled assignment and native effects. Records Harness enrollment retirement once. Codex retains the native chat. |
| `coordinator_retire_unused_writer` | Mutate, explicit writable grant or archive recovery grant | Provisioning reservation ID. A writable dispatch grant can archive its exact writer with no assignment or turn history. A replacement grant can read back a pending archive discovered in `coordinator_context` for the original profile and socket. Only verified archive releases the checkout. Recovery never submits a native archive. |
| `coordinator_interrupt_writer` | Mutate, explicit writer interruption grant | Provisioning reservation ID, exact native turn ID and stable request ID. Requires the current assigned writer, its checkout fence or exact managed worktree assignment, bound private runtime and a paused or absent Goal. Replay reads the stored result. Interruption preserves assignment, receipt and checkout state. Unresolved managed writer interruption prevents acceptance of that assignment until disposition. |
| `coordinator_pause_managed_writer_goal` | Mutate, explicit managed Goal pause grant | The current assigned worktree writer's provisioning reservation ID and a stable request ID. Verifies the bound private profile and workspace before pausing an existing Goal, preserving its objective and budget. Active turn and assignment state are independent. Replay reads the stored result. An unresolved write requires operator reconciliation before interruption or acceptance. |
| `coordinator_workspace_cleanup_preview` | Read, scoped mission with approved artifact Git | One workspace ID. Returns the recorded state, version, retry status and a point-in-time disposition. Native writer obligations take precedence over physical inspection. A clean preview requires separate custody confirmation before removal. |
| `coordinator_workspace_capture_artifact` | Mutate, explicit managed workspace capture under exclusive private runtime custody | Takes the workspace ID, task ID and exact handoff `expected_version`. Requires the settled combined native handoff and quiescent current managed writer for a fresh capture. Preserves the pinned file under a separate Git ref. A current scoped grant can recover an exact existing ref, including after acceptance. |
| `coordinator_integration_candidates` | Read, scoped mission | Lists up to 16 durable integration candidate records with exact revisions and historical dispositions. Current target freshness is unobserved in this inventory. |
| `coordinator_integration_inputs` | Read, open mission with explicit integration delegation | Takes no arguments. Observes the exact delegated Git target and lists up to 16 recorded preserved workspace revisions on that base. Preparation independently verifies the selected refs and ancestry. |
| `coordinator_integration_prepare` | Mutate, open mission with explicit `--integration-target` and approved artifact Git | Takes a stable `request_id`, `left_workspace_id`, optional `right_workspace_id`, and full `target_revision`. Each workspace must belong to the delegated mission and have a preserved candidate on that base. Preserves the exact single revision or records the two-input merge result. Preparation grants no verification or promotion authority. |
| `coordinator_integration_check` | Mutate, explicit `--integration-recipe` and snapshot custody on the scoped target | Takes `candidate_id` and full `candidate_revision`. Runs the exact approved read-only recipe and returns its structured evidence. Replays recorded evidence for the same recipe digest. An unresolved runtime or cleanup fences further checks until reconciled. |
| `coordinator_integration_accept` | Mutate, explicit `--allow-integration-acceptance` on the scoped target | Takes `candidate_id` and full `candidate_revision`. Requires a recorded operator promotion and every pending captured handoff. Verifies the exact pinned files in the promoted revision. Records the acceptances, their link to integration verification, and dependent eligibility atomically. A single input returns only `left_evidence_id`. Exact replay returns historical evidence. |
| `coordinator_integration_accept_and_continue` | Mutate, integration acceptance plus managed native dispatch | Takes the same exact candidate ID and revision. Reserves one bounded capacity batch atomically with the acceptances. Returns acceptance separately from dispatch readback. Replaying only acceptance cannot add a missing reservation, and replacement grants do not inherit dispatch authority. |
| `coordinator_workspace_cleanup` | Mutate, explicit workspace cleanup and exclusive custody grant | One workspace ID and current version. Requires the exact archived writer and independently accepted preserved artifact. The standing grant permits the first removal and readback of observed absence. Renew custody through the operator path before another destructive attempt. |
| `coordinator_retire_completed_managed_writer` | Mutate, explicit private runtime custody and archive grant. Readback under a matching recovery-only grant. | Provisioning reservation ID. Fresh archive requires the current accepted and released assignment, exact combined handoff, and idle native readback with terminal turn and empty pending activity checks. A reserved archive can be read back after interruption or grant replacement. The workspace, evidence, assignment, and receipt remain retained. |
| `mission_get` | Read | project/mission ID -> versioned contract, constraints, concise state |
| `task_get` | Read | task ID -> gates, ownership, checkpoint, blockers |
| `status_get` | Read | project ID -> compact status and confidence |
| `task_claim` | Mutate | task + expected version + cooperative session binding -> assignment/generation, or conflict. Private-native reviewer tasks and provisioned native reviewer identities require delegated dispatch for fresh claims. |
| `task_delivery_status` | Read | Exact live assignment, session, generation and outbox binding → delivery state and queued ID when available. |
| `task_delivery_ack` | Mutate | Exact project/task/assignment/generation/session/outbox/queued-message IDs, bounded receipt digest, and request ID → `DELIVERED` from `SUBMITTED_UNKNOWN` or legacy `DELIVERED_UNKNOWN`. Identical requests replay. |
| `task_complete_native_handoff` | Mutate | Exact project/task/assignment/generation/session/outbox/queued-message IDs, receipt digest, checkpoint and worker evidence. One transaction records the cooperative receipt, moves the task to `VERIFYING` and records `WORKER/CLAIM` evidence. Exact replay reads the same result while the current binding remains authorized. Existing callers may still use separate receipt, checkpoint and evidence calls. |
| `task_writer_heartbeat` | Mutate | assignment/generation/session + local MCP runtime identity -> bounded last-seen writer record; never grants takeover or proves another writer stopped |
| `task_checkpoint` | Mutate | assignment/generation + snapshot/evidence/remaining gates/next action -> checkpoint ID |
| `task_handoff` | Mutate | assignment/generation + revision + checkpoint -> transition to verifying, release cooperative writer ownership |
| `evidence_submit` | Mutate | assignment binding and bounded report -> evidence ID and stored assurance. A native-directed worker submission has `CLAIM` assurance. |
| `evidence_verify` | Read/verify | evidence ID -> digest/provenance check and limitations; no execution of artifacts |
| `coordinator_verify_artifact` | Verify and accept | Current task ID and expected version, plus optional full Git revision. The active mission's explicit artifact grant enables this tool. `coordinator_context` lists up to 16 eligible handoffs for that grant and marks truncation. Status is `PENDING`, `NONE` when no eligible target exists, or `UNKNOWN` when the read cannot be confirmed. The installed repository, Git executable and immutable task policy supply the other inputs. |
| `coordinator_verify_and_continue` | Verify, accept and dispatch eligible work | Current handoff task ID and version, optional full Git revision. Requires both artifact verification and native dispatch authority. Acceptance records continuation intent in the same transaction. New managed workspace acceptances fill a bounded batch within the existing grant. Earlier intents keep their original single-dispatch behavior. Repeat the original inputs under the same grant after an uncertain response. Dispatch remains subject to activation, capacity and native policy. |
| `finding_record` | Mutate | stable source/revision, invariant, impact, confidence, proof -> finding ID |
| `finding_disposition` | Mutate | expected version, evidence, disposition -> allowed transition, provenance |
| `knowledge_query` | Read | bounded scoped terms -> validated facts/decisions/hypotheses with evidence IDs; no semantic promotion |
| `knowledge_propose` | Mutate | type, scope, source and confidence -> proposed record, not established fact |
| `acceptance_evaluate` | Read/evaluate | Report current assignment state, or request cooperative acceptance. Native-directed work requires a separate verifier. Relevant P0/P1 findings gate acceptance and dependent release. |
| `blocker_report` | Mutate | missing prerequisite, exact unblock trigger, owner, proposed action -> state/event |
| `budget_status` | Read | mission/task -> reserved/consumed/remaining and unknown metering |
| `reconcile_request` | Mutate | valid trigger ID (or explicit manual request) -> bounded pass; never creates new scope |

No arbitrary `session_message` or general scheduler creation tool in v1. Delivery is generated from admitted tasks and templated directives by the engine, targeting pre-enrolled sessions. No generic shell execution, Git write, HTTP fetch or arbitrary file access endpoint. Evidence submissions reference only allowlisted task artifact roots, with canonicalization and file-size checks; preferably upload/capture bounded bytes through a specific trusted collector, not caller-controlled absolute paths. A same-user shell can bypass cooperative tools; document the limitation.

## Hook event normalization

Minimum fields: schema version, instance ID, project/session IDs (when enrolled), native event name, turn ID/tool-use ID/agent ID (when available), received time, source version, dedupe key, redaction status, bounded payload metadata. Prefer native correlation ID when available; otherwise use a stable hash of semantic identifiers and documented payload fields, acknowledging collision/duplicate ambiguity. Do not dedupe distinct repeated calls solely by tool name/arguments. Model request events may have no unique attempt identity; record coverage/approximation, not fabricated exact counts. Unknown events are accepted only as limited metadata with an unsupported flag; they never trigger authority changes.

### Directive envelope (text transported through native Codex)

```
AGENT-HARNESS v1
kind=TASK_DIRECTIVE
id=<delivery/directive UUID>
project=<UUID>
mission=<UUID>
task=<UUID>
assignment=<UUID>
generation=<integer>
policy_version=<integer>
expires_at=<UTC timestamp>
objective=<bounded plain text from admitted contract>
next=retrieve current task contract through Agent Harness; validate generation before acting
```

No secret, arbitrary external command, or full evidence payload. Recipient verifies current assignment/grant/version, then acknowledges via an enrolled tool if supported. Stale, expired, duplicate or mismatched directive -> no execution; record disposition. A scheduler wake directive contains only trigger ID and instruction to reconcile, not a task grant.

## Limits (initial defaults, adjustable only by approved config)

- IPC/MCP request body <= 256 KiB; hook input <= 1 MiB, parse bounded; metadata fields <= 8 KiB; query page <= 50 records. Truncated/oversize observations explicitly marked; required evidence not silently accepted.
- Artifact <= 16 MiB each, 64 MiB per task, instance soft cap 1 GiB; stop capture at limit, report missing evidence, never silently retain unbounded output. No whole transcript ingest by default.
- Automatic context capsule <= 4 KiB UTF-8; detailed evidence on demand. Do not estimate tokens as measured context occupancy.
- One active writer per task/workspace/branch, default two concurrent assignments per project and four instance-wide, one reconciliation pass per project, maximum 10 actions per pass. Default one delivery attempt plus one proven-non-effect retry. Default one stop-hook continuation per turn, two per task; max three repair rounds with explicit third-round justification. No unlimited budgets.
- Default native command timeout 15 s, hook target <= 250 ms p95 on test host with hard bound 2 s or lower native limit, IPC request 2 s (normal), long operations outside hook path. Set native timeout seconds according to documented version. Timeouts on external mutations are UNKNOWN. Limits are proposals to validate on CMDCNTR, not measured current performance.
