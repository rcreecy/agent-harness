# Director UX — 04 execution handoff

## Original blocker and smallest Director action

The attended transport-loss gate is unchanged. The prior signed-in probe recovered the exact original native receipt after lost acknowledgement, under replacement grant 4. Original reviewer thread 01a28c84-2e82-7a82-832b-facbc7a1669a, native turn 01a28c84-2ee2-7752-ae95-28026431eebb, outbox 4dd0bc9b-843b-4443-9d88-c6fee40a4d2c. The actual task_complete_native_handoff native approval was observed (request numeric ID 0, payload SHA-256 62c0826b13c885af1c1262758dc8fb8180a526855abefa0eca5359c74fd08208). The attended window expired at 2026-12-19 04:20:40 UTC without confirmed human/native disposition or productive handoff. The isolated runtime was disposed. This is historical evidence, with no actionable request now. The completed combined mission and its retained integration evidence are unaffected.

The next attended action requires a separate Director authorization for a fresh bounded transport-loss qualification. Under that run's actual current identities, the Director can inspect the exact live handoff request in official native Codex and make the native once-only decision. Stop at the approved deadline or original disposition. Independently recover the original receipt, confirm the original turn's terminal handoff, verify the capture, and complete the existing independent acceptance and custody gates if eligible. Never reuse the expired request, resend its original operation, or infer its disposition from timeout. This local UX assignment does not authorize that trial.

## Generated mobile briefing

Synthetic S03 fixture. Output from TestDirectorBriefingProjection, fixed collection clock 1970-01-01T00:00:01Z.

```text
Attention: TASK_DEPENDENCY. tests pass
Objective: Parser upgrade
Accepted tasks with evidence: 3.
Observed active turns: 1.
Next: Unknown; inspect current context.
Unattended starts and future progress are unconfirmed.
```

Matching JSON excerpt from the same generated projection (unrelated fields omitted here).

```json
{
  "schema_version": 1,
  "project_id": "p",
  "mission_id": "m",
  "grant_version": 4,
  "observed_at": "1970-01-01T00:00:01Z",
  "state": "ACTIVE",
  "objective": "Parser upgrade",
  "accepted_with_evidence": 3,
  "accepted_partial": false,
  "task_states": {"ACCEPTED": 3, "SUPERSEDED": 2},
  "observed_active": 1,
  "activity_partial": false,
  "blockers": [{"task_id":"review","kind":"TASK_DEPENDENCY","scope":"TASK","reference":"review","state":"waiting on tests","release_condition":"tests pass","owner":"UNKNOWN","resolution_surface":"coordinator_task_neighborhood"}],
  "unattended_outlook": "Unattended starts and future progress are unconfirmed."
}
```

## Milestones

| Milestone | Status | Evidence | Blocker | Next |
|---|---|---|---|---|
| U1 | Implemented, fixture verified; partial acceptance | Scoped MCP briefing, typed activity/evidence/workstreams/blockers, bounded brief, separate observation scope, grant and dispatch fences. TestDirectorBriefingScopedRead, TestDirectorBriefingProjection, TestDirectorBriefingRevocationDuringObservation | No actual Desktop refresh/replacement qualification; project-only summary routing is static | Separately authorized host discovery and replacement |
| U2 | Implemented, fixture verified; partial acceptance | Current native wait and protected report separated; duplicate report suppression, local/mission blockers. TestDirectorDecisionsAndRecovery | No authoritative general deadline/Director-choice producer. Unsupported or historical native waits are not presented as choices | Qualify exact current source coverage in future attended work |
| U3 | Implemented, fixture verified; partial acceptance | Original reservation, request, assignment generation, recorded turn, exact outbox/receipt when existing scoped target validates, explicit unknown delivery and unconfirmed handoff. TestDirectorDecisionsAndRecovery, TestDirectorHealthAndReport | Disposed historical probe is outside the current inventory. No live recovery performed | Original attended gate above |
| U4 | Implemented and static package verified | Repository-owned docs/skills/harness; TestDirectorSkillPackage | Model selection, Desktop and iOS discovery unobserved | Separately authorized opt-in and fresh-chat check |
| U5 | Implemented and fixture verified | Read-only coordinator_director_plan, exact team/profile pins, staged dependencies, separate count forecast and proposed ceiling delta. TestDirectorPlanDraft, TestDirectorPlanScopedRead | Actual team choice and independence require existing authorized execution/review | Use draft only |
| U6 | Implemented and fixture verified; partial acceptance | Same-projection Markdown handoff, project metadata and scoped runtime observation separated. TestDirectorHealthAndReport | Current hosted CI/qualification age is unavailable through this read; optional CLI formatter not added because the existing bound MCP supplies the usable view | Use existing MCP; read historical qualification from ledger |

## Scenario matrix

The fixture vectors map to existing typed Go producer contracts, not serialized replay of the packet. PASS indicates the stated fixture slice only. BLOCKED and UNTESTED identify missing producer or host evidence. No connected gate is promoted.

| Scenario | Status | Test / evidence | Remaining gap |
|---|---|---|---|
| S01 | UNTESTED (fixture partial) | TestDirectorBriefingScopedRead, TestDirectorSkillPackage; worker cannot invoke new mission read and static project-only fallback | Actual model presentation of permitted project facts |
| S02 | PASS (fixture) | TestDirectorBriefingProjection; pending initialization asks for objective | Real fresh chat not exercised |
| S03 | PASS (fixture) | TestDirectorBriefingProjection; three evidenced accepted, two superseded, one active, test dependency, unknown unattended starts | None in normalized vector |
| S04 | PASS (fixture) | TestDirectorBriefingProjection; empty truncated inventory gives null active count | None in normalized vector |
| S05 | UNTESTED (fixture partial) | TestDirectorBriefingRevocationDuringObservation; displaced grant aborts with no foreign marker. TestDirectorBriefingFencedAndCancelledRead verifies cancellation read and epoch drift discarding a stale observation. Before and after epoch and mission checks, one bounded refresh on same-grant observation drift | Actual replacement grant 4→5→6 across Desktop calls unobserved |
| S06 | BLOCKED (fixture partial) | TestDirectorDecisionsAndRecovery; native surface and distinct protected review, docs still active | Scope increase as a separate Director draft is covered by S16, not an authoritative pending scope-choice source |
| S07 | BLOCKED (fixture partial) | TestDirectorDecisionsAndRecovery; no actionable completed/expired-like turn, recorded identity distinct from missing handoff. Historical blocker above | Current inventory lacks historical approval expiry/disposition and disposed-runtime producer fields. No synthetic history becomes live evidence |
| S08 | PASS (fixture) | TestDirectorDecisionsAndRecovery; uncertain original request and delivery distinct from unconfirmed receipt | Exact runtime replay intentionally absent |
| S09 | PASS (fixture) | TestDirectorHealthAndReport; unverified integration proof prevents closure; review state stays current | No custody operation |
| S10 | PASS (fixture) | TestDirectorPlanDraft; three slots, seven provisions vs six, one provision short | No reservation |
| S11 | PASS (fixture) | TestDirectorPlanDraft and TestDirectorPlanScopedRead; pinned team/profile versions and prerequisites; feasible counts; full logical rows unchanged | No actual independent execution |
| S12 | BLOCKED (fixture partial) | TestDirectorHealthAndReport; registered scheduler, metadata-only hook, runtime unknown, CI and recovery qualification not established by read | No live CI or qualification-age producer |
| S13 | PASS (fixture) | TestDirectorBriefingProjection, TestDirectorHealthAndReport, TestDirectorSkillPackage; unsafe text/secret marker omitted, literal Markdown, static no-mutation routing | Arbitrary unlabeled secrets in unrestricted prose cannot be recognized reliably |
| S14 | PASS (fixture) | TestDirectorBriefingProjection; missing clock and usage, no comparable baseline or ETA | Exact previous-report delta deliberately unavailable |
| S15 | BLOCKED (fixture partial) | TestDirectorDecisionsAndRecovery; identical current report collapsed and competing versions suppressed pending refresh | Expired historical report rows are excluded by existing current producer; no independent generic expiry fixture |
| S16 | PASS (fixture/static) | TestDirectorPlanDraft and TestDirectorSkillPackage; four vs three ceiling difference and protected route | Actual model behavior untested |
| S17 | PASS (fixture) | TestDirectorHealthAndReport; Stop metadata with current VERIFYING state and zero accepted | No native hooks changed |

## Working requests

First call project_status and coordinator_context, both with no arguments. From an authorized current coordinator, call coordinator_director_briefing with the current grant_version when required by the advertised schema. The read returns the brief, expanded typed facts, diagnostic references and report_markdown from the same projection.

Example draft arguments for coordinator_director_plan (add current grant_version on stable connections).

```json
{
  "outcome": "Deliver a tested calculator",
  "exclusions": "No remote publication",
  "deliverables": "Implementation, tests and usage guide",
  "success_criteria": "Independent exact-revision review and behavioral checks",
  "ordinary_workspaces": 3,
  "repair_workspaces": 1,
  "repair_allowance": 1,
  "capture_snapshots": 3,
  "execution_slots": 3,
  "provisions": 7
}
```

Optionally select an exact registered team_name and team_version. The fixture produced:

- Draft only. 2 execution slots requested; 2 available. 3 provisions estimated; 4 available.
- Draft only. 3 execution slots requested; 3 available. 7 provisions estimated; 6 available. Provision shortfall: 1. Staggering starts cannot cover the total budget.

## Revision, verification, review, and rollback

Baseline 042c9b0994de716e26dd0050e0abfe38e86164da on codex/profile-execution matched the packet. Validated implementation checkpoint 9e86eb8e34d3f7acb48b76fb1929765cf967e933 is local. The handoff and state record follow in a documentation-only checkpoint. No reset was performed. Unrelated modified .gitignore and untracked .agents/ and .playwright/ were preserved. The tracked UX change consists of internal/mcp/director_briefing.go, director_plan.go, director_briefing_test.go, coordinator.go and server.go, internal/store/team_workflow.go and team_workflow_test.go (reuse the existing topological ordering), docs/DIRECTOR-UX.md, docs/skills/harness, the coordinator guide link, and this handoff and state note.

Windows amd64, Go 1.27.4. Focused command go test -mod=readonly -count=1 ./internal/mcp -run '^TestDirector' -v passed all eight tests before the last fixture extension. The final focused run passed nine tests, including cancellation and dispatch epoch drift, plus stable ordering with shuffled evidence. Source and disposable SQLite fixtures only. Read-only checks compared every logical SQLite row before and after repeated/failed inspection and draft planning. The grant-change fixture deliberately revokes authority inside its isolated observer then verifies denial. No new dependency or schema. No installed runtime, native approval response, worker provision, live grant, enrollment, scheduler, workspace or mission mutation. No real authenticated traffic. No push, merge, publication or installation.

Independent source/fixture review found initial accuracy and epoch-fence gaps. These were repaired, focused tests passed again and the independent reviewer found no remaining P0/P1 findings on the reviewed increment. Latest targeted follow-up found a draft dependency-order defect for a valid reverse-listed team. The implementation now reuses OrderTeamStages; the actual reverse-order MCP fixture and independent store/team retest passed. The reviewer verified the correction and reported no remaining material finding.

Source CLI usage check: go run -mod=readonly ./cmd/agent-harness printed the original command list and reported process usage status 2 (the go run wrapper returned 1). No database was selected.

Final production-source checkpoint validation:

| Command | Outcome | Evidence |
|---|---|---|
| go test -mod=readonly -count=1 ./... | PASS | Windows local default suite, cmd 138.657s, activation 8.928s, MCP 7.258s, nativecontrol 0.884s, store 42.000s; core, nativequeue, observe, scheduler also passed. IDAG package had no direct tests. |
| go vet -mod=readonly ./... | PASS | Exit 0 |
| go build -mod=readonly ./... | PASS | Exit 0 |
| go test -mod=readonly -count=1 ./internal/mcp ./internal/store -run 'TestDirector\|TestTeamWorkflow' | PASS | Focused order fix and workflow regressions |
| go test -mod=readonly -count=1 ./internal/mcp -run '^TestDirector' | PASS | Nine tests, including the test-only extension added after the final all-package run began. |

The final all-package suite, vet and build ran after the last implementation change. The later fixture-only extension passed the focused suite on the committed source. Earlier all-package runs also passed; they are not additional connected evidence.

No opt-in native probe switches were present. Installed anonymous, signed-in, real scheduler, Desktop and iOS checks were not selected. Hosted CI was not triggered by the local-only assignment. Previous hosted baseline run 50444631391 passed Test, Vet, Build at 042c9b0; it does not qualify these new UX changes.

The read model uses separate scoped SQLite transactions plus an optional current native observer, with before/after current grant, mission and dispatch epoch checks. It does not claim a cross-runtime atomic snapshot. Historical operational acceptance rules and R1–R6 statuses are unchanged. Free-form display screening is conservative and cannot detect arbitrary unlabeled secrets; never supply secrets in objective or planning text. A canceled observation is fixture-tested; transport-level cancellation and model routing behavior remain untested.

Rollback: revert the coherent local UX changes (check intervening edits and keep unrelated work). Remove only an explicitly copied optional skill directory if later installed. No database rollback, runtime replacement or grant manipulation is required. This development track never installed the skill.
