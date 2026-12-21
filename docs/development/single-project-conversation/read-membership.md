# Project read membership qualification

2026-12-21. Director-approved disposable source increment under [ADR-023](../../decisions/023-project-read-membership.md). Baseline `0f609a8d99dfbd3acf132a198d55eee52e666e58`, source checkpoint `1b6bcea07ec450b6174b753e06e8129032daaa69`. Branch `codex/profile-execution`. The previous v2 and supplemental results remain historical evidence.

## Authority and lifecycle

The optional project read membership is separate from the existing single-mission mutation grant. Its record in `runtime_state` keys by project and current grant version. The trusted operator store operation compares the expected membership revision, validates up to seven distinct initialized same-project peer missions, and writes the membership and scoped audit event atomically. The record binds coordinator session, grant version and dispatch epoch. A new grant requires explicit reissue. Restore and changed epoch invalidate the record. No schema migration or new store is needed.

The fixture-only MCP adapter uses the exact current grant for the primary mission, plus a read-only SQLite snapshot for authorized peers. The shared scoped progress, accepted evidence, pending review reference and workstream readers run against exact project/mission predicates. Current grant and membership are reread after the authorizing snapshot, and again after the primary observation. Changed scope returns no view. Peer native activity, actionable native prompts, eligibility and unattended progress are unconfirmed; no native callback is invoked for a peer. The displayed mutation-grant mission and peer READ_ONLY status are distinct.

Neither the membership record nor conversation focus grants a peer mutation. Existing report reads still require the precise mission grant. The user must receive the existing protected review route for a peer request. Review claims are not acceptance. Neither read membership nor the fixture approval comparison issues authority to answer a native request. The optional membership revision travels with the focus, typed intent preview and synthetic native-return identity. A changed membership invalidates prior assent or return comparisons.

The production adapter's private opt-in remains false and is only enabled in package fixtures. No CLI, MCP mutation, remote hook, scheduler, configuration or installed activation path can create or enable it. The store writer is a trusted local operator-side API, exercised only in disposable stores. It is not evidence of separately authenticated human authority. No live project or runtime was touched.

## Acceptance evidence

| Milestone | Status | Evidence | Blocker | Next |
|---|---|---|---|---|
| Persisted membership | Fixture verified | `TestProjectPersistedMembershipFixture` real store open/reopen and two authorized mission views; hidden same-title mission and foreign project excluded | Installed adapter remains disabled | Separate live operator issuance/activation review |
| Peer visibility | Fixture verified | Same test shows one accepted evidence reference, held workstream and ASSIGNED durable task, activity unknown; `TestProjectMembershipPeerReviewReadOnly` exposes a current review reference while report bytes and foreign review artifact lookup are refused | No qualified peer native observation or exact live protected disposition | Preserve read-only fallback |
| Mutation boundary | Fixture verified | Actual peer task priority and hold release refused with all logical rows unchanged; primary hold succeeds; no writer tool or catalog entry; typed peer intent denied | Peer mutation requires existing independent mission-specific grant | Use current exact grant |
| Shared capacity | Fixture verified | Same fixture maintains two cooperative assignments in the shared slots, original peer SUBMITTED_UNKNOWN receipt and custody across membership changes and replacement | No native concurrency claim | Existing slot and custody authority |
| Revocation and replacement | Fixture verified | Membership revoked during callback aborts the entire read; old focus and preview invalidated; displaced grant denied; new grant has one visible mission until explicit reissue | Actual Desktop replacement unqualified | Separate connected test |
| Transaction integrity | Fixture verified | `TestProjectReadMembershipAtomicityAndRestore` injected audit failure leaves no authority record; corrupt and restore-pending data refuse; `TestProjectReadMembershipConcurrentRevision` synchronized same-revision requests yield one success and one stale denial | Race toolchain unavailable | Retain current transaction and dispatch lock |
| Conflicting evidence | Fixture verified | `TestProjectMembershipConflictingPeerReview` suppresses conflicting decision and marks coverage partial; `TestProjectNativeReturnContinuity` refuses stale membership synthetic disposition | Native return producer unqualified | Official native path |
| J01 | Partial, stronger local evidence | Steps 08, 10 and 14 now use actual durable three-mission membership, replacement reissue and retained evidence; 09, 12 and 13 continue to refuse absent authority | Protected capture, cross-mission control and live host use unavailable | Separate qualification |

Original and supplemental case ledgers remain intact. X01, X02, X03 and X06 now have stronger actual-disposable-read evidence. PC14 remains blocked on cross-mission write authority and shared edit provenance. PC03, PC40 and PC47 remain at their recorded host limits. J01 remains BLOCKED at the product level despite passing the fixture's assertions and deliberate negative outcomes.

## Generated mobile briefing

Output from `TestProjectPersistedMembershipFixture` at the source checkpoint. The peer's durable guide task is ASSIGNED. The output correctly leaves live activity unknown.

```text
Guide: Guide has a hold on new dispatch. Other work may continue if eligible.
Guide (read only) · 1 accepted with evidence; activity unknown.
Parser · 0 accepted with evidence; activity unknown.
Visible missions; some evidence is incomplete.
New unattended starts are unconfirmed. Inspect scoped gates.
```

The same fixture reports two original occupied slots, a persisted unknown-delivery queue reference, and explicit membership reissue after replacement. The peer-review fixture reports one protected read-only review reference and an exact-report denial. No report body is included.

## J01 updated ordered trace

| Step | Actual fixture observation |
|---|---|
| 01 | DISCUSSING; no admission. |
| 02 | Operator fixture initialized research slot; one already-enrolled cooperative reviewer claim. |
| 03 | Research fixture report accepted under TEST gate; options compared in recorded synthetic claim. No protected native attestation. |
| 04 | Option two draft checked; three peak slots and three provisions; independent review remains. |
| 05 | One explicitly preauthorized engineering slot initialized; duplicate receipt unchanged. |
| 06 | Operator fixture supplied independent guide task; two actual cooperative assignments under shared capacity. Project coordinator has only engineering grant. |
| 07 | Scoped status returned while original directive pending. Governance discussion only; barrier qualification is a separate fixture. |
| 08 | Durable read membership shows engineering, guide and accepted research. Separate synthetic native wait identifies official interaction; unattended starts unknown. |
| 09 | BLOCKED foreign guide task priority change under current coordinator scope; no work or occupied slot changed. |
| 10 | Replacement grant verified; old membership fenced, explicit reissue recovered all three visible missions. Original manufactured queue receipt remains SUBMITTED_UNKNOWN, no resend. |
| 11 | Statement alone unresolved; exact synthetic disposition fixture separate from unconfirmed handoff. |
| 12 | BLOCKED protected exact capture/checks; assigned work cannot be treated as accepted. |
| 13 | BLOCKED protected closure and cross-mission guide resume. No acceptance, cleanup or publication performed. |
| 14 | Same read membership, accepted research evidence and guide ownership visible; next objective requires draft. No new admission. |

## Independent review

A separate reviewer checked the snapshot, epoch and grants, read-only catalog, original wrapper compatibility, peer disclosure and local test evidence. The initial scope and transactional fixtures passed. Follow-up peer review references, J01, proposal fencing and concurrent revision fixtures passed. The reviewer identified a partial-coverage wording edge; conflicting review observations now explicitly preserve PARTIAL and a focused regression passes. Final stale-membership native-return comparison was self-reviewed and focused-tested. No material authority defect remained.

U14 is DEFERRED, connected lifecycle remains UNAUTHORIZED and signed-in productive recovery remains BLOCKED. The previous native recovery observation and exact pending/expired historical evidence are unchanged. The next separate decision is live operator authority issuance and harmless connected scope-read qualification, with mission-local mutation controls preserved. No trial was started or scheduled.

## Verification commands and results

Windows amd64, Go 1.27.4, CGO_ENABLED=0. No AGENT_HARNESS opt-in variables were present. The previous complete source suite passed and was repeated after the conflict-coverage correction.

- `go test -mod=readonly -count=1 ./...` exited 0 (cmd 144.427s; activation 10.334s; core 0.375s; MCP 14.302s; nativecontrol 1.011s; nativequeue 0.594s; observe 0.447s; scheduler 0.509s; store 46.652s; IDAG has no direct tests).
- `go vet -mod=readonly ./...` and `go build -mod=readonly ./...` exited 0.
- Focused `go test -mod=readonly -count=1 ./internal/mcp ./internal/store -run '^(TestProject|TestDirector|TestCoordinatorObjectiveHistory|TestCoordinatorMissionProgress|TestNativeHandoff|TestCoordinatorToolsRequireLiveGrantOnDedicatedConnection)'` passed MCP 10.385s and store 4.007s.
- The final test-only stale membership assertion was added after the full test command started; `go test -mod=readonly -count=1 ./internal/mcp -run '^TestProjectNativeReturnContinuity$' -v` passed in 0.157s. No production code changed after the full, vet and build commands started.
- `go test -race -mod=readonly -count=1 ./internal/store -run '^TestProjectReadMembershipConcurrentRevision$'` could not start because cgo is disabled. The actual concurrent revision fixture passed in the ordinary suite.
- Installed-runtime, signed-in, existing live readback, Desktop, iOS and seeded upgrade probes remained outside the local fixture assignment and their usual opt-in prerequisites were absent. No hosted CI, publication or operational configuration change occurred.

All source and store fixtures used temporary directories owned by the tests. Existing unrelated modified `.gitignore` and untracked `.agents/`, `.playwright/` remain outside the commit. Origin is unchanged.
