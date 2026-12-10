# Steering amendment reconciliation

Baseline `1b135e0`, Go 1.27.4, Git 2.52.0.windows.1, installed Windows Codex 0.174.0-alpha.17. NC-52 reached a native approval or input wait after one signed-in queue acknowledgement. An anonymous App Server proved the subsequent handoff and verification path with fixture inputs. Existing Desktop planning and status evidence carries forward. Productive Desktop and supported recurring wake are still open.

| Current constraint | What it protects | Dependency for changing it |
|---|---|---|
| Writable grant ceiling one and one project checkout fence in `coordinator_control.go` and `writable_worker.go` | Same-location read/write interference and uncertain writer activity | Prove independent worktree identity, native write boundaries and a generation-bound fence per workspace. Keep the old fence for the old route. |
| Writer provisioning and inspection in `activation/provision.go` bind to the project root | Exact native cwd/profile and sandbox | Bind the observed workspace to the reservation and recheck the same path and runtime at each native effect. Protect shared Git metadata and the primary checkout separately. |
| Existing project assignments prevent writable allocation and new routes exclude peers while a project fence exists | An assignment may still use the shared primary checkout | Identify the exact workspace used by each assignment. Unknown legacy ownership keeps its existing checkout exclusion. |
| Unresolved provisioning blocks fresh attempts for a whole mission in `native_worker.go` | Unknown thread or effect and expensive repeated attempts | Reserve one known workspace and runtime route before starting a thread. Keep bounded attempt accounting and quarantine just that scope when independent peers can be proven safe. |
| One current project coordinator grant contains one mission ID | Exact scope and revocation | Represent explicitly delegated mission sets before permitting cross-mission writes. Recover from durable state and enforce scope per operation. |
| Six normalized built-in roles in `core.go` and native worker provisioning selects two | Roles currently carry enforced eligibility | Separate a versioned definition from role authority. Map definitions onto approved capabilities and keep legacy role routing. |
| Instance cap four and project default two in `dispatch_capacity.go` | Future claim throughput and overload guard | Add authorized scoped ceilings and accounting, retaining conservative defaults and one writer at each location. |
| Coordinator reconcile produces one durable continuation; lower-level multi-dispatch loop stops after uncertain submission | Replay plus exact effect correlation | Give each reserved effect independent durable identity and fencing. Fill capacity with a bounded repeat only after independent paths can be selected safely. |
| Dispatch lock includes native inspection, provisioning and queue calls | Pause, revoke and send cannot cross without a recorded effect | Move read-only planning outside the lock after rechecking version. A shorter send fence requires a committed send attempt and acknowledgement or explicit uncertainty. |
| Committed-artifact gate observes installed project HEAD; candidate preparation uses a local isolated index | Immutable independent evidence and Git effects kept separate from acceptance | Preserve exact worktree candidates under Harness-owned refs and verify a combined revision against a pinned integration target before authorized conditional promotion. |
| Used writers have no general retirement path; unused archive only | Reconciliation of reusable native sessions and outstanding effects | Prove writer quiescence and unresolved-effect clearance, preserve all required output, then reconcile exact runtime and physical cleanup. |
| Scheduler default route does not see the private worker-control socket in NC-51 | Wake authority and correct coordinator routing | Confirm a compatible existing-scheduler invocation can reach the exact coordinator. Keep deterministic reconciliation bounded and manual while the supported route is unavailable. |

## Dependency order

1. Durable workspace reservation and exact Git registration → clean never-assigned retirement with restart reconciliation.
2. Worktree sandbox probes → assignment and runtime binding → scoped ownership and independent route selection.
3. Durable deliverable and candidate references → used-writer retirement and cleanup → integrated acceptance.
4. Per-effect dispatch reservations and scoped capacity → recurring bounded capacity filling → productive concurrency.
5. Validated versioned agent/team/workflow definitions → durable task DAGs and cross-team handoffs → complete coordinator workflow.
6. Measure actual runtime use and workspace obligations throughout. Validate productive concurrency, Windows cleanup faults and endurance separately from fixtures.

Git worktrees share objects, most refs and configuration. Treat checkout contents, hooks, ignored files, submodules, reparse points and local Codex configuration as inputs to the isolation decision. Harness-controlled Git operations should use bounded commands with fixed effects. [Git worktree](https://git-scm.com/docs/git-worktree) · [Git update-ref](https://git-scm.com/docs/git-update-ref) · [Codex App Server](https://developers.openai.com/codex/app-server)

### NC-53 — Installed MXC linked-worktree probe

`python scripts/probe-native-control.py --verify-linked-worktrees --sandbox-backend mxc` ran against installed Windows Codex 0.174.0-alpha.17, with two detached Git worktrees and an anonymous private profile. The runtime reported ready and retained a paused Goal. An inert write succeeded in the selected worker’s directory through both App Server and the sandbox CLI. Attempts to write to its peer, the primary checkout, shared Git metadata, refs and objects, the selected worker’s Git administrative directory, Harness state and the temporary parent were denied. Git staging exited 128 at the index lock and the existing linked index was byte-identical afterward. No model turn ran, no approval was answered, and the probe exited 0 and removed its disposable root. This covers selected command execution destinations for one native worker. Actual concurrent productive model writes, profile isolation and repository configuration trust still require proof. [Native trace](../../lab/codex-native-validation-20261209/linked-worktrees-mxc-final.json)

### NC-54 — Two native worktree bindings and queue receipts

Windows Codex 0.174.0-alpha.17 ran `go test ./internal/activation -run '^TestProductiveHarnessTask$' -count=1 -v` with anonymous preflight and `AGENT_HARNESS_PRODUCTIVE_MCP_RECOVERY=workspace-writers`. The starting source was `8cd95d0` with the workspace routing changes. Build SHA-256 was `78655356a22a110cb3e77e368a2746915d56c59fcdc541090b3c17ea8026517a`. The empty private profile received the exact two-tool worker declaration before its App Server launched. Activation and canaries were fixtures. The isolated native coordinator MCP provisioned two paused persistent MXC writers, recovered their original provisioning requests, changed the first task's priority, and preserved its original replay identity. Dispatch checked exact worktree metadata, sandbox and handoff tool catalog before each native queue effect.

| Worker | Worktree | Queue acknowledgement |
|---|---|---|
| `01a25daf-c919-7312-9031-7906c5b2c619` | `2f28f5a5-8298-4401-bf87-ee35b8f79a4f` | `01a25daf-d551-7bd2-8e72-01d1df4d9f62` |
| `01a25daf-d0d9-7f41-8740-f75d0277e52e` | `842770bc-5a7c-4f40-a695-cd8cc5e1ff43` | `01a25daf-d6dd-79c3-a15e-9efe036c40b8` |

The wrong writer could not claim the peer task, and retirement was denied while the writer obligation remained. The probe exited 0 in 7.22 seconds and removed the owned lab. It used no signed-in inference or native approvals. Queues remain unconfirmed deliveries. A separate SQLite test confirmed an unknown provision blocks just its task/worktree, while an independent peer remains eligible. It also refused primary checkout allocation and stale dispatch after grant rotation. [Trace](../../lab/codex-native-validation-20261209/workspace-writers-native-final.log)

### NC-55 — Bounded native capacity recovery

Windows Codex 0.174.0-alpha.17 ran the anonymous workspace-writers probe from base `9ca1e05` with the capacity changes. Harness SHA-256 `6aa85fd801f5ad60235642e11fb5526f048dcfe88b9fe60706611f00e4162827`. One capacity request of two slots received queue `01a25db7-18bd-7b61-862f-cb0aeea81809` before an injected SQLite trigger prevented recording the outer slot. The batch returned an error. A separate read confirmed one live assignment and one acknowledged queue. Coordinator context listed the unfinished batch. Repeating the same request recovered the first receipt and added just queue `01a25db7-1a41-78a1-9634-c9acec074e75` for the independent writer. Exact replay was stable and a new request stopped at the occupied capacity.

The probe exited 0 in 7.14 seconds and cleaned up its disposable instance. Native dispatch and catalog checks were installed runtime operations, while activation was a fixture. It consumed no model turns or native approvals. Queue acknowledgement establishes submission, with worker delivery and productive work outstanding. [Trace](../../lab/codex-native-validation-20261209/capacity-fill-native-recovery.log)

### NC-56 — Exact managed writer interruption

Windows Codex 0.174.0-alpha.17 ran the anonymous workspace-writers probe against `ad0d199` with the interruption changes. Harness build SHA-256 `3e89dd4be90e4da1caa7af59c7fb77652e79c75c89cc9fd58f27226909624dbf`. The fixture opened two routed assignments, then activated an inert Goal on writer `01a25dbc-bed6-7f21-b3f9-b6f0ac366c2f` and paused the Goal through App Server after observing turn `01a25dbc-cde9-7220-96cc-338d7a038f44` in progress. It changed only the disposable worktree's administrative HEAD. Dispatch validation rejected the drift. The coordinator MCP interrupted that exact turn and replayed the observed result. Independent peer inspection returned the original state. SQLite still showed both original assignments and queue receipts.

The test exited 0 in 9.439 seconds, restored the fixture HEAD and cleaned up its disposable instance. There was no signed-in inference, native approval or operator intervention. The SQLite regression `TestWorkspaceWriterUncertaintyAndGrantRotationFence` also checked exact assignment binding and rejection of that assignment's acceptance while the native callback was in flight. Its unrelated assignment could be accepted during the callback. Productive interruption recovery is still open. [Local trace](../../lab/codex-native-validation-20261209/workspace-writer-interrupt-native.log) · [Codex turn interruption](https://learn.chatgpt.com/docs/app-server#interrupt-a-turn)

### NC-57 — Pause a managed writer Goal through coordinator MCP

On Windows Codex 0.174.0-alpha.17, the anonymous workspace-writers probe based on `46aed74` confirmed the managed writer Goal pause through the scoped coordinator MCP. After two separate queue acknowledgements and a fixture Goal activation, the tool paused writer `01a25dc3-49cd-7833-b417-a5c02a1d251b` and replayed the same result. Its turn `01a25dc3-5582-77d3-9f56-c304daf3fbeb` remained active until the separate exact interruption. Both receipts, both assignments and native peer observation were preserved. The probe exited 0 in 7.296 seconds, restored the fixture Git metadata and cleaned up its disposable instance. It used no signed-in inference, native approval or human intervention. Harness build SHA-256 `08b912837fe0c86df8a449ff1548bdb4137fd329aae0305b342f04f3571011be`.

Separate SQLite regressions verified the operator-event requirement in route selection and managed acceptance, including a real cooperative claim with a colliding idempotency key. An audited prior-format disposition still replays. The installed runtime probe demonstrates the normal pause and stop path. Uncertain runtime writes and authority collisions were exercised in database fixtures. [Local trace](../../lab/codex-native-validation-20261209/workspace-writer-goal-pause-native.log)
