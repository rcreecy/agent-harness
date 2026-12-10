# Native coordinator and worker MCP discovery

**Evidence ID** NC-02, 2026-12-09 Pacific. **Classification** Real Codex App Server and stdio MCP discovery in a disposable workspace, without inference. **Scope** Coordinator capability discovery and role separation for domains 5.1, 5.2, 5.4 and 5.11. This contributes evidence to scenarios A, G and J in the [acceptance ledger](CONTROL-PLANE-ACCEPTANCE.md).

## Reproduction

Run `python scripts/probe-coordinator-mcp.py` from the repository. The observed run completed in 3.5 seconds on Windows build 26300 with Go `1.27.4 windows/amd64` and Codex CLI `0.174.0-alpha.17`. The script built a fresh executable with `go build -trimpath` from worktree code at HEAD `0b393f46526f059d0635bf4bd4116152027a48e8` with uncommitted coordinator and probe changes. The executable SHA-256 was `eb5dd3575eb6922a4647c5e76a4847fa034186d8c79250a4904017a0a3baf411`.

The lab created a disposable Git repository, Agent Harness state root, and file-backed Codex home. The only trusted paths were the fixture worker repository and dedicated coordinator workspace in the child process's temporary config. The app-server used stdio, disabled apps, hooks and plugins, and validated `account: null` with refresh disabled. The model endpoint used loopback port zero. Native threads used `read-only` and `on-request`. The probe started no turn, sent no MCP tool-call RPC, and created no network listener.

The lab operator used the Harness CLI to bootstrap, admit one inert task, approve enrollment of a runtime-issued thread, and grant coordinator control for that mission. The generated worker and dedicated coordinator MCP configurations were unmodified. All runtime discovery used `mcpServerStatus/list` with the observed native thread ID, exact server name, and `detail: "toolsAndAuthOnly"`. [Codex App Server protocol](https://developers.openai.com/codex/app-server) · [Codex project trust settings](https://developers.openai.com/codex/config-reference)

## Observed results

| Check | Expected | Observed |
| --- | --- | --- |
| NC-02a, worker workspace | The worker sees cooperative MCP without operator-delegated controls. | Runtime thread `01a25c44-49c3-7bd3-93f6-32cf9f483e32` initialized `agent_harness` and discovered 14 cooperative tools, including `task_claim`, `task_checkpoint` and `project_status`. All three delegated tools were absent. A lookup for `agent_harness_control` returned an empty page. |
| NC-02b, dedicated coordinator workspace | The coordinator sees the three delegated operations and only the allowed read operations. | Runtime thread `01a25c44-4aa4-7530-b8a7-fb57670816fb` initialized `agent_harness_control` and discovered `coordinator_context`, `coordinator_task_admit`, `coordinator_set_concurrency`, `project_status`, `status_get`, `task_get` and `knowledge_query`. A lookup for `agent_harness` returned an empty page. |
| NC-02c, separation and cleanup | Observe tool discovery without a model turn, with isolated temporary state removed. | Both stdio MCP registrations reported initialized with auth status `unsupported`. No `turn/started` event appeared. The app-server process exited 0 and its temporary root was removed. |

The grant's approved enrollment referred to native thread `01a25c44-49ef-77d3-8b6b-683ba27978ab`, which the runtime allocated before the dedicated workspace was provisioned. The differently identified workspace thread subsequently discovered the granted controls. This verifies workspace-scoped launch and discovery. The stdio status and workspace binding provide no authentication of the native chat identity.

The first probe run observed the same native separation but exited nonzero because its expected dedicated allowlist incorrectly included `observation_get`. The final run checked the four allowed read tools as implemented. Direct grant validation, mutation denial, revocation and literal SQLite path handling were checked separately with `go test ./internal/mcp ./internal/store -run 'TestCoordinator|TestSQLiteOpensLiteralDatabasePath' -count=1`.

## Remaining verification

No model used the discovered tools. Desktop and iPhone attachment, tool invocation through a productive coordinator chat, native approval interaction, runtime worker provisioning, unattended execution, and coordinator recovery with active assignments remain outside NC-02. No live scheduler or existing project was accessed. The CLI setup and grant decisions were fixture operator actions.

## NC-06 — Native read-only MCP calls

`python scripts/probe-coordinator-mcp.py` now calls `mcpServer/tool/call` for `project_status` on both workspaces and `coordinator_context` on the dedicated workspace. Both status calls returned the configured disposable project. Coordinator readback included one READY task and the granted mission at version 1. Both cross-workspace tool lookups were empty. The unauthenticated server exited 0 with no turn-start event and removed temporary state. Native model-driven tool invocation, Desktop approval, and iPhone Remote remain open. [Codex App Server RPCs](https://developers.openai.com/codex/app-server)

The working tree was based on `a05fd095208e39ec1b9c27451b713b9c84a55aad`. The first passing trimmed build had SHA-256 `0691296aa480e55b1b3b5dd86367e6e0625e9d7a44378d703716a461a9244d9f`.

The expanded probe passed at build SHA-256 `e8c010dd713f1012f0182452a9539fc01c7b2e30c066ec39c2ba55363492d213`. It verified scoped state with `activation_mode=MANUAL` and `dispatch_mode=ENABLED`. The Codex subprocess and coordinator MCP used distinct local app-data roots. The project-local MCP declaration passed the installed Agent Harness state base to its own process only. The native process reported the three new task-control tools on the delegated connection and omitted them from the worker connection.

## NC-07 — Connected Desktop project discovery

**2026-12-09 Pacific.** The operator opened `C:\dev\agent-harness\lab\desktop-validation-20261209\project` in a fresh Desktop chat. App-provided turn evidence records thread `01a25c6b-cb6a-75d2-9815-2914878d1383`, turn `01a25c6b-cd91-75f1-abad-66ab5ed7c04e`, and a completed `agent_harness.project_status {}` item `exec-48334eff-51e9-4792-a7de-29126c3b5d8c`, duration 13 ms. The turn completed in 6.723 seconds on `gpt-6.2-sol`, with zero shell command items. The operator relayed that the project was empty with two assignment slots. The matching manifest reports project `d7eb8ac7-92a8-4687-bb6f-874df52d5d2e`, revision 1 and `MANUAL` activation. The trimmed build digest was `da346269313ca91832c385e8e6231622f2166cc0d22cf2a3816800e8742e8d97`.

The first operator attempt used a chat with the development repository as its current directory and reached the lab MCP via a shell subprocess. Count that attempt as a setup error. The corrected turn ran from the exact disposable workspace. The operator performed the workspace selection. No approval prompt is evidenced in the inspected turn. This case verifies connected Desktop discovery and readback. Delegated planning, productive dispatch, and iPhone Remote are separate cases.

## NC-08 — Desktop initialization and tool catalog continuity

Connected Desktop thread `01a25c71-15de-74a1-aef2-28722c556af7`, turn `01a25c71-1849-7bf2-abf1-e246fd02497f`, completed `coordinator_initialize` through its configured `agent_harness_control` server. It read back the active objective in the same chat. The initial catalog omitted planning tools until the mission became active. Desktop retained that catalog after initialization. A fresh shell-launched stdio connection admitted and reprioritized three tasks, set capacity to three, and left zero assignments. The connected chat read back the result. The shell fallback is an operational deficiency for scenarios A and M. [Details](STATE.md#2026-12-09-checkpoint--disposable-three-lane-plan)

The repair advertises the grant's planning tools while the mission slot is still pending. The write transaction continues to deny pre-initialization planning. `TestCoordinatorInitializesObjectiveBeforeAdmittingWork` tested denial, initialization, catalog equality, then admission and concurrency using the initial tool names. `python scripts/probe-coordinator-mcp.py --pending-initialization` verified the identical catalog in one native runtime thread before and after fixture initialization. The native connection read the active mission and mutation availability. The fixture initialized the objective through local stdio, performed no model work, and cleaned up. It ran on Codex `0.174.0-alpha.17` with trimmed build SHA-256 `cab6acd6b1685fac8386ffb43274e8d3eee22182190a1ba4b7a9093318af6880` based on `2f9004236a849bf25b11b5a1f9388dfe8ae1fa9a`. Desktop validation of the repaired startup catalog remains open.

## NC-13 — Connected iPhone Remote project status

The operator supplied `Pasted Image 1.jpg` from iPhone Remote showing the disposable chat `Configure mission and add tasks` on `cmdcntr · coordinator-1`. The attachment SHA-256 is `94c90cf8fbce360e3951a7cca62d324f569d57ec739dfad2930b31c0f77a03bd`.

The Codex app turn read matched the screenshot's prompt and response. Thread `01a25c71-15de-74a1-aef2-28722c556af7` used the dedicated disposable coordinator workspace. Turn `01a25c7b-68f6-7a70-b56c-f5b8c7f36bc8` started at `2026-12-09T20:25:21Z` and completed in 3.772 seconds. Its only tool item was `agent_harness_control.project_status {}`, item `exec-6ccd8157-6be2-48e1-9db7-931ffe1f1cd6`, which completed in 5 ms. The response reported mission `ACTIVE`, three `READY` tasks, and effective capacity 3. The turn contained zero shell command items.

This verifies read-only iPhone Remote supervision of the current disposable coordinator for AH-018, V-02 and the compact status portion of V-29. The screenshot establishes the mobile surface and the app record establishes the MCP operation. Mobile approval, blocker and acceptance reports, and productive execution remain open.

## NC-15 — Delegated committed artifact verification

`python scripts/probe-coordinator-mcp.py --artifact-verification` installed a fresh Harness binary in a disposable project scoped to an empty Codex profile. The lab granted only the approved Git verifier in the selected mission. The isolated coordinator discovered the verification tool and the worker catalog omitted it. The worker made a cooperative fixture claim and checkpoint through MCP before the coordinator invoked `coordinator_verify_artifact` without a supplied revision.

The App Server ran on Windows Codex `0.174.0-alpha.17` and Go `1.27.4`. The build SHA-256 was `bafa02ede7c9e7c424caa7202ea6440d4775b49a042c1e2dd5b1831cb7703b46` from source base `b2f378a` with the delegation changes. Coordinator `01a25cb6-6a1a-7aa0-985c-e8124dc7b994` read task `7ab47390-2ed1-48a7-b34a-1943977be7b7` as `ACCEPTED`. Git observed the 29-byte `verified-artifact.txt` blob at `1899b2579ef2981ed87973cfaaa333dedf5db8a7` with SHA-256 `b1054cd475c1ad30eddc85870c7cc3f9a7249bf18003dc039e9898057754ea56`. Evidence `a5166ac8-9e86-45a9-944b-e9d900831be0` was `OBSERVED`. The server exited 0, no model turn started, and the temporary root was removed.

The probe verifies native MCP invocation and readback for delegated committed-byte acceptance. Productive native delivery, Desktop and iPhone invocation of this tool, and general command verification remain open.

## NC-17 — Coordinator blocker and acceptance readback

The extended `python scripts/probe-coordinator-mcp.py --artifact-verification` ran on anonymous Windows Codex `0.174.0-alpha.17` with Go `1.27.4`. It built the interruption checkpoint `d9665ed` with the readback changes. The build SHA-256 was `395d43de82598f7989378743d3fe4e90bf120ca46bd9181fafdb160e1604c972`.

Coordinator `01a25cc5-923a-7c23-9276-57836c3abab1` held disposable task `7db9b6c1-b78f-4ac8-96ad-bb26f369c4d5`. One `project_status {}` showed `BLOCKED`, reason `DEPENDENCY`, and release condition `Fixture prerequisite confirmed`. It then resolved the hold, used a cooperative worker fixture for handoff, and called the delegated artifact verifier. `project_status {}` and `task_get` returned the same recorded decision for the accepted task. The exact Git revision was `23ba14883864f9504cf8840c79baa411e9fe8ff2`, decision event `6d94f48a-fecc-4948-b5e5-e5292264900f`, evidence `13207784-f98a-49d5-a662-eb37d781a3f3`, decision assurance `OBSERVED`, evidence source `LOCAL`.

The server exited 0 and removed the disposable root. No model turn started or human intervention occurred in the probe. The status tool keeps bounded recent task details and full task-state totals. A historical generic acceptance with no attributable evidence remains `ACCEPTED` and reports `EVIDENCE_UNATTRIBUTED`. A protected review reports operator decision assurance separately from any worker claim. This verifies the native MCP reporter, with the new blocker and acceptance outputs on actual iPhone Remote still open.

## NC-18 — Connected Desktop blocker and acceptance report

The operator opened the new disposable project `lab/mobile-readback-20261209-625021d2/project` in Codex Desktop. The operator supplied the chat result, and the Codex app record matched it. Chat `Check Agent Harness task status` was `01a25cc9-c7a5-76f2-825f-afed2d2edc59`. Turn `01a25cc9-c99f-76e3-98f1-0ee39bfd1341` completed in 7.586 seconds. Its sole tool call was `agent_harness.project_status {}`, item `exec-2989384c-8419-42e2-b96f-15368b0f3327`, which took 15 ms. There were zero shell commands in the turn.

The Desktop response reported the `DEPENDENCY` hold and that the operator must confirm the disposable fixture input. It also reported the observed decision evidence `5bb850f2-581f-4e37-9ed7-bbf24ee02639` for `deterministic acceptance`. The result matches the preflight SQLite/MCP readback. The two task outcomes came from synthetic fixtures, with manual activation and zero live assignments. The operator performed the initial workspace and tool interaction. Native run-level approval and productive task execution require separate evidence.

## NC-19 — Runtime status indicators in scoped project readback

`python scripts/probe-coordinator-mcp.py --artifact-verification` repeated the anonymous native probe on Windows Codex `0.174.0-alpha.17`, using source base `cbec331` and the status changes. Build SHA-256 was `8e44652a93f8263ce58fbebb419191bc1233bd943a64b01c95bdb464abe0e69a`. The worker and coordinator read the same `UNKNOWN` scheduler check and `NONE_RECORDED` registration. The snapshot reported `UNKNOWN` hook coverage and zero locally recorded native directives. Coordinator `01a25ccb-2ff7-7d81-8ba8-517e30bdf5bb` also passed the artifact readback. The server exited 0, removed its temporary root and started no model turn.

SQLite coverage exercised a matching hook record behind 51 newer foreign observations, exact project delivery counts, and a malformed unresolved directive. The latter produced `PARTIAL` delivery coverage with zero foreign counts. Scheduler status comes from the matching installed manifest. Live trigger health and approval behavior remain separate observations.

## NC-20 — Planning controls through one native MCP connection

The extended `python scripts/probe-coordinator-mcp.py --pending-initialization` used unauthenticated Windows Codex `0.174.0-alpha.17` and source base `79adaaa`. Build SHA-256 was `1fe1987bd79c1aa0854ae42c5752c678a1f9ec81d7329b2fed1ee481973d6679`. The same scoped native coordinator connection initialized the mission, read its unchanged catalog, admitted a task, obtained its version, set priority to 4, reduced capacity from 2 to 1, and read back one `READY` task with zero live assignments. Native coordinator `01a25ccd-e308-70d1-89d0-6b457a91ce38` received task `6648047b-cb4e-46e5-b93d-1f144fbcf26f`. The server exited 0 and removed its disposable root. No model turn or operator intervention occurred after initialization of the probe. Connected Desktop execution of the same planning sequence remains open.

## NC-23 — Connected Desktop planning without a shell fallback

After the operator authorized planning only, the disposable project received grant version 1 with ceiling 3 and pending mission slot `118df2d0-c639-4b7c-a09f-fb5227659515`. The first planning prompt was sent through a ChatGPT chat with no local working directory. It invoked no tool and left the slot pending. The app listed the correct local workspace, and an independent read-only MCP startup check found all 13 tools in the delegated workspace.

The operator retried in the project-scoped Desktop chat `Create desktop planning mission`, native chat `01a25cd8-8ce0-7813-b412-60472cf5ff38`. Turn `01a25cd8-8f05-7172-9c72-86c1ea28ed5d` completed in 23.533 seconds. Its 15 completed Harness tool calls included context, initialization, three admissions, three priority changes, concurrency, individual task reads and project readback. The app also recorded one app-summary callback. It recorded zero shell commands. Key items were initialization `exec-68e97cf8-a321-4d66-bb1a-5df86a3c868d`, concurrency `exec-f08abd74-c673-41f2-a761-cfff2bbb2a38`, and project readback `exec-60a54591-a2a8-40eb-baff-abf426753061`.

A fresh read-only MCP process confirmed objective `Validate connected Desktop planning`, mission `ACTIVE` version 2, policy version 2, effective capacity 3 and zero assignments. All three implementation tasks use `TEST`, state `READY`, version 2 and no prerequisites.

| Task | Priority | Durable task ID |
|---|---:|---|
| Build verification | 3 | `a857c1d5-0261-4bf2-b88d-22fd1771f7c9` |
| Documentation review | 2 | `dcf4e4e2-9723-4354-966e-5cd2a14357a4` |
| Recovery rehearsal | 1 | `e365c7f3-0237-4238-8b47-75f97910a4a4` |

The setup used explicit operator authorization and the operator selected the local project. The wrong-surface attempt is recorded as a workspace selection problem. The successful planning operation needed no CLI or direct worker interaction. The grant carries no native worker provisioning, dispatch, or scheduling authority. Productive orchestration and the complete A–M workflow remain open.

## NC-28 — Recoverable artifact handoff discovery

`python scripts/probe-coordinator-mcp.py --artifact-verification` passed on Windows Codex `0.174.0-alpha.17`, Go 1.27.4 and source base `b9e3bf9` with the handoff discovery change. The executable SHA-256 was `d7dc2307c1075aae103d975b499e05a7e8a86830ccafeb5ae1521520084bb95f`. The unauthenticated App Server used real coordinator and worker MCP subprocesses, disposable SQLite, and a pinned Git fixture. No model turn ran. The probe exited 0 and removed its temporary root.

`coordinator_context` returned `NONE` before the fixture checkpoint. After a cooperative handoff, it returned `PENDING` and task `3c662f48-1e3b-48f6-8a3e-1e4605f188a6` at version 5. The probe passed the listed entry directly to `coordinator_verify_artifact`. The verifier accepted exact revision `c84a04ed993aa3d3e26674cbcb2d6fc08260aefb` with evidence `21f5bd27-5e57-4012-a539-23df7bc27bd7`, source `LOCAL` and assurance `OBSERVED`. A fresh status read matched the evidence and context returned `NONE` again. [Probe report](../../lab/codex-native-validation-20261209/artifact-handoff-discovery.json)

Go regression fixtures cover cross-mission exclusion, revoked and planning-only grants, and exclusion of retired and invalid-policy handoffs. This establishes the action discovery and verification contract for a fresh coordinator connection. Desktop replacement during productive work and autonomous execution of the next eligible task remain open.

## NC-30 — Scoped mission pause and resume

The anonymous `TestProductiveHarnessTask` artifact preflight used the private Windows Codex `0.174.0-alpha.17` runtime, Go 1.27.4 and the installed coordinator MCP executable. Source was based on `443e722` with the mission pause change. The CLI grant used synthetic activation gates. The ephemeral caller in the delegated workspace read the capability, paused the mission from `ACTIVE` v2 to `PAUSED` v3, read back the pause, received a `WAIT` decision on a new reconciliation request and resumed to `ACTIVE` v4. The fixture also provisioned one disposable reviewer, admitted no tasks or directives, started no model turn and completed cleanup. [Probe trace](../../lab/codex-native-validation-20261209/mission-pause-native-probe.log)

Store and activation fixtures exercised a live existing assignment, fresh claim and retry rejection, unrelated mission eligibility, task holds during pause, stale version rejection and replay of a persisted pre-pause decision. Independent review identified a race between pause and continuation finalization. Continuation now holds the Windows dispatch lock through finalization and leaves changed assignments unresolved after an interrupted attempt. Connected Desktop use during productive worker activity remains open.

## NC-32 — Scoped reviewer enrollment retirement

The anonymous `TestProductiveHarnessTask` preflight on Windows Codex `0.174.0-alpha.17` and Go 1.27.4 provisioned a disposable reviewer through the installed MCP server. The build SHA-256 was `1c282fce258da8afd02faeb77fb99684ce2120a945a7dab29b3336cbcd0e3b33`, from source base `1a3d93e` with the retirement change. The retirement call used the current grant's reservation ID. The store returned `RETIRED`, a separate worker-status read confirmed the enrollment, and a native `thread/read` confirmed that thread `01a25d11-723f-72f3-9eb9-ec62e7ea9aea` remained idle. No task, directive, model turn or approval response occurred. The fixture gates were synthetic, the probe exited 0, and its temporary root was removed. [Probe trace](../../lab/codex-native-validation-20261209/reviewer-retirement-native-probe.log)

`TestRetireDelegatedReviewerPreservesOutstandingOwnership` checks that a live assignment or exact unresolved delivery still fences retirement. It also checks forged and revoked bindings, one audit event after replay, and that replay cannot retire an enrollment later restored by the operator. The native idle observation is point-in-time. The operation changes Harness routing. Native archive and retirement during a productive coordinator chat require separate verification. `go test ./... -count=1`, `go vet ./...` and `go mod verify` passed after independent source review.

## NC-33 — Recover exact dispatch across a coordinator MCP restart

`TestProductiveHarnessTask` ran in anonymous artifact preflight with `AGENT_HARNESS_PRODUCTIVE_MCP_RECOVERY=1`, Windows Codex `0.174.0-alpha.17` and Go 1.27.4. The Harness build SHA-256 was `43be75e8506439c718e361d81bf406b501e40093d0c9fd49d7d69063495d47e4` from source `abd446f` with the recovery change. A fixture exercised the production claim and native queue functions, then closed its database without finalizing the continuation. This injected the restart boundary after recording the queue receipt.

A new native coordinator MCP connection `01a25d16-b33d-7f21-a6a8-bd86e343f0db` discovered the request in `coordinator_context`, replayed it twice, and recovered queue `01a25d16-b301-7df0-bd18-3ccda85492b9`, assignment `1540d348-8d16-464f-b247-939516eea679`, and outbox `b00ffaed-2948-44d2-a0e1-b94839edfdff`. Read-only SQLite confirmed one live assignment and one `SUBMITTED_UNKNOWN` directive. The finalized request disappeared from the unfinished list. The probe passed and cleaned up its disposable project. It used synthetic activation and an anonymous runtime, with no confirmed worker receipt or productive turn. [Probe trace](../../lab/codex-native-validation-20261209/dispatch-restart-native.log)

## NC-34 — Independent route stays eligible when a native worker is limited

`TestProductiveHarnessTask` used `AGENT_HARNESS_PRODUCTIVE_MCP_RECOVERY=runtime-routes` with the anonymous artifact preflight and Windows Codex `0.174.0-alpha.17`. The trimmed build SHA-256 was `1a18e3e40f3fb399f913eca254bb2cf2390539afa94012d7b6cf335b3035b836` from source base `69184f7` with the routing change. The probe enrolled two distinct read-only native threads, with a fixture-only second role binding and synthetic activation. It injected `budgetLimited` into the reviewer Goal without consuming model usage.

One actual `coordinator_reconcile` reported `NATIVE_GOAL_LIMIT_REACHED` for higher-priority task `e92a87cc-d24b-4b0a-8f3c-00855549a921`, kept it `READY`, and queued independent task `c54a5b6b-1b26-43f3-a915-9a298051c17f` to peer `01a25d1d-2713-7c81-b1ef-63a9f177c3ef`. Queue `01a25d1d-29c5-7d43-9dc7-b6ab53c75140` matched one live assignment and one `SUBMITTED_UNKNOWN` directive. The probe exited 0. Go regressions cover a priority backlog, replay, all routes waiting and a stalled inspection with a responsive peer. This establishes independent native queue selection. Productive branch progress, runtime-triggered exhaustion, and writable peer provisioning remain open. [Probe log](../../lab/codex-native-validation-20261209/runtime-routes-native.log)

## NC-35 — Delegated exact reviewer interruption

Windows Codex `0.174.0-alpha.17` ran `go test ./internal/activation -run '^TestProductiveHarnessTask$' -v -count=3` with the anonymous artifact preflight and `AGENT_HARNESS_PRODUCTIVE_MCP_RECOVERY=reviewer-interrupt`. The trimmed Harness build SHA-256 was `fa631c92e7aa77c6bed8f2a8109585fc1e4e4faac4f88e3139d7d700e2b47f10` from source base `7b4e610` with the interruption change. The test issued the explicit interruption opt-in through the installed CLI and ran the real MCP server in the delegated workspace.

The fixture persisted one assignment, started an inert native turn in the anonymous profile, and paused its Goal. The coordinator tool used the exact turn from worker status. In the first trial it interrupted turn `01a25d24-2ada-7963-99a5-5c71cb6c19de` for reviewer `01a25d24-2834-7c63-8304-c471a554a954`. Replay returned the same result. A separate native inspection confirmed `interrupted` and a paused Goal with zero tokens. SQLite retained assignment `bff91bd3-a4a8-4b44-aaab-b66e345bfde8` in `ASSIGNED`. All three trials exited 0 and removed their temporary roots. There was no operator intervention. The fixture's directive was never submitted to Codex. [Probe log](../../lab/codex-native-validation-20261209/reviewer-interruption-native.log)

Independent source review found a race with coordinator replacement. The approved enrollment check now runs under the dispatch lock before reservation, and the reviewer confirmed the fix. The suite, vet, module verification and diff check passed. Productive worker interruption, connected Desktop execution and writer recovery remain open.

## NC-36 — Coordinator replacement fences the prior connection

Windows Codex `0.174.0-alpha.17` ran `go test ./internal/activation -run '^TestProductiveHarnessTask$' -v -count=3` with anonymous artifact preflight and `AGENT_HARNESS_PRODUCTIVE_MCP_RECOVERY=coordinator-replacement`. The trimmed Harness build SHA-256 was `f02e64aed11a4e9c62acf0cd008fd1b466039b180e70665b0f6f3056b9f843d8` from source base `71ab771` with the replacement change.

The original MCP admitted a task and the fixture claimed it for a read-only reviewer. After observed native replacement thread `01a25d2a-d618-7b32-84a5-9d6e160734ba` was approved in the first trial, the already-open prior MCP returned unavailable and rejected another admission. The replacement grant opened a fresh workspace connection. No-argument context and project status recovered mission `4c31aec5-e255-40d4-a5e7-993d7b16cd09` and the outstanding task. SQLite confirmed assignment `44949269-d6bc-4c8b-8513-0e21c6d42634` was still owned. Three runs passed and cleaned up. Early setup failures came from decoding the admission shape and missing trust for the second disposable workspace. Final trials used exact workspace trust in the anonymous test profile. No model turn, scheduler execution or operator intervention occurred. [Probe log](../../lab/codex-native-validation-20261209/coordinator-replacement-native.log)

Independent review and local fault injection covered a failed manifest projection followed by another approval, stale wake calls, a nonterminal wake and exact terminal scheduler readback. Live wake recovery and a connected productive Desktop replacement are still unverified.

## NC-39 — Scoped writable worker provision and dispatch

Windows Codex `0.174.0-alpha.17` ran `go test ./internal/activation -run '^TestProductiveHarnessTask$' -v -count=3` with anonymous artifact preflight and `AGENT_HARNESS_PRODUCTIVE_MCP_RECOVERY=writable-worker`. The trimmed Harness executable SHA-256 was `00408915c9dd8d1b0348db18ec3a7bef5b921b4078a044c9d76656060e7fc6ca` from source base `a3fa41b` with the integrated writer changes. An initial invocation failed before enrollment because the sanitized test process omitted the Windows user profile path. The test now supplies the observed path so ordinary-profile exclusion remains enforced.

Each trial used an existing disposable Git checkout, a private anonymous MXC runtime and separate Harness state. It enabled the explicit writable grant, discovered the capability through native MCP, provisioned one implementation worker, replayed the reservation and rejected a second writer. A canary restart was denied with no activation change. The native control then selected the bound writer ahead of an enrolled higher-priority reviewer whose route shared the fenced checkout. The installed adapter rechecked the writer's policy before queue submission. In the first run reservation `c0c4c161-12f2-41ca-8111-86da0d0aeecb` enrolled worker `01a25d41-a610-7782-9dc0-e28cbab4c61a`, with queue `01a25d41-abbf-7193-8471-1791e08f2d4a` and sole durable assignment `19a24409-0523-4129-80a7-9f1904f351b5`. All three trials passed and cleaned up. [Native trace](../../lab/codex-native-validation-20261209/writable-integration-native.log)

The test used fixture activation and no inference or operator intervention. Queue acknowledgement did not establish productive execution. Local store tests checked preexisting assignment denial, route selection, rejected second allocation, and persistence after grant revocation and reopen. Fence release remains unavailable pending an independently verified stop and disposition path.

## NC-40 — Archive and replace an unused writable worker

The anonymous writable-worker MCP probe on Codex `0.174.0-alpha.17` used a private MXC profile, fixture activation and a disposable checkout. Three runs observed archive, retired enrollment, idempotent readback, a distinct replacement and one queue acknowledgement. A final run after repairing the routing fence used trimmed Harness SHA-256 `4ff21ee33106a62cd8a26b6882b2081c4eb606e320dbb5e192c26a52094f202f` from source base `68c40d8` with this change. It archived `01a25d48-360e-7b10-bf80-6d47794d7cd7`, enrolled replacement `01a25d48-3907-7511-8a0d-e1c546d74433`, and recorded queue `01a25d48-3e01-7e03-a766-cebc50bebb51` and assignment `f31504c2-fd36-4b0c-bc00-495c08320979`. [Final trace](../../lab/codex-native-validation-20261209/writer-retirement-final.log)

Initial attempts exposed that Codex returns unloaded thread metadata after archive while its Goal endpoint no longer confirms the archived Goal. The repaired operation verifies Goal and no turn before a new archive, then reads archived membership, unloaded persistent identity and empty turn history separately. Lost-ack fixtures check that restart cannot resend the mutation. The checkout stays fenced until that readback and local retirement commit. Independent source review confirmed the retired allocation cannot regain routing after re-enrollment.

All tests ran without operator intervention or model inference. A separate anonymous stdio probe confirmed that native resume rejects the archived thread. Used workers remain out of scope for this operation because their descendants and external effects need separate disposition. [Codex App Server archive contract](https://learn.chatgpt.com/docs/app-server#archive-a-thread)

## NC-41 — Productive writer dispatch to native approval

The isolated signed-in private MXC App Server used Codex `0.174.0-alpha.17`. The existing native ChatGPT sign-in remained in its separate profile. `TestProductiveHarnessTask` ran with `AGENT_HARNESS_PRODUCTIVE_MCP_WRITER=1`, the installed Harness executable and a fresh disposable Git workspace. The binary SHA-256 was `5ed2f88d243135cfd8c073e652b1c056f718350f274b3f6f440a3a023025362a` from source `ec142e1`. Activation and scheduler readiness were fixture inputs.

The coordinator provisioned writable worker `01a25d4b-3baf-7152-954d-57fcf0514f3f` and dispatched one pinned artifact task. The native queue acknowledged `01a25d4b-3f0f-78f0-99c5-2a0262d543b5` for Harness assignment `444f1963-f433-4f39-8fbe-30c4d974ccdc`. The exact native turn `01a25d4b-3f12-7523-88a6-b4da8d68e536` emitted one completed file-change item for `writer-proof.txt`. Independent bounded file readback matched SHA-256 `da769291b34e34938fde7536180b4f29e7e181c9189be4d35ed267d195b9e6c4`. The file was absent before dispatch.

The worker then requested native approval. Coordinator status reported the same turn `inProgress` with `WAITING_ON_APPROVAL`. SQLite still reported `SUBMITTED_UNKNOWN` for the correlated queue, `ASSIGNED` for the writer task, and `PENDING` for its dependent. The probe passed those boundary assertions and removed its disposable workspace, database and runtime. An earlier run confirmed the same file change and wait before the database assertions were added. Neither trial answered an approval request. Productive handoff and independent artifact verification require a subsequent native approval trial. [Exact trace](../../lab/codex-native-validation-20261209/productive-writer-wait.log)

## NC-42 — Scoped writer dispatch hold and release

Windows Codex `0.174.0-alpha.17` ran `go test ./internal/activation -run '^TestProductiveHarnessTask$' -v -count=1` after three initial passing runs. Anonymous artifact preflight and `AGENT_HARNESS_PRODUCTIVE_MCP_RECOVERY=writable-worker` selected the isolated MXC checkout and real coordinator MCP. The trimmed Harness SHA-256 was `5b283ea9c9cb75155cc6b448937f372e2d146d61c193a829b926f150feaac724` from source base `ed224d0` with this change.

The final run enrolled writer `01a25d4f-847b-7f72-a75a-80327b33d0a7`, read back hold version 1, and observed `WAIT` with no dispatch. Releasing the hold at version 2 enabled exactly one native queue acknowledgment `01a25d4f-8972-7012-859b-987c1fa360ac` for assignment `517752e9-5e94-40b0-b455-bad8f4219c65`. The preflight used fixture activation. It passed and cleared the owned lab with zero inference and operator intervention. The SQLite regression reopened a held writer, denied new claims, fresh retries and a second checkout owner, and preserved the current owner's checkpoint authority. Independent source review found no blocking issue. Productive Desktop adjustment during an active turn remains open. [Native trace](../../lab/codex-native-validation-20261209/writer-dispatch-hold-final.log)

## NC-43 — Replacement coordinator recovers an unfinished writer archive

Three disposable anonymous runs on Windows Codex `0.174.0-alpha.17` passed `go test ./internal/activation -run '^TestProductiveHarnessTask$' -v -count=3` with `AGENT_HARNESS_PRODUCTIVE_MCP_RECOVERY=writer-archive-recovery`. The trimmed Harness binary SHA-256 was `026dfd1e4127484c20f70819ad77160c68232d1c57b601378dedcf0fe4c40a2b` from source base `0646bd3` with this change. The initial mission acceptance and activation were fixtures. The probe injected a persisted archive reservation after completion and before native effect finalization.

In the final run, replacing the coordinator revoked the previous MCP connection. The replacement `01a25d58-8300-73f1-93de-a5048bd7c09f` received an operator-equivalent recovery-only grant, discovered reservation `8e21a5d1-488e-4db0-866c-1c75adeda6ee` for native writer `01a25d58-812f-7a33-804e-844678b6c442`, and observed unconfirmed archive while the checkout stayed fenced. The probe then supplied one native archive separately to represent the original effect becoming visible. The replacement verified the exact archived and unloaded thread with empty turn history, released the fence, and replayed `ARCHIVE_RECORDED`. Dispatch and worker provisioning were unavailable to the replacement. No model turn or operator intervention occurred and the lab cleaned up. Legacy rows with no runtime pin require an original-grant replay. [Native trace](../../lab/codex-native-validation-20261209/writer-archive-recovery-final.log) · [App Server thread lifecycle](https://learn.chatgpt.com/docs/app-server#archive-a-thread)

## NC-44 — Interrupt a productive writer at native approval

Two signed-in isolated MXC runs on Windows Codex `0.174.0-alpha.17` exercised `go test ./internal/activation -run '^TestProductiveHarnessTask$' -v -count=1` with `AGENT_HARNESS_PRODUCTIVE_MCP_WRITER=interrupt`. The final trimmed Harness binary SHA-256 was `7d31e03a5b67e24fa437ff813cd8be8bb95ecfb4177727717d591b43507dba22` from source base `4eef703` with this change. Activation was supplied as a fixture. An ephemeral RPC caller used the installed grant workspace, distinct from the enrolled native coordinator identity.

The final run queued `01a25d5d-81d0-7501-a279-52df6ab6846e` for assignment `954e1ffb-ae59-468e-972b-ccb133831633` and writer `01a25d5d-7e5c-7722-91dc-aa4fcb8880ec`. The exact turn `01a25d5d-81d4-7671-bddf-069873005fdc` created the expected file, whose bounded independent readback matched SHA-256 `da769291b34e34938fde7536180b4f29e7e181c9189be4d35ed267d195b9e6c4`. Coordinator status confirmed the exact turn waiting for native approval. One delegated interrupt reached `OBSERVED`; independent native readback confirmed `interrupted` with the Goal still paused. Replay returned the stored result. SQLite retained the same assignment, checkout fence, `SUBMITTED_UNKNOWN` receipt and pending dependent. No approval was answered. Both labs cleaned up. A separate anonymous regression on the final build passed the existing reviewer interruption path with zero tokens.

The test verifies interruption of the selected native turn. External writer disposition, assignment recovery, successor execution and connected Desktop use remain open. [Writer trace](../../lab/codex-native-validation-20261209/writer-interruption-final.log) · [Reviewer regression](../../lab/codex-native-validation-20261209/writer-interruption-reviewer-regression.log) · [App Server interruption contract](https://learn.chatgpt.com/docs/app-server#interrupt-a-turn)

## NC-45 — Interruption discovery in coordinator context

An anonymous Windows Codex `0.174.0-alpha.17` App Server ran `TestProductiveHarnessTask` with `AGENT_HARNESS_PRODUCTIVE_MCP_RECOVERY=reviewer-interrupt`. The final trimmed Harness binary SHA-256 was `87fd1fc281943ae46d3fa4afb483679876ce7ddb2fe7f4d8a76e8be52d8c4500` from source base `ae996b1` with the readback implementation. Activation and dispatch were fixtures. In the installed coordinator MCP, the reviewer interruption of native turn `01a25d61-77d8-7930-9316-e98efadf59b2` read back as `OBSERVED`. Coordinator context reported the current assignment `9181f301-3751-42bb-83d6-423f7fa2d65b` and its `PENDING` delivery. The probe exited successfully with zero model tokens and no operator intervention.

SQLite coverage confirms discovery across writer interruption, database reopen and coordinator replacement. It also checks unresolved effects without an assignment and omission after an operator disposition. The recorded turn and current worker assignment are reported independently. External writer disposition and productive Desktop recovery remain open. [Native trace](../../lab/codex-native-validation-20261209/interruption-context-native-final.log)

## NC-46 — Operator-authorized native task repair

The isolated anonymous Windows Codex `0.174.0-alpha.17` App Server ran `TestProductiveHarnessTask` with `AGENT_HARNESS_PRODUCTIVE_MCP_RECOVERY=reviewer-interrupt`. The final Harness binary SHA-256 was `e85c24eacf4ce2e5bbad2f9669fcc69d506cf6a93030595176e1406c826c2a57` from source base `8d279ad` with this change. The first assignment and activation were fixtures. The native reviewer interruption reached exact terminal readback with zero tokens.

The fixture paused dispatch, quarantined generation 1, and recorded operator disposition for directive `e84cbbad-e663-474a-ae4d-04bc09384a5d`. The installed `task repair-native` command authorized one replacement generation and replayed identically on a second process. After fixture resume the installed coordinator MCP queued `01a25d66-109a-7ee2-8e83-dd0e2143325a` for assignment `30ddd425-9a16-4f0c-b9eb-0ff83b73c498` at generation 2, and the first directive stayed `RECONCILED_UNKNOWN`. The probe exited successfully with no human intervention or confirmed productive retry. The store regression covered restart, pending effect rejection, unchanged prior receipt, a later unresolved prior-worker effect and denial after spending the single repair authorization. [Native trace](../../lab/codex-native-validation-20261209/native-task-repair-final.log)

## NC-47 — Verify a committed artifact and continue once

Windows Codex `0.174.0-alpha.17` ran `TestProductiveHarnessTask` with anonymous artifact preflight and `AGENT_HARNESS_PRODUCTIVE_MCP_RECOVERY=artifact-continuation`. The final Harness executable SHA-256 was `a10c8e1039200591a1d05c3f996819ca6d0c9ed55e6a47c4f0601070042f1a1d` from source base `8a3a396` with this change. Activation and the workers' handoffs were fixtures. The first combined MCP call independently verified a Git revision for task `507d198a-b6a2-4cf9-96e8-89ac4531d8b2`, then queued dependent task `50d9cc31-4ccc-43a6-8a53-c797a160604b` with receipt `01a25d6b-cce4-7432-82f6-55e015772940`.

A fresh installed MCP connection under the same grant returned the exact acceptance and queue result. After a fixture delivery acknowledgement and handoff, the second verification reached `COMPLETE` and replay returned the same terminal response. Store tests rejected continuation from standalone historical acceptance, a stale grant and a wrong revision. A failed HEAD confirmation rolled back acceptance and its continuation intent. A focused follow-up recovered an unfinalized dispatch link after mission completion and rejected a bare decision after removing the link. The probe passed without inference or operator intervention. Native worker execution and scheduler-triggered wake remain open. [Native trace](../../lab/codex-native-validation-20261209/verify-continue-final.log)
