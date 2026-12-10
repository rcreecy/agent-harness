# Roadmap and implementation stop conditions

Ordered milestones are bounded by authority and evidence. Continue independent local core work when a native capability is blocked. Each milestone requires applicable code, tests or research evidence, independent review where available, updated STATE and a coherent local checkpoint. Full acceptance requires verified mandatory criteria. Connected Codex Desktop supplies native operator-workflow evidence.

| Milestone | Objective and scope | Exit gate |
|---|---|---|
| M0 — Feasibility and inventory | Read local host/runtime info; inspect existing scheduler source/interface; compare official Codex integration contracts to installed release. Choose maintained Go SQLite/MCP dependencies and local IPC approach; no global changes. | Capability matrix, actual source/version refs, scheduler reuse assessment, dependency choice/ADR, isolated lab plan, explicit gaps. V-01 initial/V-21 where available. Stop research when sufficient for next slice; do not block core on unavailable scheduler or mobile. |
| M1 — Durable local core | Build native executable, local store, pure domain transitions, mission/task/session enrollment, ownership, idempotent event/outbox model, local CLI status and deterministic acceptance primitives. No live native dispatch. | V-03–10, V-17–18 applicable core fixtures; restart and negative paths; `go test`/vet and source review. One complete synthetic mission from admit to accept. |
| M2 — Native observation/evidence | Scoped stdio MCP, local IPC, selected hooks, bounded evidence/artifact capture, checkpoint/context capsule and findings; disposable native Desktop test. No global config. | V-04, V-11–16, V-25, V-27 relevant gates; actual native hook/MCP observation where allowed, otherwise mark native capability pending. No self-reported evidence elevation. |
| M3 — Autonomous dispatch and scheduler reuse | Verified native queue adapter, transactional outbox, bounded reconciliation, durable mission continuation decision, existing scheduler thin adapter only after M0 review; lab namespace and actual wake-up. | V-19–24; no duplicate delivery/assignment, observed actual wake, cancellation/restart, mission-scoped successor selection, idempotent continuation, manual mode when unavailable. If reuse unsafe/unavailable, leave auto wake blocked; no replacement scheduler. |
| M4 — Engineering verification profile | Exact revision review/CI evidence, stable findings, knowledge lookup, role handoff and acceptance. Exercise the connected Desktop workflow in a disposable repository. Read-only external CI only when authorized. | V-02, V-17–18, V-25–26, V-29–30. End-to-end small local implementation with actual evidence and no automatic merge or publication. |
| M5 — Operational readiness | Backup/restore, resource bounds, crash/failure suite, docs, measured lab metrics, isolated endurance, optional startup plan only. | V-06, V-10, V-24, V-27–31; bounded inert 24 h endurance if feasible/authorized, report actual duration; no claim of unattended production readiness if tests not run. Human approval for production enrollment/autostart. |

## First vertical slice

A disposable project with one task and a simple required deterministic validation. Explicitly enroll a test session, claim task once, record checkpoint and evidence, evaluate acceptance, then hand off and terminate. Demonstrate restart between claim and acceptance, no duplicate record on repeated request, stale generation denial, and a missing gate blocks. No native integration needed to test M1 pure mechanics. Do not create a complex dashboard, plugin marketplace, provider abstraction or broad framework.

## Delivery boundaries

Initial mission authorizes local source creation, bounded research, build/tests in the new workspace, and disposable local experiments that do not modify active configuration/jobs or require extra privileges. Do not infer permission to install global tools, trust plugins, change OS startup, use other accounts, write GitHub, run paid/extended model workloads or touch existing projects. At such boundary request concrete approval; continue independent authorized work. No scheduled future promise from the implementing agent; record action and exact resumption trigger. Stop after all achievable milestone gates and explicit final report; remaining external gates listed with owner and minimal action. No speculative next phase or indefinite agent self-improvement.

## Steering amendment sequence

The existing milestones and acceptance evidence carry forward. Work on an independent later prerequisite when an earlier native gate cannot run. The explicit development authorization covers milestone pushes to the existing origin main. Product runtime promotion and publication authority are separate.

| Priority | Bounded delivery and dependency | Exit evidence |
|---|---|---|
| P0 Productive loop | Resume the NC-52 native approval path. Use an actual writer deliverable, independent acceptance and one eligible successor. | Connected approval, exact worker receipt and observed subsequent execution. |
| P1 Workspaces | Reuse verified detached worktree custody, pinned reviewer routing and bounded absence confirmation at coordinator MCP startup. Close snapshot recovery for interrupted provisioning without a native UUID. Verify maintenance triggers for the remaining cleanup obligations. | AH-021–022, V-CLEANUP-01–05, native reviewer handoff over an exact snapshot, and safe recovery and removal after failure. |
| P2 Concurrency and integration | Use independent workspace fences and explicit mission/workstream scope. Move safe observations off dispatch locks only with durable submission fences. Add bounded capacity filling. Recover stopped writers through exact archive and one-generation repair while retaining the old worktree. Verify one preserved workspace or the exact combined candidate before authorized promotion, then release eligible dependents. | AH-023–024, V-CONCURRENT-01–05, V-INTEGRATION-01–02. |
| P3 Teams | Resolve workflow stages to existing scoped tasks, evidence and dependencies. Publish pinned development and technical writing reference workflows. Carry accepted prerequisite references and exact agent definition revisions into worker assignments. Verify productive cross-team execution and review, and add bounded remediation policy. | AH-025, V-TEAM-01–04. |
| P4 Hardening | Repeat the connected workflow with restart and cleanup, then exercise sustained execution and account for interventions and resources. | AH-026, V-END-TO-END-01 and V-ENDURANCE-01. |

[Implementation dependency map](development/WORKSPACE-RECONCILIATION.md) · [Operational acceptance ledger](development/CONTROL-PLANE-ACCEPTANCE.md)
