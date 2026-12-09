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
