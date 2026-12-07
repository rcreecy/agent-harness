# Setup, Enrollment, and Activation Specification

**Status:** Proposed design for the next implementation slice  
**Scope:** Agent Harness local operator workflow  
**Audience:** Maintainers and operators on the enrolled Windows host

## 1. Purpose

Provide a short, inspectable path from a fresh native session to a bounded Agent Harness canary run without requiring an operator to derive internal IDs, database paths, or scheduler details manually.

The workflow is cooperative. A session may request registration, but it may not grant itself production authority. Production dispatch, autostart, and integration with an existing project require an explicit operator approval and a passing preflight.

## 2. Operator experience

The intended flow is:

```text
setup -> self-enroll -> operator approval -> preflight -> canary -> activate
                                      \-> pause/rollback
```

Typical commands:

```powershell
agent-harness setup --project-root C:\dev\winbin-mcp --profile dogfood
agent-harness enroll --self --project winbin-mcp
agent-harness activate --project winbin-mcp --preflight
agent-harness activate --project winbin-mcp --canary
agent-harness activate --project winbin-mcp --enable-dispatch --confirm
agent-harness activate --project winbin-mcp --pause
```

The exact native session identity must come from the trusted runtime binding or an explicit operator enrollment record. A caller-supplied thread ID is an assertion, not authentication.

## 3. Safety invariants

1. `setup` is local and idempotent. It never changes global Codex configuration, scheduler jobs, hooks, or OS startup.
2. `enroll --self` creates a **pending** enrollment proposal. It never enables dispatch.
3. `activate --preflight` is read-only except for bounded diagnostic records and creation of the dedicated local roots.
4. `--canary` is limited to an explicitly selected disposable task/session and must prove native readback.
5. `--enable-dispatch` requires a current operator approval, a verified coordinator, passing preflight, and a rollback record.
6. Autostart is an independent opt-in gate and is disabled by default.
7. Unknown external effects, stale generation, corrupt state, missing evidence, or ambiguous delivery pause activation.
8. Existing scheduler jobs, existing agent state, and unrelated projects are never modified by discovery or setup.
9. Same-user cooperation is not a security boundary; this limitation is displayed in status and documentation.

## 4. Configuration

`setup` writes a versioned project manifest under the Agent Harness state root. The manifest is operator-readable and contains no credentials.

```json
{
  "schema_version": 1,
  "project_id": "<stable UUID>",
  "project_root": "C:\\dev\\winbin-mcp",
  "profile": "dogfood",
  "state_root": "%LOCALAPPDATA%\\AgentHarness\\instances\\<project-key>",
  "artifact_root": "%LOCALAPPDATA%\\AgentHarness\\artifacts\\<project-key>",
  "coordinator_session": null,
  "approved_sessions": [],
  "rollback_owner": null,
  "dispatch_mode": "MANUAL",
  "autostart": false,
  "policy_version": 1
}
```

### 4.1 Derived values

- `project_id` is stable for the canonical project registration and is not derived from an untrusted caller string.
- `project-key` is a filesystem-safe display key, not an authority token.
- Default roots are under the current user's local application data directory.
- Existing private state directories are never selected automatically.
- If a project is already registered with a different canonical root, setup stops with `CONFLICT`.

### 4.2 Required explicit values

The operator must approve or correct:

- canonical project root and project identity;
- coordinator native session;
- approved native session allowlist;
- rollback owner and procedure;
- whether the profile is disposable, dogfood, or production-like.

The operator does not need to type database filenames, artifact manifests, scheduler IDs, or generated correlation IDs.

## 5. Command contracts

### 5.1 `setup`

`setup --project-root <path> [--profile <name>] [--config <path>]`

Behavior:

- Canonicalize and validate the project root without following unsafe reparse points.
- Determine or request the stable project registration.
- Derive default state and artifact roots.
- Create roots with restrictive current-user ACLs where supported.
- Write a pending manifest and an audit event.
- Report existing conflicting registrations.

It must not enroll a session, enable dispatch, install hooks, register a scheduler task, or configure autostart.

### 5.2 `enroll --self`

`enroll --self --project <id> [--role coordinator|worker|reviewer]`

Behavior:

- Obtain observed native session binding from the supported local runtime integration.
- Validate the session is operating in the registered project.
- Create a pending enrollment proposal with a one-time confirmation code.
- Display project, session, role, trust limitations, and expiry.

If native binding is unavailable, return `CAPABILITY_UNVERIFIED`; do not accept a caller-supplied ID as proof.

### 5.3 `enroll approve`

`enroll approve --project <id> --code <code>`

Behavior:

- Require an interactive operator confirmation.
- Bind the observed session to the project and role.
- Increment the enrollment revision.
- Leave dispatch mode unchanged.

Approval is idempotent for the same pending proposal and rejects expired or reused codes.

### 5.4 `activate --preflight`

Preflight checks:

- manifest and canonical root;
- state/artifact root ownership and quotas;
- schema and runtime state;
- enrolled coordinator and session/project binding;
- MCP and hook capability/readback;
- scheduler health and adapter identity;
- backup/restore and pause fencing;
- rollback owner and disable procedure;
- absence of conflicting active Agent Harness instances.

Output is machine-readable and human-readable. Every check is `PASS`, `FAIL`, `UNKNOWN`, or `NOT_RUN` with evidence and next action.

### 5.5 `activate --canary`

Canary requirements:

- disposable or explicitly marked dogfood task;
- one coordinator session;
- bounded directive and lease;
- observed native execution/readback;
- duplicate, stale-generation, cancellation, and pause checks;
- cleanup or explicit retained evidence.

Canary success does not automatically enable production dispatch.

### 5.6 `activate --enable-dispatch`

Requires:

- current preflight with no mandatory `FAIL` or `UNKNOWN`;
- successful canary;
- verified coordinator and scheduler reuse;
- explicit `--confirm` from the operator;
- durable activation audit record and rollback checkpoint.

The mode transition is transactional: `MANUAL -> CANARY -> ACTIVE`, or it remains `PAUSED` on uncertainty.

### 5.7 Autostart

Autostart is a separate command and approval:

```powershell
agent-harness activate --project <id> --enable-autostart --confirm
```

The first implementation must use a per-user interactive mechanism only after startup, shutdown, duplicate-process, ACL, and rollback tests pass. It must not install a Windows service, listener, or competing scheduler.

## 6. State model

```text
UNREGISTERED
  -> SETUP_PENDING
  -> REGISTERED
  -> ENROLLMENT_PENDING
  -> ENROLLED
  -> PREFLIGHT_PASSED
  -> CANARY
  -> ACTIVE

Any state -> PAUSED on corruption, authority loss, stale generation, unknown external effect, or operator pause.
PAUSED -> PREFLIGHT_PASSED only after explicit reconciliation; never auto-resume.
```

Each transition records project ID, manifest revision, actor/session binding, reason, evidence references, and UTC time. Replaying a request with the same request ID returns the stored result; a different payload conflicts.

## 7. Failure behavior

| Condition | Result |
|---|---|
| Project root conflict | `CONFLICT`; no registration |
| Native identity unavailable | `CAPABILITY_UNVERIFIED`; pending enrollment only |
| Session not bound to project | `NOT_ENROLLED`; no mutation |
| Scheduler health unknown | Manual reconcile only |
| Queue submission ambiguous | `UNKNOWN_OUTCOME`; pause new dispatch |
| Restore or database corruption | Pause, preserve evidence, require operator recovery |
| Existing live project without handoff | `FORBIDDEN`; do not take over |
| Autostart test incomplete | Dispatch may remain active only if separately approved; autostart stays off |

## 8. Acceptance tests

### Setup

- Repeated setup is idempotent.
- Roots are inside the current-user Agent Harness namespace.
- Existing private state is not selected.
- Conflicting project roots are rejected.
- No global configuration or scheduler job changes occur.

### Enrollment

- Self-registration creates a pending proposal only.
- Wrong project/session binding is rejected.
- Expired/replayed approval codes are rejected.
- Approved enrollment is visible in scoped status.
- Caller-supplied IDs alone cannot enroll a session.

### Activation

- Preflight reports every mandatory gate and evidence reference.
- Canary produces actual native readback.
- Duplicate and stale-generation dispatches are rejected.
- Ambiguous delivery pauses new work.
- Pause and rollback restore manual mode without deleting unknown state.
- Autostart remains disabled until separately approved and tested.

### Independent review

An independent reviewer must inspect the command/state transitions and run the local tests. Production-like activation is not accepted from source review alone.

## 9. Non-goals

- No automatic takeover of `winbin-mcp`.
- No inference of authority from a thread ID, repository path, or same-user process.
- No subscription-token extraction, custom inference proxy, Symphony integration, replacement scheduler, global hook installation, or network listener.
- No automatic enrollment of arbitrary sessions.
- No claim of unattended production readiness without the required endurance, rollback, and host evidence.

## 10. Implementation order

1. Add manifest schema and safe default-root derivation.
2. Add `setup` with idempotent registration and ACL/path tests.
3. Add pending self-enrollment and explicit approval flow.
4. Add preflight result model and human-readable report.
5. Add canary activation and rollback fencing.
6. Add explicit dispatch activation around the existing scheduler adapter.
7. Add autostart only as a separately gated slice.
8. Perform independent review, update `STATE.md`, and document observed host evidence.

The stop condition is a complete setup-to-canary path with negative tests. Do not implement autostart or live-project takeover merely because the earlier slices pass.
