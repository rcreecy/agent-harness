# Architecture

## Ownership boundaries

```
   Human (ChatGPT iOS Remote / native Codex Desktop)
                           |
                 native Codex sessions
        (inference, context, tools, sandbox, auth)
                 |          |             ^
         lifecycle hooks   stdio MCP      | verified native queue
                 |          |             |
                 +--- local bounded IPC --+
                            |
                  Agent Harness runtime
          +-----------------+-----------------+
          | registry / missions / assignments  |
          | policy / reconciliation / outbox   |
          | evidence / findings / acceptance   |
          +-----------------+-----------------+
                            |
                  SQLite + private artifacts
                            ^
      existing standalone scheduler (temporal trigger only)
```

No replacement mobile UI. Native Remote is the control surface. Agent Harness supplies lifecycle primitives exposed via native tools and concise reports. Optional source-control/CI reads use explicitly authorized tools; no new external write interface.

### One authority for each concern

| Concern | Authority |
|---|---|
| Native conversation, model, compaction, approvals, sandbox | Codex runtime/OS |
| Mission and task policy | Explicit human-approved contract; service-owned versioned state |
| Task admission, ownership, dispatch intent, acceptance | Agent Harness |
| When a reconciliation becomes due | Existing scheduler only (or explicit manual trigger) |
| External native queue result | Native Codex observation, separately reconciled |
| Tests and artifacts | Actual producer, preserved by evidence store |
| Git/CI state | Observed repository/CI service, not receipt text |
| Policy expansion, privileged action, costs | Human/native authorization, not a model-generated record |

A task record is not a Codex thread; an assignment links the two. No background hook starts a native turn by itself. The service creates a durable intent then invokes the verified native transport only when authorized. Reconciliation is event-driven and bounded, not an agent continuously polling or creating new work. The existing scheduler may wake the coordinator thread if no callback exists, but it cannot independently dispatch arbitrary tasks.

## Task-first execution

The Director delegates outcomes and policy to the coordinator. Harness persists execution obligations before invoking Codex. Codex owns sign-in, runtime state and approvals. A reservation identifies the task and next generation before a thread exists. The assignment and outbox own execution and delivery state after binding. Workspace custody and acceptance retain their existing gates. See [ADR-009](decisions/009-task-first-execution.md).

## Runtime components (logical modules, not microservices)

| Module | Responsibility |
|---|---|
| `cmd/agent-harness` | Local CLI, foreground run, hook bridge, stdio MCP, diagnostic commands |
| `internal/store` | Versioned SQLite schema, serialized mutations, transactions, migrations, backup |
| `internal/domain` | Pure state/eligibility/acceptance functions; dependency graph, state transitions |
| `internal/engine` | Admission, assignment generation, outbox, reconciliation, bounded budgets |
| `internal/codex` | Version probes, hook schema adapters, native queue adapter (capability-gated) |
| `internal/scheduler` | Thin adapter to discovered scheduler; no clock-driven scheduler engine |
| `internal/evidence` | Bounded capture, artifact storage, provenance, verification |
| `internal/transport` | Local IPC, stdio MCP bridge, request validation and access scope |

Folder names are suggested; a simpler layout may be accepted if the above boundaries stay testable. Prefer one executable with subcommands, not separate binaries per function. Start with a foreground per-user process on Windows; no assumption that a Windows service running in Session 0 can access Desktop sessions. Installation/autostart is later, explicitly authorized and verified. Use only necessary dependencies, select a maintained SQLite driver/MCP SDK after bounded research and record exact versions and license. Prefer no CGO requirement if a suitable driver is available; no custom SQLite or MCP implementation solely to avoid a dependency.

## Data flow and transaction boundary

1. An enrolled session emits a minimal hook event or invokes an MCP tool; parser normalizes the documented input and tags trust/coverage. Unknown input is quarantined as bounded metadata, never executed.
2. One local state writer validates version, scope, expected generation, authority, idempotency and budget. State changes, audit event and any outbox intent commit in one SQLite transaction.
3. Artifact bytes are streamed to a same-volume temp file, bounded, hashed and atomically promoted. A committed record references a verified object. Crash between file promotion and DB commit leaves an orphan, not a valid evidence record. Cleanup is explicit and conservative.
4. After commit, a bounded reconciler evaluates eligible work and authorized outbox items. No database lock is held while external commands run. It persists intent before sending, records observations after, and quarantines uncertainty instead of blindly retrying.
5. Query/status builds compact projections from the database. The native model sees bounded task context, not raw historical transcripts. The human can ask Codex to run status or use the native MCP tool.

SQLite on local disk only; enable foreign keys, use one serialized writer, WAL if validated on the chosen filesystem and driver, durable synchronous setting appropriate to acknowledged commits (default FULL), bounded busy timeout. Use DB backup API or safely quiesced backup, never simply copy a live WAL database. Do not put DB/artifacts in a repository, network drive or cloud-sync directory.

## Initial deployment topology

`C:\dev\agent-harness` is source and docs; runtime state is separate, e.g. `%LOCALAPPDATA%\AgentHarness\instances\lab\` with explicit local ACLs. Native tool config is scoped to a disposable project until verified and explicitly approved for wider use. Service has no network listener; local IPC via an ACL-restricted named pipe preferred, stdio for MCP. No global configuration edits as part of bootstrap. Separate `lab` from existing scheduler/agent state. Production namespace, boot persistence and cross-project enrollment only after authorization.

## Performance and reliability approach

Keep core transactions short, deduplicate events, bound pending queues and outputs. Hooks must return quickly; heavy hashing/test execution occurs outside synchronous hook paths. Cache only where measured. Pure state reducer + fake clock/transport tests allow repeatable crash/duplication scenarios; real native probes use inert tasks. A service outage may leave Codex operating outside companion observation; do not pretend otherwise. Disable automated acceptance/dispatch on material gaps until reconciled.
