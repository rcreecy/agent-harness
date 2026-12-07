# Native Codex integration contract

This document specifies adapters around Codex, not a new Codex runtime. The current public documentation supports hooks, MCP, native Remote, local ChatGPT sign-in and `codex queue`; installed-version and surface behavior must be measured before activation. See RESEARCH-REVIEW for source URLs.

## Capability discovery (M0)

Capture executable path/version, Desktop version where visible, current working directory/host context, `codex --help`, `codex queue --help`, `codex login status` (mode only), and applicable official docs. Never dump environment, config secrets, auth files, transcripts or other sessions. Inspect only the intended isolated profile/project config; record capability evidence, not sensitive outputs. Confirm local (not cloud) execution and actual hook/MCP availability from a disposable native thread. Create a second disposable thread if needed for independent role tests. Do not modify the live global Codex profile or existing projects. If a version or surface lacks a feature, disable its adapter and record the limitation. Do not patch Codex or reverse-engineer private protocols as a workaround.

| Capability | Published support | Host acceptance probe |
|---|---|---|
| ChatGPT sign-in | Native local CLI/Desktop login | Mode is ChatGPT, no API key fallback; verify usage accounting via native interface where observable |
| Remote | iOS can operate connected host's local chats/tools | Human starts/continues a lab chat from iPhone, sees compact status and MCP result; verify hook evidence corresponds |
| Hooks | Documented local lifecycle events; trust review and concurrent matching hooks | Scoped inert hook logs event with matching session/turn; unsupported events disabled; no impact on unenrolled project |
| Local MCP | Native stdio configuration | Native Desktop and Remote invoke a bounded read tool, then safe mutation with explicit project/assignment scope |
| Queue | Stable CLI target existing session by UUID; `--resume` may warn and exit success | Active, idle and unloaded disposable thread; observe receipt/turn, warning and unavailable cases; prove no duplicate on unknown |
| App-server | Public protocol for client-owned threads, event streaming and approvals | Optional research only if queue inadequate; do not assume a separately launched server attaches to Desktop-owned sessions |
| Context recovery | SessionStart includes compact source; native compaction remains owned by Codex | Trigger supported compaction/restart in lab; check compact event and authoritative capsule; distinguish fixture vs actual |
| Token telemetry | PostModelRequest may report usage | Optional actual observed counters; null when unavailable, no invented per-session token budget |

If queue is unsupported or does not reach the exact native session, retain manual dispatch. Do not implement an independent `codex exec` worker farm or a second app-server unless the user authorizes a design change; it would change the intended Desktop/mobile model. App-server docs are useful for understanding lifecycle semantics, not an obligation to run it.

## Hook coverage and response policy

Start with project-local command hooks for SessionStart, PreCompact, PostCompact, Stop and optionally SessionEnd, then add PreToolUse/PostToolUse and other events only with demonstrated value. Prefer command hooks for initial integration because MCP may not be ready at SessionStart and SessionEnd does not support MCP hooks. Version hook JSON exactly as documented for installed release; use Windows command override if necessary. Never use untrusted working-directory executable lookup. Hook stdout must match the native event-specific contract; logs go to private bounded diagnostics, never stdout for protocol events. Trust review is a human action.

| Event | Purpose | Behavior |
|---|---|---|
| SessionStart | Correlate enrolled session, retrieve current context capsule | Inject only validated bounded context using documented `additionalContext` output; for `compact`, inject before continuation if actual runtime supports it; no auto-enrollment |
| UserPromptSubmit | Observe scope-changing prompts and directive arrival | Store correlation/metadata by default, not raw prompt. Do not interpret text as grant; native human decision remains authoritative |
| PreToolUse | Record supported invocation, optionally advise/deny explicitly | Never return automatic permission allow/rewrite. Hook error/missing coverage is not a security denial; use OS/Codex permissions and service gates |
| PostToolUse | Capture observed output metadata / available structured status | No assertion that output is genuine exit status if schema lacks it. No undo of side effects; raw output retention opt-in and bounded |
| PreCompact / PostCompact | Record actual compaction event, checkpoint current durable records | Do not attempt to generate model summary or force compaction in the hook. Checkpoint uses already persisted records; missing data marked |
| SubagentStart/Stop | Correlate child with parent (optional) | Do not assume child independently queueable; no unsupervised delegation or extra grants |
| PreModelRequest/PostModelRequest | Optional diagnostic metadata/usage | Diagnostic only; no prompt edits or blocking; null usage stays null, dedupe uncertainty retained |
| Stop | Evaluate bounded next-action advice | Default observe-only; optional continuation only if admitted task has one concrete mandatory next action, authority and budget. Use documented decision format; check `stop_hook_active`, no loops |
| Interrupt/SessionEnd | Record observed interruption/end | Advisory, bounded (respect native maximum); do not infer writer/process dead, do not reassign on absence |
| PermissionRequest | Record/decline only | Never auto-approve or weaken native approval. Optional explicit denial only if reviewed and supported. Native security is authoritative |

Hooks from multiple sources may all run concurrently; don't assume hook order, exclusive execution or global delivery. Async hooks cannot control triggering operations and cannot start a turn. Cloud orchestrated sessions differ; they are out of scope. Avoid raw transcripts, full prompts, tool inputs, credentials and `transcript_path` reading. Capture only whitelisted metadata; explicit artifact capture via separate collector when needed. Never treat user-prompt text, hook payload or model-generated state as authenticated operator authority.

On service unavailability: bounded hook timeout, emit valid neutral native response or documented failure behavior, report coverage degraded when possible. Optional minimal local spool only if necessary after measurement: bounded per-event files, atomic promotion, no raw payload, replay dedup, capped total; otherwise no spool and clear observation-gap status. The system cannot detect every missing hook; acceptance cannot depend on hook completeness alone. Recovery revalidates actual state and mandatory evidence. Hook continuation disabled unless capability and task policy verified; service outage permits normal native stop and marks task state unresolved, never infinite stop-hook blocks.

## Native messaging

Published syntax (verify installed CLI): `codex queue --thread <UUID> --message <text> [--resume]`. Use argv, not shell interpolation. Only enrolled exact thread UUIDs and service-generated bounded directive envelopes, no arbitrary text from agent input. Queue success is not observed execution; `--resume` requires a suitable running daemon/server and may exit success with warning. Record transport metadata and sanitized outcome. Correlate later observation via documented hook/receiver receipt, not UI scrape or direct Codex database modification. Native thread identifiers may differ in representations; retain observed mapping only if proved, never strip prefixes speculatively. Queue behavior across loaded Desktop sessions and daemon ownership is an M0 test, not a documented guarantee.

Dispatch only when capability, authority, task state, generation, target and lease checks pass. Persist outbox before call; readback and acknowledgment drive delivery transitions. No same-task simultaneous native queue and Stop continuation; if using stop continuation, consume the same bounded continuation budget and record intent as applicable. Human steering supersedes tasks only through explicit reconciliation; do not override human stop/interruption with automatic resume unless separately authorized and still eligible. Stop scheduling on usage limit, unavailable auth, explicit pause or terminal disposition. Do not automate plan upgrades/top-ups. Do not claim subscription accounting can be reliably metered by local token counts.

## Context capsule

Generated from current mission version, assignment generation, allowed scope, exact revision/worktree state, remaining gates, evidence/finding IDs, consumed budget, unknown operations, current blocker and next action. Max 4 KiB UTF-8 default; prioritize safety and authority fields, omit optional detail and reference MCP for retrieval. If mandatory data will not fit, inject a minimal safe directive to load the contract/checkpoint rather than truncate constraints. No full transcript rehydration or speculative context occupancy. On resume reconcile actual repo/head, evidence and delivery before external mutation. Native context remains disposable; no guarantee of custom compaction. Missing checkpoint is explicit blocker for unsafe continuation.
