# Requirements — Agent Harness

Normative terms MUST/MUST NOT are requirements; SHOULD is a default requiring a documented material exception; MAY is optional. IDs remain stable. A requirement is accepted only with applicable evidence in VERIFICATION. This is a companion harness for a trusted personal developer environment; adversarial same-user isolation is explicitly not promised.

## Product requirements

| ID | Requirement |
|---|---|
| AH-001 | Preserve native Codex Desktop and ChatGPT iOS Remote for planning, implementation, steering and approvals. No replacement frontend or paid API dependency. Use the installed supported Codex runtime and subscription sign-in; verify authentication mode without reading or copying tokens. |
| AH-002 | Windows-first local runtime; no required WSL, container, cloud service or network listener. A single small executable and local database are preferred; Go is the selected default subject to a documented M0 feasibility check. |
| AH-003 | Maintain durable, versioned project, mission, task, session, assignment, authority, checkpoint, event, delivery, finding and acceptance records. Mission, task, session and turn lifetimes are distinct. |
| AH-004 | Model dependencies, exclusive ownership, explicit allowed actions, finite budgets, acceptance predicates and unblock conditions. Derive eligible work from authoritative state, not agent availability alone. |
| AH-005 | Enforce task transitions and mutation idempotency at the companion service; retain uncertain outcomes. Never automatically reclaim a live/unknown external writer on lease expiration. |
| AH-006 | Correlate documented native lifecycle hooks with enrolled sessions, turns and tool-use IDs where present. Track coverage, source, loss and unknowns. Unenrolled sessions remain unaffected. |
| AH-007 | Persist minimal structured, bounded checkpoints before handoff/compaction/replacement; rehydrate from current authoritative state with a strict size budget. Never claim native compaction or exact token control without proof. |
| AH-008 | Provide a small, versioned local CLI and stdio MCP interface. Each tool has explicit effects, input/output validation, policy and bounded execution. MCP tools cannot enlarge authority. |
| AH-009 | Store bounded observations and evidence artifacts with provenance, revision binding, classification and integrity verification. Distinguish claims, observed results, independent checks, and fixtures. Never accept based solely on agent assertion. |
| AH-010 | Evaluate deterministic acceptance gates against current evidence, revision, policy and unresolved findings. Human/semantic predicates remain explicitly reviewed, not inferred from text. Accept-and-stop once sufficient; blocked/escalated dispositions remain distinct. |
| AH-011 | Track delivery intent, attempts, confirmation and unknown outcomes durably. Support messaging existing enrolled native Codex sessions via verified supported mechanisms; never infer execution from a command exit status. |
| AH-012 | Review and reuse the existing standalone scheduler on CMDCNTR as the sole temporal trigger component where supported. Do not develop a competing scheduler or disturb live scheduler jobs. Unsupported reuse falls back to explicit manual reconcile, with automatic dispatch status disabled. |
| AH-013 | Reconcile on material events, startup, explicit requests and approved scheduler triggers. Dispatch at most the authorized capacity. If no eligible work exists, distinguish satisfied, waiting, blocked, paused, escalated and unknown. Do not manufacture work or wake a session merely to keep it active. |
| AH-014 | Maintain stable findings across review, remediation, verification and closure. Preserve severity/confidence and evidence; nonblocking improvements cannot become de facto completion gates. |
| AH-015 | Support exact-revision engineering verification and local/read-only external CI observations where authorized. Distinguish role convention from authenticated independent reviewer identity. Invalidate stale approvals. No automatic remote merge/push in v1. |
| AH-016 | Restrict local state, artifacts and IPC to the enrolled user/environment, prevent inadvertent cross-project access, and minimize credentials/raw logs. No claims of security against another arbitrary process with the same OS identity. |
| AH-017 | Support observable failure modes, documented backup/restore, restart reconciliation, bounded retention, safe rollback and opt-out. No silent data loss or automatic destructive repair. |
| AH-018 | Demonstrate practical supervision using the connected native Codex Desktop coordinator, with compact status, blocker and acceptance reports suitable for Remote. Retain actual iPhone observations as optional coverage. No PWA or external dashboard in v1. |
| AH-019 | Preserve engineering sufficiency: use risk-based evidence, explicit iteration budgets, stop once criteria met, and defer speculative improvements. Quantify actual progress where data exists; do not use utilization as a success metric. |
| AH-020 | Establish repeatable build/test instructions, Windows CI-ready validation, locked dependencies, independent source review and a defect/escape ledger. No global hooks or privileged runtime installation by default. |
| AH-021 | Track each workspace independently of project, workstream and native session. Pin repository and base, use a canonical isolated location, and fence assignment and runtime access by generation. Default writable engineering to detached Git worktrees after native isolation verification. Support read-only snapshots, artifact directories, scratch directories and workspace-free coordination. |
| AH-022 | Preserve deliverables, diagnostics and candidate refs before retirement. Classify tracked, untracked and ignored data. Reconcile exact Git, filesystem and runtime resources independently of model inference. Track removal, retention, retry and quarantine durably. Expose bounded inventory, cleanup preview, history and storage pressure in coordinator MCP. |
| AH-023 | Schedule independent workstreams and missions within explicitly scoped authority, workload budgets, holds, priorities, fairness and role capacity. Fill bounded eligible capacity deterministically through the existing scheduler integration. Scope uncertainty to the smallest safe resource; keep shared integrity fences. |
| AH-024 | Maintain an exact-revision integration queue with combined verification, independent acceptance, bounded remediation and target freshness checks. Serialize authorized local promotion to each affected target and preserve remote/protected merge and publication controls. |
| AH-025 | Version reusable agent and team definitions and bounded declarative workflows. Preserve active and historical obligations across definition edits and coordinator replacement. Validate capability, authority, role requirements, dependencies, evidence and repair bounds. Deliver executable development and technical writing reference teams with cross-team dependencies. |
| AH-026 | Measure productive throughput, runtime-reported inference, idle and approval waits, verification/integration latency, workspace lifecycle and disk consumption, and operator interventions. Report uncovered metrics as unknown. Verify the complete workflow from one connected Desktop coordinator with compact Remote-compatible status. |

## Profile-driven execution

AH-027 through AH-030 govern new execution. AH-011 remains applicable to legacy delivery and to durable intent and observation of fresh launches. Held Goals and worker-pool availability are compatibility behavior.

| ID | Requirement |
|---|---|
| AH-027 | The Director MUST manage outcomes, authority, standards and capacity through one native coordinator. Routine worker execution MUST be headless. The normal delivery path MUST NOT open a per-worker terminal or ask the Director to enroll, dispatch, approve routine handoffs for, or retire individual workers. The coordinator MUST handle these operations within its existing grant and surface only material decisions or authority exceptions. Native permission checks and independent acceptance remain mandatory. Replacement MUST preserve the mission, task graph, evidence and execution obligations. After the Desktop workspace is linked, the same enrolled coordinator MUST be able to adopt an approved replacement grant and reconcile prior work without linking another workspace. |
| AH-028 | Fresh execution MUST reserve an eligible task, immutable profile, scope, context and capacity before native allocation. It MUST bind observed identities and MUST NOT require a pre-enrolled worker or held Goal. Ambiguous effects MUST retain fences. |
| AH-029 | Live execution capacity MUST be accounted separately from custody and pending acceptance. Release MUST require observed quiescence and preserved output or a definitive no-effect disposition. Native permissions and protected acceptance gates MUST remain in force. |
| AH-030 | Workflows MUST pin applicable versions. Repairs MUST reference the finding and exact candidate, use a bounded budget and receive applicable independent verification. Runtime preferences MUST be supported and within authority. |

AH-031 extends AH-025 and AH-027. The coordinator MUST be able to read a bounded current task neighborhood from committed records in the granted mission. Task dependencies, exact profile pins, assignment generations, current blocker release conditions and evidence references MUST retain their source and scope. The read MUST NOT change execution or acceptance or expose raw payloads.

AH-032 requires a domain-neutral Intent-Derived Adaptive Governance framework. It MUST separate interpreted intent, protected authority, comparison, revision and durable receipt. Constitutional changes MUST use symmetric protected review. Delegated adaptation MUST stay within a verified scope, lifetime, constraint and cumulative budget with cancellable notice. The coordinator MUST be able to recover bounded current references and explicit history from the granted mission. The framework MUST ship with zero operational bindings and no production decision provider. It MUST NOT change existing operating commands, worker context, protected acceptance or the AH-031 graph contract.

AH-033 requires a bounded mission-scoped native approval observation inbox and isolated version-matched protocol fixtures. Status-only waits MUST preserve original assignment custody and MUST NOT establish an actionable request. The coordinator and passive operator view MUST expose no native response authority or raw native content. Durable qualification observations MUST distinguish fixture evidence and enforce current grant and restore bounds. Live attachment, exact protected human authorization and native responses remain separately qualified.

AH-027 project conversation continuity uses the explicit peer read membership contract in ADR-023 for disposable qualification. Additional read membership MUST NOT authorize another mission's mutation, provisioning, protected acceptance or native approval. Installed scope expansion remains disabled until separately qualified. Under separately authorized disposable qualification, coordinator-managed grant rotation MUST use an explicit operator roster, preserve a single mission mutation grant, revalidate membership and epoch, and preserve shared execution and cumulative provision limits.

## Explicitly out of scope

- Third-party orchestrator runtime, adapter, migration, fork or scheduling integration. No external orchestrator dependency.
- Reimplementing the Codex inference loop, custom model endpoint, context compaction, provider credentials, OAuth, transcript internals or usage-limit workarounds.
- New general scheduler, background process farm, native app, PWA, custom web frontend, external relay, automatic account provisioning, or internet-exposed listener.
- Distributed state, multi-host consensus, external message broker, vector database, graph database, speculative provider abstraction, custom scripting language, automated remote publishing/merging.
- Arbitrary shell execution through MCP; general-purpose remote filesystem or terminal control; full transcript collection by default; strong untrusted-tenant isolation under the same OS account.
- Changes to existing winbin-mcp branches, tasks, scheduler entries or active agents; importing its domain-specific acquisition/rights rules.

## Required capability distinction

Core is implementable without native hooks or scheduling; runtime integration is gated. If a capability probe fails, do not silently substitute an unsupported mechanism or represent the capability as passed. The product can remain usable in manual/observe-only mode. Full autonomous acceptance requires verified native messaging, temporal triggers, recovery, and connected Codex Desktop operation. Actual mobile observations provide supplemental coverage under AH-018.
