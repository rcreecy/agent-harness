# Operations and mobile workflow

## Install and operate in controlled phases

1. Work in `C:\dev\agent-harness` only; do not create a remote or modify existing source trees. Build/test locally, using pinned toolchain and dependencies. Use a disposable project and a separate private runtime instance named `lab`.
2. Run `doctor` and review the manual mode and scheduler status. Open the disposable project under the existing interactive user. Codex starts the project-local Harness subprocess over stdio when it loads the MCP declaration. Verify the project status and private state before proceeding.
3. Register a disposable repository and enroll only disposable native Desktop threads. Generate project-scoped hook and MCP configuration as preview; install/trust only within authorized disposable project, and require the user to approve native trust/permission prompts. Do not merge into global `~/.codex` configuration or disrupt other projects.
4. Use a synthetic mission with a small deterministic feature and local tests. Start, inspect and hand off through connected Codex Desktop. Record the observed operations, approvals and limitations. Agent Harness uses project-local stdio for this workflow.
5. Enable native dispatch and scheduler adapter only after their capability gates pass. Use namespace isolation, bounded test trigger, observe actual delivery, verify cleanup. No active winbin-mcp threads or scheduler jobs.
6. Run bounded failure-injection and endurance test with inert workloads first. Real unattended Codex runs require explicit usage budget and permission; no unlimited overnight loop. Stop at missing user approval or plan limit.
7. Consider optional user-session startup only after validation and explicit authorization. Do not assume Windows Service Session 0 has Desktop access. Existing scheduler may already have suitable process supervision; review without altering it. Do not add a competing timer; a startup launcher (if separately approved) is not a task scheduler. Document manual startup/recovery before persistence.

## Status contract for iOS

Ask the coordinator to call `project_status` with no arguments and summarize the result. Use `task_get` for a particular task. When the recent task has a recorded hold, the snapshot supplies the cause and release condition. Accepted tasks can include the exact evidence ID and recorded decision assurance. The following example illustrates a mobile summary.

```
Agent Harness | lab | mission M-1 | ACTIVE | observation age 12s
Tasks: ready=1 running=1 verifying=0 waiting=1 blocked=0 accepted=2
Delivery: one unconfirmed; no blind retry
Evidence: two required gates remain; no confirmed P0/P1 findings
Scheduler: VERIFIED in lab; next trigger 21:05Z; expires 21:30Z
Next: T-7 -> review after test evidence; T-8 independent ready
Human action: none
Coverage: hooks partial; independent test required for acceptance
```

When values unknown, report `unknown`; no invented percentages, token cost or uptime. Show exact next action, elapsed/remaining budget where measured, blocked prerequisites, unresolved delivery and capability status. Prefer summary under 2 KiB, details on demand. Native Desktop/mobile remains sole interaction UI in initial scope. User can request pause, status, plan or approve native prompts; any grant change uses an explicit human-controlled procedure, not automatic interpretation of agent text.

## Recurring wake prerequisite

Start a bounded recurring wake only after both activation canaries pass and the current native dispatch grant names the same mission and approved coordinator. Use `activate mission-loop-start --project-root <root> --mission <id> --every-minutes <interval> --duration-hours <lease> --confirm`. New registrations ask the coordinator to check the current grant and reconcile once. Verification and native approvals remain separate operations under their existing authority.

The existing scheduler calls the default `codex queue` route. Before registering a recurring wake, Harness checks that the default local App Server can read the exact loaded coordinator in the current delegated workspace. If that check fails or the scheduler uses a profile override, continue with manual reconciliation. After registration, check that the actual coordinator chat receives the wake and can call `coordinator_context`. The scheduler's `completed_unknown` and `turn_start_unknown` statuses leave chat activity and reconciliation unconfirmed. Use `activate mission-loop-stop --project-root <root> --confirm` to retire the exact recorded registration before replacing the coordinator or rotating a grant. Immediate grant revocation fences Harness mutations. Cancel the external wake separately because it can still reach its original session until cancellation or expiry.

Coordinator replacement checks unanswered wake canaries against the old binding. Exact terminal scheduler status lets replacement proceed without crediting the old wake as successful delivery. A pending or unavailable readback keeps the replacement blocked while that effect is unresolved. Reconcile old task-canary delivery separately. A one-shot wake can remain registered if the scheduler accepted it and the manifest write failed. Preserve the returned registration details for exact readback before enabling another wake.

## Restart and failure runbook

| Condition | Response |
|---|---|
| Service restart | Acquire exclusive instance lock; validate schema and state, reconcile pending external operations, then process eligible events; do not replay ATTEMPTING as new send |
| Codex host/daemon unavailable | The bound MCP reports `NATIVE_RUNTIME_UNAVAILABLE` when it cannot reach the configured socket. Keep existing assignments and reconcile receipt uncertainty. After the authorized runtime returns, replay the original request for readback and use a fresh request to check independent eligible work. |
| Hook or MCP outage | Mark observation gap when detected; native session can continue under native controls; required acceptance remains unresolved until actual evidence recovered |
| Scheduler unavailable | Disable auto wake; keep manual/material-event reconciliation; no duplicate temporal engine |
| Unknown queue/registration/cancel outcome | Inspect actual target/scheduler state, record evidence; if cannot resolve, quarantine and request operator decision |
| Expired assignment/unknown writer | Do not take over; verify thread and Git/workspace ownership; use independent clean workspace only if scope allows and old ownership safely fenced |
| Authority revoked/paused or usage limit | Cancel future eligible triggers where safely verified, invalidate pending directives, stop new dispatch; reconcile in-flight effects; never auto-resume against explicit interruption |
| Database corruption/disk full | Pause service mutations/dispatch; preserve diagnostic copy, no auto-delete; restore validated backup with operator approval |
| Artifact missing or mismatched | Quarantine evidence, invalidate dependent gates, reproduce narrowly if authorized |

Backups use supported consistent SQLite backup mechanism plus artifact manifest; include schema/runtime version, hashes, backup time, last sequence, and verify a restore into a separate disposable state root. Keep backups private. Restore can resurrect stale intent; restored instance begins paused with new instance generation and reconciles external delivery/registration before reactivation. Do not restore over live DB automatically. Default retention proposal: 30 days for nonessential diagnostic metadata, preserve task/acceptance/evidence referenced by active mission, and keep tombstones/dedupe keys for at least the maximum retry/replay horizon. Explicit operator review before deleting referenced artifacts; document measured storage and retention decisions.

### Reconcile and resume an activated instance

To pause new assignments to one reviewer or the isolated implementation worker, ask the coordinator to read `coordinator_worker_dispatch_hold` and apply `coordinator_set_worker_dispatch_hold` at the returned version. Release the hold at its latest version when ready to resume dispatch. An existing assignment keeps its owner, and the hold leaves the native turn, native Goal, and checkout binding in place.

For a writer that has never received an assignment or started a native turn, the current scoped coordinator can call `coordinator_retire_unused_writer` with its reservation. An uncertain archive keeps the checkout fenced and blocks mission completion and instance dispatch resume. The emergency `reconcile` report lists `unresolved_writer_retirement_items` with the exact reservation. Repeat the operation under the original grant to read the same archive attempt.

After coordinator replacement, an operator can issue a recovery-only binding while the instance is paused, including for a completed mission. Enable it with `coordinator enable --project-root <root> --mission <id> --expected-version <grant-version> --max-concurrency 1 --worker-socket <original-socket> --recover-writer-profile <original-profile> --confirm`. This requires a pending archive pinned to that runtime. In the delegated chat, use `coordinator_context` to find `recoverable_writer_retirement` and ask the coordinator to reconcile it. The call only reads native archive state. If it stays unconfirmed, keep the checkout fenced. An archive created before runtime pinning needs an original-grant retry to establish the pin. A used writer needs separate recovery.

When the operator has delegated interruption for the worker's role, the coordinator chat can stop an exact in-progress reviewer or assigned writer turn. Ask it to inspect the worker first and report the native result, delivery and assignment ownership separately. The writer's checkout stays fenced until separate recovery. Leave an uncertain attempt in quarantine for the operator disposition in step 4. The CLI in that step remains available for emergency use.

1. Use `activate pause --project-root <root>`. The instance fences new dispatch before requesting cancellation of its mission wake. If wake cancellation fails, the local fence remains paused and the wake stays recorded for reconciliation. Check the exact native turn and external writer before taking away an assignment. `reconcile --project <id> --artifacts <root>` reads the isolated instance database, including bounded unresolved directive, provisioning and Goal request IDs and the current dispatch generation.
2. Confirm what the native queue or reviewer did. A worker's correlated receipt can advance a confirmed delivery. To dispose of unresolved delivery after assessing its effects, use `outbox reconcile --project <id> --outbox <id> --request-id <id> --reason <observation> --confirm`. For an unresolved reviewer allocation, use `session reconcile-provision --project-root <root> --mission <id> --request-id <original-id> --reason <observation> --confirm`. These dispositions record the unresolved effect as `RECONCILED_UNKNOWN`. Check actual ownership separately before `task recover`.
   A recovered native task remains held on its exact earlier directive. Its blocker records the prior assignment, generation and delivery state. After independently confirming the prior writer and checkout are safe and settling the old directive, use `task repair-native --project-root <root> --task <id> --expected-version <version> --generation <old-generation> --outbox <old-outbox> --request-id <id> --reason <observation> --confirm`. This requires paused instance dispatch and permits one new assignment generation for the task. Its native routing and acceptance requirements remain in effect. Repeat the request ID to read the recorded authorization. Resume dispatch separately and ask the coordinator to reconcile once.
   While an original claim is still intact, an adapter-confirmed `FAILED_DEFINITE` record can allow one `coordinator_retry_prelaunch` on the same directive under a current bound dispatch grant. A spent request ID reads the durable outcome after restart. A crashed retry remains unconfirmed and requires reconciliation.
   Continuations recorded by the current version link their request to the original assignment and directive atomically. If the initial response was lost, the same bound coordinator can recover an unfinished link through `coordinator_context`. A replay with stored `PENDING` records uncertainty about whether Codex received the request. For an older unfinished decision without a link, inspect current ownership and outbox evidence. When the old record also lacks a coordinator binding and no claim occurred, use a new authorized request for eligible work.
3. For a reviewer provisioned by the current grant, `session pause-goal --project-root <root> --session <uuid> --expected-version <grant-version> --request-id <id> --confirm` records a one-shot native request through the bound socket. Optional `--objective` and `--token-budget` amend an inactive reviewer's paused Goal. If the reply is lost, repeat the same ID to read the stored disposition. A pending attempt or an attempted write with an unknown or mismatched outcome blocks new edits and native dispatch to the reviewer. Inspect native state and record disposition with `session reconcile-goal --project-root <root> --mission <id> --session <uuid> --request-id <original-id> --reason <observation> --confirm`. A paused Goal can leave a running turn active.
4. For an enrolled reviewer provisioned under the current grant, check `coordinator_worker_status` or `session native-status` for the exact `latest_turn`. With the Goal paused or absent, use `session interrupt-turn --project-root <root> --session <uuid> --turn <uuid> --expected-version <grant-version> --request-id <id> --confirm`. The operation uses the bound socket. It requires the same turn to still be `inProgress` and reports `OBSERVED` only after exact `interrupted` readback. Repeat the original request to read its durable disposition after a lost response. If the preflight confirmed no write, correct the named prerequisite and inspect again before authorizing a new request. `reconcile` lists unresolved interruption requests. Inspect native turn, tool and writer disposition independently, then use `session reconcile-interrupt --project-root <root> --mission <id> --session <uuid> --turn <uuid> --request-id <original-id> --reason <observation> --confirm` to record the disposition. The same turn remains fenced from resubmission. Assignment recovery still requires its own evidence and authorization.
5. Use `activate resume --project-root <root> --expected-generation <generation> --confirm` once native effects and the previous mission wake are reconciled. Resume requires the enrolled coordinator and both recorded canaries for the current activation cycle. It enables future dispatch and advances the generation. Existing task ownership remains in place. Start a separately approved bounded wake only when the existing scheduler is verified and authorized.

### Approve an independent review

Use `task approve-review` for an `INDEPENDENT_REVIEW` task after independently checking the handing-off worker's evidence, the reviewer's identity, and the review artifact. Supply the exact task version, current evidence ID, distinct enrolled reviewer, exact Git commit, artifact-relative file and SHA-256, approved local Git executable, explanation and `--confirm`. Approval verifies Git HEAD immediately before committing the task transition. The recorded assurance is `OPERATOR_ATTESTED` for that commit and artifact. The operator supplies the provenance and independence judgment. Any subsequent ref movement requires separate integration verification.

### Verify a committed artifact

Use `task admit-artifact` when the operator can pin the expected SHA-256 and Git path before dispatch. To delegate verification for that mission, enable a coordinator grant with `--artifact-git <approved-absolute-git-path>`. After handoff, the coordinator reads the current version with `task_get` and calls `coordinator_verify_artifact`. The operator can also run `task verify-artifact` directly with the installed project root, task, version, exact Git HEAD, approved Git executable and `--confirm`. A successful result records `OBSERVED` evidence for those committed bytes and releases eligible dependents. If verification fails, inspect the stored policy, task state and actual commit before retrying. [Commands](CONTRACTS.md#cli-minimum-surface-by-milestone) · [Evidence scope](EVIDENCE.md#committed-artifact-gate)

If the writer sandbox allows the file write and blocks Git staging, confirm the writer has stopped before running `task prepare-artifact`. The command takes that confirmation from the operator. Review the handoff and supply its current version and exact local HEAD. Use the returned candidate ID to inspect the parent and the one-file diff. Candidate objects are local and eligible for Git pruning while unreferenced. A late error can leave such objects behind. If the change is approved, integrate it through the project’s existing Git process before asking the coordinator to verify the current commit. Candidate preparation and local integration are separate operator actions. [Commands](CONTRACTS.md#cli-minimum-surface-by-milestone) · [Git commit-tree](https://git-scm.com/docs/git-commit-tree)

Workers can read the correlated queue ID using `task_delivery_status` and submit receipt, checkpoint and claim in one `task_complete_native_handoff` call. After a lost reply, repeat the same inputs. This flow uses two MCP calls. Any native prompts are handled through Codex under the existing approval policy. [Worker contract](CONTRACTS.md#agent-facing-mcp-tools)

### Inspect and retire a disposable worktree

The initial Windows workflow covers worktrees that have never been assigned. Supply an existing short, local directory outside the primary checkout and Harness state, an active mission and an exact base commit. Retain the stable request ID so a repeat resolves the original reservation. Use `workspace list` or the granted coordinator chat's `coordinator_context` to find unresolved workspaces.

Preview before retirement. Confirm that the workspace is under exclusive Harness custody and that no external process is writing or will resume writing until cleanup finishes. Git and filesystem checks protect the pinned bytes and administrative state, with conservative quarantine for unexpected content such as checkout conversions. After interruption, run `workspace reconcile` for the original ID. Renew the custody confirmation with `--confirm` before retrying a deletion. Expiry and retry timing confer no deletion authority. The operator owns quarantine disposition in this slice. [Commands](CONTRACTS.md#cli-minimum-surface-by-milestone)

To preserve an exact committed deliverable in a retained disposable worktree, use `workspace preserve-candidate` with the observed detached HEAD and custody confirmation. The resulting local ref keeps the commit reachable even if its checkout disappears. The ref covers committed content. Use the workspace preview and keep changed worktrees for separate preservation and integration. [Git update-ref](https://git-scm.com/docs/git-update-ref)

## Metrics (not goals to optimize at expense of correctness)

- Runnable task stranded past approved reconcile deadline, count and age; denominator eligible tasks.
- Delivery intents, definitive failures, unconfirmed/unknown and duplicate effects (distinct). Time to confirmed observation, not CLI exit.
- Safe recoveries / attempted recovery scenarios; report actual sample size and failure classes.
- Acceptance-to-handoff latency, repair rounds per accepted task, nonblocking remediation ratio, scope expansions.
- Findings verified but unclosed, reopened tasks and escaped P0/P1 defects.
- Human operational interventions per mission/hour of active execution; distinguish human product/authority decisions from routine recovery.
- Hook ingestion coverage/latency, DB/storage growth, outstanding queues, token usage only when native telemetry supplies it.

Baseline prior workflow from actual available data if authorized; otherwise label unknown. Compare in matched lab tasks with fixed objective, policy, model and time budgets where possible; report sample size and confounders. Proposed thresholds in VERIFICATION are acceptance targets, not results or evidence of improvement.
