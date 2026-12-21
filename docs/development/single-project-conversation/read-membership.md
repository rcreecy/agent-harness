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

## Connected disposable read-membership qualification

2026-12-21. The Director authorized the connected simultaneous-mission check in the existing U14 coordinator conversation. The accepted [ADR-023 amendment](../../decisions/023-project-read-membership.md) limits the newly reachable operator interface to the stable, disposable, MANUAL planning connection. `coordinator project-read-membership` requires exact expected grant and membership versions, explicit peer mission IDs and confirmation. The permitted grant is ordinary and has no native, artifact or exceptional execution delegation. The stable adapter rechecks eligibility and exact grant before returning its expanded view. Project-only, pinned and general installed routes cannot enable it. No MCP mutation was introduced. The native approval response route remains disabled.

The normal entry point regression `TestDisposableStableProjectReadMembership` proves default one-mission read, explicitly issued membership, stale revision refusal, hidden mission exclusion, peer priority refusal, denied MCP membership issuance, operator guards, displaced stamp refusal, no replacement inheritance, exact reissue and revocation. Existing membership, peer review and restore fixtures pass. `TestProjectPersistedMembershipFixture` also injects loss of final eligibility and requires rejection of the entire observation. The separate reviewer inspected the CLI, binding, native authority, catalog, late eligibility check and test evidence and found no remaining material blocking defect. The manifest guard test is synthetic; it does not represent a live concurrent manifest edit.

The isolated project `director-ux-u14-dc45256c` already contained two synthetic active missions, Guide verification and Parser validation. Both tasks remained BLOCKED at version 2 and generation 0. Current grant 2 authorizes Parser mutation only and has a one-slot coordinator ceiling. The approved operator command issued membership revision 1 with Guide as the sole peer. No native or scheduler authority was added. Through the actual refreshed stable MCP executable, direct readback returned `AUTHORIZED_MEMBERSHIP`, `CURRENT_MISSION_GRANT` for Parser and `READ_ONLY` for Guide. Both activities were unknown, and new starts remained unconfirmed. `coordinator_project_resolve` resolved Guide at grant 2/membership 1 without retargeting mutation authority. The exact Guide priority mutation returned “task is not in the granted mission”. The real project status returned two blocked tasks, zero of two project assignments, no native delivery or recurring registration, and MANUAL activation.

```text
Parser validation fixture: Parser validation fixture waits until Independent parser tests pass.
Parser validation fixture · 0 accepted with evidence; activity unknown.
Guide verification fixture (read only) · 0 accepted with evidence; activity unknown.
Visible missions; some evidence is incomplete.
New unattended starts are unconfirmed. Inspect scoped gates.
```

The disposable executable was atomically refreshed in place with SHA-256 `8e1337d5822e7d73461cd547ea2a9940e9fe39cb65a6175b783cc16ebb19a3ca`. The previous executable remains as the rollback copy with SHA-256 `2b905fa311076a1d8d2772797d54945fce963872e7bdfc73979ce71360b1fbd5`. No installed shared executable, native policy or stable workspace configuration changed. The existing Desktop conversation `01a2992f-6514-74a2-9abe-57956d91c016` initially used the old process and returned `CURRENT_GRANT_ONLY` in turn `01a29938-f41f-7601-ab79-8124adb80747`. Only its idle isolated MCP child was stopped. In turn `01a29939-85ba-7ae2-9465-d7c04b640d23` the native client reported `Transport closed` and refused to reuse stale context. Desktop exposes no scoped reconnect operation accessible to this check. The Director was asked to restart Desktop once without relinking or creating a chat. The actual two-mission Desktop read remains blocked by that reconnect, not by local membership issuance. No worker window, worker provision, native approval, protected acceptance or scheduler job occurred.

Connected execution of multiple missions and simultaneous cross-mission mutation authority are still unavailable. The authorization and evidence in this increment cover simultaneous read membership, conversation focus and the existing mission-specific mutation fence. Shared occupied-slot behavior has prior isolated fixture evidence; the connected project has zero occupied slots. Do not claim concurrent native interval evidence or original uncertain receipt recovery from this read-only setup.

Final Windows deterministic checks passed: `go test -mod=readonly -count=1 ./...` (cmd 143.307s, activation 12.088s, MCP 16.004s, store 46.091s and all remaining test packages passed), `go vet -mod=readonly ./...`, and `go build -mod=readonly ./...`. Focused final CLI/MCP/store regressions passed (3.853s, 0.836s, 0.514s). Opt-in signed-in probes were not selected. This qualification did not rerun historical hosted CI or claim race execution.

### Same-chat connected qualification after restart

The Director confirmed that Codex Desktop was restarted. The original conversation remained `01a2992f-6514-74a2-9abe-57956d91c016`. The isolated executable retained SHA-256 `8e1337d5822e7d73461cd547ea2a9940e9fe39cb65a6175b783cc16ebb19a3ca`. One scoped coordinator MCP process was present. The following actual turns completed with no new chat or workspace link.

| Turn | Connected evidence |
|---|---|
| `01a2993c-adb5-78b1-a54f-8c2f0baa8398` | Context, grant 2 project briefing, Guide topic resolution using membership 1 and context refresh all succeeded. Both missions visible; Guide read-only, Parser mutation authority. Topic resolution did not retarget the grant. |
| `01a2993d-428e-7fc2-86b6-0225f90a33b8` | Following the explicit ordinary planning grant replacement, the old grant 2 briefing call failed (reported MCP -32602). Fresh context and grant 3 briefing succeeded, showing Guide alone and `CURRENT_GRANT_ONLY`. Membership was not inherited. |
| `01a2993d-918c-7853-889f-2c675cab5e3a` | After explicitly issuing Parser as the read-only peer at grant 3/membership 1, fresh context, project briefing, Parser topic resolution and context refresh all succeeded. Both missions were visible and Guide retained mutation authority. Coverage was partial; current activity and new starts were unconfirmed. |

The exact final connected report stated that Guide had `CURRENT_MISSION_GRANT` and Parser had `READ_ONLY`. Guide and Parser each had one blocked task awaiting their independent tests. The chat acknowledged that Guide's coordinator concurrency ceiling is one and that available activity was unknown. Independent real MCP reads immediately before and after a denied Parser priority change under grant 3 returned identical task states, versions (2), generations (0), priorities (0) and project capacity (zero live assignments, two effective slots, capacity version 1). The mutation returned `task is not in the granted mission`. Activation remained MANUAL with no recurring wake or native delivery. No worker, native approval or task progression occurred. The protected grant rotation and read membership reissue were operator actions expressly scoped to the disposable qualification.

**Connected simultaneous read membership, conversation topic continuity and replacement fencing are verified.** The result establishes visibility in one native Desktop chat and preserves existing mission-specific mutation authority. Both missions remain visible in the disposable conversation for inspection. No live concurrent native execution, occupied capacity contention, original unknown-delivery receipt recovery or cross-mission mutation authorization was exercised here. Those gates retain their separate fixture and connected evidence classifications. Harness approval responses remain disabled.

## Concurrent native mission execution preparation

2026-12-21. Director authorized a separate connected overlap trial in the same U14 Desktop conversation, with no worker terminals or routine approvals. The preceding connected read milestone was pushed to origin `f2f0b6d` and verified by remote ref. The isolated project's actual preflight was MANUAL, with no rollback procedure, native observer, activation canaries or scheduler evidence. The existing enrolled coordinator was the original project-only source chat, not the actual stable Desktop conversation. Safe native transfer requires a completed prior mission under the existing rules; the two synthetic planning missions were intentionally blocked and must not be falsely completed.

The narrow [ADR-023 amendment](../../decisions/023-project-read-membership.md) now permits a pristine disposable MANUAL blocked planning project transfer, with no execution history, external effect, restore fence or recurring wake. All tasks must be blocked generation zero, and the existing exact native workspace readbacks and enrollment revocation are retained. The focused `TestNativeStableTransferOfUnstartedBlockedPlanningProject` proves READY-peer refusal and safe blocked transfer. `TestUnstartedPlanningTransferRejectsDurableDispatchHistory` proves refusal of an existing dispatch batch. The previous completed-mission transfer test still passes. The active read membership predicate now permits only verified disposable ACTIVE managed writer grants with both canaries and exact private route/worktree pool. It confers no peer mutation capability. The active flag test is synthetic, not live activation. Separate review confirmed the guard, found the batch-history edge, and verified its repair and scoped active adapter. Full Windows test passed (cmd 140.151s, activation 10.107s, MCP 13.779s, store 44.687s and every other applicable package passed), vet and build passed. Signed-in opt-in probes and race were not selected.

Real operator transfer using the independently reviewed candidate succeeded. The prior project-only enrollment and grant 3 were displaced, with revoked grant 4 read back. The actual stable chat `01a2992f-6514-74a2-9abe-57956d91c016` is now the approved enrolled coordinator and the same stable workspace anchor was preserved. The disposable executable was atomically refreshed at its existing path (SHA-256 `37a92333ff53d5929602cdc1e67fb42c51ae80de46fbd9b282a1b6caa4b271a4`); previous build `8e1337d5822e7d73461cd547ea2a9940e9fe39cb65a6175b783cc16ebb19a3ca` retained as rollback. The rollback procedure is recorded, ordinary planning grant 5 uses ceiling 2, and read membership revision 1 reauthorizes Parser as peer. Both old synthetic tasks remain blocked. The old Desktop connection rejected the new enrollment in turn `01a29946-ce67-7360-8b08-c6346bffbabf`; it did not silently adopt a different enrolled identity. A new scoped metadata-only `UserPromptSubmit` observer was staged in the same stable workspace, tested with a foreign session input (no observation), without touching global hook settings. Native trust and the first actual prompt observation remain required. The Director was asked to restart Desktop once, trust the actual disposable observer if prompted, and send `Check Agent Harness activation`. No additional workspace link or chat is needed.

The disposable Git root now has a local base `9e90fa33ef4f8728cd0c0f4b2965077423f37bec` with two independent Go test contracts. The old read-only missions remain as evidence. The trial plan is to admit two new bounded implementation missions for `Add` in `sum.go` and `Multiply` in `product.go`, each with its independent test file. Both native grants must use concurrency ceiling 2 and the same direct private runtime/profile and exact workspace pool/base. Limit the whole trial to two writer and two independent reviewer fresh provisions, no repair or retry without a material decision. Use the previously qualified claim-only two-tool route with the exact project DB binding; keep native approval responses disabled. Workers need no shell, Git, broad permissions or native approval response to produce their bounded files. Record actual native start/end intervals separately from shared occupied-slot capacity. If an original operation is uncertain, preserve that custody and use only the existing exact-receipt recovery path. Keep each capture and review mission-local and verify independent Go tests against the captured revision. Operator grant rotations must be recorded as interventions. No automatic scheduler recurrence, project publication or broader authority is selected.

Current blocker: the scoped native prompt observer and refreshed Desktop connection must be observed before actual native/scheduler evidence and the two one-time canaries can run. No signed-in private runtime or workers were started, no scheduled job registered, and no approval response sent. A retained separately isolated signed-in observation profile has the previously recorded unchanged configuration digest `0772345e3306d8e0ca26e0c7c5773587247e20372e7da14d7285d41cf2826c88`; installed Codex reports `0.178.0-alpha.5`. Reuse only after exact runtime/claim-only policy and sign-in readback, without changing the profile's persistent native permissions. If actual native approvals are necessary, fence the trial at the precise wait; no worker terminal is authorized.

The additional actual SQLite regression `TestFreshWriterCrossMissionRotationPreservesSharedCapacity` uses synthetic native start receipts and real store reservation, claim and recovery operations. Mission A starts under its grant, the exact same runtime route is reissued for mission B, and B consumes the second project slot. The third fresh reservation is refused by `errAssignmentCapacity`. Reissuing A and reopening SQLite preserves the same assignment, outbox and start receipt and both occupied slots. Original and foreign grant recovery requests are denied. Independent review found no material issue. Focused fresh writer, transfer history and current cross-mission regression passed in 0.850s, and store vet passed. The test has no native actions or observed execution intervals. It provides a prerequisite for the connected run while native activation is blocked.

The Director reported a full workstation reboot after Desktop could not relaunch. The disposable executable and current grant 5 remained present. In the same native chat, turn `01a2996d-c096-7f10-b1eb-b1a76814cffb` completed both coordinator context and project status reads on the new enrolled binding. MANUAL activation and absent native dispatch delegation were confirmed. Native hook coverage remained UNKNOWN and no trust prompt appeared in that turn. The real activation evidence command still returned `native observation evidence unavailable: no observation found`. The Desktop connection blocker is cleared. The remaining precondition is the actual trusted project prompt observation. The Director was asked to confirm the scoped observer trust in Desktop Settings and submit one prompt in the same chat. No worker runtime or canary was started.
