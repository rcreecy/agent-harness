# Single Project Conversation v2.0 — local delivery handoff

Date: 2026-12-20. Recorded baseline `844d7a785c9bca329c712b79c6c5857f5906e4ef`. Final source and fixture revision `1af8b2ff37d847664facde4fcaf4a02532023d32`. Branch `codex/profile-execution`, local checkpoints only. [Current authority map](capabilities.md) and [49-case evidence ledger](tests/results.csv) contain precise scope and observations.

## Director handoff

No Director action is needed to finish the source-only assignment. The project-wide production grant is the material design dependency. The current grant authorizes one mission. A coordinator cannot enumerate or mutate other missions simply because they share a project. The usable default fallback is a current-grant project overview and scoped focus, with independent work and wider membership qualified only in fixtures. A future design decision would require explicitly scoped multi-mission membership, resource and effect authority before connected qualification. The candidate remains uninstalled.

| Milestone | Status | Evidence | Blocker | Next |
|---|---|---|---|---|
| U15 | Implemented; local read verified | Current grant read, no foreign markers, row invariance, worker and revoked grant denial | Simultaneous production membership | Retain limited current-grant view |
| U16 | Implemented; local read and scripted focus verified | Explicit, implicit and ambiguous resolution, roundtrip, topic revision change and revoked focus | Native conversation persistence unobserved | Return current scope and caller-held preference |
| U17 | Implemented; fixture verified | Five-line brief, deterministic inbox, distinct native and protected routes | Live deadline and multi-mission observation unqualified | Report incomplete coverage |
| U18 | Fixture verified, partial | Independent B claim despite A unknown outbox, restore fence; denied foreign effect | Shared edit provenance and project mutation authority missing | Fence affected edits; no cross-mission launch |
| U19 | Fixture verified | Concurrent one-slot admission, held-slot accounting, provision limiting resource, finite priority order | Sustained native fairness unobserved | Existing atomic capacity checks |
| U20 | Fixture verified, production read fallback | Reopen, replace grant, old grant denied, exact original queue receipt and durable duplicate replay | Native receipt recovery separate | Inspect current original record, never blindly repeat |
| U21 | Scripted and static fixture verified | Explore/draft/clarify routes, actual scoped forecast, existing read-only candidate | Actual language interpretation unobserved | Draft only |
| U22 | Fixture verified | Versioned exact material preview, scope and fingerprint fences, real amendment/hold and cap denial on disposable store | No new project-wide effect authority | Existing operation-specific authority |
| U23 | Fixture verified | Existing initialization handler, request replay after reopening, changed payload denied | Arbitrary mission creation and host confirmation unavailable | Preauthorized fixture slots only |
| U24 | Fixture verified, partial | Separate owner routes, all-or-nothing refused, A hold verified, B denied | Actual hostile-review interpretation untested | Existing protected paths |
| U25 | Implemented observation; synthetic return verified | Read-only status, route to official client, wrong identity and human statement unresolved, exact synthetic disposition remains separate | Installed exact native-return producer unqualified | Official native client only |
| U26 | Fixture verified, partial | Controlled barrier, concurrent scoped status and draft, single late handoff, replacement, preserved original | Host cancellation and native conversation responsiveness unobserved | Current scoped reads; no background promise |
| J01 | BLOCKED, partial trace | 14 steps exercised and unavailable steps explicitly refused | Cross-mission controls, exact capture/checks and protected closeout | Separate authorized capability and host qualification |

The [case inputs](tests/conversations.json) are the supplied synthetic definitions. The ledger distinguishes 44 local-layer passes and five blocked cases including J01. Static checks and scripted interpretations do not establish live model behavior, native approvals or project-wide autonomy. No production authority was acquired, no worker was launched, and no existing acceptance gates were promoted.

## Checkpoints, source changes and review

| Checkpoint | Revision | Change and review |
|---|---|---|
| A | `54e180a` | Two scoped read tools, bounded projection and focus; v1.1 display corrections. Independent review found two material issues, corrected and tested. |
| B | `0d456ef` | Shared slot and independent mission fixture tests. Independent review passed. |
| C | `b143184` | Original operation and replacement fixture tests. Independent review passed. |
| D | `33fc958` | Typed intent previews and separate uninstalled candidate `harness` package. Independent review findings corrected and tested, including incomplete redacted objectives. |
| E | `90597b8` | Protected routing, exact fixture initialization replay and native-return isolation. Independent review passed. |
| F | `1af8b2f` | Additive scoped task-state counts and barrier/J01 fixtures. Independent review passed; reviewer corrected step 09 evidence wording. |

The existing coordinator catalog adds `coordinator_project_briefing` and `coordinator_project_resolve` as scoped read operations. Existing director tools retain their input contracts and the inspection skill is unchanged. The implementation lives in `internal/mcp/project_conversation.go`, `project_focus.go`, `project_intent.go`, `project_native_return.go` and associated tests, with existing coordinator registration and display helpers updated. There is no persistence migration, permission change or additional runtime dependency. The proposed [same-name skill](../../candidates/project-conversation/harness/SKILL.md) remains repository-only and calls read operations only. The new intent and disposition paths are qualified using direct local fixture inputs, not live agent effects.

## Generated examples

Five-line output from `TestProjectConversationMembershipAndFocus` (synthetic membership and clock):

```text
Parser: Affected review or assignment needs human input in the official Codex client. Inspect the scoped request. Deadline 2026-12-20 18:10 UTC.
Parser · 1 accepted with evidence; 1 active turn.
Guide · accepted count unknown; activity unknown.
Visible missions; some evidence is incomplete.
New unattended starts are unconfirmed. Inspect scoped gates.
```

Mixed decision result from `TestProjectProtectedBatchRouting` (actual disposable store hold plus typed protected routes):

```text
Independent fixture hold A confirmed. Second requested hold untouched (scope denied). Native and protected review route separately; zero decision effects.
```

Resource comparison from `TestProjectCapacityForecastLimit` (actual forecast function):

```text
Draft only. 1 execution slots requested; 2 available. 1 provisions estimated; 0 available. Provision shortfall: 1. Staggering starts cannot cover the total budget.
```

Actual contenders in `TestProjectConcurrentCapacity` returned one original assignment, one ready task and usage one for one shared slot. `TestProjectEqualPriorityReleaseOrder` observed Parser, Guide, Research over three releases. Neither example is a sustained native fairness measurement.

Replacement sequence from `TestProjectContinuityOriginalReceipt` (real disposable DB reopen and grant rotation; manufactured cooperative receipt):

```text
replacement grant 2; original request r7, same admitted task, queue receipt recorded, delivery SUBMITTED_UNKNOWN, handoff unconfirmed; no second effect
```

Concurrent discussion from `TestProjectResponsiveWorkerBarrier` (actual scoped reads, controlled fixture worker):

```text
Worker barrier closed -> project status returned -> architecture discussion/draft returned -> worker still waiting.
Late guide handoff recorded once; parser topic and assigned custody preserved.
Observation cancelled independently; original worker released once; next scoped read reports VERIFYING, not accepted.
```

Replacement during the held barrier rejected the old grant and kept the original assignment. Cancellation is fixture observation only. No native chat latency measurement or actual host cancellation was performed.

## J01 ordered event trace

Actual `TestProjectJourneyJ01` logs. The fixture uses one logical project and operator-sequenced single grants. The membership and native wait inputs are synthetic. The initialized research and engineering slots and cooperative claims are real local store operations.

| Step | Observed |
|---|---|
| 01 | DISCUSSING; no admission. |
| 02 | Operator fixture initialized research slot; one already-enrolled cooperative reviewer claim. |
| 03 | Research fixture report accepted under TEST gate; options compared in recorded synthetic claim. No protected native attestation. |
| 04 | Option two draft checked; three peak slots and three provisions; independent review remains. |
| 05 | One explicitly preauthorized engineering slot initialized; duplicate receipt unchanged. |
| 06 | Operator fixture supplied independent guide task; two actual cooperative assignments under shared capacity. Project coordinator has only engineering grant. |
| 07 | Scoped status returned while original directive pending. Governance discussion only; barrier qualification is separate. |
| 08 | Synthetic membership and native wait identify official interaction; guide active; unattended starts unknown. |
| 09 | BLOCKED foreign guide task priority change under current coordinator scope; no work or occupied slot changed. Actual independent hold success plus foreign hold denial are separately covered in E. |
| 10 | Replacement grant verified; exact original manufactured queue receipt remains SUBMITTED_UNKNOWN, no resend. |
| 11 | Statement alone unresolved; exact synthetic disposition fixture separate from unconfirmed handoff. |
| 12 | BLOCKED protected exact capture/checks; assigned work cannot be treated as accepted. |
| 13 | BLOCKED protected closure and cross-mission guide resume. No acceptance, cleanup or publication performed. |
| 14 | Same project and accepted research preserved, guide owned, next objective requires draft. No new admission. |

The test passes the implemented invariants and deliberate refusals. The integrated product case remains BLOCKED. No real native permission, protected acceptance, dispatch or project-wide mission closure was exercised.

## Regression and verification

The supplied historical input files are retained under [tests/regression](tests/regression). Existing v1 [results](../director-ux/04-execution.md) and v1.1 [results](../director-ux-v1.1/tests/results.csv) keep their dispositions. S01, S05, S06, S07, S12, S15 and C05, C15, C32, C35 remain open at their earlier evidence levels. Corrections in A retain relative paths and CI/CD, redact whole quoted absolute paths including spaces and Unicode, show singular activity and named holds, and keep comparison status separate from the generic brief. Existing focused verification re-exercised both director versions. No host presentation case was promoted.

Windows amd64, Go 1.27.4. No AGENT_HARNESS opt-in environment variables were present before the final suite. Focused `go test -mod=readonly -count=1 ./internal/mcp -run '^(TestProject|TestDirector)' -v` passed in 5.606 seconds. The focused barrier and integrated test both passed. `go vet -mod=readonly ./...` and `go build -mod=readonly ./...` exited 0. `go test -race -mod=readonly -count=1 ./internal/mcp -run '^TestProjectConcurrentCapacity$'` could not start because cgo is disabled and no gcc was found. Concurrent contenders ran in the ordinary suite. Full Windows `go test -mod=readonly -count=1 ./...` exited 0. Package timings: cmd/agent-harness 167.154s; activation 9.069s; core 0.297s; MCP 11.948s; nativecontrol 0.768s; nativequeue 0.423s; observe 0.343s; scheduler 0.390s; store 47.497s. IDAG has no direct package test files. The full checks started before the reviewed J01 log-only wording correction; the final focused regression passed after that correction. Both historical input copies have identical SHA-256 digests to the repository v1.1 input copies.

Opt-in installed-runtime, signed-in, existing-disposable-trial readback, productive recovery and baseline-seeded upgrade tests were excluded by their normal prerequisites. No installed or connected evidence was attempted. No hosted CI run was initiated. User-supplied unrelated `.gitignore`, `.agents/` and `.playwright/` changes were preserved. All new stores were test-owned temporary fixtures, removed by test cleanup. No live project read or installed runtime/configuration mutation occurred.

## Reversal

No schema conversion or live state migration exists. To reverse source changes, revert F through A in reverse dependency order, then the evidence-only documentation commit, while preserving other changes and established operational data. The unchanged v1 director read path ran in disposable fixtures during the final focused regression. Do not downgrade or manipulate a live database.

## Deferred gates

| Activity | Status | Future condition |
|---|---|---|
| U14 Desktop and iOS UX qualification | DEFERRED | Director separately authorizes fresh disposable test of skill selection, mobile readability, same-chat follow-up and scope change |
| Connected single-project lifecycle | UNAUTHORIZED | Separate host, target, permitted effects and stop-condition authorization |
| Signed-in productive recovery | BLOCKED | Fresh, separately approved, bounded native human decision and verified handoff |

The historical recovery evidence is unchanged. Original reviewer thread `01a28c84-2e82-7a82-832b-facbc7a1669a`, turn `01a28c84-2ee2-7752-ae95-28026431eebb`, outbox `4dd0bc9b-843b-4443-9d88-c6fee40a4d2c`, replacement grant 4, native request numeric `0`, `task_complete_native_handoff`, payload SHA-256 `62c0826b13c885af1c1262758dc8fb8180a526855abefa0eca5359c74fd08208`. The approved probe expired 2026-12-19 04:20:40 UTC without confirmed disposition or productive handoff. Its disposable runtime was disposed; the original historical request is unavailable. The previous observed acknowledgement-loss recovery remains evidence, never authority to answer or resend. No pending action was changed. There was no preparation, scheduling, launch or replay of any deferred trial.
