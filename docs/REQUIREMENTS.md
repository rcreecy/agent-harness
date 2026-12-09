# Requirements — baseline 0.1.0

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

## Explicitly out of scope

- Third-party orchestrator runtime, adapter, migration, fork or scheduling integration. No external orchestrator dependency.
- Reimplementing the Codex inference loop, custom model endpoint, context compaction, provider credentials, OAuth, transcript internals or usage-limit workarounds.
- New general scheduler, background process farm, native app, PWA, custom web frontend, external relay, automatic account provisioning, or internet-exposed listener.
- Distributed state, multi-host consensus, external message broker, vector database, graph database, speculative provider abstraction, custom scripting language, automated remote publishing/merging.
- Arbitrary shell execution through MCP; general-purpose remote filesystem or terminal control; full transcript collection by default; strong untrusted-tenant isolation under the same OS account.
- Changes to existing winbin-mcp branches, tasks, scheduler entries or active agents; importing its domain-specific acquisition/rights rules.

## Required capability distinction

Core is implementable without native hooks or scheduling; runtime integration is gated. If a capability probe fails, do not silently substitute an unsupported mechanism or represent the capability as passed. The product can remain usable in manual/observe-only mode. Full autonomous acceptance requires verified native messaging, temporal triggers, recovery, and connected Codex Desktop operation. Actual mobile observations provide supplemental coverage under AH-018.
