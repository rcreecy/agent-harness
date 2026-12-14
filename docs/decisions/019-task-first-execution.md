# ADR-019 — Task-first native execution

Accepted product direction, 2026-12-14. Baseline `aff6162bebb4b6f2f04224f498f7e67b5e287130`.

| Disposition | Baseline code and decision |
|---|---|
| Keep | `store/team_workflow.go` and `team_reference.go` provide immutable workflow revisions, DAGs and repair bounds. Keep exact capture, review, integration, promotion and cleanup gates. |
| Adapt | `store/agent_definition.go` and `directive_context.go` supply the profile pin and context. Start with an existing stage pin. Extend ad hoc task selection in R3. |
| Adapt | `store/native_worker.go` and `workspace_native_writers.go` persist launch intent and exclusive task/workspace custody before a native thread exists. Attach immutable fresh context to that reservation. The assignment and outbox own execution and delivery state after binding. |
| Adapt | `nativecontrol/provision.go` checks the approved private runtime, MXC and effective permissions. Fresh allocation checks the handoff tools and omits Goal mutation. The fresh adapter requests the first turn directly and records the observed turn ID as its typed receipt. |
| Adapt | `store/dispatch_capacity.go` accounts for pre-binding fresh reservations alongside live assignments. The exact quiescent capture can settle the fresh writer's slot while its assignment retains custody. |
| Retire as a prerequisite | `store/mission_runtime_routes.go` and `activation/mission_dispatch_batch.go` select across existing idle workers. Preserve those routes for legacy work. The fresh action selects the exact reserved task and never falls back to an idle worker. |
| Keep | Existing scheduler may wake an approved coordinator. Manual reconciliation remains available when wake is unavailable. |

R1 uses a READY implementation stage, a prepared detached worktree and a scoped grant. One operation validates and reserves the execution, starts a thread for that execution, then claims and submits its directive. Existing worker MCP, capture and evidence processing apply. Lost provision or queue outcomes remain fenced. Replay is readback only. Native configuration and approvals remain with Codex.

App Server exposes thread/start and turn/start with policy and activity readback. The installed anonymous runtime failed to establish a first turn with either queue/resume or an explicit queue start. Direct turn/start acknowledged both fresh worker roles. The adapter binds the client message to the durable outbox, then records the native turn ID and the receipt in one transaction. The existing worker handoff argument `queued_message_id` carries the receipt for compatibility. A fresh receipt is labeled `native_turn` and exposed as `native_turn_id`. [Codex App Server](https://developers.openai.com/codex/app-server/) · [Codex CLI reference](https://developers.openai.com/codex/cli/reference/)

The migration adds records without rewriting enrolled sessions, workspaces, receipts or evidence. Back up before upgrading. To roll back, stop launches and preserve the upgraded state. Settle its native and workspace obligations before restoring a backup to a separate paused root. Keep older binaries out of a state root with outstanding fresh attempts or mixed integration records. Older binaries lack the fresh fences and cannot read the mixed record's two evidence identities.

Historical M0–M5 and NC/V evidence keeps its original scope. EX-01 replaces held intake Goal and idle pool prerequisites for fresh launch. Native delivery, approval, continuity, capture review, cleanup and connected Desktop acceptance still require new evidence for the fresh route.
