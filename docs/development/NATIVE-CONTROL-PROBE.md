# Native Codex control probe

**Evidence ID** NC-01, 2026-12-09 Pacific. **Classification** Real runtime, isolated app-server lifecycle without inference. **Scope** User capability domains 5.2, 5.4, 5.5, 5.7 and 5.9, and scenario prerequisites A, C, D, F, H and K. The scenario verdicts remain in the [control-plane acceptance ledger](CONTROL-PLANE-ACCEPTANCE.md).

## Environment and reproduction

- Harness baseline commit `c580a6239290bd42060c67d38db4589dbd8e1f56`. Host Windows build 26300, Codex Desktop package `26.1201.5006.0`, bundled `codex-cli 0.174.0-alpha.17`, Python 3.14.4 for the probe only.
- Run `python scripts/probe-native-control.py` from the repository. The script uses disposable workspace and Codex home directories, validates the home returned by `initialize`, and requires an empty, file-backed auth state using `account/read` with refresh disabled. Each of three app-server processes uses stdio and an environment allowlist. Apps, plugins and hooks are disabled for those processes. The worker sandbox is read-only and the approval setting is on-request. The OpenAI base URL is loopback port zero for this probe, so the activation test cannot connect to a model service. The probe starts no network listener.
- The final run exited 0 in 1.5 seconds. It used a 45-second RPC deadline with a five-second per-read cap and one intentional interruption. The script checks the original thread and turn IDs, native statuses, exact listing membership, Goal changes and persistence, three empty accounts, zero token usage, negative controls and cleanup. A failed restart read or resume ends the probe without reprovisioning. All three child processes exited 0 before temporary directory removal, which the final output confirmed. The probe made no call to the Desktop daemon or existing scheduler. No account, global configuration, live chat or job was modified.
- `codex app-server generate-json-schema --out <disposable-dir>` includes the relevant RPCs and notifications without `--experimental`. The installed feature listing labels Goals stable and enabled. The CLI still labels the app-server command experimental, and the installed binary is an alpha. These observations support a version-checked integration, with capability reporting after upgrades. [Codex App Server protocol](https://developers.openai.com/codex/app-server)

## Observed sequence

The disposable persistent thread was `01a25c2d-699f-7182-a8f3-687329a4dd45`. The automatically initiated turn was `01a25c2d-6bc1-78f3-bb4e-50e0f1c00718`. The example identifiers have no use outside this expired lab.

| Check | Expected | Observed |
| --- | --- | --- |
| NC-01a, initialize and provision | Stdio handshake and a runtime-supplied thread ID | Initialized with `experimentalApi: false`. `thread/start` returned the ID and `idle`. A matching `thread/started` notification followed. Initial exact-cwd `thread/list` was empty. |
| NC-01b, provisioned thread durability | Distinguish a loaded thread from a persisted one | `thread/goal/get` initially returned null. Creating a paused Goal with budget 100 made the thread appear in `thread/list`. After clean process restart, direct read showed `notLoaded`, resume returned the same ID with `idle`, and Goal read returned the paused objective and budget. A second thread provisioned without a Goal or turn failed direct read after restart with `-32600` / `thread not loaded`. |
| NC-01c, activate and pause | Observe side effects of Goal-state transitions | Changing to `active` emitted a Goal update and a matching `turn/started` / `inProgress`. The client issued no `turn/start`. The Goal update had no turn ID. Setting the Goal back to `paused` returned a paused Goal while direct thread read still showed `active`. |
| NC-01d, interrupt | Confirm turn termination using the exact native turn ID | `turn/interrupt` accepted the matching thread and turn IDs. The matching terminal `turn/completed` event reported `interrupted`. |
| NC-01e, restart and reconcile | Read durable runtime metadata independently of the original connection | A third app-server process listed the thread, read `notLoaded`, resumed it to `idle`, and read the paused Goal with its objective and budget still intact. |
| NC-01f, amend and retire | Confirm Goal edits and archive state by reading back the runtime | Setting an amended paused objective and budget 120 returned both values. Clearing returned `cleared: true`, emitted `thread/goal/cleared`, and subsequent Goal read returned null. The same ID appeared in the archived exact-cwd listing after archive and in the ordinary exact-cwd listing after unarchive. |
| NC-01g, unknown identity | Reject lifecycle mutations for an unknown native ID | A generated negative-control UUID failed direct read with `-32600` / `thread not loaded` and failed paused Goal creation with `-32600` / `thread not found`. |

A preliminary anonymous smoke run first revealed automatic turn launch. It stopped at a probe-driver argument error after receiving `turn/started`. The process exited cleanly and its temporary directory was removed. The recorded run reproduced the behavior with transport to inference blocked explicitly and qualified it with separate turn interruption evidence.

## Integration implications

- Native Goals are a candidate for worker execution. Establishing a paused Goal gave a just-provisioned thread a durable, discoverable native record in this build. Until that record is read back, an initial thread ID is evidence of an in-process allocation. A missing list entry alone cannot distinguish an unmaterialized session from failed provisioning.
- Treat activating a Goal as a dispatch side effect. Require the same project, assignment, authority, capacity and durable intent fences as for other dispatch. Do not send a second turn through the queue when Goal activation already could have initiated one. A lost response requires scoped readback and an explicit unknown outcome when readback cannot resolve it.
- Track Goal, session, active turn, tool and approval state separately. Pausing a Goal left the active turn running. Exact-ID interruption plus its terminal turn event establishes the turn's disposition, while any external writer or tool process requires separate reconciliation before ownership can be reclaimed.
- A live connection receives useful native events. The probe established no reconnect replay cursor or global point-in-time guarantee. On reconnect, read known thread and Goal identities and qualify observations by transport, generation and time. Unknown outcome remains a valid state.
- Direct App Server integration is viable for isolated runtime lifecycle. Existing scheduler wake/readback evidence remains in [STATE](STATE.md) and [scheduler integration](../SCHEDULER.md). Retain that trigger until productive multi-turn continuation, restart recovery and idle-worker wake behavior pass end to end. Desktop and iPhone attachment, native sandbox and approval flow with a productive turn, native credential reuse in a supported isolated namespace, budget exhaustion, and integration with Harness assignment state remain unverified by NC-01. A Goal's native status supplies no Harness acceptance evidence by itself.

## NC-03 — Read-only native inspection over a private socket

- Environment: Windows amd64, Go 1.27.4, Codex CLI 0.174.0-alpha.17. The disposable AF_UNIX endpoint rejected an inherited Windows ACL. A current-user protected DACL allowed the socket to start. An NDJSON probe through `app-server proxy` then timed out at initialize. The documented Unix app-server transport uses a WebSocket HTTP upgrade, while the proxy forwards bytes. [Codex App Server transport](https://developers.openai.com/codex/app-server)
- The implementation uses `github.com/coder/websocket v1.8.16`, ISC-licensed and with zero runtime dependencies. The HTTP client dials the exact validated AF_UNIX path, rejects redirects, and bounds connection time, messages and payloads. Neither the executable nor the IPC path is selected by worker input. [Pinned dependency](https://pkg.go.dev/github.com/coder/websocket@v1.8.16)
- `AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX` pointed at the installed binary for `go test ./internal/nativecontrol -run 'TestNativeInspector(Socket|WithIsolatedAppServer)' -count=1 -v`. Both tests passed. The socket probe used an isolated home and an empty auth account, provisioned one inert thread, and set a paused 100-token Goal. A second connection confirmed the exact workspace and thread, native idle status, paused Goal and zero Goal tokens. The disposable process, socket and directories were cleaned up.
- The CLI supports `agent-harness session native-status --project-root <root> --session <uuid> --socket <local-path>`. A confirmed read describes consecutive thread and Goal observations. Connected Desktop daemon access, live worker mutations and productive model execution remain separate gates.

## NC-04 — Reviewer allocation and native queue acceptance

Run `go test ./internal/nativecontrol ./internal/activation -run 'Test(ProvisionPausedThroughIsolatedSocket|ProvisionDelegatedReviewerThroughIsolatedSocket)$' -count=1 -v` with `AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX` set to the installed binary. Set `AGENT_HARNESS_NATIVE_QUEUE_TEST=1` to include native queue submission. The disposable AF_UNIX tests used Windows, Go 1.27.4, Codex 0.174.0-alpha.17, and an empty account with inference pointed at loopback port zero.

The native adapter started persistent thread `01a25c66-328a-7491-8ccf-95a35adc2832` in the requested workspace. Codex returned an idle thread, read-only sandbox, user-owned on-request approval, and network access disabled. Subsequent reads confirmed the exact thread and a paused 100-token Goal with zero usage. The integration test reserved a reviewer intent, enrolled the distinct runtime UUID, and replayed the same request without a second allocation. The native queue returned a correlated queue message ID for the exact reviewer. Execution and completion remain unconfirmed. Both tests passed and cleaned up the isolated processes and state.

## NC-05 — Paused Goal edits

`go test ./internal/nativecontrol -run '^TestSetPausedGoalThroughIsolatedSocket$' -count=1 -v` passed on the same installed runtime. The probe set a paused Goal on thread `01a25c66-303a-7971-b0e9-023e1116df89`, amended the objective and budget, then changed only the budget to 120 and replayed a pure pause. Readback confirmed the amended objective, budget 120, idle thread, paused Goal and zero Goal usage. Wrong identity, omitted Goal, and uncertain write checks are local protocol fixtures.

## NC-09 — One signed-in native worker turn

**Environment** Windows amd64, Go `1.27.4`, Codex CLI `0.174.0-alpha.17`, source base `32ed529`. The operator authorized a disposable Codex profile and completed Codex device authorization. The native login exited 0 and an independent `codex login status` reported ChatGPT sign-in before inference. The profile and private AF_UNIX transport used user-only Windows ACLs. No credentials or browser callback data were collected.

`go test ./internal/nativecontrol -run '^TestSignedInReviewer$' -count=1 -v` passed in 3.33 seconds with `AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX` set to the installed binary and `AGENT_HARNESS_PRODUCTIVE_TEST_PROFILE` set to the authorized profile. One attempt, 60-second overall deadline, standard speed, low reasoning, read-only sandbox, on-request native user approvals. Apps, hooks, plugins and web search were disabled in the isolated test server.

| Check | Observed |
| --- | --- |
| Identity and Goal | App Server confirmed the disposable profile and native ChatGPT account type. Native thread `01a25c81-860e-7541-bda2-c6b17f722551` had a paused 100-token Goal before the turn. |
| Direct native submission | One `turn/start` acknowledged turn `01a25c81-8b12-79d3-a474-8789ca2d87ca`. |
| Execution and persistence | Matching `turn/started` and `turn/completed` notifications arrived. Exact-thread persisted readback returned `AGENT_HARNESS_SIGNED_IN_OK`, one completed turn and no tool items. The Goal stayed paused. |
| Reported usage | 14,749 total tokens, including 14,736 input and 13 output. These are turn counters. |

The test stopped the disposable App Server process and removed its transient workspace and socket. The authorized sign-in profile was retained privately for later worker validation. This was direct native execution. Harness queue delivery, acceptance, and autonomous continuation were outside this probe. [Codex App Server protocol](https://developers.openai.com/codex/app-server)

## NC-10 — Signed-in Harness dispatch stops at native interaction

The operator approved one task in a generated disposable MCP project. The test used `TestProductiveHarnessTask` with the explicit Codex and Harness executables and isolated signed-in profile. It trusted only that project's MCP declaration in the process configuration, exposed four Harness tools, and kept the native reviewer read-only with on-request user approval. The activation inputs for scheduler and canaries were fixtures. No scheduler operation ran.

1. The first signed-in preflight found no exact MCP registration and exited before task submission. The anonymous preflight reproduced zero registered servers with the dotted Windows project override. The process-local `projects` table restored discovery. The anonymous test saw exactly four approved tools and zero unexpected surfaces. It performed no inference or dispatch.
2. The authorized signed-in run discovered `agent_harness` for reviewer `01a25c89-f6cf-7562-bfa6-30e0566ae796`. The Harness persisted task ownership and directive outbox `35265213-8527-4f42-bf6c-e391a588dcdb`. Production `QueueAtSocket` returned queue ID `01a25c89-f836-7a83-b1ef-370f53630085` for that reviewer.
3. The native observer reported a waiting-on-approval or waiting-on-input flag. The observer stopped without answering a server request or sending another directive. It observed no terminal outcome, worker delivery acknowledgment, handoff or acceptance. The test reported failure for the full workflow after 9.14 seconds. The disposable process, project and SQLite state were cleaned up. The separate signed-in profile remains private. [Research ledger](RESEARCH.md#resolved-implementation-entries)

## NC-11 — Operator-visible native approval trial

The operator authorized one follow-up read-only directive with the official Codex CLI attached by `--remote unix://… resume <thread-id>`. The trial used the same four Harness tools and retained native user-owned on-request approvals. The Harness observer only classified requests. It returned no approval responses.

1. The first terminal launch stopped before dispatch after discovering the four tools on reviewer `01a25c8e-aedb-7a91-a6bb-b9b9b15d5f88`. An anonymous pseudoconsole reproduction captured `Error: stdin is not a terminal`. The test launcher now binds Windows console device handles explicitly and cleans up its own helper and Codex process using an isolated job object.
2. The updated anonymous `anonymous-tui` preflight verified a live official TUI process for reviewer `01a25c93-edbf-74c3-8689-3b60c72816e5`. It admitted no task, sent no directive, and used no account or inference. That preflight verifies process readiness only.
3. The subsequent signed-in launch recorded two disposable native sessions `01a25c94-4fca-70f2-bc1f-81fc31343eba` and `01a25c94-50e4-71c0-be23-7113fdc1ccc0`. The available structured native session metadata contained Goal and settings events only. The command transcript became unavailable at the tool context boundary. The operator reported that no terminal appeared. No correlated queue receipt, actual prompt, user decision, turn outcome, or SQLite handoff is available for verification. No resend was attempted. The disposable processes and workspace ended. Operator visibility failed, and execution remains inconclusive.

For another authorized trial, keep the sanitized test transcript outside the transient project until review. Verify that the operator can reach the exact official client before admitting a directive. The anonymous readiness preflight and NC-09 direct turn do not establish native MCP approval or authenticated delivery. [Research ledger](RESEARCH.md#resolved-implementation-entries)

## NC-12 — Windows Terminal visibility and isolated connection failure

1. With separate operator permission, `wt.exe -w new new-tab` opened a titled Windows Terminal in the interactive Windows session. The empty-profile `codex --version` command exited 0. The operator confirmed seeing the window. The diagnostic closed on its bounded timer. [Windows Terminal options](https://learn.microsoft.com/en-us/windows/terminal/command-line-arguments) · [Visibility trace](../../lab/codex-native-validation-20261209/visibility-1cdbb019f4b04606b6a353b51d19c725/visibility.jsonl)
2. The operator separately authorized one signed-in read-only task in that terminal. Its fresh binary used the same private profile and on-request approval policy. Exact reviewer `01a25ca2-310e-76d1-b7f1-03913b95346c` confirmed `agent_harness` startup, initialization and the four approved tools. The official client exited 1 after 0.23 seconds in the attached terminal, before the test established readiness. The probe exited 1 after 2.03 seconds. The test records readiness before invoking Harness dispatch, so no directive was sent in this trial. The native error detail was visible only in the terminal output if presented. [Probe trace](../../lab/codex-native-validation-20261209/terminal-approval-b97c171bf4f74bdc97f920e421b77474/terminal-trial.log) · [Exit record](../../lab/codex-native-validation-20261209/terminal-approval-b97c171bf4f74bdc97f920e421b77474/terminal-trial-exit.json)

The signed-in workflow still requires an official client that can stay attached to the private App Server through tool approval. The default managed socket was previously unreachable. The operator visibility check passed and the exact private MCP catalog was confirmed, but neither establishes native approval, worker handoff or productive Harness completion. No second signed-in task was sent under the terminal-trial grant. The signed-in profile remains under its separate local permissions.

The terminal trial used Go 1.27.4 and Windows Codex 0.174.0-alpha.17. Build commands were `go build -trimpath -o <lab>/agent-harness.exe ./cmd/agent-harness` and `go test -c -trimpath -o <lab>/activation.test.exe ./internal/activation`. The exact test filter was `-test.run=^TestProductiveHarnessTask$ -test.v -test.timeout=195s`. The SHA-256 values were `38dc3d8829edbb0b12e00297615be5d85ce083cde75aaa2e8fe1c3071a4d87c1` for the Harness and `73ae17ee027f71dded4df8659f2d380841911fa78f9130d58f640a2748dac4ea` for the test binary. The same binary passed the unsigned pseudoconsole preflight in 5.20 seconds, with the exact four-tool catalog and zero admitted tasks or model turns.

The signed-in diagnostic recorded these lines before the dispatch stage.

```text
HARNESS_TERMINAL_WRAPPER_STARTED
observed disposable reviewer 01a25ca2-310e-76d1-b7f1-03913b95346c and the exact project Harness MCP server (server=agent_harness startup=connected initialized=true catalogError=false tools=4 inventory=1 empty built-ins=0 unexpected surfaces=0)
official native Codex exited before console readiness (code 1)
native console helper exited before readiness (exit 1)
isolated Queue/MCP test ended unsuccessfully: exit status 1
--- FAIL: TestProductiveHarnessTask (2.03s)
```

## NC-14 — Standalone verification command sandbox

`python scripts/probe-native-control.py --verify-command-sandbox` ran against Windows Codex `0.174.0-alpha.17` with an unauthenticated temporary profile over stdio. `windowsSandbox/readiness` returned `notConfigured`. A fixed `cmd.exe /d /c exit 7` command requested a read-only sandbox with network access disabled and returned exit code 7. A second command with the same policy returned 0 and created the disposable workspace marker. No thread event occurred. The app server exited normally, its temporary profile and marker were removed, and the probe exited 1 because read-only enforcement failed.

Two non-admin backends were selected in separate disposable profiles using `--sandbox-backend`. Both reported `ready`. With `mxc`, both commands returned RPC error `-32603` and no marker appeared. With `unelevated`, the first command returned 7, the write command returned 1, and no marker appeared. The `unelevated` probe exited 0. Each run removed its temporary workspace and profile. No setup RPC, global setting change, or inference ran.

`command/exec` supplies a direct result without model inference. The `unelevated` result demonstrates write denial for this fixed test. A production collector needs the same verified enforcement on its effective runtime, an operator-approved deterministic recipe, and exact revision binding. [Codex App Server command execution](https://learn.chatgpt.com/docs/app-server#command-execution) · [Codex Windows sandbox](https://learn.chatgpt.com/docs/windows/windows-sandbox)

## NC-16 — Scoped exact native turn interruption

On Windows Codex `0.174.0-alpha.17`, the optional Go probe `TestInterruptTurnThroughIsolatedSocket` started an empty disposable App Server over AF_UNIX. Set `AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX` to the installed executable and run `go test ./internal/nativecontrol -run 'TestInterruptTurn' -count=1 -v`. The owned process and disposable workspace, socket and profile were cleaned up. The model endpoint was disabled and the Goal reported zero token usage.

A fresh client read a persistent active thread by exact workspace and UUID, then called `thread/turns/list` with `limit: 1`, `sortDirection: desc` and `itemsView: notLoaded`. Its response gave the live turn ID and omitted item content. The fixture paused the Goal, rejected a wrong turn ID before attempting a mutation, and interrupted the exact turn. The native client returned `OBSERVED` after metadata readback of `interrupted`. A second client saw the same terminal turn and paused Goal. A duplicate request failed preflight and the idle peer remained idle. The recorded target was thread `01a25cba-98eb-7fe1-8aae-ea138d08892c` and turn `01a25cba-9a37-7021-b427-27e67f597a46`.

An independent anonymous probe opened a second connection to the same daemon without resuming the thread. The exact live turn was visible there. Codex returned `-32600` for a wrong native turn and for a duplicate after interruption. History retained `interrupted` after the stdio daemon restarted. The source review and fixture tests separate a mutation acknowledgement, terminal turn status, native approval flags, and external writer disposition. Productive tool interruption, concurrently active peer progress, and exact-writer recovery remain open. [Codex App Server turn protocol](https://developers.openai.com/codex/app-server#interrupt-a-turn)

### Concurrent active peer follow-up

`go test ./internal/nativecontrol -run '^TestInterruptTurnThroughIsolatedSocket$' -count=5 -v` passed five times on the same Windows build with the isolated executable setting. Each run used two anonymous connections and two persistent disposable threads. Both threads had an `inProgress` turn and paused Goal before the mutation. The exact target reached `interrupted`. A fresh read of the peer returned its original `inProgress` turn and paused Goal. Both Goals reported zero tokens. The test then stopped the peer explicitly for cleanup and terminated its owned App Server. The final run targeted turn `01a25ccc-c55c-7302-b565-7cf8ab080fe4` and observed peer turn `01a25ccc-c660-7f71-9eb0-483a998bc17c` still active. This establishes isolation of an active peer turn. Productive peer progress, tool cleanup and writer recovery still require evidence.

## NC-21 — Three native queue submissions and capacity fencing

Set `AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX` to the installed executable and `AGENT_HARNESS_NATIVE_PARALLEL_TEST=1`. Run `go test ./internal/activation -run '^TestProvisionDelegatedReviewerThroughIsolatedSocket$' -count=3 -v`. The Windows Codex `0.174.0-alpha.17` probe passed all three runs. It used a private socket and an empty profile with inference disabled. Scheduler and activation canary inputs were fixtures.

Each run provisioned three distinct open reviewer threads, then admitted four independent lanes and set capacity to three. Separate continuation calls opened the same SQLite store and queued three directives through the real Codex runtime. Each task received a distinct worker and queue ID. The fourth task stayed `READY`; repeated reconciliation reported capacity exhausted, and replay recovered the first queue ID. The three live assignments persisted as `ASSIGNED` with `SUBMITTED_UNKNOWN` delivery. Owned disposable processes and data were cleaned up.

| Final run task | Native reviewer | Queue receipt |
|---|---|---|
| `9526ae24-c158-4cae-9706-33ab2ad60983` | `01a25cd0-7c4d-7b11-b8a5-f6fd4d2eb164` | `01a25cd0-7fa5-7562-aa8f-6fa54068d656` |
| `63740301-1269-48f9-812c-487d4a14d766` | `01a25cd0-7d74-76e0-b8a3-ca2ca5cfa503` | `01a25cd0-8032-7f72-92f5-0c7974edd122` |
| `1959f902-4bb8-4183-a470-2161688599f3` | `01a25cd0-7e70-77c3-9345-e8560e05c22b` | `01a25cd0-80a6-7ea0-ab01-9ff9ecc80fce` |

This verifies parallel assignment ownership, scoped native queue acknowledgement and repeat/capacity fences. Actual worker receipts, concurrent artifact progress and writer isolation require productive execution evidence.

## NC-22 — Native resource-limit status injection

The extended `python scripts/probe-native-control.py` passed on Windows Codex `0.174.0-alpha.17`. After restarting the isolated anonymous server and amending the paused Goal, the probe set `budgetLimited`, `usageLimited` and `blocked` on thread `01a25cd2-f632-77a3-98ca-860748ec0ef9`. Each status round-tripped through `thread/goal/get` with the original thread ID and zero tokens. No turn started during the limit checks, and the temporary root was removed. `TestNativeDispatchRequiresConfirmedEligibleRuntime` and `TestNativeDispatchSkipsUnavailableWorkerForEligiblePeer` cover Harness routing for the observed enums. These are explicitly injected native states. Real token consumption and a runtime-triggered budget limit remain open.

## NC-24 — Signed-in direct Terminal readiness and paused Goal prompt

The operator authorized a readiness-only client launch on the isolated signed-in profile. The trial ran `TestProductiveHarnessTask` on Windows Codex `0.174.0-alpha.17` with `AGENT_HARNESS_PRODUCTIVE_MCP_PREFLIGHT=signed-in-terminal`. It confirmed native ChatGPT mode, scoped reviewer `01a25cdc-1fdc-77e2-933f-df6122e62e75`, and exactly four allowed Harness tools. Windows Terminal hosted the official client directly, without the previous console helper. The operator confirmed the client was visible and supplied an attachment with SHA-256 `8c2c7b05b4609f58a78e0d6924d58603844ec30b59a60704573ec720be1a078f`.

The screenshot shows native Codex on the disposable path displaying **Resume paused goal?** for the Harness intake Goal. The default choice in the visible dialog would activate the Goal. **Leave paused** keeps the reviewer available for the one-directive workflow. The readiness trial sent no input, task or permission response. The launcher ended the client at its 43-second deadline and recorded exit 124. The probe reached its readback check and returned before task admission. The overall test failed because the temporary lab retained `LocalLow/Intel/ShaderCache` after cleanup. Its application workspace, socket and SQLite state were absent on inspection. The execution tool rejected removal of the residual temporary directory. This is a cleanup failure, with readiness independently confirmed by the screenshot and process metadata.

Independent review prompted bounded exact-process termination and verification, atomic markers, pinned TUI arguments, and read-only history and Goal checks for subsequent launches. The ordinary activation tests and vet passed with those changes. The patched signed-in launcher awaits its next authorized run. This trial establishes the direct native client path and a distinct Goal-resume decision. Native MCP tool approval and productive worker receipt, handoff and evidence remain unverified.

## NC-25 — One productive native reviewer directive with operator approvals

The operator authorized one read-only Harness directive. The direct terminal launcher initially exited with the added client overrides and sent no directive. A retry with the same direct official-client arguments as NC-24 then reached the operator readiness wait. That attempt timed out before the readiness confirmation and sent no directive. A fresh trial with a 120-second readiness window opened the exact reviewer, the operator chose **Leave paused**, and the probe rechecked empty turn history, idle persistent identity, paused Goal and zero used tokens before dispatch. The App Server retained the read-only, on-request operator approval policy. Scheduler and activation canaries were in-memory fixtures.

Harness queued exactly one directive to reviewer `01a25ce2-3639-7220-b4a8-0c9080f78b38`. Queue `01a25ce2-84a1-7700-a6a7-8011e14c4902` mapped to outbox `0de5bd8f-c7e0-4f09-ac8f-68acd57be420`. Turn `01a25ce2-84a4-7563-8f03-5e83412a73c2` emitted four distinct scoped native MCP approval requests for `task_delivery_status`, `task_delivery_ack`, `task_checkpoint` and `evidence_submit`. Each request closed through the official client. The probe sent no approval response. It confirmed a completed exact turn, one completion event for each approved tool, and the task in durable `VERIFYING` after handoff. The trial used a native Goal choice plus four native tool decisions, with no extra task activation.

The test exited 1 after 51 seconds because a final assistant message failed a literal sentinel comparison. The test had already checked the turn and task state. The final-text assertion preceded the structured cross-check of the persisted queue receipt and exact evidence row. Those two records were not independently verified before normal fixture cleanup, and no second directive was submitted. The revised probe logs sentinel equality as diagnostic data and keeps strict exact-target, one-turn, approval, handoff, receipt and evidence checks. [Trial trace](../../lab/codex-native-validation-20261209/direct-review-b505d4db/trial.log)

## NC-26 — Productive native receipt, handoff and claim verified

The corrected isolated `TestProductiveHarnessTask` on Windows Codex `0.174.0-alpha.17` used the official direct Terminal client, Go 1.27.4, source `bd4b621`, and the current disposable worker build `7b4fbfd4b0debe17bc599e3c374a63104e80ae735e51a3b18786f336ed7c158e`. The operator selected **Leave paused** and handled the four exact native MCP approvals. The observer answered no approval or input requests. Activation and scheduler canary inputs were fixtures. The signed-in profile used the existing native account mode.

| Record | Value |
|---|---|
| Isolated native reviewer | `01a25ce4-4611-7460-8163-d3fc5ba09de5` |
| Native turn | `01a25ce4-e9d6-75c0-bf48-3f18d446589d`, `completed` |
| Queue and outbox | `01a25ce4-e9d2-7ff2-8f83-29821ef23927` and `809ff721-a975-495d-bb47-ef3ececa1453` |
| Durable result | Exact queue receipt `DELIVERED`, one checkpoint handoff, task `VERIFYING` |
| Worker evidence | `21d891e4-78b5-412e-a794-e751dd855aba`, `TEST/CLAIM/PASS` |
| Native turn accounting | 64,054 total tokens, 63,593 input, 461 output |

The probe checked exactly one directive, four tool completions and a final response, and confirmed the Goal was still paused. The final literal sentinel comparison was false and was recorded as diagnostic data. SQLite independently returned exactly one correlated receipt, checkpoint and evidence row. The worker report retained its claim assurance. No acceptance or autonomous continuation occurred in this fixture.

The test command exited 1 after 66.93 seconds because the temporary root retained `LocalLow` after the application workspace and state were cleaned up. Post-run inspection found only that directory at `C:/Users/ryanc/AppData/Local/Temp/ahp-2025250215`. Verified execution stages and the cleanup failure are both preserved in the trace. [Trial trace](../../lab/codex-native-validation-20261209/direct-review-6fe19812/trial.log)

## NC-27 — Native coordinator MCP dispatch and approval timeout

The opt-in `TestProductiveHarnessTask` artifact mode uses authentic coordinator MCP calls over the private Windows Codex `0.174.0-alpha.17` socket. The MCP caller is an ephemeral thread in the separately enrolled coordinator's delegated workspace. The caller starts no model turn and has a read-only sandbox without network access. The probe uses a pinned, pre-seeded local Git blob, an operator-admitted `COMMITTED_ARTIFACT` task and a dependent task. The activation canaries and scheduler readiness are fixture inputs. The trial exercises the installed Harness executable, SHA-256 `192a11669f2c49511110957c230f38c0b552fbd1642a7dce69bbcf9fe7a4ab86` from source `c179c2c`.

1. The anonymous preflight passed with zero task admissions, directives or model turns. It provisioned reviewer `01a25cee-9334-7ee2-93cc-1d89d43c8ab2` through the real coordinator tool. The caller `01a25cee-92c7-7262-a6d4-ad1b24fb444c` and enrolled coordinator `01a25cee-9067-74c0-a32e-8254d10f956b` were distinct. Cleanup completed.
2. The signed-in run used the official Windows Terminal client. After the operator left the Goal paused and confirmed readiness, `coordinator_reconcile` issued one directive. The runtime acknowledged queue `01a25ceb-18dd-7322-9aed-4b93de00b943` for reviewer `01a25cea-3c67-7000-99f1-2379cb7bcc5b` and outbox `b0a7a882-e052-4c21-8f96-7d5bbbf61f02`. Turn `01a25ceb-18e0-7262-8476-f39a7ffb86fc` emitted the exact native approval request for `task_delivery_status`. The observer recorded no resolution before the deadline and sent no approval response.
3. The test exited 1 at 181 seconds. No completed turn, persisted worker receipt, handoff, committed verification or dependent release was confirmed. The disposable application state was cleaned up, with only the Windows `LocalLow` cache observed under `ahp-2988172402`. No second directive was issued. [Trial trace](../../lab/codex-native-validation-20261209/artifact-review-5f282640/trial.log)

The verifier assertion compares reopened SQLite evidence to the MCP reply by revision, evidence ID, source and assurance. A passing version of this probe would establish deterministic verification of the pre-seeded blob after a productive worker handoff and dependent eligibility. Productive artifact creation, connected Desktop mutation and successor execution require separate evidence. Codex documents operator-configurable approval modes per MCP tool. NC-27 used the existing native policy. [Codex configuration reference](https://learn.chatgpt.com/docs/config-file/config-reference)

## NC-29 — Live native approval and delivery readback

One signed-in artifact directive used the private Windows Codex `0.174.0-alpha.17` runtime, official client, and current activation fixtures. The trimmed Harness executable SHA-256 was `b838f593e96a7bb49866eafec4f098f3aa49115dd9dc3a27b0ded3bd05346ec1` from source `40e0e86`. The operator kept the intake Goal paused. Native MCP caller `01a25cfe-63e1-7d20-a8df-4067aaa6a1e6` used the workspace delegated to enrolled coordinator `01a25cfe-60c3-70e0-9c8d-73dcfb76de33`.

After the queue acknowledged message `01a25cfe-ba59-73f1-8d86-0d76acdb0553` for outbox `6102f23b-cf2f-4ab1-9e14-0d1c79a0362d`, reviewer `01a25cfe-6483-7b61-9a8f-d98e7ef6e594` started turn `01a25cfe-ba5c-7773-9e5a-33aa24adce01`. The observer saw the exact `task_delivery_status` approval request. A separate coordinator MCP connection read `WAITING_ON_APPROVAL` and the same native turn `inProgress`. SQLite still reported `SUBMITTED_UNKNOWN` for the exact same queue record. The status check added no directive or approval response. [Trial trace](../../lab/codex-native-validation-20261209/approval-readback-0f43a59a/trial.log)

The four native operator approvals closed. The exact turn completed with 79,994 reported tokens (79,523 input and 471 output), and the separate database reader checked `DELIVERED`, a `VERIFYING` checkpoint handoff and worker claim `8202cf93-946d-4ce0-8471-2f2ebc5109c3` with `TEST/CLAIM/PASS`. The dependent was still `PENDING`. The coordinator invoked the independent Git verifier for pre-seeded revision `0af489201ad174f1700e05b6aef83def3308fbf3`. A reopened read-only database matched evidence `a42a8494-5bb2-4d26-b4ab-5cd39dc11254`, source `LOCAL`, assurance `OBSERVED`, the accepted revision and dependent `2c558299-eee3-485b-b305-fe41a7fadfa8` in `READY`.

The test completed the functional checks, then exited 1 after 97 seconds because removal of the disposable root left only the Windows `LocalLow` cache. The lab exercised one productive read-only worker turn. The artifact was committed before dispatch, no successor was sent, the scheduler gates were fixture inputs, and the native MCP caller ran outside the connected Desktop chat. The only operator interventions were leaving the Goal paused and responding to the four native tool approvals.

## NC-31 — Writable implementation worker feasibility

`python scripts/probe-native-control.py --verify-workspace-write` ran on installed Windows Codex `0.174.0-alpha.17`. The probe used a new disposable, unauthenticated App Server profile and fixed commands. On both `unelevated` and `mxc`, `windowsSandbox/readiness` reported `ready`. `thread/start` and `thread/resume` reported `workspaceWrite`, native `on-request` approvals reviewed by the user, no network access in the returned policy, and temporary writable roots excluded. A paused zero-token Goal initialized the persistent thread. Readback showed it idle, and the probe observed no turn-start event.

The documented `command/exec` call requested only the worker directory as an explicit writable root. With `unelevated`, the fixed marker write returned exit 1, `Access is denied`, with no marker inside the worker directory. The same result held for the sibling worker, Harness state and temporary root. The documented `codex sandbox -P :workspace` command also failed its worker-local write. With MXC, App Server returned `-32603` for each destination, and the CLI returned exit 1 without a marker. Both probe runs exited 1 and removed their temporary roots. No elevated sandbox setup, native approval response, model instruction or global configuration change was used. [Unelevated report](../../lab/codex-native-validation-20261209/workspace-write-unelevated-final.json) · [MXC report](../../lab/codex-native-validation-20261209/workspace-write-mxc-final.json)

These results establish the requested settings and failed local write checks on this host. Neither path demonstrated a functioning worker with an independently writable scope. A supported environment needs to demonstrate an allowed worker-local write and denials to peer and Harness-state directories before granting writable implementation workers. The runtime's actual model tool path and network isolation require their own evidence. [Codex App Server](https://learn.chatgpt.com/docs/app-server#command-execution) · [Windows sandbox](https://learn.chatgpt.com/docs/windows/windows-sandbox)

## NC-37 — MXC workspace writes and productive file creation

This supersedes the negative MXC result in NC-31. On Windows 11 build `26300.10248`, the documented MXC compatibility command reported `MXC requires nonempty Unicode host SystemDrive` in the sanitized disposable process. The Windows allowlist now includes that variable. With Codex `0.174.0-alpha.17`, `python scripts/probe-native-control.py --verify-workspace-write --sandbox-backend mxc` exited 0. The App Server command wrote the worker marker and denied writes to a sibling worker directory, Harness state directory and disposable temporary root. The native sandbox CLI also wrote its worker-local marker. The anonymous App Server started no turn and its temporary root was removed. The separate `unelevated` run still denied the worker-local write. [MXC report](../../lab/codex-native-validation-20261209/workspace-write-mxc-hostenv.json) · [Unelevated report](../../lab/codex-native-validation-20261209/workspace-write-unelevated-hostenv.json) · [Windows sandbox compatibility](https://learn.chatgpt.com/docs/windows/windows-sandbox#mxc-compatibility)

In a fresh disposable Git repository, the same MXC policy allowed the workspace marker but denied `git add` at `.git/index.lock` with exit 128 and no index creation. The Git step used a fixed inert command with global Git configuration and hooks excluded. A delegated writer needs a separately authorized integration step for committed-artifact verification. [Git staging probe](../../lab/codex-native-validation-20261209/workspace-write-mxc-git.json)

The separate signed-in native test used `AGENT_HARNESS_PRODUCTIVE_WORKSPACE_WRITE=1`, the existing isolated ChatGPT profile, a private App Server socket, and `go test ./internal/nativecontrol -run '^TestSignedInReviewer$' -count=1 -v`. It used one disposable file-edit task per model run and preserved native on-request user approval. One preliminary invocation stopped before any turn on an unexpected TUI config field. A subsequent turn completed but failed the response-text assertion before artifact checks. Two follow-up turns passed. The last checked the completed native item path. No native approval request was answered by the test.

Worker thread `01a25d32-34eb-77c3-9352-3df3d60d63de` completed exact turn `01a25d32-3749-79b2-8dab-24e86a5e8799`. One native `fileChange` completed at `native-worker-fixture.txt`. Independent readback matched SHA-256 `a9a6a19f18b5005c779c59e477524a267d27a4ff68b897c903062cf5417b7a34` and verified no other workspace entry. The native turn reported 30,425 tokens and kept the Goal paused. The private App Server and transient workspace were removed. The turn required no operator interaction. [Exact-turn trace](../../lab/codex-native-validation-20261209/workspace-write-signed-in-exact.log)

The workspace-write adapter is used only in the probe. It confirms readiness, the exact work directory, and an idle persistent thread with a paused Goal. Independent source review verified explicit network-disabled policy validation and rejection of additional writable roots. Network enforcement, writable Harness provisioning, queue-to-handoff and independently authorized Git integration remain open.
