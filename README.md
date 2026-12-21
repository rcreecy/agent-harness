# Agent Harness

Coordinate engineering delivery on Windows through one native Codex conversation. Trace scoped objectives, fresh specialist execution, independent review, recovery and acceptance.

**[Documentation](https://creecy.me/projects/agent-harness/)** · [Quickstart](#quickstart) · [Architecture](https://creecy.me/projects/agent-harness/architecture/) · [Issues](https://github.com/rcreecy/agent-harness/issues)

The coordinator loses its connection while a worker is editing a file. Did the task finish? Is it safe to retry? Agent Harness keeps local records of tasks, sessions and evidence so an operator can inspect what happened before deciding whether to resume.

**Current scope** — Agent Harness is moving toward a supervised private alpha for one Director. Connected disposable trials have demonstrated headless specialist delivery, actual concurrent writers and reviewers, scoped grant rotation, scheduled continuation through closeout, and recovery of an original native turn after a lost transport acknowledgment. Protected acceptance and local promotion remain explicit Director decisions. The productive recovery trial still requires final protected closeout. Ordinary repositories, production enrollment, unattended deployment, autostart and Harness-native approval responses remain outside the qualified scope. Automatic dispatch is off by default. See the [current private-alpha acceptance record](docs/development/PRIVATE-ALPHA-ACCEPTANCE.md).

## Safety boundary

Agent Harness is a cooperative governance layer, not a sandbox or authentication perimeter. Native Codex and operating-system approvals remain authoritative. Hooks are advisory observation, not enforcement. Do not use caller-supplied IDs, thread claims, or model messages as proof of independent authority.

The harness does not replace the standalone scheduler and must not be connected to active `winbin-mcp` agents without separate authorization.

## Quickstart

### Requirements

- Windows 10/11 amd64.
- Go 1.27 or compatible on `PATH`. The lab verified `go1.27.4 windows/amd64`.
- Codex Desktop signed in through its native flow for the coordinator chat. Recent connected disposable trials used `codex-cli 0.178.0-alpha.5`.
- No SQLite CLI is required; the application uses the pinned pure-Go `modernc.org/sqlite` driver.

### Build

From the Agent Harness checkout, build and check the local executable.

```powershell
go version
go mod verify
go test -mod=readonly -count=1 ./...
go vet -mod=readonly ./...
go build -mod=readonly -trimpath -o .\bin\agent-harness.exe .\cmd\agent-harness
.\bin\agent-harness.exe doctor
```

`doctor` reports `mode` as `manual` and `network_listener` as `false`. Follow the coordinator quickstart to connect one disposable chat. [Setup, initialization prompt and operator examples](docs/COORDINATOR.md)

## Documentation

| I want to… | Start here |
| --- | --- |
| Set up a disposable coordinator chat | [Coordinator guide](docs/COORDINATOR.md) |
| Follow the relationships between tasks, evidence and decisions | [Interactive graph model](https://creecy.me/projects/agent-harness/graph-model/) |
| Understand how the coordinator works | [Architecture](https://creecy.me/projects/agent-harness/architecture/) |
| Check private-alpha readiness | [Current acceptance record](docs/development/PRIVATE-ALPHA-ACCEPTANCE.md) · [Historical acceptance ledger](docs/development/CONTROL-PLANE-ACCEPTANCE.md) |
| Recover an interrupted session | [Emergency recovery](docs/OPERATIONS.md#reconcile-and-resume-an-activated-instance) |

## Operator reference

Agent Harness records missions, tasks, sessions, evidence, findings, hook observations, recovery and acceptance decisions locally. Codex retains control of inference, permissions, approvals and compaction. Keep using the native Desktop and iOS Remote clients.

<details>
<summary>Reconciliation and bounded dispatch</summary>

For a side-effect-free manual reconciliation view, run:

```powershell
.\bin\agent-harness.exe reconcile `
  --project $projectId `
  --artifacts $artifactRoot
```

This reports task states, runtime generation, pending or unknown outbox effects, and orphan artifacts. It never dispatches, retries, cancels, or changes state.

For a bounded active-dispatch pass, admit one task and reconcile it through the enrolled coordinator:

```powershell
.\bin\agent-harness.exe task admit `
  --project $projectId `
  --objective 'Implement one bounded change and report through Agent Harness MCP' `
  --gate IMPLEMENTATION `
  --role implementation `
  --confirm

# Explicit operator recovery after confirming the old external writer stopped
.\bin\agent-harness.exe task recover `
  --project $projectId `
  --task <TASK_ID> `
  --generation <STALE_GENERATION> `
  --reason 'operator confirmed the stale worker is stopped' `
  --confirm

.\bin\agent-harness.exe activate reconcile `
  --project-root $projectRoot `
  --codex-path 'C:\Program Files\WindowsApps\OpenAI.Codex_26.1123.13983.0_x64__2p2nqsd0c76g0\app\resources\codex.exe' `
  --limit 1 `
  --confirm
```

The pass atomically claims a READY task and creates its directive outbox entry, then queues one bounded native directive. Queue success remains `SUBMITTED_UNKNOWN` until native evidence is observed; queue failure becomes `UNKNOWN` and is not retried automatically.

`task recover` requires operator confirmation that the exact prior writer has stopped. It quarantines the assignment and records recovery at a new task version. Cooperative-only work returns to `READY`. Prior native delivery leaves the task `BLOCKED` with the exact directive reference and a native repair requirement. Recording `RECONCILED_UNKNOWN` preserves uncertainty and does not release that hold.

Record rollback authority before production-like activation:

```powershell
.\bin\agent-harness.exe activate rollback-authority `
  --project-root $projectRoot `
  --owner 'operator via authenticated chat' `
  --procedure 'operator requests activate pause in chat; preserve state and unknown effects; restore only to a separate validated backup root after explicit review'
```

The executable is `.\bin\agent-harness.exe`. Keep runtime databases outside source control.

</details>

<details>
<summary>Runtime state</summary>

## Runtime state

Use a separate database and state root for each disposable project or test:

```powershell
$env:AGENT_HARNESS_DB = 'C:\dev\agent-harness\lab\native-mcp\harness.db'
$env:AGENT_HARNESS_STATE_ROOT = 'C:\dev\agent-harness\lab\native-mcp'
```

The hook command requires its database to resolve under `AGENT_HARNESS_STATE_ROOT`.

</details>

<details>
<summary>Core commands</summary>

## Core commands

```powershell
# Read-only capability summary
.\bin\agent-harness.exe doctor

# Create and accept a synthetic mission
.\bin\agent-harness.exe demo --project lab

# Read one task, with mandatory project scope
.\bin\agent-harness.exe status --project lab --task <TASK_ID>

# Explicitly enroll a native session; there is no automatic enrollment
.\bin\agent-harness.exe session enroll --session <NATIVE_SESSION_ID> --project lab --role coordinator
```

### Role-aware worker loop (legacy compatibility)

For the current profile-driven route, the enrolled coordinator admits pinned tasks and launches fresh isolated native workers within an approved disposable grant. The following cooperative enrollment and task-claim commands remain available for existing compatibility workflows.

Tasks and sessions are role-fenced. The supported roles mirror the historical project stack: `coordinator`, `implementation`, `reviewer`, `watchdog`, `acquisition`, and `security`. Explicit enrollment remains supported for trusted expansion, while fresh workers may self-register provisionally through MCP. Provisional registration is cooperative metadata, not authentication or production approval.

Enroll each observed native session with its approved role, then admit work for the same role:

```powershell
.\bin\agent-harness.exe session enroll --session <IMPLEMENTATION_SESSION_ID> --project $projectId --role implementation
.\bin\agent-harness.exe task admit --project $projectId --objective 'Implement one bounded roadmap slice' --gate IMPLEMENTATION --role implementation --confirm
```

A fresh worker session for a bounded task can register itself from the project-local MCP session:

```text
Call `session_register` with:
{"project_id":"<PROJECT_ID>","session_id":"<NATIVE_SESSION_ID>","role":"implementation"}
```

The coordinator may route bounded work to provisional workers, and a single coordinator may self-register provisionally. Trusted production enrollment still requires the operator CLI approval flow. Retire or discard ephemeral worker sessions after their tasks are accepted. When several provisional sessions share a role, routing selects the newest registration, while explicitly enrolled sessions remain preferred; retired sessions are never eligible.

`reconcile_get` returns all READY roles to the coordinator and only matching READY work to a worker session. `task_claim` derives the role from the durable registration record. A mismatched role is rejected at the storage boundary. This establishes distinct ownership and review lanes; native delivery to non-coordinator sessions remains a separate, explicitly observed capability gate.

</details>

<details>
<summary>Guarded activation workflow</summary>

## Guarded activation workflow

The activation workflow derives dedicated per-user roots and keeps the runtime in manual mode until explicit approval and capability evidence exist. See [Activation specification](docs/ACTIVATION.md) for the contract and gates.

For a new disposable project, one-time bootstrap prepares the project-local MCP configuration without changing global Codex settings:

```powershell
.\bin\agent-harness.exe bootstrap --project-root C:\path\to\project --profile dogfood
```

Start a fresh native session in that project after bootstrap. The session should discover the project-local `agent_harness` server; enrollment and activation remain explicit gates.

```powershell
.\bin\agent-harness.exe setup --project-root C:\path\to\project --profile dogfood
.\bin\agent-harness.exe enroll self --project-root C:\path\to\project --session <OBSERVED_SESSION_ID>
.\bin\agent-harness.exe activate approve --project-root C:\path\to\project --code <ONE_TIME_CODE>
.\bin\agent-harness.exe activate preflight --project-root C:\path\to\project
.\bin\agent-harness.exe activate canary-start --project-root C:\path\to\project --confirm
.\bin\agent-harness.exe activate canary-verify --project-root C:\path\to\project --evidence native-readback:<reference> --confirm
.\bin\agent-harness.exe activate task-canary-start --project-root C:\path\to\project --codex-path '<absolute codex.exe>' --confirm
.\bin\agent-harness.exe activate task-canary-verify --project-root C:\path\to\project --evidence native-session:<id>;marker=AGENT_HARNESS_TASK_CANARY_OK;queued:<id> --confirm
.\bin\agent-harness.exe activate pause --project-root C:\path\to\project
```

`enroll self` creates a pending proposal; it does not activate dispatch. Current preflight intentionally reports native delivery and scheduler capability as `UNKNOWN` until those capabilities are independently observed, so the canary command remains blocked on an unverified host.

`canary-start` registers one bounded reconcile wake for the approved coordinator and returns the scheduler registration. The operator must observe the fresh native response and then run `canary-verify` with a bounded evidence reference. Scheduler submission alone is not proof of native execution.

`task-canary-start` creates one synthetic task, claims it for the approved coordinator, persists a fixed task directive in the outbox, and queues it through the explicit Codex executable path. The native session must return `AGENT_HARNESS_TASK_CANARY_OK`; only then may `task-canary-verify` mark the delivery as observed. The task canary is dogfood-only and read-only.

</details>

<details>
<summary>Hook observation</summary>

## Hook observation

The hook bridge accepts bounded JSON on stdin and stores metadata only. It does not retain raw prompts, transcripts, credentials, or arbitrary command text.

```powershell
'{"turn_id":"turn-1"}' |
  .\bin\agent-harness.exe hook `
    --db $env:AGENT_HARNESS_DB `
    --instance lab `
    --project lab `
    --session <ENROLLED_SESSION_ID> `
    --event UserPromptSubmit `
    --source-version codex
```

Project-scoped observations require an enrolled session bound to the same project. Unknown or malformed events become explicit metadata-only rejection records.

</details>

<details>
<summary>MCP</summary>

## MCP

Run a project-scoped stdio MCP server:

```powershell
.\bin\agent-harness.exe mcp --project lab --db $env:AGENT_HARNESS_DB
```

The read-only MCP surface includes:

- `project_status` — bounded project recovery snapshot without task or session arguments;
- `status_get` / `task_get` — project-scoped task state;
- `observation_get` — latest metadata-only hook observation for an enrolled session;
- `knowledge_query` — provenance-bearing proposed knowledge.

The bounded assignment mutation surface also includes `task_checkpoint` and `evidence_submit`. These require explicit project, session, assignment, generation, and bounded payload/evidence fields. They are cooperative same-user controls; native approvals remain authoritative.

`task_delivery_ack` records an observed native receipt only when the project, task, assignment, generation, target session, outbox ID, queued message ID, bounded `sha256:` receipt digest, and idempotency request ID all match. Identical retries replay the stored result; conflicting retries reject. It advances only `SUBMITTED_UNKNOWN` to `DELIVERED`; a definitive `UNKNOWN` delivery remains quarantined and cannot be retroactively acknowledged.

MCP requests are bounded and strictly validated. Mutating finding and knowledge operations remain operator CLI paths until a stronger caller/session mutation contract is available.

</details>

<details>
<summary>Findings and knowledge</summary>

## Findings and knowledge

```powershell
# Record a finding against an exact source revision
.\bin\agent-harness.exe finding record `
  --project lab --revision rev-1 `
  --invariant 'required evidence is present' `
  --impact P2 --confidence high

# Dispose it with revision, applicability, reference, and assurance evidence
.\bin\agent-harness.exe finding disposition `
  --id <FINDING_ID> --project lab --version 1 `
  --current-revision rev-1 --disposition VERIFIED `
  --evidence 'revision=rev-1;applies_to=rev-1;ref=lab-test;assurance=OBSERVED'

# Propose and query bounded knowledge; proposals never become facts automatically
.\bin\agent-harness.exe knowledge propose `
  --project lab --kind decision --scope M4 --source evidence-1 `
  --confidence high --proposition 'hook coverage is metadata-only'
.\bin\agent-harness.exe knowledge query --project lab --terms hook
```

</details>

<details>
<summary>Backup and restore</summary>

## Backup and restore

Backups and restores never overwrite an existing destination. Restored databases are paused, receive a new recovery generation, and convert pending outbox work to `UNKNOWN` until reconciled.

```powershell
.\bin\agent-harness.exe backup --out C:\lab\backup.db
.\bin\agent-harness.exe restore --in C:\lab\backup.db --out C:\lab\restored.db
```

For artifact manifests and files, pass an artifact root to both operations:

```powershell
.\bin\agent-harness.exe backup --out C:\lab\backup.db --artifacts C:\lab\artifacts
.\bin\agent-harness.exe restore --in C:\lab\backup.db --out C:\lab\restored.db --artifacts C:\lab\restored-artifacts
```

Artifact files are bounded per file and in total, and manifest hashes are verified after restore. Orphan artifacts and unknown outbox entries are reported; they are not silently deleted or replayed.

</details>

<details>
<summary>Native Codex and iOS Remote testing</summary>

## Native Codex and iOS Remote testing

Use only a disposable project and an explicitly enrolled session. A project-local MCP configuration must be trusted and reviewed by the operator. Native tests should report task state, generation, version, hook event, coverage, unsupported status, and session/project binding.

The validated disposable path includes native MCP calls, `UserPromptSubmit` hook capture, and an observed iPhone Remote briefing in the same coordinator conversation. A cached MCP catalog may require a Codex Desktop restart when the tool surface changes. The stable linked workspace supports approved grant replacement in the same enrolled conversation. Native approval-response handling remains disabled.

</details>

<details>
<summary>Scheduler policy</summary>

## Scheduler policy

The existing standalone scheduler at `C:\tools\agent-scheduler` is a temporal trigger only. Agent Harness owns admission, reconciliation, authority, and task state. Scheduler reuse is capability-gated, tested in disposable namespaces, and disabled by default until required evidence exists. Do not modify existing schedules or use the scheduler to dispatch arbitrary task directives.

</details>

## Validation

Run the bounded local dogfood automation:

```powershell
.\scripts\verify-dogfood.ps1 -CodexPath 'C:\Program Files\WindowsApps\OpenAI.Codex_26.1123.13983.0_x64__2p2nqsd0c76g0\app\resources\codex.exe'
```

Use `-Profile production-like` for an isolated production-shaped rehearsal; it still never enrolls a real project or enables live dispatch. The script creates a unique child under `lab`, rejects reparse-point escapes, builds a run-specific temporary executable, runs build/test/vet, bootstraps and synthetically self-approves a fixture enrollment, verifies metadata-only hook correlation, creates a synthetic task, checks the fixed reviewed scheduler script against its approved SHA-256 with a bounded probe, runs preflight, pauses the instance, and writes an evidence report. It records `PARTIAL` until native runtime readback, production handoff, autostart, and live-agent approval are observed. Failures fence the disposable instance and retain a blocked report.

The standard local gate is:

```powershell
go test -mod=readonly -count=1 ./...
go vet -mod=readonly ./...
go build -mod=readonly -trimpath -o .\bin\agent-harness.exe .\cmd\agent-harness
```

Current lab evidence also covers corruption rejection, foreign-database rejection, destination overwrite protection, artifact hash/copy bounds, paused restore fencing, unknown outbox inspection, orphan reporting, and a 1,000-event inert hook sample. The Go race detector is unavailable on the validated host because CGO is disabled.

<details>
<summary>Repository documentation and evidence</summary>

## Documentation map

- [AGENTS.md](AGENTS.md) — execution and authority contract
- [Requirements](docs/REQUIREMENTS.md) — normative scope and non-goals
- [Architecture](docs/ARCHITECTURE.md) — components and authority boundaries
- [Contracts](docs/CONTRACTS.md) — CLI, MCP, hook, and data semantics
- [Codex integration](docs/CODEX-INTEGRATION.md) — native hooks, MCP, queue, and Remote
- [Scheduler](docs/SCHEDULER.md) — reuse and safety rules
- [Security](docs/SECURITY.md) — trust boundaries and limitations
- [Verification](docs/VERIFICATION.md) — acceptance matrix
- [Current acceptance and evidence](docs/development/CONTROL-PLANE-ACCEPTANCE.md) — capability domains and end-to-end scenarios
- [Emergency recovery](docs/OPERATIONS.md#reconcile-and-resume-an-activated-instance) — pause, inspect, reconcile and resume
- [Roadmap](docs/ROADMAP.md) — milestone exit gates
- [State](docs/development/STATE.md) — factual execution state and evidence
- [Research ledger](docs/development/RESEARCH.md) — capability findings and unknowns

Do not treat a successful command exit, fixture result, or model assertion as proof of production readiness. Consult the state and research ledgers for the current evidence disposition.

</details>

---

[Ryan Creecy](https://creecy.me/) · [Agent Harness documentation](https://creecy.me/projects/agent-harness/)
