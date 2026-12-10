# Execution state — initial checkpoint

**Baseline:** 0.1.0 | **Date:** 2026-12-06 | **Project:** Agent Harness

The [autonomous control plane acceptance ledger](CONTROL-PLANE-ACCEPTANCE.md) tracks the current completion goal and scenarios A–M. Earlier milestone entries below apply only to their recorded scope.

## Current state

- Specification extracted to `C:\dev\agent-harness`; product source and deterministic M1 tests now exist. No host configuration, native session, scheduler job, winbin-mcp workspace or remote was modified.
- Host evidence: Windows 11 Pro build 26300, `CMDCNTR\\ryanc`, Git 2.52.0.windows.1, Codex CLI 0.173.0-alpha.4.1, Go 1.27.4 from `C:\dev\adguard-classifier\.tools\go\bin`, ripgrep 15.2.0. Go and SQLite CLI are not on PATH; the application uses the reviewed pure-Go `modernc.org/sqlite` v1.39.1 driver.
- Scheduler source is identified at `C:\tools\agent-scheduler\agent-scheduler.ps1` (latest patched SHA-256 `847C855E6AA5D2A7F94C389C1D4B1943B1F20EE8C8D3A4542216B4FFDC353DC1`). The authorized patch adds durable registration/cancellation intent, canonical state roots, task identity/readback checks, submission/revision fencing, scoped uninstall, bounded in-flight reconciliation, and revision-checked cancellation. Health was observed PASS after patch: Task Scheduler Running and queue command available. Existing schedules count remains 2 and was not modified. A disposable Luna 5.6 CLI wake was subsequently observed through the Agent Harness adapter; automatic enablement remains scoped/disabled by default pending native hook/MCP and mobile gates.
- Native Codex Desktop and iOS Remote, current subscription sign-in and native controls are mandatory target behavior. Actual installed capabilities and interoperability remain unknown.
- Existing winbin-mcp agent sessions/jobs/source workspaces must not be disturbed.

## Milestone tracker

| Milestone | Status | Evidence / next |
|---|---|---|
| M0 | ACCEPTED/PARTIAL | Host/toolchain inventory and scheduler source review recorded; scheduler health, isolated validation and disposable native wake evidence pass; native Desktop/iOS product gates remain partial |
| M1 | ACCEPTED (local core) | Go/SQLite durable vertical slice, restart, stale generation, duplicate claim, idempotent replay and independent review findings/remediation |
| M2 | ACCEPTED/PARTIAL | Bounded metadata-only hook normalization and durable observation path pass local gates; read-only stdio MCP and a native `UserPromptSubmit` hook producer are verified in disposable Luna 5.6 runs; enrolled session/project correlation remains partial |
| M3 | ACCEPTED/PARTIAL | Scheduler source patched; lab race/reconcile tests pass; disposable `gpt-5.6-luna` CLI target received the fixed reconcile wake and returned `NATIVE_WAKE_OBSERVED`; adapter remains disabled by default pending broader native gates |
| M4 | ACCEPTED/PARTIAL | Disposable iPhone Remote MCP supervision is evidenced by the operator screenshot; exact-revision/finding lifecycle and hook coverage remain incomplete |
| M5 | ACCEPTED/PARTIAL | Failure/recovery, backup/restore, artifact integrity, pause fencing, unknown-outbox inspection, resource bounds, and bounded endurance sample pass; 24-hour endurance and production enrollment remain unclaimed |

## Execution checkpoint template

At each meaningful boundary update rather than append repetitive status:

- Date/time; current milestone; local revision/dirty snapshot; actual scope and authorized operation.
- Completed requirements and verification IDs; artifact references; commands and actual results; independent review provenance or explicitly unavailable.
- Active work, owner/session if applicable, policy version, outstanding delivery/side-effect uncertainty, budget consumed/remaining.
- P0/P1 findings; deferred nonblocking findings; blockers and exact unblock triggers.
- Next smallest independent task; remaining scope; acceptance disposition.

## 2026-12-06 checkpoint — M0/M1

- Scope: extracted specification, inventoried host/toolchain, performed targeted scheduler discovery, implemented and tested local M1 core only. No native Codex messaging, hooks, MCP, scheduler adapter, automatic wake-up, network listener, or live project enrollment.
- Evidence: `go test ./...` PASS; `go vet ./...` PASS; `go build -trimpath -o bin/agent-harness.exe ./cmd/agent-harness` PASS; disposable `agent-harness.exe doctor` reports `mode=manual`, `scheduler=UNKNOWN`, `network_listener=false`; disposable `demo` reaches `ACCEPTED` at generation 1. Tests cover restart recovery, stale generation denial, duplicate claim denial, idempotent claim replay, deterministic gate evidence requirement, and transactional event/outbox writes.
- Dependency/source: `modernc.org/sqlite v1.39.1` and its checksummed transitive module set from `go.mod`/`go.sum`. Build used Go 1.27.4 on Windows amd64.
- Review: independent reviewer found P1 defects across two review rounds; all reported blockers were remediated (idempotent replay ordering, assignment/evidence binding, persisted gate/outcome and assurance checks, enrolled-session enforcement). Local post-remediation gates pass; independent verification of the final patch is not claimed. No independent native or mobile evidence exists.
- Deferred review risks: caller-supplied DB path root enforcement and explicit versioned migration metadata remain P2 follow-ups for the operational/storage milestone; they are not claimed verified.
- Blockers: native hooks/MCP and iPhone supervision remain unobserved. Closed Desktop-owned thread activation remains unsupported. Automatic scheduler enablement stays scoped/disabled by default until those gates are satisfied; M1 local core remains accepted.

## 2026-12-06 checkpoint — M2 local observation slice

- Scope: added `hook` CLI, bounded JSON metadata normalization, correlation IDs, payload digest, scope-aware dedupe, durable observation records, transactional observation/outbox event, enrolled session/project binding, and metadata-only rejection records. No raw hook payload or transcript is stored.
- Evidence: `go test ./...` PASS; `go vet ./...` PASS; trimmed Windows build PASS. Disposable CLI probe PASS for first observation, duplicate replay with same observation ID, malformed JSON rejection with `rejected_payload`, and out-of-scope DB rejection. Tests cover unknown event degradation, metadata overflow, cross-session dedupe separation, scoped session binding, malformed rejection persistence, and path containment.
- Runtime contract: `agent-harness hook --db <scoped-db> --instance <id> --event <name>` reads at most 1 MiB plus one byte, applies a 2-second input deadline, stores only bounded metadata/digest, and reports `INVALID_HOOK` for rejected input. State root defaults to `%LOCALAPPDATA%\AgentHarness\instances` and may be explicitly set for disposable lab fixtures.
- Review: separate review-agent pass supplied P1 findings; all reported blockers were remediated and local gates rerun. Review-agent environment reported Go unavailable, so its final output is source review only; independent execution of the final patch is not claimed.
- Limitations: native hook schema/correlation, stdio MCP protocol interoperability, actual Desktop session enrollment, and iPhone supervision remain UNKNOWN. Hook observation is cooperative and advisory, not a security boundary.

## 2026-12-07 checkpoint — scheduler remediation / M3 native disposable wake

- Authorized operation: created `lab\scheduler` disposable copy and fake queue transport; patched maintained `C:\tools\agent-scheduler\agent-scheduler.ps1`. No live scheduler jobs, watchdog registration, winbin-mcp sessions, or Codex private state were changed.
- Lab evidence: baseline concurrent-run test reproduced duplicate delivery (`queueInvocations=2`); patched copy passed with `queueInvocations=1`. Cancellation race passed with final `status=canceled` and `deliveryState=canceled_after_submission_unknown`. In-flight reconciliation fixture passed with `status=unknown`, `delivery=unknown`. Both patched source copies parse successfully. Lab orphan tasks were verified against the lab script path and removed; no live tasks were removed.
- Agent Harness adapter: `internal/scheduler` now pins the maintained script path, requires a non-empty reuse evidence reference and enrolled coordinator thread, emits only a fixed reconcile directive, supports inspect/readback, and carries a revision fence for cancellation. Adapter defaults disabled until reuse evidence and native delivery are verified.
- Maintained-host evidence: scheduler `health` PASS after patch; Task Scheduler `Running`, queue command `true`; the two pre-existing schedule records were not modified. The disposable native probe added one canceled record, which remains auditable in scheduler state; its OS task was cleaned up.
- Native disposable evidence: with explicit approval, `codex exec -m gpt-5.6-luna` created a read-only disposable target; the Agent Harness native probe registered a one-shot wake, observed scheduler completion as `completed_unknown/turn_start_unknown`, and cleaned up the task. Resuming the same CLI thread produced `Authoritative state reconciled once; no dispatch issued.` and `NATIVE_WAKE_OBSERVED`. No live watchdog or winbin-mcp schedule was changed.
- Final gates: local `go test ./...`, `go vet ./...`, and trimmed Windows build PASS after the final patch; maintained scheduler parse/health PASS. Native hook/MCP correlation and actual iPhone Remote supervision remain UNKNOWN and require operator-observed disposable targets. Legacy schedules created before revision-bearing task arguments may remain non-cancellable until explicitly renewed; this is intentionally surfaced as `cancel_unknown` rather than force-removed.

## 2026-12-07 checkpoint — M2 stdio MCP probe

- Implemented the smallest read-only stdio MCP surface: `initialize`, `tools/list`, `status_get`, and `task_get`, with a 256 KiB line bound and explicit project scope. Local unit tests and native build pass.
- Native CLI probe used per-invocation configuration only, with a disposable fixed-argument wrapper and lab database. Codex discovered `agent_harness` and issued `status_get`; the call was refused because the run used `approval=never` and native Codex required approval for the MCP tool. No approval bypass was used and no global MCP configuration changed.
- Exact blocker: rerun the disposable MCP probe in an interactive/native-approved context, then invoke the same read-only tool from the disposable iOS Remote session. Hook correlation remains pending because no native hook producer has been configured or observed.
- Approved native MCP evidence: rerun with `codex exec --approve-for-me` returned `MCP_NATIVE_APPROVED_OK`; Codex recorded a completed `status_get` call with scoped task state `ACCEPTED`, generation `1`, version `4`. The project-local disposable config was trusted only for this lab probe; no global MCP configuration changed.

## 2026-12-07 checkpoint — iPhone Remote MCP observation

- Operator-provided iPhone screenshot (`Photo 1.jpg`) shows the actual native Remote session `Test MCP connectivity` in project `native-mcp`, reporting “Agent harness MCP connectivity is working” and a successful probe against project `lab`: task `ffe335eb-c350-416d-a30e-9e6aed85b30e`, state `ACCEPTED`, generation `1`, version `4`.
- Disposition: native iOS MCP read observation is `VERIFIED` for this disposable target as operator-provided evidence. It does not prove native hook delivery/correlation, independent reviewer identity, or production enrollment.
- Two-way coordination evidence: queued test message `01a24ea8-8878-7bb0-8c19-189581eb9505` was answered by the connected native-MCP session with exact values `state=ACCEPTED`, `generation=1`, `version=4`. The thread remained under its native active-writer ownership; no competing resume was forced.

## 2026-12-07 checkpoint — native hook producer probe

- Official installed hook schema was verified against the current Codex hooks documentation: trusted project `.codex/hooks.json`, structured stdin, `UserPromptSubmit` and `SessionStart` command events, and explicit hook trust review.
- Disposable native run used project-local hook configuration and explicitly authorized hook-trust bypass. `UserPromptSubmit` fired; the metadata-only bridge returned `bridge_exit=0`, `observation_ok=true`, `observation_id_present=true`, and `duplicate=false`. The same turn completed the MCP read with `state=ACCEPTED`, `generation=1`, `version=4`.
- Limitation: the probe intentionally omitted project/session binding because the operator enrollment API is not yet exposed in the CLI. Native producer and durable observation are verified; enrolled native session/project correlation remains `UNKNOWN/PARTIAL`. No raw hook payload or transcript was persisted.
- Enrollment-bound evidence: disposable thread `01a24eb4-6eb9-7a40-ab4e-a1399a109b42` was rejected before enrollment, then explicitly enrolled to project `lab` with `session enroll`; resume returned `ENROLLMENT_BOUND`, and the native hook marker reported `bridge_exit=0`, `observation_ok=true`, observation ID present, `duplicate=false`. This verifies the local enrolled correlation path without auto-enrollment.
- Observation readback evidence: native Codex called the new scoped `observation_get` tool for the enrolled disposable session and received `event_name=UserPromptSubmit`, `coverage=observed_metadata_only`, `unsupported=false`, with an observation ID. The identical readback is queued to the active iOS thread as message `01a24eb6-b7b8-7ca3-b73e-818c287fdcb5`.
- iOS follow-up evidence: operator screenshot shows the active native thread still returns `status_get` values `ACCEPTED / generation 1 / version 4`, but reports `observation_get` unavailable because its connected Agent Harness MCP surface is stale. Refresh/reconnect is queued as message `01a24eb7-8e95-7f02-bdad-694309a7bb0f`; no claim of iOS hook readback is made.
- Compatibility fallback: `status_get` now includes a bounded project-scoped `hook_observation` summary when available; local tests pass. A final status-only readback is queued to the iOS thread as message `01a24eb9-465a-7cd0-b3be-7d865dd213b6` to avoid requiring MCP surface refresh.
- Scope remediation and fresh-process evidence: `status_get` now rejects task/project mismatches. A new correctly scoped `lab` task `6cc2f30c-078c-419c-9911-4ffb103c6642` was verified through a fresh MCP process with `ACCEPTED / 1 / 4` plus `UserPromptSubmit`, `observed_metadata_only`, `unsupported=false`. The corrected iOS probe is queued as `01a24ebb-b4ec-7192-8118-73c23cc0a515`.
- Final iOS result: the active thread returned `ACCEPTED / 1 / 4` for the corrected task but still omitted `hook_observation`; event name, coverage and unsupported remain unavailable. This confirms the active iOS MCP process has not reloaded the updated Agent Harness binary. No further in-thread refresh control is exposed.
- Refreshed iOS result: a new native-MCP session returned `state=ACCEPTED`, `generation=1`, `version=4`, with `hook_observation.present=true`, `event_name=UserPromptSubmit`, `coverage=observed_metadata_only`, and `unsupported=false`. The stale-process blocker is cleared for a fresh disposable native-MCP session.

## 2026-12-07 checkpoint — M4 finding lifecycle / compatibility retry

- Implemented durable finding records and dispositions with exact source revision, invariant, impact, confidence, optimistic version fencing, structured current-revision/applicability evidence, and restricted assurance. Added operator-only `finding record` / `finding disposition` CLI paths; no finding mutation is exposed through MCP without a stronger caller/session mutation contract.
- Implemented provenance-bearing `knowledge propose/query`; proposals remain `PROPOSED` and queries are project-scoped. Added project-bound CLI status and strict MCP framing/argument validation.
- Added project-bound status validation and bounded `hook_observation` summary compatibility in `status_get`. Local tests, vet, and Windows build pass.
- Disposable lab MCP processes holding the updated executable were stopped by exact command-line scope only; no live scheduler or winbin-mcp process was touched. Retry message `01a24ec3-617a-7ff1-a9d8-5b1aed6b07e7` was queued to the active native thread.
- Independent review found P1 cross-project claim/finding scope and weak finding evidence validation, plus P2 MCP argument validation. Repairs now enforce enrolled session/project match, task/finding project match, structured current-revision/applicability/assurance evidence, nullable project-level findings, enum validation, and strict MCP fields. Post-repair `go test ./...`, `go vet ./...`, and build pass. The reviewer did not rerun after the second repair round; no independent final acceptance claim is made.
- Final narrow independent review passed after the complete repair set: JSON-RPC framing/IDs, mission immutability, claim replay authority, project-scoped CLI status, evidence assurance, nullable finding output, and `knowledge_query` all passed. Reviewer independently ran `go test ./... -count=1`, `go vet ./...`, and trimmed build; no P0/P1 findings.

## 2026-12-07 checkpoint — M5 backup/restore slice

- Added non-destructive `backup` and `restore` CLI operations using SQLite `VACUUM INTO`, source/destination integrity checks, and refusal to overwrite an existing destination.
- Evidence: store tests and disposable CLI run both passed; backup and restored databases reported `integrity=ok`. No live or production database was used.
- Remaining M5 scope: corruption/disk-full fixtures, artifact recovery, resource bounds, and bounded endurance. Production restore/autostart remains disabled.
- M5 follow-up evidence: corrupted backup fixture was rejected by integrity validation. A disposable 100-event `UserPromptSubmit` hook probe completed successfully with p95 `30.91 ms` and max `58.68 ms`; this is a single local sample, not endurance or production readiness.

## 2026-12-07 checkpoint — M5 local/disposable acceptance

- Final M5 review PASS: `go test ./... -count=1`, `go vet ./...`, and trimmed Windows build pass. Restore validates application schema marker, required tables/runtime rows, artifact manifests and SHA-256 hashes; restored dispatch is paused with generation increment; pending outbox entries become `UNKNOWN`; task mutations are fenced while paused; unknown outbox items and orphan artifacts are reportable; artifact copy is bounded per-file and in total.
- Failure fixtures PASS: corrupted backup, foreign SQLite database, existing destination, invalid destination shape, and orphan artifact reporting. Endurance sample PASS: 1,000/1,000 inert hook events, 25.69 seconds, 38.93 events/sec, 2.2 MB database.
- Race detector is unsupported on this host because Go race requires CGO and the approved toolchain has CGO disabled. A 24-hour endurance run was not performed. Production enrollment, autostart, and live scheduler enablement remain disabled by authority and scope.

## 2026-12-07 checkpoint — guarded activation workflow

- Implemented the narrow setup/enrollment/preflight slice described in `docs/ACTIVATION.md`. New CLI paths derive dedicated per-user state and artifact roots, persist a versioned manifest, create pending self-enrollment proposals, require one-time approval, emit structured preflight checks, and support explicit pause.
- Activation remains guarded: canary/dispatch transitions require confirmation and a fully passing preflight. Native delivery and scheduler capability are intentionally `UNKNOWN` until independently observed, so the disposable canary remains blocked on an unverified host.
- Evidence: activation package tests, `go test ./... -count=1`, `go vet ./...`, trimmed Windows build, and a disposable CLI setup → pending enrollment → approval → preflight → blocked canary → pause flow passed. No live project, scheduler job, native session, autostart configuration, or global configuration changed.
- Remaining scope: trusted runtime session binding, observed native delivery/readback, scheduler adapter enablement, production handoff, and autostart. No production-readiness claim.

## 2026-12-07 checkpoint — native-wake canary slice

- Added the reviewed scheduler adapter constructor and guarded `canary-start` / `canary-verify` CLI paths. `canary-start` registers one bounded reconcile wake for the approved coordinator; `canary-verify` requires scheduler readback plus an operator-observed native evidence reference before setting `canary_verified`.
- Dispatch remains fenced until canary verification. Scheduler submission alone is not treated as native execution, and no automatic schedule was registered during implementation testing.
- Final local gates after this slice: `go test ./... -count=1`, `go vet ./...`, trimmed Windows build, and `git diff --check` PASS. Dogfood host evidence already shows native delivery and scheduler health PASS; the canary registration/readback path remains operator-run.

## 2026-12-07 checkpoint — bounded task canary implementation

- Added a fixed-argument native queue adapter, durable synthetic task/assignment/outbox creation, and `task-canary-start` / `task-canary-verify` commands. The directive is generated by the harness, read-only, bounded, and targets only the approved coordinator session.
- Queue success records `SUBMITTED_UNKNOWN`; only an exact operator-observed native marker and matching queued-message ID may transition the outbox to `DELIVERED_UNKNOWN` and mark the task canary verified. Dispatch remains fenced until that verification.
- Local gates: `go test ./... -count=1`, `go vet ./...`, trimmed Windows build, and `git diff --check` PASS. No task canary was dispatched during implementation testing; the next action is an operator-run dogfood canary.

## 2026-12-07 checkpoint — scoped task acknowledgment surface

- Added strict stdio MCP `task_checkpoint` and `evidence_submit` mutations with project, enrolled-session, assignment, generation, and bounded field validation. Store helpers fence checkpoint/evidence writes to the assignment session.
- Evidence: MCP checkpoint/evidence integration test, full Go tests, vet, trimmed Windows build, and diff check pass. The surface remains cooperative and does not authenticate a caller beyond the enrolled-session contract; no live project was changed.
- Next: use the task canary session to submit a checkpoint/evidence result through these tools, then implement bounded general reconciliation. Automatic production dispatch and autostart remain disabled.

## 2026-12-07 checkpoint — one-time bootstrap

- Added idempotent `bootstrap --project-root <path> --profile <profile>`. It derives roots, initializes the project database, and writes a matching project-local `.codex/config.toml` for the built Agent Harness MCP executable; it refuses to overwrite a differing config and does not edit global Codex settings.
- Bootstrap tests pass for creation, repeat execution, and conflict refusal. Full Go tests, vet, and trimmed Windows build pass. Native session self-registration still requires the runtime-provided session binding; production/live-agent handoff and autostart remain explicit gates.

## 2026-12-07 checkpoint — automated disposable dogfood verification

- Added `scripts/verify-dogfood.ps1`, a bounded operator-run verifier that creates a unique disposable project, runs tests/vet/build, bootstraps and enrolls a synthetic session, records a metadata-only hook, creates a synthetic accepted task, checks the reviewed scheduler health surface, runs preflight, pauses the instance, and writes `agent-harness-verification.json`.
- Verification run `c88b3fd18c52480e99a00a72ea07e9fe` passed all local/disposable gates. Report: `lab/automated-dogfood-c88b3fd18c52480e99a00a72ea07e9fe/agent-harness-verification.json`.
- The verifier deliberately reports native runtime readback, production handoff authority, autostart/reboot validation, and live-agent scope approval as pending. It does not touch winbin-mcp, register live schedules, modify global Codex configuration, or claim production readiness.

## 2026-12-07 checkpoint — fresh native dogfood readback

- Operator-observed fresh-session read-only verification succeeded for project `5b40e4ac-03b8-4fb3-8296-4879cccd44ba`, session `01a250ca-b85e-7122-ab54-560b92d0d089`, and task `2a4a66f6-cec0-41ff-9e1e-460a0860fa69`.
- Observed values: `ACCEPTED`, generation `1`, version `4`, event `UserPromptSubmit`, coverage `observed_metadata_only`, unsupported `false`; project, session, and task bindings matched.
- No files, tasks, activation, or configuration were changed by the verification. Native disposable readback is now `VERIFIED`; production handoff, live-agent scope approval, autostart/reboot validation, and any production enrollment remain pending.

## 2026-12-07 checkpoint — verifier review remediation

- Independent review of the verifier found and the implementation repaired: unrestricted project-root creation, ambiguous synthetic approval semantics, unbounded/unidentified scheduler probing, missing failure fencing, misleading pass disposition, and missing persisted report path.
- The verifier now restricts targets to new children of a non-reparse `lab` root, records synthetic fixture self-approval explicitly, enforces an immutable approved SHA-256 and receive-time 128-line/64 KiB bound on the fixed scheduler health probe, pauses and writes a blocked report on post-bootstrap failure, persists its report path, and reports `LOCAL_AUTOMATION_PARTIAL_NATIVE_AND_PRODUCTION_GATES_PENDING` when native/production gates remain unknown.
- Re-run from `C:\Windows` passed: scheduler health `ok=true`, report path round-tripped, synthetic enrollment mode was explicit, and preflight remained correctly `ready=false` because native delivery/readback was not observed by the local fixture.
- Final independent review pass: no P0/P1 findings remain in the verifier; the scheduler producer enforces the output limits while consuming data, with timeout and cleanup.

## 2026-12-07 checkpoint — disposable dogfood dispatch enabled

- After fresh native readback, `activate preflight` returned `ready=true` with project root, state root, artifact root, enrollment, native delivery, and scheduler all `PASS`.
- Explicitly enabled dispatch for disposable project `5b40e4ac-03b8-4fb3-8296-4879cccd44ba`; manifest revision `12`, mode `ACTIVE`, autostart `false`, canary and task-canary verification retained.
- This is not production enrollment or live-agent takeover. winbin-mcp, global configuration, autostart, and live scheduler jobs remain untouched.

## 2026-12-07 checkpoint — production-like validation rehearsal

- Extended the verifier with an explicit `-Profile` selector and run-specific temporary executable so validation does not overwrite a harness binary held by an MCP process.
- Production-like rehearsal passed local build/test/vet, bootstrap, synthetic enrollment, metadata hook, accepted synthetic task, scheduler health, and pause fencing. Report: `lab/automated-production-like-78531fa71a264b388dc0a91387baaed6/agent-harness-verification.json`.
- Disposition remains `LOCAL_AUTOMATION_PARTIAL_NATIVE_AND_PRODUCTION_GATES_PENDING`; no real production enrollment, live dispatch, autostart, or winbin-mcp change occurred.

## 2026-12-07 checkpoint — bounded manual reconciliation report

- Added read-only `reconcile --project <id> --artifacts <root>`, which reports runtime mode/generation, project task-state counts, pending and unknown outbox effects, unknown item identities, and orphan artifacts. It performs no dispatch or mutation.
- Added a store fixture proving pending effects and unknown external effects are surfaced as `MANUAL_RECONCILE_REQUIRED`, while the command remains side-effect free. Full tests and vet pass; the build passed to a unique temporary executable because the shared MCP binary was in use.
- This is the next M3 slice; autonomous general reconciliation and production dispatch remain gated on broader scheduler/authority evidence.
- Independent review initially found cross-project leakage, unbounded orphan output, and read-only database creation; remediation now rejects zero/mixed/nonmatching project identities, caps orphan output at 100 items/1 MiB with truncation metadata, and uses an existing-database read-only open path. Final review found no P0/P1 blockers.
- Read-only reconciliation against the existing dogfood database correctly refused with `reconcile requires an isolated project database`, demonstrating the new safety fence; no database or project state was changed.

## 2026-12-07 checkpoint — winbin-mcp handoff scaffold

- With explicit operator authorization and the prior stack stood down, created a dedicated production-like Agent Harness manifest for `C:\dev\winbin-mcp`.
- Assigned project ID `a39c4eb2-ba26-4336-ad49-5c2e9c2a1047`; state root is `C:\Users\ryanc\AppData\Local\AgentHarness\instances\winbin-mcp`; artifact root is `C:\Users\ryanc\AppData\Local\AgentHarness\artifacts\winbin-mcp`.
- Bootstrapped project-local `.codex/config.toml`. Dispatch remains `MANUAL`, autostart is `false`, and approved session list is empty. No scheduler job, global configuration, task, or agent was changed.
- Remaining handoff gate: a fresh native session must provide its session ID for explicit self-enrollment, followed by operator approval and native readback. Rollback owner/procedure must also be recorded before production-like activation.
- Recorded rollback authority as `operator via authenticated chat` with a pause/preserve/separate-validated-restore procedure. The winbin-mcp handoff manifest remains `MANUAL`, with no approved sessions, dispatch, or autostart.

## 2026-12-07 checkpoint — winbin native canary verified

- Added project-local `UserPromptSubmit` hook bridge for the enrolled coordinator; a bounded test event produced observation `2444a07b-8f41-470d-b4cd-e6def81a2b61` with exact project/session binding, `observed_metadata_only`, and `unsupported=false`.
- Approved coordinator enrollment, recorded native and scheduler capability evidence, and verified wake canary `sch_52302d9ef7fa4937acdb` using exact native session and `AGENT_HARNESS_CANARY_OK` evidence.
- Queued and verified one bounded read-only task canary: task `d4f2792b-838c-4014-ba45-d2baa2e1104b`, assignment `7c17d566-cc8e-474b-b26a-17e2eca09e80`, queued message `01a25157-6105-79a0-ba4b-22a02e72851b`, marker `AGENT_HARNESS_TASK_CANARY_OK`.
- Handoff manifest remains `CANARY`, autostart `false`; active dispatch still requires explicit operator confirmation. No productive winbin task was dispatched.

## 2026-12-07 checkpoint — bounded general dispatch loop slice

- Added bounded task admission and active manual reconciliation: `task admit` creates one validated task, while `activate reconcile` atomically claims READY work and creates a directive outbox entry before invoking the fixed native queue adapter.
- Reconciliation is limited to 1–10 tasks, requires ACTIVE mode, rollback authority, an enrolled coordinator, explicit confirmation, and a 30-second native queue timeout. Request IDs include task version; objective input is bounded and rejects control characters.
- Queue outcomes remain explicit: `SUBMITTED_UNKNOWN` on transport success, `UNKNOWN` on definitive queue failure, and unresolved outbox-state errors stop the pass. No automatic retry or scheduler replacement was added.
- Evidence: full Go tests, vet, temporary Windows build, atomic claim/outbox test, and independent focused review pass. This advances the implementation loop but does not claim unattended production autonomy; native task acceptance and recovery/failure suites remain next gates.

## 2026-12-07 checkpoint — winbin ACTIVE dispatch

- Operator explicitly authorized ACTIVE dispatch for winbin-mcp while keeping autostart disabled.
- CLI transition completed for project `a39c4eb2-ba26-4336-ad49-5c2e9c2a1047`; manifest mode is `ACTIVE`, revision `10`, native delivery `PASS`, scheduler `PASS`, canary verified, task canary verified, and preflight `ready=true`.
- Autostart remains `false`. No additional productive task was dispatched during activation; the only task delivery was the bounded read-only canary recorded above.

## 2026-12-07 checkpoint — autonomy-loop safety fencing

- Added the bounded MCP reconciliation surface: enrolled coordinators can list READY work and claim one task with project, session, version, and idempotency fencing. The storage transaction rechecks the persisted task project, so a caller cannot claim work across the configured project boundary.
- Added active manual reconciliation that atomically claims READY work, records a task-directive outbox item, and uses the reviewed standalone scheduler/native queue path. Queue success remains `SUBMITTED_UNKNOWN`; queue failure remains `UNKNOWN`; no blind retry or scheduler replacement was added.
- Corrected pause semantics: `activate pause` now durably pauses the project database, increments the runtime generation, converts pending outbox effects to `UNKNOWN`, and blocks subsequent MCP claims. Pause is idempotent.
- Evidence: `go test ./... -count=1`, `go vet ./...`, trimmed Windows builds, project-fence regression, pause-fence regression, stale-manifest recovery, and paused-runtime activation refusal pass. Final independent source review reported no P0/P1 findings for the complete transition path, including canonical Windows mutex identity and propagated restoration failures.
- Status: implementation is advancing toward the autonomous loop, but full production autonomy is not yet claimed. Remaining mandatory evidence includes crash/unknown-delivery recovery, duplicate/overlapping reconciliation, native productive-task acceptance through the MCP surface, actual mobile supervision for the target workflow, and bounded endurance. Autostart remains disabled.

## 2026-12-07 checkpoint — reconciliation failure fencing

- General reconciliation now accepts an injectable delivery function for deterministic failure testing. A successful native queue result is recorded as `SUBMITTED_UNKNOWN` and the assigned task is not blindly retried; a queue failure is recorded as `UNKNOWN` and terminates the current pass before later READY tasks are touched.
- Evidence: two-task success/failure fixtures, no-retry assertion, later-task preservation, full Go tests, vet, trimmed Windows build, and diff check pass. Independent focused review found no P0/P1 findings.
- This closes the bounded pass failure-fencing slice. Full autonomous production-loop acceptance still requires crash/restart injection around claim/send/receipt, overlapping wake coalescence, native productive-task completion/acceptance, actual mobile supervision for the target workflow, and bounded endurance.

## 2026-12-07 checkpoint — overlapping reconcile coalescence

- Added a concurrent two-pass fixture for the same READY task. The transactional claim fence produces exactly one native queue invocation; the competing pass cannot claim or deliver the task a second time.
- Evidence: overlap fixture, full Go tests, vet, trimmed Windows build, diff check, and independent focused review pass. This closes the duplicate/overlapping reconciliation gate for the implemented path; crash injection around process termination remains separate.

## 2026-12-07 checkpoint — restart recovery after committed claim

- Added a close/reopen fixture at the claim-before-native-receipt boundary. The assignment and pending directive remain durable, the read-only reconciliation report surfaces the pending external effect, and replay cannot create a duplicate assignment.
- Evidence: restart fixture, full Go tests, vet, trimmed Windows build, diff check, and independent focused review pass. Process-crash injection during native send remains an empirical/native boundary not simulated by this fixture.

## 2026-12-07 checkpoint — autonomous-loop hardening review

- Closed the final source-level blockers found by broad independent review: reconciliation now holds the dispatch mutex across claim, native send, and outbox update; native queue, scheduler adapter, and scheduler health subprocesses have bounded output and fallback deadlines; degraded native observations cannot establish readiness; and task-canary outbox/close failures are propagated.
- Evidence: full Go tests, vet, trimmed Windows build, diff check, and final independent review pass with no P0/P1 findings.
- Production-loop status: code-level loop safety is substantially complete, but the specification still requires empirical gates before claiming full unattended autonomy: process termination during native send, actual scheduler wake/cancel/restart behavior, productive native task completion and acceptance, target mobile supervision, and bounded endurance. Autostart remains disabled by explicit scope.

## 2026-12-07 checkpoint — role-aware worker lanes

- Added durable role metadata to sessions and tasks with migration-safe defaults for existing records.
- Supported roles mirror the historical project stack: `coordinator`, `implementation`, `reviewer`, `watchdog`, `acquisition`, and `security`. Legacy `worker` enrollment normalizes to `implementation`.
- Reconciliation filters worker views by role, lets the coordinator evaluate all READY roles, and routes each admitted task to the first registered session matching its required role, preferring explicitly enrolled sessions over provisional ones. Storage-level claim and atomic directive paths reject role mismatches. Coordinator approval remains explicit and worker sessions cannot self-authorize.
- Repaired reviewer findings for legacy `worker` normalization, canonical role persistence, and serialized schema-column migration. Evidence: role mismatch/routing MCP and activation tests, enrollment persistence test, legacy-schema migration fixture, full Go tests, vet, build, and diff check. Independent review PASS with no P0/P1 findings.
- Status: role ownership and local role-targeted dispatch semantics are implemented; native delivery evidence for non-coordinator sessions, productive acceptance, crash/restart behavior, mobile supervision, and endurance remain separate production gates. No live winbin-mcp task or configuration was changed.

## 2026-12-07 checkpoint — provisional ephemeral worker registration

- Added MCP `session_register` for fresh cooperative sessions. It creates `PROVISIONAL` role metadata with `trusted=false`; it cannot downgrade an explicitly enrolled session, cross project boundaries, or grant production approval. One provisional coordinator is allowed so the coordinator can self-register without an operator enrollment ceremony.
- Provisional sessions participate in bounded role routing, task claims, and metadata-only observation. Existing explicit operator enrollment remains supported for trusted long-lived agents.
- A provisional coordinator may operate the coordination loop, but preflight reports `UNKNOWN` and production evidence/canary/activation still require explicit trusted enrollment; this preserves the one-time production approval boundary.
- Evidence: provisional registration and role persistence fixtures, full Go test suite repeated three times, vet/build/diff checks, and no live project mutation. This does not create Codex sessions; the host/coordinator still supplies fresh native session creation.

## 2026-12-07 checkpoint — explicit stale-assignment recovery

- Added operator-only `task recover` for a confirmed-stopped stale assignment. The operation quarantines the prior assignment, marks matching pending/submitted directive effects `UNKNOWN`, records `TASK_REQUEUED`, and returns the task to `READY` with an incremented task version; assignment generations are never reused.
- Corrected the live-assignment index migration so `QUARANTINED` assignments no longer prevent an explicitly authorized next-generation claim.
- Evidence: disposable recovery fixture, full Go tests repeated three times, vet, diff check, and no live winbin-mcp database mutation. The operator must still verify that the old external writer is stopped before invoking recovery.

## 2026-12-07 checkpoint — fresh provisional role routing

- Corrected role routing so explicitly enrolled sessions remain preferred, while the newest provisional session wins among same-role provisional workers. Retired sessions remain excluded.
- Added fixtures covering both retired stale workers and an older still-recorded provisional worker, preventing stale provisional registrations from capturing newly admitted work.
- Validation is pending the local Go toolchain; source diff checks are available. No winbin-mcp database, task, scheduler, or configuration was touched.

## 2026-12-07 checkpoint — bounded directive delivery receipt

- Added MCP `task_delivery_ack` and a storage transaction that verifies project, assignment, generation, target session, directive payload, outbox ID, queued message ID, and bounded `sha256:` receipt digest before advancing `SUBMITTED_UNKNOWN` to `DELIVERED`.
- Added positive and negative store fixtures plus MCP integration coverage. Invalid or duplicate receipts leave the outbox unchanged; definitive `UNKNOWN` effects remain unrecoverable without explicit operator reconciliation.
- Validation: `go test ./... -count=1`, `go vet ./...`, trimmed Windows build, and `git diff --check` all pass. No winbin-mcp state or configuration was touched. Native productive delivery remains unobserved.

## 2026-12-07 checkpoint — receipt replay and binding remediation

- Remediated review findings in `task_delivery_ack`: the coordinator persists the verified queued-message ID, receipt acknowledgment uses request-id idempotency with conflict rejection and replay, conditional state updates require one affected row, and the original directive payload is preserved while the receipt is stored in the event/idempotency records.
- Added bounded control-character/size checks for receipt identifiers and MCP request coverage for the replay path.
- Validation: full Go tests, vet, Windows build, and diff check pass. Race testing remains unsupported on this host because CGO is disabled. No winbin-mcp state or configuration was touched.

## 2026-12-07 checkpoint — native worker delivery/readback validation

- Operator validation against the explicitly authorized winbin-mcp handoff reached a live acquisition session after discovering and unarchiving the prior provisional worker thread. Scheduler health was PASS; the first route correctly became UNKNOWN because the recipient was archived, and recovery returned the task to READY without retrying blindly.
- A subsequent route delivered to acquisition session `01a25206-b989-7971-8218-0ba6cc2132cb`; assignment `214bef74-ce46-44f1-81cc-3fd4e6403f4a`, generation `7`, outbox `5355533c-be67-4a6e-a87e-02af7db72488`, queued message `01a2523d-eae8-7503-90cf-6ca446abcad8` was acknowledged as `DELIVERED` through `task_delivery_ack`.
- The bounded B1 worker validation passed `npm run check` (642/642, zero failures/skips) and produced checkpoint `d881c74c-f44c-47ea-a8d1-a460c74703ca` plus evidence `624441b3-a070-4652-ba6f-9cbbaf80f36b`, with outcome `UNKNOWN` because required acquisition manifest facts are absent. Acceptance dry run returned `NOT_COMMITTED`/`VERIFYING`; no product, network, acquisition, remote write, or configuration action occurred.
- This verifies native non-coordinator delivery/readback and safe UNKNOWN handling, but does not establish productive acquisition readiness, autonomous acceptance commit, autostart, or full production autonomy.

Do not mark a requirement verified solely because the specification exists or a test fixture passes. Use `VERIFIED`, `PARTIAL`, `UNSUPPORTED`, `UNKNOWN` for capabilities. Record actual milestones as accepted, partial, blocked or pending with evidence. A user's new constraint or explicit authority change supersedes prior design assumptions; preserve the history.

## 2026-12-07 checkpoint — durable mission continuation loop

- Added `mission_continue` to the scoped MCP surface and `activate mission-continue` to the CLI. The operation evaluates authoritative mission/task state in one transaction, records a durable continuation event, and uses request-ID idempotency for replay.
- Continuation ordering is safety-first: blocked work transitions the mission to `BLOCKED`; in-flight assignment/running/verification returns `WAIT`; the oldest READY successor returns `DISPATCH`; only an all-accepted mission transitions to `COMPLETED`. Empty missions block. Unknown delivery is never retried by continuation.
- CLI continuation dispatches at most one successor and filters the native queue pass to the selected mission. It retains existing ACTIVE-mode, rollback-authority, explicit-confirmation, role-routing, outbox, and unknown-delivery fences. MCP `mission_continue` is decision-only so a worker cannot trigger native dispatch from the coordination surface.
- Evidence: durable idempotent dispatch/completion fixture, blocked-before-ready ordering repair, MCP scope/tool integration coverage, full Go tests, vet, and trimmed Windows build pass. This closes the local mission-decision/continuation slice; actual scheduler wake/restart, process termination during native send, productive acceptance, mobile supervision, and bounded endurance remain empirical production gates. Autostart remains disabled.

## 2026-12-08 checkpoint — empirical scheduler wake/restart and production-bound readback

- Standalone scheduler health returned `ok=true`, Task Scheduler `Running`, and the reviewed Codex queue command path.
- Disposable native wake `sch_99148e3ffab54757b4b4` reached `completed_unknown` / `turn_start_unknown` after a fresh adapter instance was created. The cancellation-and-reregistration probe passed: the original registration was replaced with a higher revision, cancellation read back as `canceled`, and a new registration reached `completed_unknown` / `turn_start_unknown`. The probe now requires a manifest-backed dogfood/disposable target whose coordinator binding matches the supplied session, rejects the protected winbin-mcp root case-insensitively, and fails closed on cancellation/readback errors.
- Correctly bound production readback wake `sch_f675bc611161448897e7` queued native message `01a25325-4cb9-7e63-8201-a79e9b434d63` to coordinator `01a251e1-30ba-79c3-b34b-a943985f8f43`. The scheduler `status` command returned `completed_unknown` / `turn_start_unknown`; the coordinator performed one read-only reconciliation and reported no claim, dispatch, retry, acceptance, or mutation. This validates scheduler-to-coordinator binding and safe non-dispatch behavior for this operator-observed run.
- Current production queue remains unresolved: task `dd6ae269-9d42-4e3e-b2f7-fade603d2ed6` is READY/version 1/generation 0 with required role `implementation`, but no non-retired implementation session is registered. B1 remains VERIFYING with UNKNOWN acquisition evidence and must not be retried blindly.
- The operator reports mobile supervision through the Codex desktop app's remote workflow as the intended path; this is recorded as operator-reported workflow evidence, not independently observed iPhone evidence. Productive acceptance and bounded endurance remain pending.

## 2026-12-08 checkpoint — explicit UNKNOWN outbox disposition

- Added operator-only `outbox reconcile`, which transitions one project-bound `UNKNOWN` effect to `RECONCILED_UNKNOWN` with a bounded reason and audit event. It does not retry, assert delivery/no-effect, requeue work, or alter assignment/task state.
- This closes the missing supported disposition for quarantined historical effects. B1 generation 7 remains `VERIFYING` with `OBSERVED/UNKNOWN` evidence and must be handled separately; the READY canary remains undispatched.

## 2026-12-08 checkpoint — bounded mission wake loop

- Added `activate mission-loop-start` and `activate mission-loop-stop`. The loop uses the reviewed standalone scheduler's recurring interval, targets only the approved coordinator, records one mission ID, requires ACTIVE mode/native and scheduler evidence/rollback authority, and enforces a 1-minute-to-24-hour interval with a maximum 7-day lease. Registration failure compensates by canceling the scheduler task; pause cancels an active loop; terminal expiry/cancellation clears loop metadata; unknown/submitted delivery remains cancel-required.
- Wake messages remain coordination-only: they instruct one bounded mission continuation and explicitly prohibit dispatch from the wake message itself. Autostart is unchanged and remains disabled; stopping or pausing the project remains operator-controlled.
- Added adapter coverage for bounded recurring arguments and directive semantics. Full Go tests, vet, unique Windows build, diff check, and independent review pass with no P0/P1 findings. No recurring production loop was enabled during implementation testing.

## 2026-12-08 checkpoint — writer identity and recovery diagnostics

- Scope: added durable assignment-writer correlation for MCP task claims, including runtime ID, process ID, process start marker, assignment generation and last-seen heartbeat. Added `task_writer_heartbeat` and read-only `task writer-status` surfaces.
- Safety: writer identity is observed runtime metadata, not authentication. Missing, stale or unverified process state remains UNKNOWN; no lease timeout, heartbeat absence or process assertion authorizes automatic takeover. Existing explicit recovery still requires operator confirmation that the exact writer is stopped.
- Evidence: fixture tests cover same-transaction claim correlation, valid heartbeat, mismatched writer rejection, missing legacy identity fail-closed status, and MCP tool exposure. Full tests, vet, Windows build and diff check pass. Independent review was attempted twice but no verdict was returned; final review is self-review and is not claimed as independent acceptance.
- Known limitation: historical assignments created before this slice, including the winbin-mcp B1 generation-7 assignment, have no writer record and remain unresolved until an operator can identify the exact writer or apply a separately authorized disposition.

## 2026-12-09 checkpoint — control plane reconciliation and MCP scope

- Baseline `c580a62`, Windows amd64, Go 1.27.4, installed Codex CLI 0.174.0-alpha.17. Baseline `go test ./... -count=1` passed eight packages. Existing untracked `agent-harness.exe` was preserved.
- Independent source review identified project and current enrollment checks missing from MCP checkpoint/evidence/acceptance, and ID-less calls executing without a reply. Added red-to-green regression coverage and transactional scope checks. `go test ./internal/mcp ./internal/store -count=1`, `go test ./... -count=1`, `go vet ./...` and `git diff --check` passed. Separate source review approved this bounded change. [Escape ledger](ESCAPES.md)
- Runtime probe NC-01 observed thread creation, paused Goal persistence, automatic turn start on activation, and exact turn interruption. The probe used isolated unauthenticated stdio, zero model tokens, and removed temporary state. [Native control probe](NATIVE-CONTROL-PROBE.md)
- Privileged lifecycle controls, independent acceptance and the capability gates in the acceptance ledger remain open. Current work is limited to the Agent Harness repository and disposable tests.

## 2026-12-09 checkpoint — project discovery and dependency readiness

- New `project_status` provides a project-bound recovery snapshot without caller-supplied IDs. Store and MCP fixtures exercised read-only reopen, mixed-project isolation, legacy-field bounds, page byte limits and redaction of session/assignment identifiers. A fresh trimmed Windows build returned the same configured project from a standalone stdio MCP request. A separate native CLI run did not confirm that read. [R-031](RESEARCH.md)
- Task admission can append to an open mission with prerequisites in the same mission. The last prerequisite acceptance releases eligible dependents transactionally. A local fixture with a blocked task showed continuation returning independent ready work. Actual authorized blocker transitions and native concurrent operation remain open. [Acceptance ledger](CONTROL-PLANE-ACCEPTANCE.md)
- Go 1.27.4 on Windows amd64. Focused store/MCP and dependency tests passed, as did a disposable executable CLI-to-MCP proof with READY and PENDING tasks. Independent source review covered snapshot bounds and dependency integrity. The disposable test directories were removed.

## 2026-12-09 checkpoint — assignment capacity and routing

- Project concurrency is versioned, defaults to two, and may be set from one to four through the operator CLI. Both claim transactions enforce one live assignment per session and four per instance. Lowering the cap preserves existing ownership, including unresolved registrations. Existing tasks without a capacity record use the default.
- Reconciliation filters unassigned enrolled targets before the pass limit. Native continuation pins its coordinator and selected task version. Advisory requests have a separate replay namespace. A prior native request still replays its stored decision subject to current version and binding checks. Canary admission rolls back if the claim fails capacity.
- Go suites passed for the bounded Windows fixture. Independent review identified routing starvation, canary rollback, snapshot degradation and replay separation, each addressed by the follow-up changes and focused tests. The three-target proof uses a simulated native queue. Actual runtime concurrency, review and approvals remain open. [Acceptance ledger](CONTROL-PLANE-ACCEPTANCE.md)

## 2026-12-09 checkpoint — delegated planning and native discovery

- A dedicated, operator-approved coordinator workspace exposes scoped task admission and concurrency policy changes. Writes check current delegation and enrollment in the transaction. An authorized replacement can replay an admission request. The worker connection has no delegated operations, and a revoked coordinator connection cannot use shared mutation tools.
- A fresh trimmed Windows build passed disposable setup, scope checks, versioned policy mutation, replay and revocation through stdio. The native NC-02 probe separately verified thread-scoped tool discovery for the dedicated and worker workspaces, with no authenticated account or turn. Both proof runs removed temporary state. [NC-02](COORDINATOR-MCP-PROBE.md)
- Independent review reproduced the SQLite filename-to-URI bug on Windows. Both read/write and read-only paths now use a URL-encoded SQLite filename. Literal `#` and `%2F` regression coverage passed. The original untracked executable was preserved.

## 2026-12-09 checkpoint — bounded delivery, work controls, and native status

- Native status uses the documented WebSocket protocol over an explicitly supplied private AF_UNIX socket. NC-03 tested real idle session and paused Goal readback on Windows without an authenticated account, active turn or TCP endpoint. [NC-03](NATIVE-CONTROL-PROBE.md)
- The task directive supplies scoped readback IDs. A late receipt remains possible after checkpoint; task acceptance checks unresolved directive ownership before promoting dependents. Mission completion also waits on scoped critical findings. An operator hold records the cause and trigger and preserves task version and ownership rules. Prioritization reorders eligible work and invalidates earlier versions.
- Canary reservation is atomic with the assignment and native directive. Replays use the same wake-cycle intent. Marker verification preserves native receipt eligibility. Explicit scoped enrollment, retirement, grant changes, recovery and native send use one dispatch lock. Native delegate dispatch passed an injected-queue fixture with idempotent replay and revocation.
- Validation on Windows and Go 1.27.4: `go test ./... -count=1`, `go vet ./...`, `go mod verify` and `git diff --check`. A native NC-02 rerun after the receipt-tool change found the isolated worker and coordinator tools and rejected both cross-workspace lookups. It recorded build digest `65e1f9479f924640aa4eaa442ccece3241af34c8e14a4179c2a8deee05c84afa` from a dirty snapshot based on `e9e0f9a`. No live scheduler, production session, user account, or unrelated project changed.

## 2026-12-09 checkpoint — coordinator bootstrap, reviewer lifecycle, and recovery

- A planning-only grant may reserve a mission slot before a coordinator chat supplies its objective. Initialization is single-write and replayable. Current task versions fence delegated priorities and holds. A terminal mission remains discoverable with read-only controls. `project_status` reports the installed activation mode separately from the local database dispatch fence.
- NC-04 through NC-06 confirmed private-runtime reviewer provisioning, the paused Goal and zero usage, queue acceptance, and direct native MCP readback. Queue acceptance was recorded separately from execution. Resume and mission completion keep ambiguous directive, provision and Goal effects open until a matching outcome or operator disposition is recorded. [Native tests](NATIVE-CONTROL-PROBE.md) · [MCP tests](COORDINATOR-MCP-PROBE.md)
- Protected review verified wrong-actor denial, immutable artifact bindings, exact Git commit and artifact digest, and operator-attested acceptance. The disposable CLI-to-MCP fixture used revision `cf478787fb46f990f7da1ed0068065158fdc2e03` and digest `8242e24bbab67711ffb7a1d9dee3b43a6dae0f7bd1b2a1171f9f24cb8e3bfcbb`. Temporary Git and artifact state were removed. Independent source review found and rechecked the provisioning cap, precommit Git observation, and review artifact binding guards. The fixture establishes the gate mechanics. Productive independent review remains open.
- NC-07 observed a completed connected Desktop `agent_harness.project_status` call in the disposable workspace. After the operator approved planning-only delegation, the exact observed thread was enrolled and a dedicated workspace was generated for project `d7eb8ac7-92a8-4687-bb6f-874df52d5d2e`, mission `59e8f48b-fd30-492e-ba13-979254e46e4a`, grant version 1 and ceiling 3. Build digest `e8c010dd713f1012f0182452a9539fc01c7b2e30c066ec39c2ba55363492d213`. Native worker provisioning, dispatch and scheduling remained disabled in this grant. The disposable project is retained for the connected verification. [NC-07](COORDINATOR-MCP-PROBE.md)

## 2026-12-09 checkpoint — disposable three-lane plan

- Project `d7eb8ac7-92a8-4687-bb6f-874df52d5d2e`, mission `59e8f48b-fd30-492e-ba13-979254e46e4a`, grant version 1, ceiling 3. The connected `coordinator_initialize` call with request `nc07-disposable-three-lane-initialize-v1` persisted “Validate a disposable three-lane project plan.” and transitioned the mission to `ACTIVE` version 2. The connected inventory still omitted three planning writes after `coordinator_context` reported them available.
- A fresh Python 3.14.4 stdio client used the declared `agent-harness-control.exe mcp --coordinator-root <disposable-project-root> --grant-version 1` from the exact delegated workspace and lab state base. The server identified itself as Agent Harness 0.1.0. The executable matched the NC-07 build digest above. `tools/list` exposed `coordinator_task_admit`, `coordinator_task_set_priority` and `coordinator_set_concurrency`. All three calls succeeded within the planning grant. The source checkout remained based on `a05fd095208e39ec1b9c27451b713b9c84a55aad` with existing worktree changes.
- Stored `READY` tasks, each version 2 with gate `TEST`, role `implementation` and no prerequisites: build verification `08c04831-fc17-44d9-8842-23044f2a2e8e` at priority 3, documentation review `84d63fa7-cece-4869-933e-58993d725ee6` at priority 2, and recovery rehearsal `ac800e56-750b-40ae-9598-420175c71632` at priority 1. Used the listed lane order as descending priority. Scoped `task_get` confirmed no prerequisites. Connected `project_status` also returned the three task records and capacity policy version 2 with limit 3, effective limit 3 and zero live assignments.
- Activation reported `MANUAL` and the database fence reported `ENABLED`. Grant dispatch and reviewer provisioning were unavailable. The stdio child exited 0, no temporary files or native worker turns were created, and lab state was retained for readback. Connected admission, priority and capacity controls, actual lane execution, and iPhone Remote remain unverified. [R-034](RESEARCH.md)

## 2026-12-09 checkpoint — durable workstreams and pause recovery

- A delegated mission can create named workstreams and admit tasks with optional membership. Membership is immutable and written with the task and idempotency record. Older tasks remain ungrouped and their admission replay identity is unchanged. The workstream list derives task counts from stored state. Task detail and `project_status` include membership. `coordinator_context` returns the bounded authoritative objective and version.
- Store and MCP fixtures verified cross-mission rejection, legacy replay compatibility, three-lane planning primitives and recovery readback. The installed app-server probe exposed the workstream tools on the authorized workspace and returned the empty list for the inert fixture. Startup catalog equality across initialization still passed at source base `3442df7` and trimmed executable SHA-256 `a512f68eaf775e4a5c1cb2e93016296f882fec38f2c45f4a717ef0da82683fb9`. Its account was empty and no turn started. [NC-08](COORDINATOR-MCP-PROBE.md)
- Dispatch pause now commits its database fence before attempting scheduler cancellation. It retains the unresolved wake binding on cancellation failure. Wake registration serializes with pause, and a late finalizer can clear only its exact current wake. Focused injected failure tests and independent source review passed without contacting the live scheduler. [Recovery](../OPERATIONS.md)
- `TestSustainedWorkflowSimulatedRuntime` observed 39 task state changes outside of admission, 15 continuation decisions, 11 directive intents, 10 handoffs and one reopen with three role lanes outstanding. It required three simulated authority actions and no routine human activations. This supports local recovery regression coverage. Scenario L requires productive native turn evidence. [Acceptance ledger](CONTROL-PLANE-ACCEPTANCE.md)

## 2026-12-09 checkpoint — objective amendment and worker readback

- New operator grants may opt into amending an existing mission's objective. The MCP operation checks the exact grant and mission version, keeps task ownership, and records one replayable result. Legacy and initialization-only grants retain their existing scope. `python scripts/probe-coordinator-mcp.py --objective-amendment` passed. A local stdio fixture amended the objective while native app-server read back the new version and the same READY task. The trimmed build SHA-256 was `347f25be8da18c8a7d0f3d33e6658c107088a714c561e8ae789daf294888da48` from source base `c8faec6`. No account or model turn was used.
- `coordinator_worker_status` reads one reservation from the grant's private runtime. It reports local enrollment, exact thread activity and approval flags, and the separately observed native Goal budget. The readback is checked against current authority again before disclosure. The opt-in private socket fixture observed an idle enrolled reviewer with a paused Goal, rejected an unrelated thread, then revoked the grant after a native read and verified the observation was withheld. Tool input accepts the reservation ID only.
- The default managed app-server control socket failed a read-only version check with Windows error 10050. The operator authorized and completed native device sign-in for a disposable profile. The native CLI exited 0 and a separate `codex login status` check confirmed ChatGPT sign-in. The user-only Windows DACL protects the profile and socket directory. Agent Harness did not read or copy credentials. The retained Desktop planning lab still has worker dispatch off. [Runtime diagnostic](RESEARCH.md#resolved-implementation-entries)

## 2026-12-09 checkpoint — native dispatch and historical ownership

- Exact-runtime preflight inspects the eligible bound reviewer before creating a directive. Missing state, active turns, a native Goal limit, and a blocked Goal keep that reviewer off the route for the pass. An available peer can still proceed. Trusted pre-launch failure records `FAILED_DEFINITE` for the exact assignment and outbox. Queue errors after a start remain `UNKNOWN`. The recovery report distinguishes both outcomes.
- A recovered task with native delivery history now stays `BLOCKED` under `NATIVE_REPAIR_REQUIRED`. The exact historical effect survives recovery. A generic `RECONCILED_UNKNOWN` disposition cannot authorize another claim or legacy replacement acceptance. Independent source review checked claim and acceptance fences and disjoint work. The sustained fixture now exercises a cooperative interruption with 39 task state changes, 11 assignments, 10 directive intents and one restart. [AH-ESC-007](ESCAPES.md)

## 2026-12-09 checkpoint — signed-in reviewer and native approval

- One direct signed-in native reviewer turn completed with a persisted exact sentinel and no tools. A separate authorized Harness run discovered the four scoped worker tools, persisted the directive, received the exact native queue ID, and stopped at a native input or approval wait. No task handoff or acceptance was observed. [NC-09 and NC-10](NATIVE-CONTROL-PROBE.md)
- The follow-up official terminal launch first failed before dispatch. The anonymous reproduction showed why explicit Windows console handles were required. The updated anonymous preflight verified an isolated live Codex TUI process without running a turn. The operator reported that no terminal appeared in the signed-in repeat. Its execution and handoff remain inconclusive. No further signed-in directive was attempted. [NC-11](NATIVE-CONTROL-PROBE.md#nc-11--operator-visible-native-approval-trial)

## 2026-12-09 checkpoint — bounded native prelaunch retry

- A dispatch-enabled coordinator on a bound private runtime can retry one exact `FAILED_DEFINITE` directive. The store checks the adapter's original prelaunch proof, assignment generation, reviewer enrollment and active grant. The retry uses the same assignment and outbox. If reservation wins, it fences checkpoint handoff until submission has a disposition. If handoff wins, the reservation is rejected. Interrupted, already spent and uncertain calls never acquire new retry authority. Independent code review confirmed the handoff fence and replay semantics.
- `TestProvisionDelegatedReviewerThroughIsolatedSocket` with `AGENT_HARNESS_NATIVE_RETRY_TEST=1` passed. After a confirmed missing-executable prelaunch failure, the anonymous private Codex runtime acknowledged one actual retry for reviewer `01a25c96-62f9-7401-9c03-a57f4ac06cdf`, outbox `d108e97e-0441-4c8e-9a80-9edbce9e1f09`, queue `01a25c96-64be-74b1-a4aa-846787e66b04`. Exact replay recovered the same queue ID and a second request was denied. Inference was disabled. Activation input was a fixture. [Operator recovery](../OPERATIONS.md#restart-and-failure-runbook)
- An overlapping reconcile intermittently failed with Windows error 183. The named-mutex repair now waits on the already open exact handle. A deterministic lock test covers error 183, and the concurrent reconcile passed 50 repeats. Full Go suite, vet, module verification and diff checks passed. [AH-ESC-008](ESCAPES.md)

## 2026-12-09 checkpoint — reviewer dispatch holds

- A coordinator with the current private runtime and dispatch grant can read or change one enrolled reviewer's durable hold using its reservation and hold version. The hold fences future native and cooperative claims and fresh same-assignment retry. It preserves existing ownership and exact request readback. Older databases start with no holds. A replacement grant cannot change a prior grant's reservation.
- Focused store and MCP tests covered restart, old schema, stale and foreign authority, pending retries, preserved handoff, and unaffected peers. Independent source review found no blocking issue. The anonymous `TestProvisionDelegatedReviewerThroughIsolatedSocket` probe confirmed reviewer `01a25c9a-8d65-7b00-a9f7-a8ea092c2bd5` lost and regained dispatch eligibility while its native thread was idle and the Goal paused. No inference was enabled. The full Go suite, vet, module verification and diff checks passed. [Coordinator controls](../COORDINATOR.md)

## 2026-12-09 checkpoint — native evidence and operator-visible terminal

- Native-directed worker reports persist as `CLAIM`, including requests that claim `OBSERVED`. Older native evidence with unknown provenance cannot commit acceptance. The exact-revision operator-attested review path keeps its independent gate. Task acceptance also checks open P0/P1 findings for the exact task and for project-wide scope within the acceptance transaction. Unrelated task findings do not gate independent peers. The full suite, vet and separate source review passed; the 39-transition test still uses simulated runtime and verification.
- The operator confirmed that the unsigned Windows Terminal diagnostic was visible. The separately authorized final signed-in trial discovered exact reviewer `01a25ca2-310e-76d1-b7f1-03913b95346c` and the four approved tools. The official client exited 1 before console readiness and the 2.03-second probe ended before dispatch. The native approval gate remains blocked. No additional signed-in work was sent. [Trace and resumption condition](NATIVE-CONTROL-PROBE.md#nc-12--windows-terminal-visibility-and-isolated-connection-failure)
- The next native gate needs a supported attached client that reaches operator approval on the private runtime or a verified alternative runtime connection. The connected Desktop planning catalog retest, current iPhone Remote and productive real-runtime scenarios remain open. Ordinary native gates also need a verified deterministic evidence source. Only fixture results and directly observed native setup or queue behavior are accepted at this checkpoint.
- At source `10507e0`, `python scripts/probe-coordinator-mcp.py --pending-initialization` confirmed the same initial catalog after fixture initialization, scoped reads, zero model turns, and temporary root cleanup. Harness build SHA-256 `75a34dd9f5595db74a307247513a49f6c2a8a3d70b0b24c9b691829af522eb93`. The script reported the worktree as dirty because the pre-existing untracked executable was present. The tracked source was unchanged. The isolated reviewer probe also repeated hold/release and one native retry with exact replay on the same revision.

## 2026-12-09 checkpoint — connected iPhone Remote status

- The operator's iPhone screenshot and the matching Codex app turn verified `project_status` in the disposable coordinator chat. The mission reported `ACTIVE`, three `READY` tasks, and effective capacity 3. The app recorded one completed scoped MCP call and zero shell commands. The read-only mobile status check has passed. Mobile approval and productive lifecycle verification remain open. [NC-13](COORDINATOR-MCP-PROBE.md#nc-13--connected-iphone-remote-project-status)

## 2026-12-09 checkpoint — private reviewer routing and verifier feasibility

- The original cooperative claim reproduced a fresh assignment for an observed private-runtime reviewer without a native directive. The identity fence now blocks that path and keeps older worker claims subject to native verification. A second fence persists `native_required` for new reviewer tasks admitted under combined private provisioning and native dispatch authority. An alternate provisional reviewer, unbound native queue and unbound retry cannot take these tasks. Grant rotation and restart preserve the route. Earlier tasks keep their stored route. [Access and routing](../SECURITY.md) · [Operator controls](../COORDINATOR.md)
- Focused regressions and independent source review covered legacy migration, revocation, exact historical replay and evidence provenance. The anonymous `TestProvisionDelegatedReviewerThroughIsolatedSocket` exercised an alternate provisional reviewer denial before sending work to the bound reviewer `01a25cac-6cbe-7bd1-83ac-c1038ac640bf`. It received queue `01a25cac-6eca-7a12-9a91-240f182b90c9` for the exact prelaunch retry and returned the same ID on replay. Inference was disabled. Existing processes need the updated Harness binary to enforce new task routing.
- The standalone verifier preflight found the isolated default Windows profile allowed a requested read-only command to write its marker. An explicitly selected `unelevated` backend in a separate empty profile reported `ready`, returned 7 for the exit check, and denied the write with exit 1. MXC reported `ready` but both test commands returned RPC error `-32603`. All fixtures cleaned up. The passing probe covers one write-denial case. A production verifier still needs a permitted deterministic recipe, exact revision and effective sandbox validation. Productive approval remains unresolved. [NC-14](NATIVE-CONTROL-PROBE.md#nc-14--standalone-verification-command-sandbox)

## 2026-12-09 checkpoint — exact committed-artifact verification

- `task admit-artifact` records one immutable Git path and expected SHA-256 with a `COMMITTED_ARTIFACT` task. `task verify-artifact` reads the exact committed regular blob through the operator-approved Git executable. The scoped store verifies the current handoff, version, policy, delivery and material findings. It records evidence and releases dependents in the acceptance transaction after rechecking HEAD. Generic MCP evidence cannot satisfy this gate. [Gate contract](../EVIDENCE.md#committed-artifact-gate)
- The disposable real Git/SQLite fixture used Git `2.52.0.windows.1` on Windows and simulated native delivery. It accepted the 17-byte blob at commit `15a66756bdfc2bd6912138731f6e246fa3246f22` as evidence `b1693f3f-e011-4e5c-b3ab-3dd96b0db44c`, even though the working-tree file differed. The dependent advanced to READY. Regression tests covered wrong revisions, mismatched digest, HEAD drift rollback, duplicate acceptance, project scope, and a Windows junction in object metadata. The fixture cleaned up its temporary repository and state.
- Artifact verification currently uses an operator CLI in a direct local repository. Production test recipes, authenticated reviewer provenance, and native approval and continuation remain separate acceptance requirements.

## 2026-12-09 checkpoint — delegated committed-artifact verification

- The operator can add `--artifact-git` to a grant for an initialized mission. The scoped coordinator discovers `coordinator_verify_artifact`. It supplies the current task version and may provide an expected revision. The Harness uses the registered project, approved Git executable and immutable task policy. It rechecks grant and mission in the acceptance transaction. Ordinary grants and the direct operator CLI retain their existing authority. Focused and independent checks rejected cross-scope, revoked and forged grants, plus caller-supplied Git executable input.
- On Windows Codex `0.174.0-alpha.17`, the anonymous App Server probe verified a 29-byte Git blob at commit `1899b2579ef2981ed87973cfaaa333dedf5db8a7`. It recorded `OBSERVED` evidence `a5166ac8-9e86-45a9-944b-e9d900831be0` and read back `ACCEPTED`. This used the real delegated MCP operation after a cooperative fixture handoff. The worker had no verification tool. No model turn started. The server exited 0 and the disposable root was removed. Full Go suite, vet, module verification and the existing catalog continuity probe passed. [NC-15](COORDINATOR-MCP-PROBE.md#nc-15--delegated-committed-artifact-verification)

## 2026-12-09 checkpoint — exact turn interruption and disposition

- `coordinator_worker_status` and `session native-status` supply bounded turn metadata when available. The operator-confirmed `session interrupt-turn` uses the current private runtime grant, an enrolled exact session and active native turn UUID, a paused or absent Goal, and a durable pre-write reservation. It reports success after exact `interrupted` readback. A confirmed no-write preflight permits a new explicit request. A possible write fences that turn from resubmission across restart and grant rotation.
- A dedicated SQLite ledger keeps operator interruption records outside worker replay scope. Unknown interruptions appear in bounded recovery diagnostics and fence new work for the affected worker. Manual dispatch resume and mission completion wait for disposition. The separate operator reconciliation records unresolved effects without transferring task ownership, making a native call, or restoring the interruption budget.
- On Windows Codex `0.174.0-alpha.17`, the anonymous socket probe confirmed terminal readback for the exact live turn, wrong and duplicate preflight rejection, a paused zero-usage Goal and an unchanged idle peer. Independent RPC inspection corroborated runtime semantics. Source review found and repaired a spent reservation after definite preflight refusal and a shared idempotency scope collision. Productive child-tool interruption, active peer continuation and writer recovery remain open. [NC-16](NATIVE-CONTROL-PROBE.md#nc-16--scoped-exact-native-turn-interruption) · [Recovery procedure](../OPERATIONS.md#reconcile-and-resume-an-activated-instance)
- Full `go test ./...`, `go vet ./...` and `go mod verify` passed. The isolated socket, Goal edit and exact interruption probes passed three consecutive runs. The isolated reviewer provisioning and scoped status test also passed. The SQLite fixtures cover failed audit commits, read-only inspection of a legacy database, restart, grant rotation and the unaffected peer's eligibility.

## 2026-12-09 checkpoint — compact blocker and acceptance readback

- `project_status` includes the current cause and release condition on a recent held task. Both status views show the acceptance decision's exact evidence reference, assurance and revision where recorded. New acceptance events bind their selected evidence. Older generic decisions preserve task state and report unattributed evidence. Exact protected decisions can be read from the existing artifact verification or transaction-matched review record. Operator decision assurance stays distinct from a worker's evidence assurance and source.
- The isolated native MCP probe used a new disposable fixture and verified a hold, release, cooperative handoff and accepted Git blob through the same coordinator client. The server exited 0 and removed the owned lab without model inference. Independent source review and regressions covered legacy and malformed evidence, ordinary versus protected acceptance, and response bounds. Actual iPhone use of the new fields still needs verification. [NC-17](COORDINATOR-MCP-PROBE.md#nc-17--coordinator-blocker-and-acceptance-readback)

## 2026-12-09 checkpoint — connected Desktop acceptance scope

- The operator removed the requirement for further iPhone validation. Connected Codex Desktop supplies native workflow acceptance. NC-13 remains actual-device evidence for the historical compact status check.
- The prepared disposable reporter project is `lab/mobile-readback-20261209-625021d2/project`, project `0d957813-8c16-4bb2-a9cd-ca8b03e39e8e`. Its local MCP protocol check reported manual activation, zero assignments, one synthetic blocked task and one synthetic accepted task. The accepted task's decision evidence ID is `5bb850f2-581f-4e37-9ed7-bbf24ee02639`. The fixture can be used for a connected Desktop read. The real-runtime worker receipt, native approval and continuation criteria remain open.
- The user-run Desktop check passed. The app recorded one `agent_harness.project_status {}` call in 15 ms with zero shell commands. The returned blocker and exact observed evidence ID matched the fixture state. [NC-18](COORDINATOR-MCP-PROBE.md#nc-18--connected-desktop-blocker-and-acceptance-report)
- The status snapshot now includes scoped native directive counts, latest project hook coverage and the installed scheduler record. Unknown and partial values remain explicit. The anonymous App Server returned the expected empty or unobserved values, and fixtures verified project scope through newer unrelated observations and malformed delivery records. [NC-19](COORDINATOR-MCP-PROBE.md#nc-19--runtime-status-indicators-in-scoped-project-readback)
- The NC-16 follow-up passed five real anonymous App Server runs. An active peer kept the same turn `inProgress` while the target reached `interrupted`. Both Goals stayed paused with zero usage. The peer was interrupted separately during cleanup. [Concurrent peer evidence](NATIVE-CONTROL-PROBE.md#concurrent-active-peer-follow-up)

## 2026-12-09 checkpoint — three native queue receipts and connected planning setup

- NC-21 passed three independent anonymous runs, each with three native queue receipts, distinct durable assignment owners, replay with the original queue ID and a fourth ready task held by capacity. No productive receipt or work advancement was inferred. [NC-21](NATIVE-CONTROL-PROBE.md#nc-21--three-native-queue-submissions-and-capacity-fencing)
- After user approval, the connected Desktop fixture received planning grant version 1 with ceiling 3 for new mission slot `118df2d0-c639-4b7c-a09f-fb5227659515`. The grant uses observed Desktop identity `01a25cc9-c7a5-76f2-825f-afed2d2edc59` and sibling `coordinator-1` workspace. Its installed planning build SHA-256 is `7b4fbfd4b0debe17bc599e3c374a63104e80ae735e51a3b18786f336ed7c158e`. Provisioning, native dispatch and scheduler authority were absent. A fresh connected coordinator turn is pending.
- The first planning prompt reached `MCP Mission Setup Blocked`, app record `6b19cfe5-c1a0-83ea-b883-77281c3a2aac`, with kind `chatgpt` and no local workspace. The prompt matched the trial and no tools were called. Read-only stdio diagnostics from the exact installed workspace confirmed all 13 MCP tools, `PENDING_INITIALIZATION`, and no runtime delegation. The app lists the correct local project. A retry was requested in a fresh project-scoped Codex chat.
- The retry passed from `Create desktop planning mission`. The app recorded 15 completed Harness calls and zero shell calls in one turn. A fresh read-only MCP process confirmed the active objective, priorities 3/2/1, effective capacity 3 and zero live assignments. The earlier tool-catalog failure is closed for the planning workflow. The productive-worker evidence boundary remains. [NC-23](COORDINATOR-MCP-PROBE.md#nc-23--connected-desktop-planning-without-a-shell-fallback)

## 2026-12-09 checkpoint — visible signed-in native readiness

- The separately authorized readiness check opened Windows Terminal with the official signed-in Codex client on the isolated reviewer. The operator screenshot confirmed Codex's native paused Goal prompt. No directive, task, approval response or model turn was submitted. End-of-window shutdown completed, followed by a cleanup failure limited to a residual temporary Intel shader cache. The execution tool rejected removing that residual. Subsequent test code tightens process and cleanup handling. Productive dispatch requires separate authorization. [NC-24](NATIVE-CONTROL-PROBE.md#nc-24--signed-in-direct-terminal-readiness-and-paused-goal-prompt)

## 2026-12-09 checkpoint — one productive reviewer turn and native approvals

- NC-25 used the operator-authorized single directive after confirming the exact empty idle reviewer and paused Goal. The four Harness tool approval requests closed in the visible official TUI. The exact native turn completed and the durable task reached `VERIFYING`. The probe failed later on its literal final-text sentinel and exited before the exact receipt/evidence assertions. Fixture cleanup succeeded for the submitted trial. The sentinel is now diagnostic and acceptance still depends on structured evidence. No second directive was submitted. [NC-25](NATIVE-CONTROL-PROBE.md#nc-25--one-productive-native-reviewer-directive-with-operator-approvals)
- NC-26 independently observed exact queue receipt `DELIVERED`, checkpoint handoff to `VERIFYING` and worker evidence `21d891e4-78b5-412e-a794-e751dd855aba` with `TEST/CLAIM/PASS`. Four native operator choices resolved. Native usage for the exact turn was 64,054 tokens. No acceptance or successor turn occurred. The command exited 1 after a residual Windows cache directory prevented complete lab cleanup. The single-task path is verified with this cleanup limitation. [NC-26](NATIVE-CONTROL-PROBE.md#nc-26--productive-native-receipt-handoff-and-claim-verified)

## 2026-12-09 checkpoint — coordinator MCP dispatch to native approval

- The artifact continuation preflight passed through a real coordinator MCP server in a private Codex runtime. The ephemeral RPC caller and enrolled coordinator had distinct native identities. Its generated workspace was read-only and disposable. No productive turn was sent during preflight.
- A separate signed-in run invoked the real coordinator MCP dispatch, observed exact native queue and turn IDs, and stopped at the first native `task_delivery_status` approval after its bounded deadline. The operator handled the paused Goal choice. No tool approval resolution, productive handoff, independent acceptance or successor was confirmed in this trial. [NC-27](NATIVE-CONTROL-PROBE.md#nc-27--native-coordinator-mcp-dispatch-and-approval-timeout)

## 2026-12-09 checkpoint — discoverable verification after handoff

- `coordinator_context` now lists current committed-artifact handoffs with exact task versions under a current artifact grant. This read shares the verifier's assignment and policy eligibility checks. Independent review identified retired and policy-less handoffs that would have hidden actionable work. The implementation and regressions now exclude them.
- NC-28 observed the context change `NONE → PENDING → NONE` through the installed App Server, with exact local Git acceptance and separate SQLite-backed readback. The handoff was a cooperative fixture. The test ran no model turns and completed cleanup. [NC-28](COORDINATOR-MCP-PROBE.md#nc-28--recoverable-artifact-handoff-discovery)

## 2026-12-09 checkpoint — recurring wake authorization

- Registration now checks both exact current-coordinator canaries and the active dispatch grant for the wake's mission and session. Coordinator approval reloads the latest manifest under the same lock and requires retiring an outstanding wake before switching the coordinator session. A denied replacement does not enroll the new session, and replay of an old approval code cannot restore a retired session. The recurring payload asks for one continuation after checking current scope. Fixture scheduling and compensation paths invoke no live scheduler.
- Read-only inspection of the installed scheduler at SHA-256 `847c855e6aa5d2a7f94c389c1d4b1943b1f20ee8c8d3a4542216b4ffdc353dc1` confirmed default `codex queue --thread ... --message ...` with no private-socket argument. An active grant does not establish that the scheduled target can reach the delegated workspace. Productive scheduled continuation remains unverified. Immediate grant revocation fences MCP mutations, and terminating the existing external wake still requires cancellation or expiry. [Runbook](../OPERATIONS.md#recurring-wake-prerequisite)
- Independent source re-review confirmed the locked enrollment and recurring registration repairs. `go test ./... -count=1`, `go vet ./...`, and `go mod verify` passed. The anonymous Windows Codex `0.174.0-alpha.17` initialization regression passed with stable tools, priority 4, capacity 1, zero live assignments and zero model turns. Its local build SHA-256 was `d1bf0246898ccaf8e634381722723dfee161e2e5ead0fc430e41ea75c1222602` from source base `61f9a9a` with this change. [Probe report](../../lab/codex-native-validation-20261209/scheduler-fence-coordinator-planning.json)

## 2026-12-09 checkpoint — productive handoff and deterministic acceptance

- NC-29 confirmed live `WAITING_ON_APPROVAL` for the exact in-progress turn through a separate coordinator MCP connection while durable delivery was `SUBMITTED_UNKNOWN`. After four native approvals, the single reviewer directive reached `DELIVERED`, handed off and recorded its claim. It left the dependent `PENDING` until the distinct Git verifier persisted `LOCAL/OBSERVED` evidence for the pinned fixture. A reopened database confirmed acceptance and dependent `READY`.
- This trial used an ephemeral caller in the granted workspace, fixture activation gates and an artifact committed before dispatch. It ran no successor. The functional evidence was recorded before a cleanup exit 1 that left only a Windows `LocalLow` cache. The next productive proof requires a worker-produced artifact, a supported approval path through the routine coordinator experience, and actual multi-turn continuation. [NC-29](NATIVE-CONTROL-PROBE.md#nc-29--live-native-approval-and-delivery-readback)

## 2026-12-09 checkpoint — scoped mission pause and resume

- A current native dispatch grant can pause or resume new assignments for its mission through coordinator MCP. The mission version controls the mutation. A durable execution fence invalidates old dispatch decisions across pause and resume. Active native turns and current assignments keep their state. Dispatch remains subject to the instance fence after resume. Independent review confirmed the continuation finalization repair. The task hold tools remain usable during the pause.
- NC-30 observed `ACTIVE → PAUSED → WAIT → ACTIVE` on the installed App Server with an anonymous account and no model turns. Store and activation fixtures separately covered an existing live assignment, fresh claim and native retry rejection, blocked replay, and continued eligibility for another mission. Desktop operation while productive work is active remains open. [NC-30](COORDINATOR-MCP-PROBE.md#nc-30--scoped-mission-pause-and-resume)

## 2026-12-09 checkpoint — writable worker capability boundary

- NC-31 confirmed idle workspace-write thread creation and resume with native user approvals in disposable Windows Codex profiles. `unelevated` denied the intended in-scope write through both App Server and the sandbox CLI. MXC returned a command execution error. Both profiles were removed and no inference ran. Writable implementation-worker provisioning remains unavailable on the tested path until an actual in-scope write and out-of-scope denials can be observed. [NC-31](NATIVE-CONTROL-PROBE.md#nc-31--writable-implementation-worker-feasibility)

## 2026-12-09 checkpoint — idle reviewer enrollment retirement

- The current private runtime coordinator can retire an idle reviewer's Harness enrollment using its reservation. The operation checks exact native thread and Goal disposition, current grant, ownership and unresolved effects. A repeated call reads the previously retired enrollment. Native thread inspection remains possible through Codex.
- NC-32 exercised the real MCP operation, independent status readback and native idle thread read in an anonymous lab. No productive turn occurred. The Go regression covers an existing live assignment, quarantined ownership with unresolved delivery, stale scope, and one retirement event across replay. [NC-32](COORDINATOR-MCP-PROBE.md#nc-32--scoped-reviewer-enrollment-retirement)

## 2026-12-09 checkpoint — recover unfinished exact dispatch

- Native continuation links its request to the exact assignment and outbox in the claim transaction. A fresh coordinator process operating under the current binding can discover up to eight unfinished linked requests and recover the persisted attempt without resubmission. Pending or ambiguous delivery remains unconfirmed, and older attempts without durable links still require operator reconciliation.
- NC-33 injected an unfinalized queue receipt and opened a new native MCP connection in the same delegated workspace. Context discovered the original request, two readbacks matched the original queue, and SQLite confirmed one assignment and one directive. Local fixtures also recovered a linked `PENDING` record without initiating a send. Productive interruption with writer recovery and Desktop replacement remain open. [NC-33](COORDINATOR-MCP-PROBE.md#nc-33--recover-exact-dispatch-across-a-coordinator-mcp-restart)

## 2026-12-09 checkpoint — runtime-aware independent dispatch

- Private runtime continuation considers the highest-priority ready task for each bounded worker route. It isolates slow probes under a shared deadline, then checks current eligibility in SQLite and revalidates the selected target before a single claim/send. Replay preserves the original decision and linked delivery. Independent source review confirmed the SQLite and probe deadline repairs.
- NC-34 injected a limited native reviewer Goal and observed one queue acknowledgement for the independent route while the reviewer task stayed `READY`. The second role binding and activation gates were fixtures, and worker execution was unconfirmed. [NC-34](COORDINATOR-MCP-PROBE.md#nc-34--independent-route-stays-eligible-when-a-native-worker-is-limited)
- The same build replayed the restart fixture successfully from a fresh MCP connection. A separate read-only `codex app-server daemon version` check on `0.174.0-alpha.17` still exited 1 with Windows socket error `10050` on the default managed route. No daemon or global configuration was changed. [Restart regression](../../lab/codex-native-validation-20261209/runtime-routes-restart-regression.log)

## 2026-12-09 checkpoint — delegated exact reviewer interruption

- An explicit private runtime grant can allow a coordinator to interrupt an exact native turn of a reviewer it provisioned. The current manifest enrollment is checked under the dispatch lock, and the grant and reservation are checked before the native call. Replay preserves the result and attribution. An unresolved write fences further interruptions for the worker. Independent source review confirmed the coordinator replacement race was fixed. The existing emergency CLI wrapper still uses its original pre-lock approval check.
- NC-35 passed three consecutive isolated Windows Codex runs. Coordinator MCP interrupted the selected inert turn, independent native inspection matched the turn, and SQLite preserved the assignment. The fixture used synthetic activation and ownership, zero model tokens and no operator intervention. Productive recovery and connected Desktop interruption remain open. [NC-35](COORDINATOR-MCP-PROBE.md#nc-35--delegated-exact-reviewer-interruption)

## 2026-12-09 checkpoint — coordinator replacement authority

- Replacement approval revokes the prior grant and retires other coordinator registrations in the installed project. The SQLite assignment remains owned. Approval checks old wake and task-canary effects before clearing their activation metadata. A replacement has to establish its own activation evidence. Stale activation edits and wake operations are fenced against the current manifest.
- The Go regression superseded an approval interrupted by a manifest write failure and fenced the intermediate identity. It rejected a nonterminal wake and proceeded on exact terminal fixture readback. NC-36 verified three installed native App Server runs in which the old connection lost writes and a fresh connection recovered the same mission and outstanding assignment. Desktop replacement during productive execution and a live scheduler cutover remain open. [NC-36](COORDINATOR-MCP-PROBE.md#nc-36--coordinator-replacement-fences-the-prior-connection)

## 2026-12-09 checkpoint — MXC worker artifact feasibility

- NC-37 restored the missing `SystemDrive` variable in the disposable process. MXC then wrote a worker-local fixture and denied writes to the peer, Harness state, and temporary directories. The unelevated backend still denied the in-scope write. MXC denied staging at `.git/index.lock` inside a fresh repository.
- A signed-in direct worker produced the exact file in one completed turn, with native file-change and independent byte readback. The Goal stayed paused. Writable provisioning remains unavailable from coordinator MCP. The next integration needs a current private runtime and isolated checkout bound to one writer, exact handoff, and independently authorized integration that leaves native Git protection in place. [NC-37](NATIVE-CONTROL-PROBE.md#nc-37--mxc-workspace-writes-and-productive-file-creation)

## 2026-12-09 checkpoint — profile-bound writable worker queue

- The native writable adapter now requires an explicit MXC profile and rejects overlap between the workspace, native profile and control socket. A pre-dispatch check reads the exact idle persistent worker, confirms workspace and approval policy after native resume, and compares the latest turn before and after. The paused Goal remains in effect.
- NC-38 confirmed this native path using the supported queue command. One submitted prompt produced one exact completed file-change turn and the expected bytes in the worker's disposable directory. No GUI automation or approval response was needed. No Harness assignment, evidence handoff, or successor ran. [NC-38](NATIVE-CONTROL-PROBE.md#nc-38--profile-bound-writable-worker-through-native-queue)

## 2026-12-09 checkpoint — writable worker through coordinator MCP

- Coordinator MCP now exposes a single implementation-worker allocation under an explicit private MXC runtime grant. The store reserves the checkout before the native effect. Its fence survives revocation and restart, and other routes are excluded before task ranking. Writable task dispatch and definite prelaunch retry recheck the current native policy. A definite no-start provisioning failure clears its allocation fence.
- NC-39 observed coordinator provisioning, replay, second-allocation denial, and one accepted native queue submission for a durable writer assignment. Activation gates were fixture inputs and inference was disabled. A productive handoff, independent integration, and verified writer retirement remain open. [NC-39](COORDINATOR-MCP-PROBE.md#nc-39--scoped-writable-worker-provision-and-dispatch)

## 2026-12-09 checkpoint — unused writer retirement

- Scoped coordinator MCP durably reserves one archive attempt for an unused implementation worker. If native archive is uncertain, the existing checkout fence remains and prevents further dispatch. Separate readback of the archived, unloaded thread and empty turn history precedes local retirement and transactional fence release. Re-enrolling the old UUID does not restore its earlier route.
- NC-40 exercised archive and replacement through installed native MCP. The checkout accepted one distinct replacement and one native queue submission. Store and RPC fixtures cover lost acknowledgements, process reopen and assignment/turn-history rejection. Productive writer retirement, independent Git integration and connected Desktop recovery remain open. [NC-40](COORDINATOR-MCP-PROBE.md#nc-40--archive-and-replace-an-unused-writable-worker)

## 2026-12-09 checkpoint — productive writer through coordinator dispatch

- NC-41 used an isolated signed-in App Server. The real coordinator MCP provisioned a writable implementation worker and submitted one durable assignment. The exact turn created one file, and independent bounded readback verified its bytes.
- A separate coordinator status read confirmed `WAITING_ON_APPROVAL` for the exact in-progress turn. The correlated receipt remained `SUBMITTED_UNKNOWN`, the task stayed `ASSIGNED`, and the dependent stayed `PENDING`. The probe ended without answering the approval. Productive handoff and independent Git integration remain unverified. [NC-41](COORDINATOR-MCP-PROBE.md#nc-41--productive-writer-dispatch-to-native-approval)

## 2026-12-09 checkpoint — isolated writer dispatch hold

- Coordinator MCP can hold or release future dispatch for the exact observed implementation reservation under the current writable runtime grant. The versioned hold fences selection, fresh claims and fresh retries. An existing assignment keeps its owner and the checkout and native turn keep their current state.
- NC-42 observed `held → WAIT → released → one native queue acknowledgment` in the isolated anonymous App Server. Store regressions covered reopen, stale release, retry denial and preserved checkpoint authority. Full Go tests, vet and module verification passed. Productive Desktop adjustment remains open. [NC-42](COORDINATOR-MCP-PROBE.md#nc-42--scoped-writer-dispatch-hold-and-release)

## 2026-12-09 checkpoint — unresolved writer archive gates

- An unfinished archive reservation now blocks mission completion and emergency instance resume. Read-only reconciliation lists the exact reservation, mission, session and request time. The checkout remains fenced. Only the current archive readback path can settle this reservation, and it does not resend an uncertain archive.
- `TestUnconfirmedWriterRetirementBlocksCompletionAndResume` reopened a disposable SQLite database with its only task accepted and archive outcome unconfirmed. It observed a manual-reconcile report, continuation `WAIT` and rejected instance resume. Simulated exact archive readback cleared the report and permitted resume and completion. NC-40 supplies separate installed runtime archive evidence. Recovery across grant replacement for an unresolved archive remains open.

## 2026-12-09 checkpoint — replacement writer archive recovery

- Newly reserved archives pin their original runtime socket and profile. A replacement recovery-only grant requires an exact unfinished reservation and works while the instance is paused, including after the mission has completed. It uses native readback, rejects an unconfirmed archive without releasing the fence, and records the replacement's attribution when the observed archive settles. Legacy rows require an original-grant retry to establish the pin.
- NC-43 exercised three anonymous installed Codex runs through a replacement coordinator MCP workspace. Unconfirmed state preserved the fence. The probe supplied the original effect separately. Independent native readback settled that archive, released the checkout, and replayed the recorded result. Used-writer recovery and productive connected Desktop coordination remain open. [NC-43](COORDINATOR-MCP-PROBE.md#nc-43--replacement-coordinator-recovers-an-unfinished-writer-archive)

## 2026-12-09 checkpoint — productive writer interruption

- An explicit writer interruption grant can stop the currently assigned writer's exact native turn. The private runtime adapter checks the profile, turn identity and paused or absent Goal. The interruption ledger preserves assignment ownership, receipt and checkout fence after replay or uncertain effects.
- NC-44 confirmed native interruption twice after a worker produced the expected file and reached an approval wait. Independent readback confirmed `interrupted`. The final run retained assignment ownership and pending delivery. Reviewer regression, full suite, vet and module verification passed. External writer disposition and connected Desktop continuation remain open. [NC-44](COORDINATOR-MCP-PROBE.md#nc-44--interrupt-a-productive-writer-at-native-approval)

## 2026-12-09 checkpoint — interruption discovery in coordinator context

- A bound coordinator can discover up to eight relevant interruptions for its mission, including attempts from a prior grant. The response prioritizes unresolved attempts and reports current assignment and delivery state separately from the recorded turn. It never authorizes assignment release.
- The anonymous Windows Codex `0.174.0-alpha.17` reviewer interruption probe returned the exact recorded turn, current assignment and `PENDING` delivery from the installed coordinator MCP. A SQLite regression reopened an interrupted writer, rotated the coordinator grant, denied the stale binding and reconstructed the same owner under the new binding. [NC-45](COORDINATOR-MCP-PROBE.md#nc-45--interruption-discovery-in-coordinator-context)

## 2026-12-09 checkpoint — bounded native assignment repair

- Explicit operator repair on a paused instance can authorize one new generation of a quarantined native-routed task. The exact prior directive must be settled and the old session's Goal and interruption effects must be reconciled. The original assignment and receipt stay in history. Newly unresolved prior-session effects still fence the retry.
- NC-46 interrupted an inert native reviewer, used the real repair CLI twice to read one authorization, then queued a distinct generation through installed coordinator MCP. Initial ownership, activation and safe operator disposition were fixtures. The subsequent task execution and native receipt were unconfirmed. [NC-46](COORDINATOR-MCP-PROBE.md#nc-46--operator-authorized-native-task-repair)

## 2026-12-09 checkpoint — one continuation after committed-artifact acceptance

- The coordinator can verify a pinned committed artifact and reconcile once in the same call when both authorities are delegated. An exact grant-bound continuation marker commits with acceptance. Replaying the original handoff reads the stored result and uses the same continuation request. Standalone acceptance cannot authorize this operation retroactively.
- NC-47 exercised real Git verification, a native successor queue acknowledgement, identical readback from a fresh connection and terminal mission completion after a second fixture handoff. It used anonymous Codex, fixture activation and cooperative handoffs. Unattended wakes and productive continuation remain open. [NC-47](COORDINATOR-MCP-PROBE.md#nc-47--verify-a-committed-artifact-and-continue-once)

## 2026-12-09 checkpoint — native Goal budget exhaustion

- Worker status reports the current native dispatch wait separately from execution. The dispatch guard honors native limited status and observed usage at or above a reported budget, including a paused Goal.
- NC-48 observed a signed-in Goal reach `budgetLimited` from actual usage. The final probe recorded one turn, 4,634 reported tokens under a budget of 1, and zero Harness assignments after repeated reconciliation. The separate anonymous peer probe preserved independent route eligibility. Productive multi-worker exhaustion, native unavailability during recovery and a global resource budget remain open. [NC-48](COORDINATOR-MCP-PROBE.md#nc-48--runtime-triggered-goal-budget-exhaustion)

## 2026-12-09 checkpoint — private runtime outage and restart

- Native socket loss now reports a runtime-unavailable reason distinct from an unconfirmed thread read. NC-49 killed and reaped a disposable App Server after a real queue acknowledgement. The installed MCP subprocess recovered that receipt and recorded WAIT for a separate eligible task without claiming it. After the exact private runtime restarted, the original WAIT replay stayed stable and one fresh request queued the independent peer. Productive connected Desktop recovery still needs verification. [NC-49](COORDINATOR-MCP-PROBE.md#nc-49--private-app-server-outage-and-restart)

## 2026-12-09 checkpoint — discover accepted work awaiting continuation

- A fresh chat on the same grant can find up to eight verified artifact continuations whose response is unfinished. Discovery supplies the original handoff version, revision and evidence ID for safe replay. Existing continuation markers gain the same deterministic request identity during migration. Standalone acceptances and prior grants cannot supply these actions.
- NC-50 simulated interruption between acceptance and reconciliation. A fresh installed native MCP connection discovered the handoff and queued exactly one successor. Replay returned the same receipt and the completed operation left the pending list. Final fixture handoff went through real Git verification. [NC-50](COORDINATOR-MCP-PROBE.md#nc-50--discover-pending-artifact-continuation-after-reconnect)

## 2026-12-09 checkpoint — scheduler route guard

- Recurring registration now checks the exact loaded coordinator and delegated workspace on the default local Codex control socket before calling the scheduler. The scheduler source still invokes bare `codex queue`, and the read-only default daemon version check returned Windows socket error `10050`.
- A private installed Codex probe rejected a coordinator in the project root and an unavailable socket. It confirmed an exact loaded thread in the delegated workspace. The registration fixture verified an unavailable route never reached the scheduler callback. No scheduler registration or productive wake ran. [NC-51](COORDINATOR-MCP-PROBE.md#nc-51--recurring-scheduler-route-guard)

## 2026-12-09 checkpoint — GIT-02 artifact candidate preparation

- The operator can prepare an exact, pinned artifact using a temporary Git index after confirming the writer has stopped. Preparation returns a local candidate commit ID. The existing integration process and independent verification remain separate. This addresses the Git staging restriction observed in NC-41. [Operator workflow](../OPERATIONS.md#verify-a-committed-artifact)
- Windows Git 2.52.0.windows.1 with Go 1.27.4. Reproduce with `go test ./cmd/agent-harness -run 'TestArtifactCandidate' -count=1 -v`. One observed fixture prepared candidate `b07dffeba8522fdc7b5325e82c317dbf6be358d4` on base `604e6bf3597a90a35ebcb8c6fbcffeeeed9be043`. A 15-byte raw CRLF artifact retained its exact digest. Unrelated staged changes, index bytes and refs were preserved. Verification after explicit fixture integration recorded `4d0c94a3-5373-490a-82ae-87a42bb404c0` and released the dependent. The disposable repository and installer state were test-managed temporary directories.
- Independent source review reported no blocking finding and distinguished operator confirmation of writer quiescence from runtime observation. This exercise used real Git and a cooperative handoff fixture. It consumed no Codex model turns or native approvals. Connected Desktop productive writer, semantic review and integration still need an end-to-end run. [Scenario I](CONTROL-PLANE-ACCEPTANCE.md#operational-scenario-ledger)

## 2026-12-09 checkpoint — combined worker handoff

- A worker can submit a matching receipt, checkpoint and `CLAIM` in one transaction after reading its queue ID. Separate calls remain available. Store rollback leaves the original assignment and receipt intact on any write failure.
- Independent review identified two defects before integration. A dedicated handoff table fences caller-selected cooperative claim keys. A current enrolled same-generation binding can replay its saved receipt after independent acceptance releases the assignment. Regressions include failure rollback, reopen, acceptance before replay, and retired session denial. Re-review passed.
- NC-52 exercised the two-tool catalog, real native queue, App Server worker MCP, independent Git verification and exact post-acceptance replay in an anonymous disposable profile. The probe used fixture worker data. The signed-in reviewer test now targets the two-tool protocol and requires native operator handling to establish an actual prompt count. [NC-52](COORDINATOR-MCP-PROBE.md#nc-52--combined-native-worker-handoff)
- The signed-in boundary run confirmed the two-tool catalog and one queue acknowledgement, then stopped at a native approval or input wait with exit 1. The exact prompt and productive combined handoff remain unverified. No native prompt was answered. [Signed-in boundary trace](../../lab/codex-native-validation-20261209/native-handoff-signed-in-boundary.log)

## Steering amendment checkpoint — never-assigned Windows worktrees

- Reconciled AH-021–026 against existing ownership, mission grants, scheduling and native lifecycle. The P0 signed-in approval dependency remains open. The legacy project-wide writer fence still protects the primary checkout. [Dependency map](WORKSPACE-RECONCILIATION.md) · [Roadmap](../ROADMAP.md#steering-amendment-sequence)
- The workspace CLI reserves a request-scoped UUID, pins a detached base, and verifies full Git registration identity. Preview detects hidden tracked bytes, ignored data and unexpected administrative state. Confirmed exclusive-custody retirement checks directory and registration removal, records transitions, and bounds cleanup attempts. The current coordinator grant can read the mission’s outstanding obligations.
- `TestWorkspaceGitLifecycle` ran real Git 2.52.0.windows.1 on Windows with Go 1.27.4. It replayed preparation, preserved an unrelated worktree and primary HEAD, quarantined ignored, hidden tracked and administrative data, recovered an injected lost provisioning reply and confirmed removal after an injected lost cleanup reply. The test used model-free disposable worktrees and test-managed cleanup. It consumed no subscription inference.
- This slice covers never-assigned work only. Actual writer and runtime retirement, preservation of used work, scheduled triggers and connected Desktop operation remain open. [Acceptance matrix](CONTROL-PLANE-ACCEPTANCE.md#steering-amendment-scenarios)
- NC-53 observed worker-local writes and denial across the peer, primary checkout, shared Git metadata and protected state in one anonymous MXC linked-worktree sandbox. Staging was denied and the linked index stayed byte-identical. It ran no model turn. [Native probe](WORKSPACE-RECONCILIATION.md#nc-53--installed-mxc-linked-worktree-probe)

### Windows cleanup regression and clean endurance

- On Windows Git 2.52.0.windows.1 and Go 1.27.4, source base `9d1967b` with the endurance test ran 100 consecutive never-assigned lifecycles in 2m35.08s. Mean preparation was 472 ms and mean retirement was 1.077 s. No managed registration, worktree directory, Git administrative directory or outstanding obligation remained. Unrelated checkout contents and repository refs were unchanged. The test used no model turns and produced no novel deliverables. Reproduce with `AGENT_HARNESS_WORKSPACE_ENDURANCE=1` and `go test ./cmd/agent-harness -run '^TestWorkspaceGitCleanEndurance$' -v -count=1 -timeout 5m`. [Trace](../../lab/codex-native-validation-20261209/worktree-endurance-100.log)
- A true Windows handle opened without delete sharing produced persistent `CLEANUP_RETRY` with one attempt. Immediate reconciliation did not spend another attempt or report removal. A destructive retry now requires fresh custody confirmation. Scoped inventory remains readable after mission completion and rejects a displaced grant or unrelated mission.
- Race instrumentation was attempted. Go requires cgo, and the host has no GCC on PATH. Standard regression and vet checks passed. A used-work preservation endurance run remains open.

### Detached workspace candidate preservation

- `workspace preserve-candidate` records an exact detached descendant and creates one direct Harness-owned ref with a compare-and-set check. The operator confirms exclusive custody. A pre-existing ref without a reservation is rejected. Replay independently checks the ref, including after loss of the source directory. Acceptance, integration and dirty-worktree retirement retain separate gates.
- `go test ./cmd/agent-harness -run '^TestWorkspaceCandidate' -count=1 -v` passed on Windows Git 2.52.0.windows.1, Go 1.27.4. In a disposable fixture based on `d9cc075`, exact candidate `60138f6630eebb513e8d6c1d9c0220c99787f18e` stayed reachable from `refs/agent-harness/candidates/d8cc39cd-a937-4de3-9778-6a450ec0bae4` after external removal of the checkout and its parent. Primary HEAD stayed fixed and Harness quarantined the changed checkout. Another fixture recovered a matching ref after an injected gap before SQLite finalization. Independent review prompted a dangling symbolic ref check and source-independent readback. No native model turn ran.

### Capture a pinned worktree artifact without staging

- `task prepare-artifact --workspace <id>` reads the admitted file from the exact retained worktree and constructs a dedicated one-path commit using a transient index. The Git ref belongs to the workspace. Its durable capture identifies the exact handoff generation. This is operator-attested source custody. Actual native worker ownership remains a separate gate.
- `TestWorkspaceArtifactCaptureUsesPinnedWorktreeAndPreservesHandoff` exercised Windows Git 2.52.0.windows.1, Go 1.27.4, SQLite and a fixture worker handoff. A fault after ref creation left a pending reservation. Exact retry recovered revision `9334643eb32faa0d2c139643927002b035ea1e4c`. Both indexes and all checkout HEADs remained unchanged. Explicit fixture integration followed by independent Git observation recorded evidence `e6dff5f6-494f-4a06-80b2-ac5b64e7a2d1` and released the dependent. After acceptance, exact replay reconciled an injected pending reservation from the existing ref. It refused to recreate a missing ref. Wrong bytes, stale version, duplicate workspace capture and cleanup of the used workspace were refused.
- The test ran no native model turn. A failed build may leave unreferenced Git objects. The captured ref covers the pinned file, and other contents remain protected by the used-work fence. The next dependency is path-bound native assignment with authorized worktree ownership and retirement.

### Managed worktree writer routing

- The separate `--workspace-writers` grant binds a retained pristine worktree to one ready task and one native writer. Dispatch validates the exact registration, effective MXC policy and two-tool worker catalog. Atomic claim binds the assignment to the workspace. Priority and task hold/release advance scheduling state while original provision input stays replayable. Unknown provision and outstanding writer obligations fence that workspace. Legacy checkout provisioning cannot overlap them.
- NC-54 confirmed two real paused private App Server writer identities and two native queue acknowledgements. It exercised scoped MCP, priority steering, replay, cross-lane claim denial and blocked cleanup. No productive signed-in turn, handoff, or concurrent file change was observed. [NC-54](WORKSPACE-RECONCILIATION.md#nc-54--two-native-worktree-bindings-and-queue-receipts)
- Activation and private profile setup are still prerequisites. Terminal release and cleanup require the exact observed runtime and assignment to be reconciled. The signed-in operator approval path remains open.

### Capacity filling for managed workspace grants

- `coordinator_fill_capacity` reserves a bounded batch and commits each slot through the existing single-dispatch path. It releases the dispatch lock between slots and rechecks state and authority before another native action. Exact replay preserves linked queue effects and can reconcile an already completed mission or an unlinked decision fenced by pause. Legacy `coordinator_reconcile` retains its single-decision contract.
- NC-55 injected a bookkeeping failure after the first real native queue receipt. The current coordinator discovered the parent request and recovered the original slot, then filled one remaining slot. SQLite showed exactly two live assignments and two native queue acknowledgements. Same-request replay was stable and a fresh request stopped at capacity. [NC-55](WORKSPACE-RECONCILIATION.md#nc-55--bounded-native-capacity-recovery)
- Independent review found and prompted repairs for mission-completed replay, stale pause epochs, and collisions with existing standalone request prefixes. Regression tests cover completion across reopen and no-send disposition after an epoch change. Batch recovery is scoped to the original grant. Scheduler integration, productive concurrent work and replacement-grant recovery remain open.

### Exact managed writer interruption

- Explicit interruption delegation applies to the exact current worktree writer and assignment. Stop validates the recorded runtime directory and private profile. Provisioning and dispatch still require pinned Git metadata and a trusted configuration path.
- NC-56 interrupted an inert managed writer through installed coordinator MCP with two independently assigned routes. Replay kept the original result, both queue receipts stayed in place, and peer runtime status stayed unchanged. Independent review found an acceptance race. A transactional regression now rejects acceptance during unresolved interruption of that writer and allows unrelated acceptance. [NC-56](WORKSPACE-RECONCILIATION.md#nc-56--exact-managed-writer-interruption)
- Productive concurrent execution, partial-work recovery and retirement remain open.

### Delegated managed writer Goal pause

- An explicit new opt-in lets the coordinator pause an existing Goal for the exact current managed writer. The native adapter verifies workspace and private profile and preserves the Goal objective and budget. The running turn can remain active and requires its own interruption decision.
- NC-57 used the installed MCP surface for pause, exact replay and exact-turn interruption. Local tests exercised denial without the new grant, wrong profile, pending acceptance and restart replay. Independent review found that a cooperative claim sharing an idempotency key could mask an uncertain Goal write. Routing, recovery and acceptance now require a matching operator audit event. Audited legacy dispositions remain replayable. [NC-57](WORKSPACE-RECONCILIATION.md#nc-57--pause-a-managed-writer-goal-through-coordinator-mcp)

- NC-58 proved that the experimental App Server queue inventory sees an exact item added through its own API. It returned empty for two worktree writers with outstanding CLI queue acknowledgements. An empty queue or background terminal list cannot release a used workspace. The next independent retirement case is a worker with settled delivery and independent custody evidence, with physical workspace cleanup gated separately. [NC-58](WORKSPACE-RECONCILIATION.md#nc-58--native-retirement-inventory-boundaries)

### Coordinator workspace cleanup preview

- The coordinator can preview one workspace in its delegated mission using the operator-approved Git executable. The read rechecks grant, workspace version and writer or artifact obligations before returning. NC-59 observed two clean worktrees before provisioning and the corresponding native retirement obligations afterward, with their workspace versions intact. The first run identified an MCP result-envelope defect, fixed before the successful repetition. Used-work retirement and automatic cleanup remain open. [NC-59](WORKSPACE-RECONCILIATION.md#nc-59--scoped-workspace-cleanup-preview)

### Managed writer archive and grant recovery

- A new explicit custody and archive grant supports a completed worker with exact combined handoff and independent acceptance. It verifies terminal native state and checks the bound runtime for pending queue items, background terminals, spawned threads and attached chats before sending archive. The workspace remains retained for preservation and physical cleanup decisions.
- NC-60 faulted SQLite after the native archive. A recovery-only grant discovered and confirmed the native result, the previous grant was rejected, and the workspace file and peer enrollment survived. Delivery and acceptance were fixtures. A productive Desktop retirement and physical cleanup of a used workspace remain open. [NC-60](WORKSPACE-RECONCILIATION.md#nc-60--managed-writer-archive-recovery)

### Physical cleanup after managed artifact preservation

- Worktree retirement now accepts an exact archived managed writer with an independently accepted and preserved single-file capture. Harness checks the captured ref, linked registration, original index and administrative files, exact working bytes, and readable local copies of all matched blobs. The existing custody confirmation and quarantine rules still apply.
- NC-61 captured fixture bytes, verified the artifact through native coordinator MCP, recovered the actual writer archive, refused destructive cleanup when an auxiliary object was missing, and reconciled a physical removal after SQLite finalization failed. It recovered the accepted bytes from the surviving ref. Productive Desktop execution and scheduled used-work cleanup remain open. [NC-61](WORKSPACE-RECONCILIATION.md#nc-61--managed-artifact-preservation-and-physical-cleanup)

### Coordinator-delegated used-worktree cleanup

- An explicit cleanup grant lets the mission coordinator initiate the first exact preserved-worktree removal and reconcile observed absence. It checks the workspace version and capture under current authority. The dispatch lock is held for each effect. Read-only Git scans run outside it.
- NC-62 refused cleanup from an archive-only grant, for a stale version, and for a peer with an outstanding writer. It refused planning under a cleanup-only grant. An expired pending reservation left the worktree intact and reported the renewed-custody requirement. The authorized first removal and its post-fault reconciliation ran through installed coordinator MCP, preserved the accepted bytes and used no operator CLI at the removal step. The probe used fixture handoff and initial grant setup. Productive Desktop execution and scheduled cleanup remain open. [NC-62](WORKSPACE-RECONCILIATION.md#nc-62--coordinator-delegated-worktree-cleanup)

### Acceptance-driven managed capacity filling

- New managed workspace acceptances in `coordinator_verify_and_continue` persist an evidence-bound capacity limit with the acceptance. The same MCP call attempts all eligible slots within that grant. Exact replay recovers accepted artifact batches, while existing standalone requests and pre-upgrade acceptance intents retain their original behavior.
- NC-63 recovered a fixture handoff's independently verified acceptance after the first native receipt and a database bookkeeping fault. A fresh coordinator MCP connection resumed the batch, recorded exactly two distinct worktree queue receipts and preserved both assignments. The legacy single-dispatch probe also passed. The installed scheduler script still hashes to `847c855e6aa5d2a7f94c389c1d4b1943b1f20ee8c8d3a4542216b4ffdc353dc1` and offers only its default Codex queue route. There was no scheduler change or authenticated productive execution. [NC-63](WORKSPACE-RECONCILIATION.md#nc-63--accepted-artifact-fills-managed-capacity)

### Combined Git integration verification and promotion

- Harness records exact preserved workspaces, pinned target, combined commit and operator-attested independent outcome. It records textual conflict without losing inputs. The coordinator can inspect mission-scoped history. A direct status query with approved Git observes current target freshness.
- The Windows Git fixture exercised semantic failure after independent passes, remediation, stale-base rejection, and conditional local promotion. Lost preparation and promotion finalization were recovered. A pending promotion at the base fenced further writes until explicit disposition. Promotion requires an unchecked-out dedicated local branch and exclusive custody. [GIT-03](WORKSPACE-RECONCILIATION.md#git-03--combined-verification-and-local-promotion)

### Coordinator integration preparation

- `coordinator enable --integration-target` explicitly delegates preparation for one dedicated Windows local branch in the existing mission. The coordinator can combine two exact preserved workspaces, observe conflict or obtain the immutable combined revision, and recover a pending request through a matching replacement grant. Git object writes are fenced by current authority. Git config cannot be edited or renamed during merge execution. Candidate ref creation checks the pinned branch in the same Git transaction. Independent review and target promotion remain separately authorized.
- Real Windows Git and the local coordinator MCP fixture recovered the exact candidate after a database fault. The test denied a stale grant, cross-mission input, branch override and ref creation while the target was locked or stale. Independent source review prompted the Git authority and config fences and found no remaining blocking issue after repair. Connected Desktop worker integration remains open. [GIT-04](WORKSPACE-RECONCILIATION.md#git-04--coordinator-integration-preparation)
- A fresh coordinator connection can use `coordinator_integration_inputs` to observe the delegated target and discover matching recorded preserved inputs. The Windows Git fixture refused a missing target, omitted inputs on the old base after target movement, and denied the replaced grant. [GIT-05](WORKSPACE-RECONCILIATION.md#git-05--coordinator-integration-input-discovery)

### Native combined verification

- `integration check` runs an operator-approved read-only verifier against the exact raw Git snapshot in an isolated unsigned MXC App Server. It records structured evidence atomically with the candidate verdict and never takes a verdict from user-supplied evidence fields. A replacement process can read or replay the same observation after it is recorded. Live target freshness and promotion retain separate checks.
- NC-64 used installed Codex and Windows Git to reject the known combined regression and pass a remediated revision. It also verified an inconclusive command deadline, denied writes, evidence rollback, replay and verified teardown. Independent review prompted an effective-backend check, neutral working directory and deadline classification. [NC-64](WORKSPACE-RECONCILIATION.md#nc-64--native-exact-revision-verification)
- NC-65 exercised a standing coordinator recipe grant through local MCP and the installed unsigned MXC runtime. The grant pins both executables and the exact recipe. A replacement grant recovered the same verdict from SQLite after the recipe file was removed. Durable execution reservations fence another check after an unconfirmed native result or cleanup. The operator recovery path requires observed snapshot absence and confirmation of runtime quiescence. Signed-in productive deliverables, automatic crash reconciliation and connected Desktop remain open. [NC-65](WORKSPACE-RECONCILIATION.md#nc-65--delegated-native-integration-check)

### Delegated managed workspace capture

- The coordinator can discover a settled artifact handoff's managed workspace and preserve its exact pinned file without operator CLI at capture time. A fresh capture requires explicit private runtime custody, the exact managed assignment, a settled combined native handoff, and a current quiescence observation. Capture and acceptance remain separate. A replacement grant within the open mission can recover an exact existing ref. New Git ref publication still requires the current managed writer authority.
- NC-66 used installed anonymous Codex, real Git and local MCP to capture, recover after SQLite interruption, read the same capture after acceptance, archive, and confirm cleanup. A separate replacement fixture refused the missing ref and recovered the same published commit after its restoration. The test used a fixture handoff and operator-controlled fixture integration. Real productive handoff and approval, connected Desktop, and automatic integration remain open. [NC-66](WORKSPACE-RECONCILIATION.md#nc-66--delegated-managed-workspace-capture)

### Acceptance of promoted captured artifacts

- An explicit integration acceptance grant lets the coordinator verify both captured handoff files in the operator-promoted revision. A prepared Git transaction holds the integration branch and candidate refs through the atomic SQLite acceptance. Exact replay returns the historical evidence after later target movement. Existing planning and preparation grants do not acquire acceptance authority.
- NC-67 ran the combined check in installed unsigned MXC, recorded fixture operator promotion, then accepted both gates and released the dependent through local MCP. Two positive acceptance records and the linkage to combined verification share one SQLite transaction. The test observed rollback after a fault during the second acceptance and ordinary Git write denial while both refs were locked. Connected Desktop, productive native handoffs and automatic delivery of the next task remain open. [NC-67](WORKSPACE-RECONCILIATION.md#nc-67--acceptance-of-promoted-workspace-artifacts)

### Managed continuation after paired acceptance

- `coordinator_integration_accept_and_continue` commits a single evidence-bound capacity intent with the pair acceptance. The response reports acceptance and dispatch separately. Interrupted work is discoverable by integration candidate ID. Only the same grant can resume the intent, and the single-artifact continuation refuses it.
- NC-68 observed one actual installed Codex queue acknowledgement after paired fixture handoffs, then recovered that receipt after a bookkeeping fault. Its replacement-grant and binding checks exercised the generated local MCP binding. The worker did not acknowledge delivery or run a productive turn. Connected Desktop and recurring scheduler delivery remain open. [NC-68](WORKSPACE-RECONCILIATION.md#nc-68--native-successor-after-integration-acceptance)

### Workstream dispatch holds

- The delegated coordinator can hold or release new work by workstream. Task readiness, ownership, and prior native delivery remain independently observable. A hold fences fresh claims, directives, approved prelaunch retries and managed writer reservations. Continuation can select peer work or report when every ready task is held. Restart old Harness and MCP processes before relying on a hold.
- Store and MCP regression tests exercised scope, stale versions, peer progress, existing handoff, and reopening. Independent source review found no blocking issue in upgraded processes. NC-69 confirmed hold and release through installed anonymous Codex App Server MCP. Productive Desktop adjustment remains open. [NC-69](COORDINATOR-MCP-PROBE.md#nc-69--workstream-dispatch-hold)
- Rechecked the maintained scheduler with unchanged source SHA-256 `847c855e6aa5d2a7f94c389c1d4b1943b1f20ee8c8d3a4542216b4ffdc353dc1`. Its only queue actuator has no private socket argument. `codex app-server daemon version` again returned Windows socket error 10050. Existing automatic registration remains disabled for this route. [NC-51](COORDINATOR-MCP-PROBE.md#nc-51--recurring-scheduler-route-guard)

### Delegated worktree preparation

- An operator can pin a dedicated checkout pool and exact base on a managed writer grant via `coordinator enable --workspace-pool <directory> --workspace-base <commit>`. The coordinator can prepare or recover an exact worktree through MCP and pass it to native writer provisioning. The request scope and outstanding reservation cap persist in SQLite. Windows config and filesystem custody are rechecked before Git runs.
- NC-70 prepared two isolated native writer worktrees through installed App Server MCP, recovered after interrupted provisioning finalization, and observed two distinct native queue acknowledgements. No signed-in worker handoff or connected Desktop turn occurred. [NC-70](WORKSPACE-RECONCILIATION.md#nc-70--delegated-native-worktree-preparation)
- Focused race-detector validation could not build on this Windows host. Enabling CGO reached `C compiler "gcc" not found`. Standard tests, vet, and module verification passed.

### Cleanup of unused delegated worktrees

- The explicit unused-worktree cleanup grant uses the existing preview and cleanup tools for a worktree from its exact pinned pool and revision. It requires durable preparation provenance and zero writer, candidate or capture history. The harness verifies base blobs before removal, checks exact filesystem and Git absence afterward, and retains the audit record. A destructive retry still needs renewed operator custody. [NC-71](WORKSPACE-RECONCILIATION.md#nc-71--cleanup-of-an-unused-delegated-worktree)

### Workspace retention pins

- The cleanup-delegated coordinator can pin or release an exact workspace before cleanup starts. The pin is versioned, audited, visible in inventory and cleanup preview, and fenced in SQLite. CLI and MCP cleanup both honor it. Regular retention expiry and scheduled maintenance remain open.
- NC-72 exercised pin, denied cleanup, explicit release and confirmed removal through installed Codex MCP. Regression reopened the database, rejected stale versions, direct cleanup transitions and changes after cleanup began. The 100-worktree regression with the stronger blob checks completed in 2m36.208s with zero managed residuals and an untouched unrelated checkout. It used pristine worktrees. [NC-72](WORKSPACE-RECONCILIATION.md#nc-72--durable-worktree-retention-pin)

### Retained workspace history

- The coordinator can read up to 16 provisioning, pin and cleanup events for an exact workspace, including after removal. New transition events record the version, attempts and retry deadline. Old events retain their available fields. A scope check uses the current grant and the workspace's durable mission. NC-73 observed all seven events for one removed worktree through installed App Server MCP. [NC-73](WORKSPACE-RECONCILIATION.md#nc-73--removed-workspace-history)

### Versioned team workflow admission

- Project-scoped team definitions are append-only and instances pin one exact version. The coordinator can publish, instantiate and recover a team through MCP. Instantiation admits the entire bounded DAG into the existing workstream and dependency machinery in one transaction. A same-mission external dependency can gate another team's roots. Existing roles, authority, and protected acceptance checks still apply.
- NC-74 exercised publication, admission, exact replay and inventory through installed App Server MCP. SQLite regressions exercised version pinning, grant replacement, cross-team dependency release, independent-review gate refusal, cycle/role rejection and rollback after a late-stage fault. Independent review identified the encoded-size boundary and the unsupported native TEST acceptance path. The implementation enforces both at admission. Team lifecycle controls, versioned agent definitions, reference development and writing teams, and productive artifact handoff remain open. [NC-74](COORDINATOR-MCP-PROBE.md#nc-74--versioned-team-workflow-admission)

### Team pause, resume and retirement

- A team has independent versioned dispatch state. Pause fences its new claims, native writer provisioning, and fresh directives or prelaunch retries. It preserves active assignments, already submitted effects, handoff, and evidence. Another team in the same workstream stays eligible. Retirement is terminal after all stages are accepted and live assignments settle. It preserves historical records.
- Replay skips an unchanged unclaimed selection when the exact team or workstream is held and the original selection has no linked dispatch effect. Capacity filling can then move to an independent slot. Changed selections and already-linked attempts follow existing recovery.
- NC-75 exercised pause and resume through installed anonymous App Server MCP. SQLite fixtures exercised active handoff during a pause, a shared-workstream peer, stale and displaced grants, durable resume and gated retirement. Productive Desktop team execution and signed-in artifact handoff remain open. [NC-75](COORDINATOR-MCP-PROBE.md#nc-75--team-lifecycle)

### Team artifact policies

- A versioned stage can require a pinned committed artifact. Fresh admission requires explicit team artifact delegation and existing Git verification authority. Stage tasks, policies and dependencies commit together. Managed implementation writer reservations recheck capture authority after grant rotation. Existing verification-only grants can continue verifying admitted policies.
- NC-76 observed the signed-out App Server accept exact Git bytes for a development stage and release a writing team's prerequisite. The fixture supplied the original commit and handoff. Managed-worktree output still follows capture and authorized integration before acceptance. Productive native output and team concurrency remain open. [NC-76](COORDINATOR-MCP-PROBE.md#nc-76--team-artifact-gate-and-dependent-release)

### Single-workspace integration

- The coordinator can prepare one captured workspace as an exact integration candidate, use the existing independent check and operator promotion path, then accept the gated task and continue eligible native work with the integration grant. The response and task history carry one real acceptance. The existing SQLite foreign keys retain their shape and point at the one real input for single-workspace records. An older Harness binary requires the current binary to finish a single-workspace candidate.
- NC-77 exercised the exact commit under installed Windows MXC, rejected target drift, released a dependent after promotion, and independently checked the primary HEAD. Installed App Server MCP recovered one native successor queue after an injected bookkeeping fault and refused displaced authority. Two-input verification and recovery also passed. Productive handoff, successor execution and the connected Desktop workflow remain open. [NC-77](WORKSPACE-RECONCILIATION.md#nc-77--single-workspace-integration-and-successor-recovery)

### Concurrent signed-in worktree writes

- NC-78 observed two signed-in native workers produce distinct exact files in separate Harness worktrees through one coordinator capacity request. Both files were independently read and written after both native turns had started. Each file was absent from the peer and primary checkouts. Both exact turns were still active, awaiting native approval, with their original assignment and queue receipt. No approval response was sent. [NC-78](WORKSPACE-RECONCILIATION.md#nc-78--concurrent-productive-worktree-edits-and-native-approval-waits)
- This satisfies the bounded V-CONCURRENT-01 two-native-writer edit scenario. Handoff, independent review and acceptance of productive concurrent work, additional workstream capacity, worker recovery, and the connected Desktop workflow are outstanding.

### Productive workstream blocker isolation

- NC-79 recorded the first signed-in workstream in `WAITING_ON_APPROVAL` before the coordinator filled a second slot. The unrelated workstream produced and independently verified its own file, and the first writer retained its exact wait, receipt and assignment. Both capacity requests replayed without duplicate submission. This passes V-CONCURRENT-03 for productive peer progress during a blocked assignment. Connected Desktop intervention and recovery, scheduler initiation and handoff remain open. [NC-79](WORKSPACE-RECONCILIATION.md#nc-79--productive-peer-work-during-a-native-approval-wait)

### Productive interruption with a continuing peer

- NC-80 used the delegated coordinator operation to interrupt a signed-in worktree writer at a native approval wait. A peer then produced its own output. Independent readback confirmed the first exact turn was interrupted and its original file, receipt and assignment were intact. [NC-80](WORKSPACE-RECONCILIATION.md#nc-80--productive-writer-interruption-preserves-partial-work)
- V-CONCURRENT-04 remains partial. Operator-native task repair is bounded and requires the exact settled directive, but the observed managed route continues to pin the task. Existing archive requires accepted work. The next recovery slice needs a verified disposition that fences the old worker and releases its route while retaining its workspace and evidence. An `interrupted` turn alone leaves the original assignment in place.

### Managed writer repair archive and replacement

- Paused operator repair can archive a managed writer for an exact quarantined assignment, settled directive and previously observed interrupted turn. The archive retains the old worktree and its cleanup fence. A durable archive and the one-generation repair together release the old task route. The new writer requires its own worktree and native identity. Archive uncertainty is read back without resending. Explicit abandonment requires the original grant, the exact attempt ID, and a restarted private runtime with a fresh observation of the unarchived quiescent turn.
- NC-81 verified actual native archive, controlled resume, exact replacement generation 2 and a fresh productive edit. It retained the original file and original reconciled directive. Earlier databases with a recorded repair on the unchanged generation can archive the old writer without consuming a second repair. NC-80 and NC-81 together cover the bounded V-CONCURRENT-04 proof. Operator dispositions were exercised by the fixture. The original worktree remains tracked. Approving the replacement handoff and recovery entirely from connected Desktop remain open. [NC-81](WORKSPACE-RECONCILIATION.md#nc-81--productive-replacement-after-managed-writer-archive)

### Managed writer recovery readback

- `coordinator_context` returns exact recorded repair obligations for its delegated mission, including after coordinator grant rotation. A replacement connection can recover the archive attempt, task version, original assignment generation, turn and directive. The view distinguishes archive readback, repair authorization and spent budget. Native eligibility and operator authority are checked by the separate recovery operations.
- NC-82 verified the two actionable archive and repair stages through signed-in App Server MCP. Store regressions verified restart, rotated and displaced grants, exhausted budget and disappearance after recovery. Related full-suite testing found workspace history could display cleanup pending ahead of confirmed removal when both events shared a Windows timestamp. The query now breaks timestamp ties by insertion order. A fixture forces equal times with reversed event IDs. [NC-82](WORKSPACE-RECONCILIATION.md#nc-82--scoped-recovery-obligation-readback)

### Coordinator replacement with multiple owned assignments

- NC-83 verified two real productive worktree writers remained assigned and paused for approval through coordinator replacement. The new scoped connection recovered both exact bindings and the old connection received correlated authorization denials. Shared status remains redacted. The new read-only `managed_assignments` view is restricted to the current grant's mission. [NC-83](WORKSPACE-RECONCILIATION.md#nc-83--coordinator-replacement-with-two-productive-writer-assignments)
- V-CONCURRENT-05 is verified for two outstanding productive assignments and displaced authority. Scenario G still requires connected Desktop replacement, outstanding approvals and continued management through the newly authorized chat.

### Development and technical-writing reference workflows

- Version 1 reference definitions publish through scoped MCP and instantiate into ordinary versioned team tasks. Development pins the implementation artifact and schedules independent validation. Writing runs draft, editorial report and revision under distinct-reviewer and operator-attestation controls. An accepted implementation can release the writing lane while development validation remains eligible.
- The existing worker delivery read now includes the pinned gate, artifact policy and bounded prerequisite acceptance and artifact references under the same live assignment binding. The shared native approval policy is unchanged. The references identify artifacts without widening filesystem permissions.
- NC-84 verifies both reference catalogs, installed-runtime Git acceptance and cross-team release. Store fixtures complete both workflows with separate review attestations and verify context through each handoff. Actual model-generated handoffs and archive or artifact access in the connected Desktop team workflow remain open. [NC-84](WORKSPACE-RECONCILIATION.md#nc-84--reference-teams-and-worker-handoff-context)

### Explicit sharing of independently reviewed text

- The operator can opt in during independent review approval to share the exact text with any direct dependent assignment in the same mission. The worker read is bounded to 16 KiB, pinned to the accepted digest and checked against the live assignment and exact outbox. Legacy approvals remain unshared. Native approval settings and filesystem scope are unchanged.
- NC-85 exercised exact file delivery through the installed two-tool worker connection. Store regressions covered both accepted writing inputs, stale scope, unshared acceptance and digest drift. The signed-in editorial workflow and automatic capture from its worker worktree remain open. [NC-85](WORKSPACE-RECONCILIATION.md#nc-85--approved-editorial-text-handoff-to-a-native-assignment)

### Native editorial handoff without manual file transfer

- An exact worker handoff can include bounded review text. Harness stores the text atomically with the receipt, checkpoint and claim. The mission coordinator can inspect it in MCP. The operator can explicitly approve its exact digest and share it with direct dependents. Read-only editors can submit reports through the same flow. Backup and restore verify the submitted bytes against the evidence digest.
- NC-86 exercised installed Windows App Server MCP, the approval CLI with real Git HEAD verification, and exact dependent readback. It used anonymous fixture calls and fixture operator approval. Connected Desktop model-authored editorial work and approval remain open. [NC-86](WORKSPACE-RECONCILIATION.md#nc-86--native-submission-and-approval-of-editorial-text)

### Three signed-in workstreams under one capacity request

- NC-87 used the current delegated coordinator interface to raise concurrency to three, plan three distinct workstreams, provision their isolated writers, and fill all three slots in one replayable request. Each live Codex writer produced its exact fixture file after the latest of the three recorded turn starts. Each then waited for native approval. No human intervened. Provisioning used three fixture worktree preparations by CLI, and teardown was disposable lab cleanup. Independent review of the outputs, connected Desktop control and autonomous retirement remain open. [NC-87](WORKSPACE-RECONCILIATION.md#nc-87--three-productive-workstreams-in-one-capacity-fill)

### Recoverable dispatch after independent review approval

- `task approve-review --continue` commits the exact reviewed task acceptance and its bounded dispatch request together, then invokes the existing managed capacity fill. Scoped MCP can recover the same batch by evidence ID after interruption. A replacement coordinator sees prior-grant obligations without inheriting their effect authority. Capacity dispatch revalidates installed activation and enrollment under the dispatch lock.
- NC-88 injected a failure after one native queue send. A new App Server MCP connection recovered the original successor assignment and receipt and cleared the pending request. Store tests verified rollback on Git drift, reserved request isolation and the replacement fence. Operator approval used a fixture CLI command. Model execution of the successor, automatic maintenance beyond the approval-triggered batch, and connected Desktop approval remain open. [NC-88](WORKSPACE-RECONCILIATION.md#nc-88--dispatch-recovery-after-review-approval)

### Dependency-pending writer preparation and productive successor

- A delegated coordinator can prepare an exact paused managed writer before its prerequisites settle. The task is ineligible for dispatch until acceptance of its last prerequisite advances both the task and routing versions. A new grant can discover and recover a never-assigned writer on its original runtime route. Adoption verifies native quiescence before and after resume, and preserves original provisioning provenance. Older reservations without a recorded runtime route still require separate reconciliation.
- NC-89 adopted a pending writer across grant rotation, executed the prepared successor after fixture approval, and independently verified its exact isolated bytes. The probe stopped at native approval. Signed-in artifact consumption, handoff, connected Desktop review, and multi-task autonomous continuation remain open. [NC-89](WORKSPACE-RECONCILIATION.md#nc-89--productive-successor-after-review-and-grant-rotation)

### Mission-wide native approval visibility

- `coordinator_native_assignments` joins current provision-backed assignments to their recorded delivery state and bounded, parallel native observations. Prior-grant, mismatched and retired enrollment states remain visible without a live probe. A sampled wait without an observed active turn offers no operator action. The read rechecks recorded ownership, enrollment and installed coordinator authority before returning.
- NC-90 read all three actual approval waits in one scoped MCP call while their receipt states remained `SUBMITTED_UNKNOWN`. No approval was answered. Prompt routing and decisions from the connected Desktop coordinator remain open. [NC-90](WORKSPACE-RECONCILIATION.md#nc-90--one-coordinator-read-of-three-native-approval-waits)

### Bounded cleanup passes for preserved workspace obligations

- The installed scheduler digest remains `847C855E6AA5D2A7F94C389C1D4B1943B1F20EE8C8D3A4542216B4FFDC353DC1`. Source inspection confirmed a native queue target and no fixed local callback. The available recurring route still requires an observed default-profile coordinator and a model turn. No scheduler jobs or configuration were changed.
- The scoped cleanup pass pins up to four archived, accepted and preserved workspaces before performing effects. Replay cannot select another workspace, even across grant rotation. An interrupted removal rechecks physical absence without another destructive send. A page cursor allows progress past an unresolved item. NC-91 observed native archive, exact Git removal and resumed MCP finalization. [NC-91](WORKSPACE-RECONCILIATION.md#nc-91--bounded-preserved-workspace-cleanup-pass)

- NC-92 read logical file lengths and available local volume space for two scoped worktrees through installed App Server MCP. The bounded Windows observation reports its scan start and the oldest outstanding workspace. It does not estimate reclaimable bytes or trigger deletion. [NC-92](WORKSPACE-RECONCILIATION.md#nc-92--bounded-workspace-storage-readback)

- GIT-06 completed 100 real preserve-and-retire Git lifecycles in 18m10.085s. All 100 exact artifacts remained readable, no managed path or registration was left unexplained, and the unrelated checkout stayed unchanged. Worker handoff and archive were fixtures. This passes the bounded V-CLEANUP-01 worktree requirement. Productive runtime and scheduler cleanup remain separate gates. [GIT-06](WORKSPACE-RECONCILIATION.md#git-06--one-hundred-preserved-cleanup-lifecycles)

### Versioned agent guidance for team assignments

- NC-93 confirmed native coordinator MCP publication and exact revision pinning for both implementation and reviewer stages. Cooperative claims returned pinned guidance, and store tests verified the native directive binding before and after backup/restore. Agent guidance uses existing roles. Native permissions, model selection and evidence gates remain enforced through their established routes.
- The approved development and writing reference workflows accept optional exact stage pins. Current gaps include bounded review-driven remediation, richer definition policy and productive Desktop organization acceptance. [NC-93](COORDINATOR-MCP-PROBE.md#nc-93--versioned-agent-definitions)

### Bounded rejection and repair of a submitted review

- NC-94 added opt-in one-round repair for native read-only reviewer stages through explicit operator disposition. The old report remains durable, the old reviewer is excluded from that task, and ordinary scheduling can select unrelated work while a replacement is unavailable. Independent review identified and verified fixes for legacy repair namespaces, artifact substitution, reviewer re-enrollment and same-role route starvation.
- The installed App Server refused an idle reviewer with no terminal turn and confirmed quiescence after one signed-in read-only sentinel turn. That turn reported 14,839 input and 13 output tokens despite a minimal prompt. The successful retry, changed artifact and downstream release are SQLite fixtures. Productive review replacement, writer remediation and Desktop approval remain open. [NC-94](COORDINATOR-MCP-PROBE.md#nc-94--review-repair-preflight-and-replacement)

### Native context cost baseline

- NC-95 measured 14,839 baseline input tokens for a 76-byte no-tool prompt, including 11,392 cached. Omitting automatic skill instructions in the isolated test reduced reported input by 1,920. Disabling additional test-only tools lowered total input further and also lowered cache reuse. All three exact turns completed with 13 output tokens. No runtime defaults changed. Productive per-assignment accounting and organization throughput remain open. [NC-95](COORDINATOR-MCP-PROBE.md#nc-95--measured-native-context-overhead)

### Revision snapshot reservation and cleanup

- NC-96 closed the interval in which an integration check could create a disposable directory before SQLite recorded custody. Installed MXC and real Git confirmed failure and success verdicts, absence after cleanup and exact scoped evidence replay. This proof applies to transient verification recipe snapshots. Native reviewers still provision against the registered project workspace. [NC-96](WORKSPACE-RECONCILIATION.md#nc-96--reserve-integration-snapshot-custody-before-creation)

### Standalone pinned revision snapshot

- GIT-07 added a durable Windows revision snapshot strategy. It recovers exact workspace identity and bytes, and tracks uncertain creation or unpreserved contents. Operator retirement rechecks local Git object availability and directory absence. Native reviewer-session binding and automated maintenance remain open. [GIT-07](WORKSPACE-RECONCILIATION.md#git-07--durable-revision-snapshot-lifecycle)

### Native reviewer bound to a pinned revision snapshot

- An explicit private runtime grant binds a read-only reviewer to the prepared snapshot and exact task version. Dispatch and definite retry verify Git bytes and native policy. Hand-off context records the pinned revision. The independent approval path checks the exact submitted report and rechecks the snapshot even when primary HEAD has moved. Archive fences mission completion and filesystem cleanup until observed.
- NC-97 used the installed anonymous App Server to reject the primary checkout and a modified snapshot, queue once after exact restoration, and physically retire a separate snapshot after archive. The SQLite fixture exercised acceptance and a restart during archive bookkeeping. No live model turn or human approval occurred. A lost provisioning identity retains custody. Productive signed-in review, automatic cleanup and the connected Desktop workflow remain open. [NC-97](WORKSPACE-RECONCILIATION.md#nc-97--native-reviewer-routing-and-snapshot-archive)
- NC-98 checkpoints the runtime-issued reviewer UUID before requesting its paused Goal. A native trial injected a finalization failure, replayed the same pending reservation without enrolling the reviewer, observed native archive and verified physical removal. A lost `thread/start` response can still leave custody unresolved because the ordinary runtime inventory may omit an empty thread. [NC-98](WORKSPACE-RECONCILIATION.md#nc-98--preserve-a-confirmed-snapshot-reviewer-id-before-goal-mutation)
- NC-99 reproduced the earlier interruption boundary. A checkpointed Codex thread had no readable turn history before Goal persistence. Retirement preserved custody. One fixture-owned native paused Goal allowed verified archive and cleanup of that exact thread, without a model turn. A separate snapshot still queued. Harness-managed recovery at the earlier boundary remains open. [NC-99](WORKSPACE-RECONCILIATION.md#nc-99--archive-fence-before-native-goal-persistence)
- NC-100 moved paused Goal creation into scoped MCP retirement. Initial provisioning and retirement share one durable write reservation. The installed probe interrupted archive bookkeeping after Goal confirmation, retained custody, then replayed exact Goal and empty history before archiving the original thread. Operator cleanup verified physical absence. Threads with missing identity or an unconfirmed, spent write remain fenced. [NC-100](WORKSPACE-RECONCILIATION.md#nc-100--coordinator-recovery-of-a-checkpointed-reviewer-before-goal-persistence)
- NC-101 connected the preserved writer capture to a pinned reviewer using scoped MCP. Preparation derives the revision and pool, reserves custody before creation, and preserves the task pin across snapshot removal. The installed probe independently checked capture bytes, route denials, replacement of an unused snapshot and exact queue receipt. The source handoff was a fixture. Productive review, operator acceptance and Desktop completion remain open. [NC-101](WORKSPACE-RECONCILIATION.md#nc-101--prepare-a-pinned-review-from-a-preserved-writer-capture)
- NC-102 verified actual signed-in writer output and a distinct signed-in reviewer reading the captured file in its pinned snapshot. An explicit lab-only unknown handoff bridged the interrupted writer approval wait into ordinary capture. The review stopped at native approval, preserving assignment and receipt state. A model-produced review finding, handoff, independent approval and connected Desktop flow remain open. [NC-102](WORKSPACE-RECONCILIATION.md#nc-102--actual-writer-output-reached-a-signed-in-snapshot-reviewer)
- NC-103 confirmed the exact native reviewer, turn and unconfirmed receipt from one scoped inventory call, which reported `NATIVE_CLIENT_REQUIRED`. A fresh history read returned the preceding completed item while the current turn awaited approval. Native prompt review and decisions remain with the authorized Codex client. [NC-103](WORKSPACE-RECONCILIATION.md#nc-103--confirm-the-reviewer-approval-wait-through-scoped-mcp)
- NC-104 removed an accepted capture snapshot through scoped MCP after native reviewer archive. Explicit delegation, a retained report and a locked candidate ref gate the first removal. An interrupted update reconciled physical absence with one attempt, leaving a temporary replacement directory untouched during replay. The approval and submitted handoff were fixtures. Connected Desktop execution and unattended maintenance remain open. [NC-104](WORKSPACE-RECONCILIATION.md#nc-104--remove-an-accepted-capture-snapshot-through-scoped-mcp)
- NC-105 recovered the pending attestation with the exact submitted report, worker, snapshot and Git revision through scoped MCP. Older acceptance records leave attribution unconfirmed while preserving report readback. The initialization prompt now covers attestation and successor recovery. A protected review still requires the operator decision route. [NC-105](WORKSPACE-RECONCILIATION.md#nc-105--recover-an-exact-pending-review-attestation)
- NC-106 found the pending evidence from `coordinator_context` before reading the report. Its bounded list omits report bodies and settled reviews. The anonymous fixture and the stale grant regression cover the read path. [NC-106](WORKSPACE-RECONCILIATION.md#nc-106--discover-pending-reviews-at-coordinator-startup)

### Managed scratch directories

- NC-107 verified opt-in preparation, exact request replay, quarantine and confirmed empty removal through installed Codex MCP. The Windows handle fences path replacement while the kernel refuses populated directory removal. An alternate stream and an uncheckpointed directory are retained. Native scratch assignment and artifact directory strategies remain open. [NC-107](WORKSPACE-RECONCILIATION.md#nc-107--managed-scratch-directory-custody)
- NC-108 bound a native implementation worker to one delegated scratch directory and independently observed its inert turn, interruption and archive. The accepted fixture report survived verified empty cleanup. Default or changed-pool grants cannot adopt the writer, and corrupted report bytes fence cleanup. Signed-in text production, scratch repair and artifact directory preservation remain open. [NC-108](WORKSPACE-RECONCILIATION.md#nc-108--native-scratch-writer-and-retained-report)
- NC-109 verified a separate artifact-directory grant, exact native routing and preservation of one binary file before acceptance. The archive and physical file removal were observed, and the exact bytes survived database backup and restore. The report, bytes and attestation were fixtures. Productive approval, replacement during a capture obligation, and multi-file delivery remain open. [NC-109](WORKSPACE-RECONCILIATION.md#nc-109--preserve-a-file-before-directory-task-acceptance)
- NC-110 replaced the enrolled native coordinator while an artifact handoff awaited capture. The fresh scoped MCP connection recovered the exact report and route, captured the file, archived the original writer after fixture approval, and cleaned up. The displaced coordinator and a mismatched recorded socket were denied. Capture and archive effects identify the replacement grant. Connected Desktop and productive handoff remain open. [NC-110](WORKSPACE-RECONCILIATION.md#nc-110--recover-artifact-capture-through-coordinator-replacement)
- NC-111 verified an explicitly shared accepted file remained readable through worker MCP after source retirement. An unrelated assignment, stale generation, unsubmitted directive and corrupt bytes were denied. The producer decision and consumer queue receipt were fixtures. [NC-111](WORKSPACE-RECONCILIATION.md#nc-111--deliver-an-accepted-file-to-a-dependent-after-cleanup)
- NC-112 used two actual native consumer queue acknowledgements with exact replay after the producer team's source workspace retired. The dependent team read the exact shared file and the unrelated team was denied. Technical-writing reference version 2 teaches the draft stage to read shared files. Model consumption and connected Desktop remain open. [NC-112](WORKSPACE-RECONCILIATION.md#nc-112--native-queue-delivery-for-a-cross-team-artifact-handoff)
- NC-113 extended the bounded cleanup pass to delegated scratch and artifact directories with accepted preserved handoffs and confirmed archive. Windows probes verified that replay after interrupted bookkeeping confirms exact absence without a second removal. Corrupted evidence fenced the effect, and accepted bytes remained readable. Both probes used fixture handoff and approval. Scheduled invocation remains open. [NC-113](WORKSPACE-RECONCILIATION.md#nc-113--bounded-cleanup-of-accepted-directory-workspaces)
- NC-114 verified a fresh coordinator connection under the same grant can discover the exact cleanup replay inputs, confirm absence and clear the inventory after interrupted finalization. Store tests cover nonempty cursor recovery, corrupt records and displaced grants. Scheduled invocation remains open. [NC-114](WORKSPACE-RECONCILIATION.md#nc-114--recover-a-cleanup-replay-after-coordinator-reconnect)
- NC-115 added automatic absence confirmation for up to four recorded attempts when the delegated MCP process starts. Installed Windows probes settled interrupted scratch and artifact cleanup with one recorded removal and preserved present peers. Prototype scheduler routing remains disabled for the private runtime. [NC-115](WORKSPACE-RECONCILIATION.md#nc-115--confirm-interrupted-workspace-removal-at-mcp-startup)
- NC-116 connected completed writer archive and exact workspace cleanup in one opt-in coordinator call when both permissions are delegated. Native scratch and artifact probes retained separate archive and cleanup results through failed finalization and replay. Retention and corrupted evidence fenced cleanup. [NC-116](WORKSPACE-RECONCILIATION.md#nc-116--retire-a-writer-and-clean-its-exact-eligible-workspace)
- NC-117 observed one successful signed-in delivery read and the exact native approval request for the handoff write. The observer left the request unanswered and verified the unchanged assignment and queue receipt. The final handoff, independent acceptance and successor execution remain open. [NC-117](COORDINATOR-MCP-PROBE.md#nc-117--identify-the-signed-in-handoff-approval)
- NC-118 let a replacement coordinator observe two ongoing writer approval waits through the same recorded private runtime. Both exact turns and queue receipts remained intact. Store tests fenced changed runtime routes and stale grants. The test supplied activation fixtures and answered no native prompts. [NC-118](WORKSPACE-RECONCILIATION.md#nc-118--observe-prior-writer-approval-waits-after-coordinator-replacement)
- NC-119 exposed pending artifact preservation state and exact assignment generation. Installed MCP readback distinguished missing, intact and corrupted preservation independently of operator attestation. A legacy read-only pending report remained readable without the newer workspace tables. [NC-119](WORKSPACE-RECONCILIATION.md#nc-119--distinguish-artifact-preservation-from-a-pending-review-decision)
- NC-120 recovered an unstarted approved review after a distinct coordinator enrolled with the same approved capacity. The new grant reserved and queued exactly one successor. Prior-grant batches with an existing reservation remain fenced. The fixture used operator attestation and observed native queue rather than productive completion. [NC-120](WORKSPACE-RECONCILIATION.md#nc-120--resume-an-unstarted-approved-review-after-coordinator-replacement)
- NC-121 let a replacement read the exact receipt from an already reserved review continuation after a native queue send and interrupted batch bookkeeping. Adoption remained fenced. The recorded delivery stayed `SUBMITTED_UNKNOWN`. [NC-121](WORKSPACE-RECONCILIATION.md#nc-121--recover-a-reserved-review-continuation-receipt-after-replacement)
- NC-122 exercised a distinct native coordinator recovering an unstarted approved review, preparing an isolated worktree, provisioning its writer and observing the signed-in successor produce exactly one verified file before native approval. Queue replay retained one assignment. Predecessor handoff, attestation and activation were fixtures. [NC-122](WORKSPACE-RECONCILIATION.md#nc-122--execute-an-approved-review-successor-after-coordinator-replacement)
- NC-123 recovered a standalone Git acceptance after the first dispatch reservation failed. A distinct enrolled coordinator with the same approved capacity adopted two verified idle writers and obtained one native queue receipt per task. Existing reservations fence adoption. The installed probe used fixture activation and handoff. [NC-123](WORKSPACE-RECONCILIATION.md#nc-123--recover-unstarted-git-artifact-continuation-after-coordinator-replacement)
- NC-124 required current Git preservation before snapshot absence could close a cleanup obligation. Installed MCP replay preserved a replacement directory and kept cleanup pending while the original source ref drifted. Startup recovered after restoration with one attempt and retained report bytes. The operator CLI still retires unused snapshots. [NC-124](WORKSPACE-RECONCILIATION.md#nc-124--verify-source-preservation-before-finishing-snapshot-cleanup)
- NC-125 observed a replacement coordinator adopt four idle native writers, provision a reviewer and select that reviewer through bounded route inspection. Exactly one queue receipt remained. The fixture used native submission and did not run inference. [NC-125](WORKSPACE-RECONCILIATION.md#nc-125--inspect-adopted-workers-and-a-new-reviewer-in-one-dispatch-decision)
- NC-126 exposed current-grant provisioning attempts in coordinator context. A distinct native replacement read one used attempt and three remaining after four adoptions and one new allocation. [NC-126](WORKSPACE-RECONCILIATION.md#nc-126--report-the-current-provisioning-budget)
- NC-127 installed a managed grant with an explicit allocation budget of six. Native provisioning continued after two observed idle retirements, exhaustion refused a seventh allocation, and exact replay recovered the sixth. [NC-127](WORKSPACE-RECONCILIATION.md#nc-127--configure-a-managed-grants-provisioning-budget)
- NC-128 kept four independent managed writer routes visible behind seven higher-priority tasks sharing a reviewer. Installed MCP still selected the prioritized reviewer. The store regression made that reviewer unavailable and selected the unrelated writer in the same bounded pass. [NC-128](WORKSPACE-RECONCILIATION.md#nc-128--retain-independent-routes-behind-a-shared-review-backlog)
- NC-129 recovered a capacity slot interrupted before a claim. After MCP reprioritized the selected task, replay recorded the stale slot without sending and dispatched an independent peer in the same batch. Exact replay retained one native receipt. [NC-129](WORKSPACE-RECONCILIATION.md#nc-129--continue-capacity-fill-after-an-obsolete-unlinked-selection)
- NC-130 correlated an assignment's stored creation time with timestamped native Goal counters. An assigned worktree writer reported a paused Goal, a budget of 100, zero tokens and zero seconds. Tests distinguish that observed zero from absent or unconfirmed Goal state. [NC-130](WORKSPACE-RECONCILIATION.md#nc-130--report-native-goal-resources-with-assignment-status)
- NC-131 fenced pre-claim selections at the exact team and workstream policy versions. On installed MCP, pause and release invalidated the original unlinked slot and the next slot queued the resumed task once. Legacy unlinked decisions use an unchanged initial policy baseline. [NC-131](WORKSPACE-RECONCILIATION.md#nc-131--discard-an-obsolete-selection-after-a-workstream-pause-and-release)
- NC-132 extended bounded storage observations to owned snapshots, scratch and artifact directories. Installed scoped MCP measured empty and quarantined scratch/artifact peers and retained existing cleanup behavior. Replaced or unrecorded directories remain unconfirmed. [NC-132](WORKSPACE-RECONCILIATION.md#nc-132--observe-storage-across-managed-directory-strategies)

## 2026-12-10 execution checkpoint — Goal usage limit

The Goal service reported `usageLimited` during this run. The mission remains incomplete. NC-131 was committed and pushed as `72c8cbc`; NC-132 adds independently reviewed storage reporting for all implemented directory strategies. The existing untracked root executable is unrelated and excluded. No live scheduler jobs, global configuration, native approvals, or winbin-mcp resources were changed. Installed probes were anonymous disposable runtimes, with fixture handoffs and exact cleanup observations.

Next eligible priority: close the productive writer → independent native review → acceptance → successor loop through the supported native approval client, using the existing isolated profile and tests. Do not replace required approval or Desktop evidence with queue acknowledgements or additional fixtures. Connected Desktop end-to-end, recurring scheduler routing to the delegated coordinator, sustained productive execution and complete operational acceptance remain open in CONTROL-PLANE-ACCEPTANCE.md. Existing initialization and emergency recovery instructions are in docs/COORDINATOR.md. Resume by reading this checkpoint and the current ledger, reconciling any trial state before new native effects; no active native trial was left by this checkpoint's successful disposable probes.
Final NC-132 checks: `go test ./...`, `go vet ./...`, and `go mod verify` passed. No active test process remains. The milestone is ready for the authorized origin/main checkpoint.

## 2026-12-10 connected Desktop productive trial checkpoint

Resume source `67230e70456b72329e836044621452f867ec6f70` matched `git ls-remote origin refs/heads/main`. `get_goal` returned `usageLimited`, null remaining tokens and no reset timestamp. Installed `codex --version` returned `0.174.0-alpha.17`. The read-only inventory found no `s/a.sock` endpoint among five prior `ahp-*` temporary lab directories and no socket file under the recorded native validation lab. This checks the documented disposable endpoints only. No resumable approval was identified. Primary repository inventory contained one worktree. This checkpoint started zero native model turns, dispatched zero assignments, requested zero approvals and issued zero wakes. It created no trial workspace. Current execution stage is pre-dispatch; no current-trial worker IDs or approval waits exist.

The first missing transition is opening an operator-facing approval client on the exact worker runtime for the connected Desktop trial. Installed CLI parsing accepts `codex --remote unix://<private-socket> resume <session-id>` and NC-26 historically verified an operator receiving and resolving native prompts through the direct Windows Terminal path with the isolated profile. NC-117 identified the modern handoff prompt as `task_complete_native_handoff` after `task_delivery_status`. The exact writer attachment and approval visibility for the planned connected Desktop trial still require live confirmation. Wait for restored Goal capacity and an operator-visible native client before dispatch; do not substitute the temporary observer. Neither historical assignment may be redispatched as part of the new trial.

Use one dedicated disposable Desktop coordinator mission with two independent implementation tasks. Plan two separate one-file deliverables with pinned deterministic expectations and a later task dependent on B. Allow capacity for the live B assignment, an independent reviewer and any eligible peer. Budget at least five fresh provisions under the same grant for two writers, two snapshot reviewers and one successor writer. Before dispatch, confirm the disposal pool, two-tool worker catalog, approval policy, baseline worktree inventory and exact runtime route. Keep worker B pending at a genuine native wait while A completes if timing allows. Record `coordinator_native_assignments` before and after each approval and A's removal. If any queue response is uncertain, read back the exact existing reservation and delivery before retrying; reuse the recorded request ID for supported replay.

For each lane record start and completion time, workspace ID and path, native thread and turn, assignment and queue, submitted handoff, pinned revision and digest, independent reviewer turn and actual verdict, acceptance evidence, native archive, Git registration and directory readback, and preserved bytes after removal. Recheck B's ownership and obtain a productive observation after A's cleanup. Observe the dependent's first productive action after B's acceptance and account for both review snapshots and its workspace. Record each human action and wake separately. The connected workflow remains open and recurring scheduler delivery is a separate gate.

### Trial project prepared after Goal reactivation

Goal readback returned active with no explicit token limit. At source `3ecff10`, the trimmed build produced SHA-256 `e7b381af603eb34b54d7a269da6c68bf16139dbb20f3810e7cd916113d28514a`. The disposable repository is `lab/desktop-productive-trial-20261210/project` with one registered checkout at `a4599296c4f4f404a5643fc611ca33112c6d89dd`. Initial bootstrap rejected the reused default registration key. Retrying with a process-local `LOCALAPPDATA` under the dedicated trial directory succeeded. Project-local MCP points at that isolated database. No existing registration or global configuration changed.

A direct, read-only stdio MCP call returned project `97293a0b-bc30-4a3a-9a0e-4bd96fb404c6`, activation mode `MANUAL`, zero sessions, missions and assignments, and no recorded recurring wake. Its separate store dispatch-policy field returned `ENABLED`. `coordinator status` confirmed no coordinator grant and version zero. This is setup evidence. The next transition is the operator opening this specific project in a fresh Codex Desktop chat and confirming the same MCP readback, then enrolling that verified chat and confirming the exact native approval client before starting work. The operator was given the project path and readback prompt. No worker turn, dispatch, approval, wake or managed workspace occurred.

### Signed-in runtime preflight while Desktop enrollment is pending

The Desktop connector's project inventory and 25 recent Codex chats showed no match for the prepared trial. The registered trial grant remains inactive. The prior turn advanced the trial by creating and bootstrapping the dedicated repository. This turn used the existing isolated profile and the checked-in `TestProductiveHarnessTask` preflight to confirm the installed signed-in App Server and Harness catalog were still reachable. With `AGENT_HARNESS_PRODUCTIVE_MCP_PREFLIGHT=signed-in`, the probe observed disposable reviewer `01a26053-0c38-7343-bfbb-1fd0dc878fe6` and four tools on its reviewer-only preflight route. It passed in 2.06 seconds, stopped before admission or dispatch and cleaned up its generated workspace. This was a separate preflight, with fixture activation. It does not validate the planned trial's two-tool writer catalog or the operator-facing approval attachment.

An attempted PowerShell launch of a persistent private runtime was rejected by automatic command review before execution with the reason `blocked by policy`. No persistent runtime was launched by that command. The supported checked-in test was used for the bounded readiness observation. The prepared Desktop repository and activation state remain available for the operator readback already requested.

### Staggered acceptance preflight

The Desktop app project inventory and 35 recent Codex chats still showed no match for the trial. There was no current operator readback or trial turn. Prepared two local, unchecked-out refs in the disposable repository, `refs/heads/agent-harness/lab-accept-a` and `refs/heads/agent-harness/lab-accept-b`, both at `a4599296c4f4f404a5643fc611ca33112c6d89dd`. The trial still has one registered checkout and neither ref contains worker output. Candidate criteria use exact ASCII bytes with no BOM or newline. A: `lane-a.txt`, `harness-desktop-a`, SHA-256 `0b1db5858d3c9266641c913f9d7d1cc0dc6048a02ee408055f29a7b69df662b7`. B: `lane-b.txt`, `harness-desktop-b`, SHA-256 `520b93a5d8bf9d6075770fb1dd53502b5e66b48dcef097bcdf46156c15e90a80`. Successor: `successor.txt`, `harness-desktop-successor`, SHA-256 `d502a0d7c4a101c890ace381df1e43542336a31bf9ee9d324fe70a73620e2555`.

Source reconciliation found a separate implementation dependency before staggered acceptance can pass. Two workers pinned to the same base cannot promote in sequence on one target: `preservedIntegrationInput` requires the workspace base to equal the current target base. The two refs avoid the Git collision, but the current grant pins only one target. Changing grants while B is active is not a validated workaround because fresh retirement of an ordinary Git writer requires its original grant. Keep both refs as inert setup. Do not dispatch the trial on the assumption that target rotation will carry B through retirement. A bounded same-grant remedy is to verify and promote a fresh integration candidate combining B's preserved output with the current descendant target, with an explicit original-base ancestry check and existing promotion freshness fence. The alternative is explicitly delegating both independent targets under one grant. Neither path has yet been implemented or verified.

### Staggered integration after the target moves

The coordinator can now discover preserved inputs whose workspaces were pinned to another base. That inventory reports ancestry as unverified. For a single input, preparation requires the current target and preserved worker revision to descend from the same exact recorded workspace base. It rejects an already-integrated input and uses a three-way merge from that base. The combined revision has the current target as first parent and the preserved worker revision as second. It remains subject to fresh verification, operator promotion and the existing ref locks for acceptance. Two-workspace candidates retain their original same-base requirement.

The Windows regression exercised the advanced-target path with a simulated prior promotion and fixture handoff. The installed Codex verifier checked the combined exact revision before operator-promotion fixture and scoped MCP acceptance. The accepted candidate was `dc92a755-1f21-418f-8f4d-723598c715fc`, revision `1428dd783202afeaf8127fcba2908723f6ce2f11`, verification `d2d2c1d4-7ae1-4c65-b46f-c2f7e0968699`, acceptance evidence `bba80de8-702d-48d9-a111-bae2ec55317e`. The dependent became ready. The test retained the prior file and rejected acceptance after target drift. Independent source review found the missing inventory route, which is covered by the MCP discovery regression. No connected Desktop enrollment or attempts were observed. This unblocks using the same target and grant for both planned lanes. [Runtime trace](../../lab/codex-native-validation-20261209/staggered-integration.log)
The disposable Desktop MCP binary was rebuilt in place before enrollment. SHA-256: `c42e73b97b9cfbb7bfa7ce49b468710e5cb901d8660f170a2cb6af2cac948e82`. Use `refs/heads/agent-harness/lab-accept-a` for the connected staggered trial. The spare B ref remains at baseline and is outside workflow use.

### Connected activation preflight after staggered integration

The installed unsigned Windows Codex verifier passed the advanced-target regression on pushed implementation `a254653` in 15.07 seconds. Candidate `fba429a0-7ea8-4bce-9da7-e2f48db2a184`, revision `524ff7413d510fd7d3b55778fa3a9cb428a88b53`, verifier evidence `c6746f71-7b5a-41d5-9b38-7ba5edac7fa7`, acceptance `34bab3db-e4d6-4c0c-a986-f8a7b16ae712`, dependent `85149d3b-7162-481b-aca1-c08891caea9e` released. Fixture writer and simulated prior promotion remain explicit. The preceding full suite passed, with the later discovery change covered by the focused MCP, command and store suites. [Trace](../../lab/codex-native-validation-20261209/staggered-integration-pushed.log)

Ran the installed trial binary's `activate preflight` against the exact isolated project and confirmed correct project, state and artifact roots. Recorded rollback ownership for the disposable operator and the exact-project pause and reconciliation procedure via `activate rollback-authority`. Readback advanced that check from FAIL to PASS. Activation remains MANUAL, and enrollment is absent. Native delivery and scheduler capability remain UNKNOWN. The actual activation gate also requires the one-shot scheduler and task-canary evidence before issuing a dispatch grant. The recurring scheduler gate is separate. The signed-in reviewer preflight and fixture activation cannot supply the missing trial enrollment, hook observation or canary receipts. The next externally dependent action remains the requested Desktop readback. No scheduler jobs, assignments, or native turns were started.

### Project-local native observation prepared

The trial was still absent from the Desktop connector's recent Codex chats. Prepared its project-local `.codex/hooks.json` and a fixed-path `observe-desktop-prompt.ps1` beside the disposable checkout. They observe only `UserPromptSubmit` and pass bounded input to the existing metadata-only observer with the exact trial project and database. The bridge emits only the native continue response and captures no raw payload. It requires normal Desktop hook trust. A Windows PowerShell smoke check returned the native continue response. An exact synthetic UUID sent to the actual observation CLI was rejected because it was unenrolled. No synthetic event constitutes native activation evidence.

Bridge SHA-256 `12aaa685649ff23fa0cd31081c8d3728c0a1151c9fa7e9f171cb41c68f62c10b`. Hook declaration SHA-256 `97ebd7a8d5ec9fd1aac5cb7c70f85d64dd70d45e5341f61e8e0e3e123389a90e`. Both files are scoped to the ignored local trial. After native MCP readback and enrollment, run one ordinary prompt in the initial enrolled project chat with the hook approved, then verify its real observation before requesting activation. The hook observation and the one-shot scheduler and task canaries remain open.

### Pinned trial verifier prepared

The Desktop trial still had no matching recent chat. Prepared the ignored local `lab/desktop-productive-trial-20261210/integration-recipe.json` and a dedicated empty verifier snapshot parent. Recipe SHA-256 `2e93bf8fc5a0dd2e6f6866fb8213d413904efd1c22a43dacf36d5469dd4ddeda`. It pins the installed Codex executable, Windows PowerShell executable, and inline read-only check. The check requires the exact A bytes in every promoted candidate, validates B and the successor when present, and refuses a successor without B. The integration acceptance gate separately requires the exact captured file for the selected producer in the promoted candidate. Keep both gates when running B and the successor. Do not rely on the recipe alone to prove their presence.

Ran the verifier command on explicit disposable filesystem fixtures. Missing A and corrupted B returned the semantic failure exit 7. A alone, A plus B, and A plus B plus successor returned 0. The temporary fixture directory was removed. This checks the recipe logic only. No native verification run, operator delegation, promotion, approval or work dispatch occurred. Use the exact recipe with the existing integration delegation after connected activation.

### Connected chat enrollment approved

Desktop chat `Check project status` (`01a2605f-f677-7871-b053-301eec02aceb`) completed the exact `agent_harness.project_status` MCP call without shell activity. The operator supplied the matching project ID and MANUAL activation mode. After explicit operator approval, the enrollment became APPROVED. Scoped planning grant 1 reserved mission `7440050e-888b-4e37-9cef-be33caf1f1b4`, ceiling three, with workspace `local/AgentHarness/instances/project/coordinator-1` under the disposable trial root. No productive grant was issued. Activation preflight now passes enrollment and rollback; the real native observation and scheduler readiness remain unknown. Keep the initial project chat as the hook and activation identity. Use the delegated workspace for mission planning only after its supported MCP readback.

### Native hook verified; isolated scheduler canary canceled after failure

After operator trust, enrolled Desktop turn `01a26069-362a-7702-a854-523ce4814bdd` completed `project_status`. The installed `activate evidence` advanced native delivery and read-only scheduler health to PASS at manifest revision 4. Preflight returned ready. Started one bounded scheduler canary `sch_060d353d5365431884c6` under the trial-specific scheduler root. Windows Task Scheduler recorded its exact launch at 06:44:36 PST with exit 2 and no next run. Its action passed the isolated DataRoot, but the scheduler record remained registered/not_due with no transport attempt and the enrolled Desktop chat showed no corresponding turn. The installed scheduler checks DataRoot against its process's LOCALAPPDATA; the scheduled child uses its ordinary environment, which does not admit the process-local trial root. This is the leading source-based diagnosis; task stderr was unavailable.

Canceled only that exact registration at revision 1. Scheduler readback returned canceled and Windows confirmed the exact OS task absent. Manifest retains the canceled canary reference and is in CANARY mode, unverified. Current start rejects another unresolved manifest registration, so a supported terminal-cancellation recovery is needed before retry. An isolated scheduler namespace under the scheduler's normal root also needs a supported exact route from Harness. No task canary, recurring schedule, productive worker dispatch or activation was credited. No pre-existing job was changed.

### Canceled activation canary reconciled

The new `activate canary-reconcile-canceled --confirm` operation rechecks the approved coordinator under the activation lock and reads the exact scheduler registration. It will clear only an unverified wake with no task-canary history, after confirmed terminal cancellation. It cannot start a new schedule or add verification evidence. The regression rejects a wrong registration ID, uncertain cancellation, and task-canary history.

The rebuilt trial binary applied that operation to `sch_060d353d5365431884c6`. The real scheduler returned canceled for revision 1. The manifest advanced to revision 6, returned to MANUAL, and retained the verified native and scheduler capability observations. The scheduler's canceled record remains the external audit. The next operation needs a namespace under the inherited scheduler account's normal scheduler root that is explicitly selected and scoped to this trial. No replacement canary was registered.
Independent review found two compatibility gaps. Recovery now preserves PAUSED and clears only stale evidence from a prior canary. Starting a fresh canary clears prior-cycle evidence. Regression coverage checks both paths and refuses evidence for the exact current registration.

### Isolated scheduler route delivered a connected Desktop wake

Added explicit `activate canary-start --project-scheduler-namespace`. The adapter resolves Windows Local App Data through the Known Folder API and passes one fixed project-specific DataRoot to the installed scheduler. Harness keeps its separate lab database. Only the scheduler subprocess receives the corresponding Local App Data environment. Recovery, verification and replacement inspect the recorded route. Independent review found a stale pre-lock route on replacement and a retry hazard if registration completed without a recorded response. The final patch reads the route from the locked manifest and pins a project namespace before submission. An unknown result fences retry and replacement pending reconciliation. Moving the Windows profile's Known Folder can make old project records unavailable; the adapter does not search unrelated roots.

The installed isolated attempt `sch_7f5a1abefe144aa3a1f1` produced queue `01a2606f-26e2-7ab2-bf5b-58787d36fc41`. The scheduler still reported `completed_unknown/turn_start_unknown`, but independent Desktop readback matched the full fixed directive, project, coordinator and trigger `activation-canary-7` in completed turn `01a2606f-3fec-73e0-86fe-8aa3b6036e20`. The chat treated it as informational, gave stale MANUAL status and emitted no required activation marker. No canary verification was recorded. No task canary or productive dispatch occurred. Preserve the exact attempt and request operator readback/confirmation of the delivered wake and required success marker rather than retrying submission. Focused activation and scheduler tests, vet and build passed.

### Activation wake now requests the evidence it needs

Rechecked the original Desktop canary. It still has no follow-up marker or fresh status readback. The fixed one-shot activation directive previously requested only generic reconciliation, which left the chat to infer which readback to perform. The adapter now requests one `project_status` call and the required marker only when the project matches and the mode is CANARY. The no-dispatch directive remains, and recurring wake text remains unchanged. Regression, focused scheduler and activation suites, vet and the disposable build passed. The new directive applies to future registrations; it does not change the pending wake. Continue the exact already-delivered wake using the previously requested Desktop readback before issuing a task canary.

### Project canary verification checks transport correlation

Project-namespaced activation verification now requires the exact scheduler ID, the enrolled coordinator as scheduler target, and a native queue identifier in terminal scheduler readback. It rejects registered-only and mismatched records even when marker text is supplied. The operator-observed Desktop marker remains a separate gate. Legacy activation keeps its existing contract. Focused scheduler and activation tests, vet and the disposable build passed. The enrolled Desktop chat still has the original delivered wake and no follow-up marker. No duplicate wake or task canary was sent.
Full Windows verification at `46ad2bd` passed `go test ./...`, `go vet ./...` and `go mod verify`. The final Developer Desktop readback still showed only the completed original wake. No follow-up marker, task canary or worker dispatch occurred. [Regression trace](../../lab/codex-native-validation-20261209/project-canary-regression.log)

### Both connected activation canaries passed

Under standing testing authorization, sent one read-only follow-up via the Codex app connector to the enrolled `Check project status` chat. Turn `01a2607d-41f2-78b0-8b76-700602e5dafd` called `project_status` and returned `AGENT_HARNESS_CANARY_OK` with CANARY mode and matching project. Harness verified the original schedule `sch_7f5a1abefe144aa3a1f1` and correlated its scheduler receipt. No duplicate scheduler wake was issued.

Then the fixed task canary submitted queue `01a2607d-9233-7f41-b43c-04db1a3a18d9` and outbox `309322af-05a7-4329-ac16-98d0915e19aa`. Desktop turn `01a2607d-97d3-7390-af09-62d6fe4381c2` called `reconcile_get` and returned `AGENT_HARNESS_TASK_CANARY_OK`, with no ready work. Harness accepted the correlated marker and transitioned to ACTIVE at manifest revision 11. Grant 1 remains planning-only and no productive worker was provisioned or dispatched. The delegated coordinator folder still needs to be opened in Desktop with its project-local MCP declaration before connected planning.

### Private worker runtime staged for the connected trial

Prepared the trial-only worker launcher (SHA-256 `a95ed49625e1d97de335ef558561237ffe98566b38cb786038a26225d66b8a99`) against the already authorized isolated profile. The launcher binds the ACTIVE trial manifest and exact project database, restricts the worker MCP declaration to delivery status and native handoff, and uses MXC with on-request user approval and network access disabled for workspace writes. Started the official App Server on local `lab/desktop-productive-trial-20261210/ipc/a.sock` under an owner-only ACL. The exact socket accepted a local connection. The supervised shell handle was 14290 at startup. Recheck that handle and the endpoint before relying on it. Socket reachability does not establish native workspace sandbox policy, catalog startup, or approval presentation for a particular worker.

The Desktop connector still showed only the original project chat and no chat under the delegated coordinator workspace. Planning grant 1 remains in place and no worker, assignment, turn, or approval request was created. Continue in the delegated Desktop workspace after its project-local MCP trust review. Establish actual worker approval visibility before dispatching productive work.

### Delegated coordinator context verified locally before Desktop connection

The private socket remained reachable. A read-only stdio call from the exact `coordinator-1` directory returned project `97293a0b-bc30-4a3a-9a0e-4bd96fb404c6`, reserved mission `7440050e-888b-4e37-9cef-be33caf1f1b4`, grant 1, `PENDING_INITIALIZATION`, and capacity ceiling three. Generic mutations and dispatch were unavailable. This establishes workspace and database binding only. Desktop still listed no project or chat for the delegated directory. Once the operator opens that folder and reviews its project-local MCP prompt, use the connected chat to initialize the objective and prepare the planning controls. No worker or assignment was created.

### Connected delegated coordinator MCP readback

On 2026-12-10, Codex Desktop listed `Validate MCP trust prompt` (`01a2608a-25fb-73b1-ab84-205dae380142`) at the exact delegated `coordinator-1` workspace. One read-only `agent_harness_control.coordinator_context({})` call in that chat returned project `97293a0b-bc30-4a3a-9a0e-4bd96fb404c6`, reserved mission `7440050e-888b-4e37-9cef-be33caf1f1b4`, grant 1, and ceiling three. The mission remained `PENDING_INITIALIZATION`. Generic mutations, native assignments and dispatch were unavailable. The native Desktop connection is verified. Operator-visible trust dialog presentation and the operator's choice remain unobserved.

Source checkpoint `8e597fc`. The installed Codex executable reported `0.174.0-alpha.17` with `--version`. The configured trial executable's SHA-256 was `aa9ae63d0340f0cd421fc566efa1fe14d94e3de4c7194e4503ff6fa47c354331`. The check used one scoped MCP read, one recent-chat lookup and read-only local checks. It created no trial resources. Obtain the operator's direct observation if trust dialog coverage is required. Worker approval visibility remains a separate open gate.

### Connected mission initialized and productive grant issued

The operator reported the project-local MCP connection in Desktop settings and no trust dialog. The connected chat `Validate MCP trust prompt` initialized mission `7440050e-888b-4e37-9cef-be33caf1f1b4` and created Lane A `3083641a-daeb-4047-812a-48dad4e3fc19` and Lane B `d446277b-360e-4f43-8eff-49208b1440f1` through scoped MCP in turn `01a2608c-382a-7622-bdd2-739075f4fdf4`. Readback showed ACTIVE, version 2, with no tasks.

Under standing testing authorization, the trial rotated to grant 2 for the exact same mission, with six allocations, concurrency ceiling three, the existing private runtime, and scoped managed writers, snapshot reviewers, capture, local integration and cleanup. The first grant attempt rejected the multiline recipe before issuance. The bounded single-line recipe kept the same checks and was accepted with SHA-256 `20f44e4c4c1c09f00131c418f884cc7c2953f3c659c5d8a872dbe29f5a8eef03`. Grant 2 exposes a new `coordinator-2` workspace. No tasks or workers were created. Connect that workspace in Desktop and verify the new tools, then confirm native worker approval visibility before starting productive work.

### Connected coordinator-2 MCP readback

On 2026-12-10, Codex Desktop listed `Validate agent-harness MCP connection` (`01a2608e-ac10-7712-9220-367031ac8f2a`) at the exact `coordinator-2` workspace. In that chat, `agent_harness_control.coordinator_context({})` and `agent_harness_control.project_status({})` both returned project `97293a0b-bc30-4a3a-9a0e-4bd96fb404c6` and active mission `7440050e-888b-4e37-9cef-be33caf1f1b4` at mission version 2. Coordinator context reported grant 2, a mission concurrency ceiling of 3, and 0 of 6 worker allocations used. It reported native dispatch, managed workspaces, snapshot review, integration and cleanup as delegated. The readbacks establish the connected scope and grant metadata. Native worker approval and the productive lifecycle remain unverified by this check.

Source checkpoint `9b8639a`. Installed Codex CLI reported `0.174.0-alpha.17`. Two scoped MCP reads, one matched Desktop chat lookup and read-only local checks created no trial resources or cleanup obligations. Confirm native worker approval visibility before productive dispatch. [R-153](RESEARCH.md)

The delegated chat received the bounded setup request in turn `01a26091-9f17-7000-8e19-5c13cdc83318`. It completed without invoking MCP and asked for the human operator to confirm the scope directly in that chat. This is a chat-level authorization boundary. No team definitions, tasks, worktrees, native workers, or dispatches were created by that turn. Reuse the existing prompt after direct operator confirmation; it permits setup only and preserves the separate worker approval visibility check before dispatch.

### Grant 2 exact verifier smoke check

While the connected setup request awaits direct operator confirmation, validated the exact grant 2 recipe executable and literal inline argument against disposable files. Missing A and corrupted B failed with exit 7. Correct A and correct A+B passed. The fixture was removed. The installed client also accepted the private Unix endpoint and exact-session resume syntax in help mode. It has not yet attached to a writer because the grant 2 chat has not created one. The trial still has one registered repository checkout.

### Verified task canary releases assignment capacity

While the connected setup still awaited direct operator confirmation, scoped status showed one live assignment. It was the read-only task canary, not productive work. The original marker verification had left the task ASSIGNED and its directive unresolved. The verification path now closes the exact reserved canary task, claim and receipt in a transaction, retains a dedicated operator-confirmed event, and uses bounded directive binding validation. The general acceptance view does not attribute ordinary acceptance evidence to this specialized event. Review caught a risk of closing a canary mission that later acquired other work. The revised path releases dependents and completes only an isolated canary mission after the existing completion blocker checks.

Replayed the already observed Desktop marker for the exact prior task and queue through the installed disposable binary. The verified task became ACCEPTED and live assignment count fell from one to zero, with activation still ACTIVE. No native send was made. The final build replayed the terminal closeout successfully. Focused canary tests and vet passed. The separate direct operator confirmation in the connected coordinator chat remains pending.

### Connected Desktop provisioned both paused writers

Independently read the operator-authorized setup turn `01a26106-4cee-76b2-a70c-eb65b0c1af20` in coordinator-2. Its scoped MCP calls published and instantiated both lane definitions, prepared both worktrees, provisioned both writers, and queried their status and native assignments. The operator reported both tasks READY at version 1 and both writers idle with paused Goals. Local Git confirmed precisely two new locked detached worktrees at the original baseline and the private socket remained reachable.

| Lane | Task | Native reservation | Native thread | Workspace |
|---|---|---|---|---|
| A | 4a19b8d9-e66a-42bc-9284-662d3276e42a | 0d69ff26-75a3-4464-96ec-03c2b09d16ed | 01a26106-ff01-7ee3-bcd6-6f6636f460d2 | c5f4053e-e2fa-4508-8f21-d653337fada3 |
| B | 6e650521-19ce-436f-a762-0a5639a04598 | 06b578fb-1721-4902-9c14-8a10c5f0be19 | 01a26107-1a04-7fe0-bc1e-e29593b78562 | 810e983b-5a71-4330-bc41-29f5d7818e58 |

Launched the official client with the exact A thread and private socket in Windows Terminal. The title `Agent Harness trial writer A` became visible to the process inventory, but no matching Codex process remained observable. The exact attachment and prompt visibility are unconfirmed. Preserve both paused writers and resolve the terminal attachment before dispatch. No task was queued.

### Concurrent dispatch refused a native sandbox mismatch

The directly authorized coordinator turn `01a2610f-d7c7-79d3-a878-3b1f9eed9ba4` attempted `trial-concurrent-dispatch-v1` once. Both lanes returned WAIT, no queue receipt, and no assignment. The exact worker reservations still read idle, persistent, and paused. A temporary installed-runtime probe called the same managed dispatch preflight for both threads and observed `workspace_write_resume_policy_mismatch`. Filtered App Server readback showed the expected thread IDs and worktree CWDs, on-request/user approval, but `readOnly` sandbox for both. Explicit workspace-write parameters on a resume of these already-loaded threads also returned readOnly. No turn, filesystem write, or approval was initiated. The temporary probe source was removed.

Harness now reports `NATIVE_WORKSPACE_WRITE_POLICY_MISMATCH` for this known failure. Activation and nativecontrol tests and vet passed. The attached terminal clients were started without remote permission overrides after Codex rejected them. It remains unverified whether initial App Server workspace-write defaults or attachment order are decisive. Next reconcile the attached clients, then test the supported runtime configuration while retaining the two task and workspace bindings. Do not reuse the terminal WAIT request as a new dispatch after a route repair.

### Workspace-write attachment probe

At `f930725`, tested installed Codex `0.174.0-alpha.17` on two disposable, unsigned App Servers. The comparison pinned MXC, no workspace network, excluded temporary roots, and on-request/user approval. One server used a read-only default and the other explicitly used a workspace-write default. For each, Harness provisioned one paused workspace writer, a separate client sent the supported no-overrides `thread/resume`, and the production writable guard rechecked that exact thread. Both returned the expected workspace-write policy and passed the production recheck. The probe exited successfully in 1.18 seconds. It submitted no turn and removed its disposable profiles and sockets.

This rules out the default alone as a sufficient explanation for the connected trial. The probe used an App Server client at the protocol boundary, so it does not establish official Terminal behavior. Both real trial writers and worktrees remain preserved. The next comparison is to close only their Terminal clients while leaving the exact App Server and paused Goals running, then repeat the managed policy check before reattaching. Do not restart the trial server or start another batch based on this probe.

### Existing writers recovered after native unload

Both exact writers still failed the managed policy check immediately after closing their idle terminal clients. Kept the original App Server, paused Goals and worktrees. Read native status until both threads became notLoaded, then resumed each exact thread with its bound worktree CWD, workspace-write sandbox, on-request approval and user reviewer. App Server returned workspaceWrite with the exact restricted policy for each. The production guard also passed after official native clients reattached. No task turn ran. The previous v1 dispatch remains a recorded WAIT with no effects.

Coordinator-2 turn `01a2611a-711a-71d1-a1d3-478106a26369` declined the relayed retry and requested direct operator authorization for v2 in that chat. It did not call MCP or queue work. Recheck the exact managed policies before the next bounded dispatch and keep both original writer bindings.

### Connected Desktop dispatched both recovered writers

Directly authorized Desktop turn `01a2611a-f476-77e3-af45-42bc7b6c98e1` used one `trial-concurrent-dispatch-v2` capacity-two call. Both native turns overlapped and produced the expected file digests independently confirmed on disk: A `0b1db5858d3c9266641c913f9d7d1cc0dc6048a02ee408055f29a7b69df662b7`, B `520b93a5d8bf9d6075770fb1dd53502b5e66b48dcef097bcdf46156c15e90a80`. Both original worktrees and paused goals remained bound.

| Lane | Assignment | Queue | Native turn |
|---|---|---|---|
| A | 5cee081c-e8b5-4abe-a5ee-2f1587c874a8 | 01a2611b-28f3-7353-bb11-b6381d7348f7 | 01a2611b-28f4-7cb0-9961-d24a6c75201b |
| B | 37785cc3-a46c-4d47-bb9d-4f8c06570f9f | 01a2611b-2a11-7103-9071-2d701f926683 | 01a2611b-2a12-71a3-90a8-34f3fa5c2ce0 |

At 09:58:43 PST, scoped inventory showed both exact turns in progress and WAITING_ON_APPROVAL. Both deliveries were still SUBMITTED_UNKNOWN. The operator was asked to review only Lane A in its native client, approve the handoff if the prompt matches, and leave Lane B waiting for the staggered review and cleanup demonstration. Exact prompt contents and operator decision remain unconfirmed. No second dispatch was attempted.

### Lane A handoff recovered without dispatching a new assignment

Lane A's original turn ended idle. Native item readback showed a successful delivery-status read, failed native handoff for an empty required argument, and a worker report that receipt_digest was missing. The worker had committed the one correct file in `95e493ee673f68a0fa89b271b55584ddeaa0e60c`. Verified the single parent, clean workspace and sole changed path, and created the exact local recovery ref `refs/agent-harness/trial-recovery/lane-a-native-commit`. The normal capture path still requires the pinned detached base, so preserve both the recovery ref and the original worktree until that separate custody issue is resolved.

The exact worker delivery read now returns a stable SHA-256 receipt digest derived from the recorded assignment and queue binding. It appears only after queue acknowledgement and authenticates neither the worker nor the artifact. Focused directive and native handoff regressions and vet passed. Under the operator's direct coordination authorization, sent one follow-up to Lane A on the private socket with the exact calculated receipt digest and the original queue ID, explicitly forbidding edits or new commits. Follow-up queue `01a26123-4aca-7913-9337-fa72f4124fc1` started native turn `01a26123-4acb-7610-a804-62852d0ccc5d` while preserving original assignment and receipt. Lane B remained waiting on its original turn. No new assignment was dispatched.

### Preserve an exact commit produced by a native writer

Capture can preserve the exact detached worker commit after handoff. Candidate verification checks its raw parent, single authorized checkout-safe path, file mode and SHA-256. Cleanup still requires the captured and accepted ref and archived writer. It additionally checks the current index, working files and Git metadata against the exact preserved revision. The narrow metadata allowance covers one reflog transition and a commit-message file that matches the preserved commit. Unexpected files still prevent removal.

Windows Git and SQLite regression coverage exercises capture and restart-safe replay of both working-file and detached-commit handoffs. It rejects a new executable artifact, confirms the exact detached commit is preserved, and checks that the same worktree stays ineligible for cleanup without capture or with unpreserved files. The test uses fixture handoffs. Independently reviewed the source and added the path, mode and ancestry checks identified in review.

Scoped installed-runtime readback at 10:10:52 PST still showed both writer turns `WAITING_ON_APPROVAL` and both original deliveries `SUBMITTED_UNKNOWN`. Both worktree hashes remained unchanged. Lane A's local recovery ref is preserved. Connected native handoff, review, acceptance, writer archive, cleanup and successor execution remain open.

At `760cfe3`, `go test ./...` and `go vet ./cmd/agent-harness` passed on Windows with Go `1.27.4` and Git `2.52.0.windows.1`. The new binary bound to the existing grant for readback and independently confirmed both pending approvals again at 10:14:08 PST. A separate anonymous installed-Codex probe then used a fixture detached commit and handoff, captured exact revision `269b79be50487cff1a9de1aa31a7a23ead32a58a` through delegated MCP, recovered interrupted capture and archive bookkeeping, confirmed physical directory and Git registration removal, and read the accepted bytes from the preserved ref. `TestProductiveHarnessTask` passed in 23.518 seconds using `AGENT_HARNESS_PRODUCTIVE_MCP_PREFLIGHT=anonymous`, `AGENT_HARNESS_PRODUCTIVE_MCP_RECOVERY=workspace-writers`, `AGENT_HARNESS_MXC_RETIREMENT_PROBE=1` and `AGENT_HARNESS_MXC_PRESERVED_CLEANUP_PROBE=1`. It used no model inference, approval response or human intervention.

At 10:19:30 PST, scoped readback again observed both assignments waiting at the same native turns. Under the operator's explicit permission to coordinate with the Desktop chat, one read-only app-routed follow-up asked the coordinator to read `coordinator_native_assignments` and `coordinator_context`. Turn `01a26130-7ff7-7c83-a43b-8ebfff69c954` declined the relayed read and asked for operator confirmation in that chat. It made no MCP call. Use the fresh private-runtime readback for current status. No approval response, redispatch or handoff was attempted.

The extended cleanup fixture alternates working files and exact detached commits. Its first run confirmed 80 removals before the 15-minute Go test timeout interrupted the remainder. The final residual audit did not execute. The timeout left one worktree and the unrelated control worktree in the exact test-owned temp root `TestWorkspaceGitPreservedEndurance1020152093`. Command execution policy rejected the attempted removal of that root. A fresh run uses a separate temporary root and a 40-minute test timeout.

The fresh run at `ea220e0` passed all 100 lifecycles, including 50 working-file and 50 detached-commit captures, in 19m44.166s with `AGENT_HARNESS_WORKSPACE_PRESERVED_ENDURANCE=1` and `go test ./cmd/agent-harness -run '^TestWorkspaceGitPreservedEndurance$' -count=1 -v -timeout 40m`. It verified all 100 candidate refs and exact bytes after removal, no unexplained worktree directories or registrations in the new fixture, and no changes to the unrelated checkout, primary index or user refs. Mean preparation, evidence and preservation, and retirement took 761ms, 4.162s and 6.269s. Runtime handoff and archive were fixtures. At 10:48:15 PST, both live trial assignments still showed `WAITING_ON_APPROVAL` with `SUBMITTED_UNKNOWN`. Lane A's exact follow-up is the first missing transition. Keep both attached native clients and preserve both assignments until the operator can review Lane A's native prompt.

### Derive an omitted native receipt during handoff

The initial Lane A failure showed that a missing digest could consume an approved attempt even when assignment and queue were known. `task_complete_native_handoff` now derives an omitted `receipt_digest` from the same project, job, assignment, generation, session, outbox and queue values used by `task_delivery_status`. The store still requires exact match against the persisted submission before any handoff or replay. The evidence digest stays separate, explicit legacy receipts still work, and the tool still records a `CLAIM` subject to independent acceptance and the existing native approval policy.

`TestNativeHandoffToolKeepsEvidenceAtClaim` exercises omitted receipt, matching explicit replay, changed checkpoint rejection, and rejection of a foreign queue, generation or binding. Independent source review found no blocking issues. With Windows Codex `0.174.0-alpha.17`, the anonymous `TestProductiveHarnessTask` probe used `AGENT_HARNESS_PRODUCTIVE_MCP_PREFLIGHT=anonymous` and `AGENT_HARNESS_PRODUCTIVE_MCP_RECOVERY=artifact-continuation`. It recorded queue `01a2614b-3027-7a30-a2e7-73e4230cac4d`, checkpoint `a9a1a689-8625-44b5-a0e2-0c1102273aaf` and claim `b27e389e-4788-46a2-8985-475b78502023` without a submitted receipt digest. It replayed the same handoff with the advertised digest after fixture acceptance and returned the original IDs. The probe passed in 3.462 seconds without a model turn or an operator approval.

The live trial still has two assigned tasks and no artifact handoffs. Scoped reads confirmed grant 2 can capture a workspace, provision a snapshot reviewer, run the integration check, accept an operator-promoted revision and clean an accepted workspace after archive. The current integration target `refs/heads/agent-harness/lab-accept-a` is still at `a4599296c4f4f404a5643fc611ca33112c6d89dd`. The recipe hash matches the grant, both executable hashes match the recipe, and the verification snapshot root exists. Lane A's recovery ref still resolves to `95e493ee673f68a0fa89b271b55584ddeaa0e60c`.

Resume by reading the live handoffs through `coordinator_context` after the operator acts on Lane A's native prompt. Use only the observed current task version. Capture A's original workspace and compare the returned revision to the protected recovery ref. Prepare a snapshot from that capture for independent review. Use the single-workspace integration path for A, hold the promotion for the operator, then accept and retire the exact writer with cleanup. Before proceeding on B, confirm A's directory and registration are absent, its preserved bytes are recoverable, and B still owns its original assignment. B's single-workspace integration can target A's promoted descendant of their common base, subject to fresh verification. Both native requests remain in their original clients. The optional receipt change is available on a fresh process and was deliberately left out of the active trial process.

### Validate independent review in the writer's named workstream

The installed anonymous `TestProductiveHarnessTask` snapshot probe now puts the actual fixture task and worktree in a named workstream, like each live lane. It rejected an ungrouped review task before reserving the snapshot, then dispatched the same-workstream reviewer from the exact detached capture `500ee56646f3abea5e3b7de1d741445574907429`. Snapshot `df8c6750-e1e6-4992-9f98-2571c1f144a7` and the native assignment context matched the artifact SHA-256. The probe recovered the submitted fixture report, attested to the exact snapshot revision with a distinct reviewer identity, observed native archive, and confirmed physical removal after interrupted finalization. Review evidence `6b4b476f-fe19-431e-b47a-4d71c57ee7bc` remained readable. The run passed in 18.822 seconds with `AGENT_HARNESS_SNAPSHOT_REVIEWER_POLICY_PROBE=capture`, anonymous `workspace-writers` preflight, and both retirement and preserved-cleanup flags. Handoff and attestation were fixtures. No signed-in review was run.

Live `project_status` showed two occupied slots against limit 2 at policy version 1. The writer still counts against that limit after handoff. Under the current ceiling of three, raise the limit to three using the current policy version before reconciling A's snapshot reviewer. Admit that reviewer in A's workstream without a prerequisite on A's acceptance, since the review must precede acceptance. Keep B's original assignment in place. Both native turns still waited for approval during readback.
