# Private-alpha source integration

## Candidate inputs and resolution

- Owner main `3bcf165d8741daf55d28f0b033c0ac83b2884732`, PR #1 merged from `6f2add587683971c5933ca7a00ccafee38e946ae`.
- Implementation `9b16b2cd39b3d323d418d5f285a9e6ddb3c2bc3a` (`codex/profile-execution`), newer than the previous review `1b48bd5`.
- Common ancestor and pre-respec migration seed `aff6162bebb4b6f2f04224f498f7e67b5e287130`.
- Integration created from owner main in a separate direct Git worktree. README was the only merge conflict. Retained PR #1 quickstart, documentation structure, Creecy.me links and details; updated capabilities and expressly scoped readiness. No installed executable, live database, runtime configuration, local main or implementation checkout changed by integration.
- Added focused migration rollback correction (AH-ESC-022) and hostile-review actual scoped refusal regression. Added current alpha evaluation record and independently reviewed future eligibility proposal. Disposable guard, legacy path, zero IDAG bindings and disabled approval responses remain in force.

## Windows gates

Go 1.27.4 Windows amd64. Uncached `go test -mod=readonly -count=1 ./...` with direct short TEMP/TMP `C:\dev\ah-t-88e93b` passed after both corrective tests (cmd 121.217s, activation 6.621s, core 0.031s, MCP 9.159s, nativecontrol 0.243s, nativequeue 0.084s, observe 0.044s, scheduler 0.056s, store 24.781s; IDAG has no standalone test files). `go vet -mod=readonly ./...` (`C:\dev\ah-v-5382f3`) and `go build -mod=readonly ./...` (`C:\dev\ah-b-e9fdac`) passed. Built a separate trimpath local executable and `doctor` returned manual mode, no network listener. Focused hostile actual stored-review read and unauthorized mutation test passed. No fixture cleanup failure was observed in these gates. Windows opt-in installed native probes not selected in the ordinary suite; connected trial evidence is separate. Prior hosted profile-tip run [50869435317](https://github.com/rcreecy/agent-harness/actions/runs/50869435317) passed. Draft [PR #2](https://github.com/rcreecy/agent-harness/pull/2) ran both hosted Windows checks on integration head `d977347f612084bab73bf9196cdb69e5ccd5ba99`. [Push run 50872611929](https://github.com/rcreecy/agent-harness/actions/runs/50872611929) and [PR run 50872691221](https://github.com/rcreecy/agent-harness/actions/runs/50872691221) passed Test, Vet and Build. GitHub reported CLEAN merge state. Owner merge remains pending.

```powershell
$env:TEMP = 'C:\dev\ah-t-88e93b'
$env:TMP = $env:TEMP
go test -mod=readonly -count=1 ./...
go vet -mod=readonly ./...
go build -mod=readonly ./...
```

Use a new direct empty short TEMP for each repeat. Do not change global TEMP settings. Dispose only the run's own validated fixture paths after evidence retention and process quiescence.

## Copy migration and rollback

A separate independently executed test archived baseline `aff6162bebb4b6f2f04224f498f7e67b5e287130` to an isolated temporary directory. It used `internal/store/respec_upgrade_test.go` as the explicit baseline seed driver and built/tested the **actual baseline source**, not an emulation of its schema. On the archived source, `AGENT_HARNESS_RESPEC_SEED=<direct isolated seed.db>` and `go test -mod=readonly -count=1 ./internal/store -run '^TestRespecUpgradeFromBaseline$' -v` generated the fixture (synthetic native receipts). Seed SHA-256 `9fea8776ed863753fe1b9da5971a33b38b9e85bddfc8d6928a1ebe25747d6be0`, expected JSON SHA-256 `480d5df1665adcb9f089586bb81a1ea6e249000d87d3690e31b0663d3c6a3450`. On the integrated source, `AGENT_HARNESS_RESPEC_VERIFY=<same untouched seed.db>` and the following executed on copies:

```powershell
go test -mod=readonly -count=1 ./internal/store -run 'TestRespecUpgradeFromBaseline|TestRespecMigrationFailureRollback|TestBackupAndRestoreVerifyIntegrityAndRefuseOverwrite|TestRestoreDoesNotPublishBeforePauseSucceeds|TestRestoredHandoffRetainsCustodyThroughResume' -v
```

Baseline upgrade and repeated open retained the exact fixture grant, profile pin, original reviewer snapshot/assignment, writer worktree/assignment, native outboxes/receipts and pending evidence; competing reservations remained denied. On a separate pre-respec seed copy a later governance DDL collision caused the uncorrected migration to fail while committing initial schema. The corrected `BEGIN IMMEDIATE` now encloses all initial schema and subsequent DDL/backfill operations, and injected rollback compares the entire logical schema before/after. Journal mode WAL configuration is separate from that transaction. The seed is untouched; this is logical rollback, not a claim of byte identity of the failed copy. Post-correction tests passed. A separate overlay test exercised production `Restore(seed, new paused copy)`, then exact `respecUpgradeFixture` comparison, pause and restore fence, generation 1→2. The earlier source fixture and expected JSON hashes remained unchanged. Independent review passed. Reproducible local baseline seed and diagnostic overlay retained at `C:\dev\ahm-7f42` (outside Git). No live DB accessed for this migration test.

## Review and rollback procedure

Independent source review found no blocking findings. It checked merge resolution, migration transaction and failure regression, exact stored hostile-report refusal and the eligibility proposal. Do not merge the PR until owner review and green hosted checks. Source rollback before merge is to leave the draft PR unmerged and retain existing main and implementation refs. If an owner later approves merging but a regression requires rollback, restore source using a reviewed revert of the integration merge or a new reviewed correction branch; no forced update. Never downgrade an installed runtime against an upgraded DB by assumption. Before any future deployment: pause the exact affected isolated instance, stop its exact wake, independently establish native custody/quiescence and retain unchanged executable and verified backup. Restore only to a separate validated paused root, inspect retained ownership/evidence and dispatch epoch/fences before reattachment. Resume only after explicit authorized verification. Any unknown effect, unrestored witness, failed backup or unresolved workspace blocks cutover. Keep existing installs and retained workspaces untouched during source integration. Owner retains final merge authority.

[Current acceptance record](PRIVATE-ALPHA-ACCEPTANCE.md) · [Eligibility and rehearsal](PRIVATE-ALPHA-ELIGIBILITY.md) · [Operations](../OPERATIONS.md)

## Subsequent rehearsal corrections

Draft PR #2 remains unmerged. Latest substantive source `bfeb8dfdcb73c67bc6f8dafed2325e6af1934a6b` passed local uncached Windows Go test, vet and build, focused archive/repair regressions, and independent source review. Hosted Windows push [50890947154](https://github.com/rcreecy/agent-harness/actions/runs/50890947154) and PR [50890956659](https://github.com/rcreecy/agent-harness/actions/runs/50890956659) passed. The immediately preceding ordering correction `24620f9d832c7d646158099be41296448ea3a6c2` likewise passed both hosted Windows gates and local exact recovery regression. These corrections affect captured integration ordering and protected recovery after grant replacement; they add no schema migration or native response permission. Connected observations ran only with explicitly approved disposable executable refreshes, with the prior executable retained each time. No ordinary-project installation or merge is qualified by this evidence. [Connected rehearsal evidence](PRIVATE-ALPHA-REHEARSAL.md).
