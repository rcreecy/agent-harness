# Architecture self-review and research record

**Review date:** 2026-12-06. This is a design review, not an implementation audit or host test. Primary public documentation and targeted repository source were consulted. The exact installed Codex Desktop/CLI versions, scheduler implementation, Windows user/session configuration, account usage behavior and actual mobile test remain unverified. The specification is complete enough for bounded implementation because these uncertainties are explicit capability gates rather than assumed APIs.

## 1. Corrections to the initial design

| Earlier assumption / potential flaw | Evidence or reasoning | Revised decision |
|---|---|---|
| Symphony should own scheduling | User expressly rejects integration and has an existing generic scheduler. Prior project had repeated all-idle failure because no verified wake mechanism existed. | No Symphony runtime/adapter/dependency. Existing scheduler temporal-only after source audit; one dispatch owner. |
| Existing scheduler is usable and its API known | User reports it was built; prior request described desired wake-up capability, but no source/path/completion report was accessible. | Explicit discovery and isolated review gate; conceptual adapter only. No invented commands, no replacement scheduler; manual mode if unavailable. |
| Companion could attach to Desktop app-server | Public app-server is client protocol; supports thread resume but does not prove cross-process attachment to current Desktop-owned live session. | Native CLI queue preferred; actual loaded/unloaded tests. App-server reference only, no new daemon or worker farm. |
| Queue exit proves agent woke | CLI docs state resume failure may warn while exiting successfully. | Durable intent, submitted-unconfirmed, actual observation and ack separate; uncertain outcomes quarantined. |
| All lifecycle hooks fire and can enforce policy | Docs show partial coverage, concurrent matching hooks, error paths, trust review, async limitations, diagnostic-only model hooks. | Opt-in scoped observation; service-owned mutations enforced separately; no security perimeter claim, no auto-approval. |
| MCP hooks are ideal for startup | MCP may not be ready at SessionStart; SessionEnd does not support MCP hooks. | Start with small command hooks, use stdio MCP for explicit tools; actual installed-version tests. |
| Stop means task accepted | Native Stop controls turn continuation, not task acceptance; hooks may repeat or be absent. | Distinct task/session/turn lifecycle, bounded stop continuation and deterministic per-gate acceptance. |
| Context rehydration can use model summary | Native compaction remains in Codex; hook additional context available after compact where supported. | Structured durable checkpoints, bounded capsule from authoritative state, preserve unknowns and evidence; no custom compactor. |
| PostToolUse provides all raw evidence | Docs describe model-facing tool output; not always OS status, not every tool observed. | Whitelisted metadata; separate deterministic collectors/CI when required; assurance classes. |
| Reviewer identity can be trusted by role field | winbin-mcp itself states shared-account markers are cooperative; Augani review records caller-supplied name/test strings. | Role separation process distinct from authenticated independence; no strong claim under same OS identity. |
| SQLite + hashes make immutable evidence | Same-user process can alter DB/files; hash does not establish truth or independent origin. | Integrity detection/provenance, explicit trust boundaries; no tamper-proof claim. |
| Lease timeout permits reassignment | Native worker might still write; PID/elapsed time insufficient. | Generation fences companion state, not filesystem/native tools; quarantine unknown writer, safe reconciliation before takeover. |
| Retries can be made exactly once | External queue/scheduler lack proven idempotence across crash window. | Transactional outbox, stable IDs, observed external state, no blind retry; at-least-once requests may happen but duplicate effects not claimed impossible outside service. |
| Windows service is straightforward | Windows services run Session 0; Desktop interaction/user credential scope not guaranteed. | Foreground interactive-user process first, explicit validated autostart later; no admin/service installation. |
| Named pipe default is secure | Microsoft docs default DACL grants broader access; remote clients and generic write rights require care. | Explicit DACL and local scope, review endpoint ownership; no same-user adversary claim. |
| Model/token budget can be enforced exactly | Native telemetry optional and incomplete; subscription limits not identical to tokens. | Finite directive/continuation/operation budgets, usage null if unknown; no paid fallback. |
| General tools and broad model access are desirable | AO/Symphony/Augani findings show privileged tool/API surface and ambient environment risk. | Small scoped tools, no arbitrary shell/API, restricted credentials, no automatic merge. |
| More agents, tools, dashboards imply maturity | Current workflow can become over-governed, deadlocked or overengineered. | Minimal vertical slice; explicit sufficiency, role profile, no PWA/multi-provider/distributed infrastructure. |

## 2. winbin-mcp workflow analysis

Interpreted earlier `winbin-dir` as public `rcreecy/winbin-mcp` (formerly discussed as windir-mcp). Reviewed tree at `d38203bfe8c6e41422b7cab760f41cbb77169334`. This is public source inspection, not access to private ledgers, actual host scheduler or all live agents. Current source establishes process intent and some recorded facts; it does not prove every agent follows the process or that liveness is solved.

| Observed pattern | Evidence | Agent Harness adaptation / testable benefit |
|---|---|---|
| Distinct mission, bounded passes and task closure | W1, W2 | Separate durable entities; all-idle reconcile and mission predicates (V-23); fewer eligible tasks stranded is a target, not measured improvement |
| Watchdog event-only; heartbeat attempted without future runs | W2, W3 | External verified temporal trigger; watchdog exceptions only, no routine approval (V-21–24) |
| Explicit role registration and private thread IDs not authentication | W3, W4 | Observed session registry, cooperative identity distinction and versioned assignments (V-08, V-14) |
| One writer per branch, author relinquishes on IMPL_READY | W4, W5 | Exclusive generation and safe handoff; reject duplicate claim (V-08) |
| Exact current base/head, CI jobs and guarded merge; base race acknowledged | W6, W7, W8 | Revision-bound gates and invalidation; no auto merge in v1 (V-26) |
| Findings stable across review, fix, verify, closure; verified-but-open reconciliation | W2, W7 | Durable findings lifecycle (V-25) |
| Progressive context and checkpoint before compaction; actual runtime measures only | W9 | Structured bounded capsule, no model inference of context occupancy (V-13) |
| Consumed acquisition authorization and separate empirical/fixture evidence | W10, W11 | Authority reservation and evidence classes, unknown outcome no blind retry (V-09, V-15) |
| Pinned CI actions, least permissions, Windows/Linux/macOS jobs | W12 | Pin dependencies/actions, Windows-first tests; no need for three OS matrix in initial Windows-specific harness (V-03, V-31) |
| Escape ledger and smallest complete vertical slice | W1 | Regression after confirmed escapes, acceptance floor, scope/repair budget (V-18, V-30) |

Main design improvement: make these processes transactional machine-readable records rather than dependent on individual agents maintaining private Markdown ledgers. Do not replace winbin-mcp's own contracts or import product-specific acquisition policies. No empirical before/after improvement has yet been established; the lab metrics define how to measure it.

## 3. Reference project synthesis

The previously recommended very-high-fit projects were OrchestratorInc Agent Orchestrator, OpenAI Symphony and Augani Agent Orchestrator. Norma/ARTEX is the primary harness inspiration; Paseo is a useful secondary reference for daemon/adapter design. Source review of the first three in the earlier conversation was targeted, not exhaustive. No code copying or runtime dependency on any of these projects. Other shortlist projects were not exhaustively re-audited because no unique required capability depended on them.

| Reference | Well-founded pattern | Adaptation and limits |
|---|---|---|
| Norma / public ARTEX derivative (N1, N2) | Session, event iterator, explicit terminal reason, tool/result pairing incl. denial, read-only vs mutating scheduling, durable recorder distinct from compacted working state, bounded settlement | Agent Harness owns durable lifecycle/evidence and small tool contracts, not inference or raw transcript. No custom compaction, no copying leaked/proprietary upstream. Track missing tool result explicitly; only companion operations are serialized/enforced. |
| Symphony (S1–S4), **reference only** | Task-tracker reconciliation, concurrency, isolated workspace, retries, explicit workflow and failure modes; workspace canonicalization | Borrow deterministic eligibility, safe retry and ownership model. No integration whatsoever. Avoid broad provider-native GitHub mutation tool, ambient inheritance and unauthenticated dashboard. Existing scheduler reused. |
| Augani (A1–A4) | Bounded task contracts, detached job state, checkpoints, review gates, loopback/token/Host/Origin controls | Use state/contract discipline; do not inherit POSIX-only runner, caller-supplied independent review or periodic scope checks as prevention. Windows native, actual provenance and final validation; no HTTP. |
| OrchestratorInc (O1–O5) | Port/adapters, broad test and race coverage, explicit remote trust ADRs, access scopes | Narrow adapter interfaces and failure-injection tests; avoid cloud-linked credentials, remote terminal/control and externally callable automation hooks. No need for huge application surface. |
| Paseo (P1, P2) | Transport-neutral tool catalog, daemon-owned state, distinction between schedules creating agents and heartbeats waking existing agent | Separate tool semantics from MCP transport; existing-thread wake only and strict expiry. No separate mobile client/relay, no provider farm. |

Shared patterns: separate execution context from durable state, structured observations, explicit scope and lifecycle, single authority per mutation, bounded retries and context, native adapters rather than ad hoc scraping, testable negative paths. These are architectural patterns, not assurance endorsements. Specific claims about source behavior remain pinned to source reviewed; moving documentation requires revalidation.

## 4. Primary source register

### Native Codex and platform

- C1 — [Codex as a platform](https://developers.openai.com/blog/codex-as-a-platform): native harness ownership, app-server/SDK/CLI alternatives. Does not guarantee interoperability with Desktop's currently live sessions.
- C2 — [Hooks](https://learn.chatgpt.com/docs/hooks): event schemas, trust, concurrent hooks, Windows overrides, SessionStart compact injection, partial tool coverage, failure behavior, async limitations, Stop continuation, diagnostic-only model events. Consult exact installed release.
- C3 — [CLI reference](https://learn.chatgpt.com/docs/cli/reference), [developer commands](https://learn.chatgpt.com/docs/developer-commands): queue by UUID/name, resume warning with successful exit, native login and local tooling. M0 must check actual CLI flags.
- C4 — [Remote connections](https://learn.chatgpt.com/docs/remote-connections): iOS uses connected host projects, credentials, permissions and tools; actual user-side test required.
- C5 — [Authentication](https://learn.chatgpt.com/docs/auth), [pricing](https://learn.chatgpt.com/docs/pricing): ChatGPT subscription sign-in vs API key billing; no token handling by companion. API recommendation for generic CI not a reason to change this personal use constraint.
- C6 — [App-server](https://learn.chatgpt.com/docs/app-server): documented thread lifecycle and events; new server not assumed to share Desktop ownership. [MCP](https://developers.openai.com/codex/mcp): supported local tool configuration. [Plugin packaging](https://developers.openai.com/plugins/build/plugins): optional packaging and hook discovery; no marketplace publication needed.
- C7 — [Windows named pipe security](https://learn.microsoft.com/en-us/windows/win32/ipc/named-pipe-security-and-access-rights), [interactive services](https://learn.microsoft.com/en-us/windows/win32/services/interactive-services): explicit access controls and Session 0 constraints.
- C8 — [SQLite WAL](https://www.sqlite.org/wal.html): local same-host concurrency and WAL limitations; choose driver/backup method in M0.

### winbin-mcp (pinned source)

- W1 — [AGENTS.md](https://github.com/rcreecy/winbin-mcp/blob/d38203bfe8c6e41422b7cab760f41cbb77169334/AGENTS.md)
- W2 — [Mission governance](https://github.com/rcreecy/winbin-mcp/blob/d38203bfe8c6e41422b7cab760f41cbb77169334/docs/agents/governance.md)
- W3 — [Watchdog](https://github.com/rcreecy/winbin-mcp/blob/d38203bfe8c6e41422b7cab760f41cbb77169334/docs/agents/watchdog.md)
- W4 — [Shared role protocol](https://github.com/rcreecy/winbin-mcp/blob/d38203bfe8c6e41422b7cab760f41cbb77169334/docs/agents/README.md)
- W5 — [Implementation](https://github.com/rcreecy/winbin-mcp/blob/d38203bfe8c6e41422b7cab760f41cbb77169334/docs/agents/implementation.md)
- W6 — [Coordinator](https://github.com/rcreecy/winbin-mcp/blob/d38203bfe8c6e41422b7cab760f41cbb77169334/docs/agents/coordinator.md)
- W7 — [Reviewer](https://github.com/rcreecy/winbin-mcp/blob/d38203bfe8c6e41422b7cab760f41cbb77169334/docs/agents/reviewer.md)
- W8 — [Repository state](https://github.com/rcreecy/winbin-mcp/blob/d38203bfe8c6e41422b7cab760f41cbb77169334/docs/development/STATE.md)
- W9 — [Context policy](https://github.com/rcreecy/winbin-mcp/blob/d38203bfe8c6e41422b7cab760f41cbb77169334/docs/agents/context.md)
- W10 — [Acquisition role](https://github.com/rcreecy/winbin-mcp/blob/d38203bfe8c6e41422b7cab760f41cbb77169334/docs/agents/acquisition.md)
- W11 — [Repository state](https://github.com/rcreecy/winbin-mcp/blob/d38203bfe8c6e41422b7cab760f41cbb77169334/docs/development/STATE.md), recorded authorization/operational gaps (claims from repository, not independently rerun).
- W12 — [CI](https://github.com/rcreecy/winbin-mcp/blob/d38203bfe8c6e41422b7cab760f41cbb77169334/.github/workflows/ci.yml)

### Other reference projects (design only)

- N1 — [Public ARTEX derivative Norma README](https://github.com/sglogger/ARTEX/blob/main/norma/README.md): documented SDK architecture and tests; original upstream provenance not independently established.
- N2 — [Norma harness package v0.4.4](https://pkg.go.dev/github.com/c2tsh4rk/Norma@v0.4.4/harness): loop, recorder and settlement API, derivative package; no code reuse or assumption of canonical upstream.
- S1 — [Symphony spec](https://github.com/openai/symphony/blob/be10a1b79df723d6d7612b5651c8522704dafb2e/SPEC.md)
- S2 — [Symphony workflow](https://github.com/openai/symphony/blob/be10a1b79df723d6d7612b5651c8522704dafb2e/elixir/WORKFLOW.md)
- S3 — [Symphony GitHub agent tool](https://github.com/openai/symphony/blob/be10a1b79df723d6d7612b5651c8522704dafb2e/elixir/lib/symphony_elixir/github/agent_tool.ex) and [client](https://github.com/openai/symphony/blob/be10a1b79df723d6d7612b5651c8522704dafb2e/elixir/lib/symphony_elixir/github/client.ex)
- S4 — [Symphony workspace](https://github.com/openai/symphony/blob/be10a1b79df723d6d7612b5651c8522704dafb2e/elixir/lib/symphony_elixir/workspace.ex), [router](https://github.com/openai/symphony/blob/be10a1b79df723d6d7612b5651c8522704dafb2e/elixir/lib/symphony_elixir_web/router.ex), [CI](https://github.com/openai/symphony/blob/be10a1b79df723d6d7612b5651c8522704dafb2e/.github/workflows/make-all.yml)
- A1 — [Augani runner](https://github.com/Augani/agent-orchestrator/blob/8d9b897c49500e8e1b54ec8028352544db95618d/plugins/agent-orchestrator/scripts/cli_agent_job.py), notably worker execution/monitoring and review functions
- A2 — [Augani runner tests](https://github.com/Augani/agent-orchestrator/blob/8d9b897c49500e8e1b54ec8028352544db95618d/plugins/agent-orchestrator/tests/test_cli_agent_job.py)
- A3 — [Augani dashboard](https://github.com/Augani/agent-orchestrator/blob/8d9b897c49500e8e1b54ec8028352544db95618d/plugins/agent-orchestrator/scripts/dashboard_server.py), [tests](https://github.com/Augani/agent-orchestrator/blob/8d9b897c49500e8e1b54ec8028352544db95618d/plugins/agent-orchestrator/tests/test_dashboard_server.py)
- A4 — [Augani CI](https://github.com/Augani/agent-orchestrator/blob/8d9b897c49500e8e1b54ec8028352544db95618d/.github/workflows/ci.yml)
- O1 — [OrchestratorInc backend CI](https://github.com/OrchestratorInc/agent-orchestrator/blob/725869ddc8ce6659e3c529e5c80a1cdb3d70ddaf/.github/workflows/go.yml)
- O2 — [Authentication](https://github.com/OrchestratorInc/agent-orchestrator/blob/725869ddc8ce6659e3c529e5c80a1cdb3d70ddaf/backend/internal/httpd/auth.go) and [access gate](https://github.com/OrchestratorInc/agent-orchestrator/blob/725869ddc8ce6659e3c529e5c80a1cdb3d70ddaf/backend/internal/httpd/access_gate.go)
- O3 — [Remote deployment trust model](https://github.com/OrchestratorInc/agent-orchestrator/blob/725869ddc8ce6659e3c529e5c80a1cdb3d70ddaf/docs/self-hosted-remote.md)
- O4 — [Automation webhook ADR](https://github.com/OrchestratorInc/agent-orchestrator/blob/725869ddc8ce6659e3c529e5c80a1cdb3d70ddaf/docs/adr/0007-unauthenticated-automation-hook.md), [computer-use ADR](https://github.com/OrchestratorInc/agent-orchestrator/blob/725869ddc8ce6659e3c529e5c80a1cdb3d70ddaf/docs/adr/0008-remote-computer-use.md)
- O5 — [Secret scanning workflow](https://github.com/OrchestratorInc/agent-orchestrator/blob/725869ddc8ce6659e3c529e5c80a1cdb3d70ddaf/.github/workflows/gitleaks.yml)
- P1 — [Paseo architecture](https://github.com/getpaseo/paseo/blob/main/docs/architecture.md), moving branch consulted 2026-12-06.
- P2 — [Paseo schedules](https://github.com/getpaseo/paseo/blob/main/public-docs/schedules.md), distinction between new agent schedules and existing-thread heartbeats.

## 5. Sufficiency of this specification

The product scope, ownership, data semantics, interfaces, security assumptions, phased integration, tests, stop conditions and source rationale are specified. Material unknowns are bounded in the research ledger. Exact scheduler commands, DB driver, MCP SDK, native hook payload variants and actual process topology are intentionally not invented. They are implementation discovery items with acceptance tests and fallback states. This avoids a false completeness claim and preserves useful work if integrations fail. No source-level or dynamic security clearance for an upstream project is claimed; no third-party project is required as a runtime dependency except the user's independently built scheduler if verified and reusable.
