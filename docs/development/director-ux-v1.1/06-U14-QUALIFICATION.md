# U14 attended UX qualification

2026-12-21 — **Connected Desktop and mobile read-only qualification verified, with presentation limitations.** The Director separately authorized this read-only disposable UX qualification after the signed-in recovery trial. No installed production component was replaced.

| Check | Result | Evidence |
|---|---|---|
| Current source | Verified | `c4b678c938b66d989c83123204a075c0c3748fb8`; hosted Windows Test, Vet, Build passed in [run 50827013301](https://github.com/rcreecy/agent-harness/actions/runs/50827013301). Installed Codex CLI 0.178.0-alpha.5. |
| Fresh disposable target | Local setup | Unique project folder basename `director-ux-u14-dc45256c`; project ID `3f9d674f-0fa7-4c59-b7d6-4794e561ab76`. Bootstrap created project-local MCP config using the exact freshly built Harness executable. No global installation or active-project edit. |
| Project-local inspection package | Local copy verified | Repository-owned v1.1 `harness` skill copied under the disposable repository's `.agents/skills/harness`; SHA-256 of both SKILL.md files `8b625cee456303d830f5acede85cc62161d157df4e0417d06bfb1255b1ecf2f2`. The uninstalled broader candidate remains separate. |
| Project-only preflight | Local real MCP verified | Current `project_status` returned exact project ID, MANUAL activation, ENABLED store dispatch mode, zero live assignments, zero tasks/missions/sessions, no recurring wake. `coordinator_context` returned -32602 coordinator control unavailable. No write tool called, no workers launched. |
| Desktop skill discovery, project-only chat | Connected, partial | Director linked the disposable folder as `director-ux`. Fresh thread `01a2992c-9bf5-7b73-9725-12f23fa635eb` successfully called `project_status` and reported that the coordinator-only read was unavailable. The model reported discovering the skill; the original prompt prohibited reading its contents. |
| Authorized coordinator read and context change | Connected verified | Director linked the dedicated stable coordinator workspace. The fresh chat read the project-local shipped skill and called `project_status`, `coordinator_context` and `coordinator_director_briefing` at grant 1. Replacement grant 2 retained the same workspace and conversation. The previous stamped briefing read failed; a refreshed context and grant 2 briefing succeeded. |
| Mobile readability and follow-up | Connected verified with Director observation | Director confirmed phone readability and sending “What needs me?” in the same chat. Native transcript shows the exact user message, all three scoped reads at current grant 2, and a conservative decision answer. Device source and layout are Director-reported. |

After Desktop registration, use the fresh project's native skill discovery to invoke the shipped read-only inspection skill. Observe project-only response and denied coordinator access without a remembered mission ID. If available, separately enroll the disposable coordinator through the existing protected setup, and link the dedicated read-only planning workspace. Maintain manual activation and no native dispatch grant, scheduler or worker. Confirm a same-chat scoped follow-up and stale grant/context change on the disposable target. Ask the Director to inspect the compact result via iOS Remote and report observed device behavior; if the mobile device is unavailable, preserve the partial gate. Native prompt decisions remain official-client-only, and U14 does not constitute connected multi-mission lifecycle or native recovery closeout acceptance.

The earlier connected recovery request completed its original signed-in handoff, but the disposable probe failed at unconfirmed snapshot cleanup response before mission completion. See the new historical entry in [the recovery acceptance ledger](../CONTROL-PLANE-ACCEPTANCE.md#bounded-recovery-trial-checkpoint). No native approval response was issued by Harness. No rerun of that disposed runtime occurred.

## Recovery readback fixture hardening

The observed cleanup error did not retain a detailed native frame or durable post-cleanup record. Its cause remains unclassified. The isolated test now inspects the exact current-grant snapshot record after an unconfirmed cleanup response, requires the original READY identity, two version transitions, exactly one cleanup attempt, no remaining cleanup obligation and physical absence, and revalidates the grant. It never resends removal. Unconfirmed cleanup fails the run. This adds fixture evidence recovery without changing production cleanup, native permission policy or acceptance.

`TestRecoveredSnapshotCleanupReadback` passes actual disposable store tests for READY/PENDING refusal, false physical removal, stale version, altered immutable identity and displaced grant. Independent review identified and verified the exact identity correction. Windows `go test -mod=readonly -count=1 ./...` passed (cmd 132.512s, activation 9.074s, MCP 13.074s, store 41.121s; other packages passed). The final exact identity test-only correction passed the focused regression in 0.272s; final vet and build exited 0. No second signed-in reviewer or cleanup resend occurred. The prior actual result remains partial; local fixture hardening is not an observed native closeout.

The Director reported a late approval interaction, without an independently correlated exact native request choice. The verified handoff and archived reviewer are the observed evidence. The Director also reaffirmed that routine individual worker approvals and terminals are unacceptable in the final workflow. The attended recovery selector retained native handoff approval deliberately for this qualification; its one official-client exception remains an intervention. The normal headless claim-only route has separate narrowly scoped fixture qualifications. The final coordinator experience must avoid routine native decisions and exceptional terminal use, and route unavoidable material decisions through the protected qualified interface. ADR-022 response functionality remains disabled. Native permission enforcement and protected independent acceptance remain mandatory.

## Connected Desktop observations

The Director linked the initial project and the one grant-following coordinator workspace in Desktop. The initial project-only chat observed zero work and a missing coordinator read surface. After that check, the disposable store received two synthetic blocked tasks. Guide verification requires passing independent guide tests. Parser validation requires passing independent parser tests. No worker or native socket was delegated. The initial grant selected Guide verification, with a concurrency ceiling of one. The project remained manual with no wake registration.

Coordinator thread `01a2992f-6514-74a2-9abe-57956d91c016`, turn `01a2992f-660c-78f1-b0f9-6a828d73b989`, successfully read the exact project-local `.agents/skills/harness/SKILL.md` (command exit 0), then called all three advertised read operations successfully. The Director briefing at grant 1 reported:

> **Current mission — Guide verification fixture** · Active
>
> - **Attention** — Blocked until independent guide tests pass.
> - **Progress** — 0 accepted with evidence, 1 blocked.
> - **Activity** — Unknown. One observed free slot.
> - **Next** — Satisfy the guide test dependency.
> - **Outlook** — New starts are unconfirmed.

The chat added a separate coverage disclosure that two project missions existed, only Guide verification was in its current grant, and decision coverage was incomplete. The five briefing bullets were rendered with a heading and coverage text beyond the strict five-line presentation budget. This is a presentation limitation in the model response; the native skill picker and phone layout are not independently established by a text transcript.

The scoped operator setup then replaced grant 1 with grant 2 for Parser validation using `coordinator enable --expected-version 1 --max-concurrency 1 --stable-workspace --confirm`. The returned workspace was identical. In the same Desktop chat, turn `01a29930-6073-78b1-87fe-1c73b79dfeac` attempted `coordinator_director_briefing` at version 1 (tool failed; the chat reported MCP -32602), refreshed `coordinator_context` (completed), and called the briefing at version 2 (completed). It reported Parser validation and the independent parser test blocker, with no old Guide mission facts in the current briefing. Neither the workspace nor the chat was relinked or restarted.

Independent readback via `coordinator status` confirmed active grant 2, the new mission and the same workspace. Each task returned BLOCKED, version 2, generation 0 and `native_required: false` via the real CLI task reader. No worker provision, native decision, scheduler mutation or task transmission took place. The two tasks remain inert. The grant has no native execution capability; it remains available for inspection of the retained qualification evidence. The scope rotation is a sequential one-mission grant check, not the connected simultaneous-membership qualification.

## Connected mobile observation and disposition

The Director confirmed that the briefing was readable on the phone and that they sent “What needs me?” from the same coordinator chat. Independent Desktop transcript readback shows that exact user message in turn `01a29932-ce06-71d0-ae05-f5d993759189` (completed in 8.831 s). The model called `project_status`, `coordinator_context` and `coordinator_director_briefing` with grant version 2. All three calls completed. Its actual response was:

> **No decisions currently visible that need you.**
>
> Decision coverage is partial for Parser validation fixture. The approval inbox is unavailable, so I can’t rule out pending approvals.
>
> No actions taken.

The chat retained the current mission after grant replacement and disclosed the missing approval inbox instead of asserting that no approvals exist. No mutation tool, worker launch, scheduler action or native approval response appears in that turn. The device attribution and readability are the Director's direct observation. The exact input, same conversation, completed scoped calls and output are independently observed in the native transcript; it does not expose device provenance or the physical display.

U14's authorized read-only Desktop and mobile observations are complete. The strict five-line final presentation and native skill-picker selection remain qualified limitations. No actual approval request was present to test its routing. This observation proves a responsive decision-status read and safe coverage disclosure, not approval execution, simultaneous mission delivery or recovery closeout. The two synthetic tasks remain blocked and the disposable grant has no native execution delegation. No further live testing is authorized by this checkpoint.
