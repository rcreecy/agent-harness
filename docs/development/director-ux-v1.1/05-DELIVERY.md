# Director UX v1.1 — 05 delivery handoff

**Local source and fixture increment.** No Director decision is required for the completed source changes. U14 remains deferred. The original attended signed-in recovery gate is separately blocked and unchanged.

## Delivery checkpoints

Baseline c6a9cdfd91230e5f279d393a0247f809ef7d88e6 matched the packet on codex/profile-execution. The pre-existing modified .gitignore and untracked .agents/ and .playwright/ were preserved. No reset, shared-checkout switch, push or merge occurred.

| Unit | Status | Local checkpoint and evidence | Remaining dependency |
|---|---|---|---|
| U13 | Implemented, fixture verified | 94ab41c; TestDirectorDisplaySafetyV11 failed against v1 blanket filtering, then passed benign path/terminology, credential, control and injected-link cases. Independent review caught bearer/URL/path-boundary gaps; corrected and retested. | Free-text detection cannot identify arbitrary unlabeled secrets. Keep sensitive producer fields out of presentation. |
| U8 | Implemented, fixture verified | feb4520; TestDirectorOrderingV11 verifies consequence ordering, verified-deadline precedence, repeated render and conflicting/duplicate choices. 6c1c94f adds permutation and report-consistency coverage. | Current native producer lacks a verified human-action deadline and general scope-choice lifecycle. Synthetic deadlines are not current observations. |
| U9 | Implemented, fixture verified with blocked positive start evidence | fd156f8; TestDirectorOutlookV11, TestDirectorOutlookFencesV11, TestDirectorRecordedWakeFallbackV11. Active and eligible coverage, workstream attribution, resources, paused/restore/reconciliation fencing; scheduler metadata does not establish a current start. | C15: no reliable current wake/reachability producer to establish an affirmative automatic-start observation. |
| U7 | Implemented, fixture verified | b41cf62 and 26775c9; TestDirectorBriefingV11, TestDirectorCombinedBriefBudgetV11, TestDirectorComparableSnapshotUnavailableV11, TestDirectorBriefingScopedRead. Five lines and 640 code points with shared budget; title from bounded mission-scoped nonserialized task objective; no raw codes needed in ordinary mobile prose. | C05 actual project-only host presentation and comparable historical reports unobserved. |
| U10 | Implemented, fixture verified | 18f09cf; TestDirectorAdvisoryChoicesV11. Separate advisory objects, recomputed shortfall and scoped custody suggestions, separate recorded human choices. | No persisted approval lifecycle or new authority added. |
| U11 | Implemented, fixture/static verified | c1f84a4; TestDirectorPlanContingencyV11, TestDirectorPlanScopedRead, TestDirectorPlanWorkflowStaticV11. Existing checker verifies alternative counts; unchanged total and retained resource estimates; paused/unavailable team and missing inputs routed in inspection skill. | Actual model decomposition and selection deferred; independence remains a protected evidence obligation. |
| U12 | Implemented, fixture verified with source gaps | 1f42088; TestDirectorRecoveryChainV11, TestDirectorRecoveryWindowV11, TestFreshWriterReservationTransfersCapacityAndPinsContext. Exact scoped capture record readback including accepted writer awaiting retirement; wrong generation, assignment and foreign grant denied; no native replay. | C32: historical expiry/disposition producer absent. C35: full correlated named verification/attestation chain unavailable in current read. Existing acceptance and cleanup gates remain authoritative. |
| U14 | **DEFERRED** | No connected session, installation, enrollment, scheduling, approval or testing. | Separate Director authorization in a future instruction. |

Final validated source and test revision: 6c1c94f030732ff26909072a7c56a84ba7135553 (includes all seven slices and final focused fixture extensions). This handoff and state note follow as a documentation-only checkpoint.

## Changed source and packages

- internal/mcp/director_briefing.go, director_order.go, director_outlook.go, director_presentation.go, director_advisory.go, director_plan.go, director_recovery.go
- internal/mcp/director_briefing_test.go, director_v11_test.go, director_advisory_test.go, director_recovery_test.go, director_examples_test.go
- internal/store/workspace_artifact_capture.go, fresh_writer_test.go, project_snapshot.go
- docs/skills/harness/SKILL.md, references/inspection.md, docs/DIRECTOR-UX.md
- This handoff, completed tests/results.csv, retained packet cases and development STATE note.

The existing coordinator_director_briefing and coordinator_director_plan input schemas, grant/epoch checks, machine codes and authority restrictions remain. New presentation fields are additive. The task blocker objective is bounded and not serialized on the existing MissionProgress wire shape. CoordinatorWorkspaceCaptureRecord is an internal, read-only, current-grant entry point sharing exact capture validation in one transaction. Its result is a durable scoped capture reference, not independent Git byte verification or cleanup permission. No new runtime dependencies, schema, hooks or operational commands.

## Case ledger

[Completed conversational cases](tests/results.csv) lists all 40 cases with actual local evidence level, test reference, revision, result, remaining gap and review. The normalized [v1.1 conversations](tests/conversations.json) and [v1 vectors](tests/v1-scenarios.json) are retained as source specifications. Case IDs never enter the renderer.

Counts are 36 local projection/static passes, three blocked (C15, C32, C35), one untested (C05 actual host presentation). These counts are not connected or production acceptance. Current verified deadlines and mission-wide choices are synthetic in C07/C09/C10; current producer gaps are separately identified. Static skill cases exercise package references, allowlisted reads and walkthrough instructions; no model request was launched. The real scoped MCP read fixtures include foreign and displaced grant denial, dispatch-epoch drift, repeated/failed/canceled observations and logical SQLite row equality. The actual draft checker tests exact team/version, missing input rejection, conditional lower-peak alternative and impossible-contingency constraint with all logical rows unchanged.

### v1 reconciliation

The original handoff dispositions are preserved. The current default focused tests run all preceding Director regressions and the new v1.1 fixtures. No related local pass promotes an original connected or upstream gate.

| Case | v1 status | v1.1 evidence / remaining gap |
|---|---|---|
| S01 | UNTESTED | C05 worker denial and static project-only routing; actual presentation deferred |
| S02 | PASS fixture | Original pending initialization regression |
| S03 | PASS fixture | C01/C13 human presentation and evidence counts |
| S04 | PASS fixture | C06/C19 unknown or partial lower bounds |
| S05 | UNTESTED | C12 source grant/epoch conflict tests; actual host replacement deferred |
| S06 | BLOCKED | C20 distinct advisory vs genuine native interaction; general scope decision lifecycle unavailable |
| S07 | BLOCKED | C32 historical expiry/disposition producer unavailable; exact previous blocker below |
| S08 | PASS fixture | C08/C33 uncertain original receipt and no retry |
| S09 | PASS fixture | C35 separate capture/acceptance/cleanup; original closure blocker regression stays passing, richer correlated named check gap |
| S10 | PASS fixture | C21/C26 distinct provision contingency and peak demand |
| S11 | PASS fixture | C25/C28 pinned profiles, real forecast and conditional waves |
| S12 | BLOCKED | C15/C19 scheduler and hook metadata distinguished; qualification age and current wake observation unavailable |
| S13 | PASS fixture | C37–C40 conservative display safety and static data-only routing |
| S14 | PASS fixture | C04 current facts; incomparable previous baseline, no inferred delta |
| S15 | BLOCKED | C11 duplicate and conflict suppression; historical authoritative expiry/current identity unavailable |
| S16 | PASS fixture/static | C23/C28 existing grant route only; no execution |
| S17 | PASS fixture | C19 Stop turn metadata and original health/report regression |

## Actual before / after output

The same TestDirectorGeneratedExamplesV11 fixture ran on an isolated archive of c6a9cdf and the current source. Fixed collection time 2026-12-20T18:00:00Z. The utterances name independent packet requirements; these are real deterministic renders, not model transcripts.

### Overnight

Before:

```text
Attention: NATIVE_INTERACTION. Inspect original pending request in official Codex client.
Objective: Parser upgrade
Accepted tasks with evidence: 3.
Observed active turns: 1.
Next: READY
Pending human decision holds affected work; other eligible starts are unconfirmed.
```

After:

```text
Attention: Review needs human input in the official Codex client. Inspect the scoped request.
Objective: Parser upgrade · Accepted with evidence: 3.
Observed 1 active turns. Documentation may continue.
Next: Affected work waits until review passes.
New starts are unconfirmed.
```

The fixture has no integration title producer; actual scoped task labels now display in the disposable Guide review fixture.

### Decision

Before: recorded choices=1; separate draft summary with provision shortfall 1; proposals=<nil>.

After: recorded choices=1; separate draft remains constrained, with a PROVISION_SHORTFALL proposal (scope DRAFT, additional 1, actor GRANT_OWNER). Actual recommendation: Preserve independent review and repair verification; reduce scope or seek the additional allowance. Existing protected delegation procedure; no grant change or launch performed.

### Planning

Before:

```text
Draft only. 2 execution slots requested; 2 available. 6 provisions estimated; 5 available. Provision shortfall: 1. Staggering starts cannot cover the total budget.
```

After:

```text
Draft only. 2 execution slots requested; 2 available. 6 provisions estimated; 5 available. Provision shortfall: 1. Staggering starts cannot cover the total budget. Under the stated repair assumption, 4 base plus 2 contingent provisions equals 6.
```

Calculation: two writers and two independent reviews are four base provisions. One repair and one re-review add two contingent provisions, making six estimated against five available. The shortfall is one. The actual lower-peak scoped checker fixture compares independent waves with three requested slots against two available, retaining all three estimated provisions. When declared repair contingency is greater than the unchanged total, both original and alternative remain constrained. No resource allocated or reviewer independence inferred.

### Receipt

Before:

```text
EXACT_RECEIPT_VERIFIED | Recorded original turn identity | Inspect exact reservation in coordinator_native_assignments.
```

After:

```text
EXACT_RECEIPT_VERIFIED | Exact original receipt verified in the scoped record | Inspect the original handoff and terminal turn record.
```

Report excerpt:

```text
Exact original receipt verified. Handoff unconfirmed. Acceptance unconfirmed for this assignment and revision. Named verification remains unconfirmed by this read. Cleanup eligibility unknown. No retry or recovery action performed.
Next inspection: Inspect the original handoff and terminal turn record.
```

The current scoped capture fixture additionally proves a preserved accepted writer's exact assignment/generation capture record before retirement, rejects wrong generation/assignment and foreign grant, and retains proof and disposition separately from cleanup execution.

## Verification, review and local effects

Windows amd64, Go 1.27.4. No AGENT_HARNESS_* opt-in switches were present. Source-only tests and disposable fixtures; no signed-in native workload, external service, live project read, new listener, installed binary, skill/hook modification, grant change, native response, scheduler mutation, deployment or publication.

- go test -mod=readonly -count=1 ./internal/mcp -run '^TestDirector' passed on the final focused fixture revision (23 Director test functions, including original v1).
- Focused store and MCP tests passed for exact accepted capture and foreign/wrong binding denial, mission progress and project snapshot scope.
- The actual baseline and current TestDirectorGeneratedExamplesV11 runs passed with the same synthetic fixture. A source-only baseline archive resides in a random temporary directory; the execution policy rejected its verified-directory recursive removal, so the baseline archive and extracted public source remain at C:UsersyancAppDataLocalTempah-ux-baseline-0b2e36abca8e48589c1e66641fe601f1. No live runtime DB, authentication data or pending operator state is in that copy.
- go test -mod=readonly -count=1 ./... — PASS at 6c1c94f. Windows local default suite: cmd/agent-harness 152.182s, activation 9.913s, core 0.362s, MCP 8.348s, nativecontrol 1.026s, nativequeue 0.564s, observe 0.444s, scheduler 0.478s, store 46.565s. IDAG has no direct test files.
- go vet -mod=readonly ./... — PASS, exit 0 at 6c1c94f.
- go build -mod=readonly ./... — PASS, exit 0 at 6c1c94f.
- A prior complete local source suite, vet and build passed at the U12 implementation boundary. Final verification above includes the later scoped label and targeted fixture corrections. No hosted CI was triggered. Native and scheduler opt-in probes were not selected.

Independent review: the separate approval_readonly_review session examined each source slice with focused Go fixtures. Findings included bearer/URL/private-path screening, conflicting choice scope, partial stream attribution and restore/dispatch fences, combined mobile budget, conditional contingency fit and accepted-before-retirement capture readback. Confirmed material findings were corrected; the reviewer rechecked the corrections, including the bounded nonserialized label integration, and reported no remaining material finding. Final permutation/recorded-wake tests were author-verified after the review, with no subsequent production code changes. These were independent source/fixture reviews, not protected live acceptance.

No escape ledger entry is required for the newly specified v1.1 behavior or findings caught before slice acceptance. The original accepted-gate histories remain intact.

Rollback: after checking for intervening edits, revert only the owned source/test and documentation checkpoints in reverse dependency order. Preserve unrelated .gitignore, .agents/, .playwright/ and prior completed evidence. The optional repository-owned skill was never installed. No database downgrade or runtime removal is required.

## Original attended recovery gate — BLOCKED, unchanged

The prior signed-in transport-loss qualification recovered original native reviewer thread 01a28c84-2e82-7a82-832b-facbc7a1669a, turn 01a28c84-2ee2-7752-ae95-28026431eebb and outbox 4dd0bc9b-843b-4443-9d88-c6fee40a4d2c under replacement grant 4 after genuine acknowledgement loss. Actual task_complete_native_handoff native approval replay request numeric 0, payload SHA-256 62c0826b13c885af1c1262758dc8fb8180a526855abefa0eca5359c74fd08208, was observed. The official native client attached to the same original turn. The window expired at 2026-12-19 04:20:40 UTC without confirmed human/native disposition or productive handoff. The isolated runtime was disposed. Timeout established neither denial nor approval. There is no actionable request from that historical runtime. Preserve all completed mission evidence and pending operator actions.

The next decision is a separately authorized bounded new signed-in transport-loss qualification with direct human native disposition, followed by independent verification of the original productive handoff and closeout if eligible. Do not restart the disposed trial. No new authorization was inferred or requested in this local track. Harness approval responses remain disabled.

## U14 — DEFERRED at local handoff

No scheduling, installation, enrollment, session creation, approval or connected testing. U14 and the distinct signed-in transport-loss qualification require separate future authorizations. Director availability alone conveys neither authority. Stop after this local handoff.

Subsequent Director authorization and connected Desktop/mobile observations are recorded separately in [U14 qualification](06-U14-QUALIFICATION.md).
