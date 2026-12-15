# Attended calculator trial

This card records an attended native diagnostic. Routine connected delivery requires headless workers and zero per-worker Director actions under [DR-05](../VERIFICATION.md). Use this diagnostic only for a separately authorized investigation of a native approval boundary.

Run only after the Director explicitly says they are ready at the Windows workstation. Use the current Agent Harness checkout, Windows Terminal, the installed Codex and Git executables, and the already authorized disposable local Codex profile signed in natively. Use an absolute profile directory separate from the ordinary `.codex` home. Enter the profile path locally. Keep credentials in Codex. Use a fresh PowerShell session with other Harness probe overrides unset. Before launch, identify an observed independent reviewer session from the authorized disposable environment. The operator will explicitly approve that identity for the disposable project and review both reports. Keep that role distinct from either report author.

```powershell
$trialProfile = Read-Host 'Absolute path to the authorized disposable signed-in Codex profile'
if (-not [IO.Path]::IsPathFullyQualified($trialProfile) -or -not (Test-Path -LiteralPath $trialProfile -PathType Container)) {
    throw 'Use the existing absolute disposable profile directory.'
}
Get-Command wt.exe -CommandType Application -ErrorAction Stop | Out-Null
go build -o ./bin/agent-harness.exe ./cmd/agent-harness
if ($LASTEXITCODE -ne 0) { throw 'Build failed.' }
$env:AGENT_HARNESS_PRODUCTIVE_TEST_PROFILE = (Resolve-Path -LiteralPath $trialProfile).Path
$env:AGENT_HARNESS_PRODUCTIVE_TEST_HARNESS = (Resolve-Path ./bin/agent-harness.exe).Path
$env:AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX = (Get-Command codex.exe -CommandType Application -ErrorAction Stop).Source
$env:AGENT_HARNESS_PRODUCTIVE_MCP_ARTIFACT_GIT = (Get-Command git.exe -CommandType Application -ErrorAction Stop).Source
$env:AGENT_HARNESS_PRODUCTIVE_MCP_TEST = '1'
$env:AGENT_HARNESS_PRODUCTIVE_MCP_WRITER = 'fresh-delivery'
$env:AGENT_HARNESS_PRODUCTIVE_MCP_APPROVAL_TRIAL = 'direct'
go test ./internal/activation -run '^TestProductiveHarnessTask$' -count=1 -v
```

1. Wait for `HARNESS_FRESH_WRITER_APPROVAL_WAIT`. It provides the actual thread, original turn, verified window title, observed request kind and UTC deadline. A client process marker alone does not identify a live approval.
2. Locate `Agent Harness calculator handoff <last eight characters of the turn ID>`. Review the exact `task_complete_native_handoff` request in that window. If you authorize it, select one-time **Allow** before the reported deadline. Leave chat input empty and report the decision. If the title, request or timing differs, stop and report what appeared. The run has a six-minute inner budget from probe startup. The marker reports the remaining deadline.
3. The probe observes the original writer turn complete and closes the temporary approval client so it releases the worktree directory. The client may display exit code `1` when the probe closes it. The probe binds the native handoff, verifies the model-produced calculator bytes against the pinned digest and preserves the exact Git candidate.
4. If the fresh reviewer requests native handoff approval, wait for `HARNESS_FRESH_REVIEWER_APPROVAL_WAIT`. Locate `Agent Harness calculator review <last eight characters of the turn ID>`. Use one-time **Allow** only for the exact `task_complete_native_handoff` request before the same trial deadline. Leave chat input empty.
5. At `HARNESS_ATTENDED_OPERATOR_GATE`, inspect the exact submitted report and candidate. Use a second PowerShell pane to submit protected acceptance. Use the isolated `local_app_data` from the marker in that pane. The attester MUST use a separately approved reviewer enrollment in this disposable project. It MUST differ from the report author. The JSON file named by the marker contains the exact report text and its digest. The command below can enroll and explicitly approve the observed reviewer for this lab. Do this once per trial.
6. When the gate file includes `integration`, verify and promote the exact candidate using the same review evidence. The branch is dedicated to the disposable trial. The coordinator then accepts the promoted result, archives the first reviewer and writer, removes their workspaces and starts a fresh validator at the accepted revision.
7. If the validator requests approval, use the same exact reviewer marker and deadline. The final operator gate has no integration object. Inspect and attest the validator report. The coordinator retires the validator, removes its snapshot and emits `HARNESS_ATTENDED_DELIVERY_COMPLETED` only after mission completion.

In a new plain PowerShell tab, run this command from the Harness checkout. Paste only the live marker's JSON when the script prompts. Inspect the displayed report and exact candidate before supplying an independent reviewer and attestation.

```powershell
.\scripts\attest-calculator-trial.ps1
```

The [attended result](CONTROL-PLANE-ACCEPTANCE.md#attended-calculator-handoffs) completed the signed-in known-answer workflow through native handoffs, protected acceptance, successor validation, retirement, cleanup, and mission completion. The independent checks in this trial inspected source and matched the pinned digest. Connected writing, scheduler delivery, and sustained continuation remain open.

On timeout or client exit, record the last observation and let the probe clean up its disposable workspace. Close an expired tab without restarting it. An unresolved approval is not a denial. Check the original lab disposition before a fresh authorized attempt. Do not resubmit in the old tab or schedule a retry. [Writer capture boundary](../../internal/activation/fresh_writer_windows_test.go#L318) · [Terminal restart guard](../../internal/activation/reviewer_readiness_windows_test.go#L150)

## Open-ended calculator trial

In the same invocation, select `AGENT_HARNESS_PRODUCTIVE_MCP_WRITER=fresh-open-ended` to exercise direct ADR-020 acceptance. This mode pins the approved base, five paths, and two named checks from the [software v2 example](../decisions/020-open-ended-git-artifacts.md#disposable-software-v2-example). The model creates the files and submits its native handoff without a predicted implementation digest. Harness measures the captured files before preparing the independent reviewer snapshot.

Use the same approval windows and operator script. The script displays the measured files at the exact revision. It asks `yes` or `no` separately for `integer-sum` and `batch-sum`. Answer `yes` only after independently verifying the displayed requirement on that revision. The worker's test file or report alone does not authorize a check. Press Enter or answer `no` if a check cannot be confirmed. The runner uses protected direct acceptance and starts a successor on the accepted snapshot after retirement and cleanup. The `PROMOTED` integration step in the known-answer run does not apply to this mode. Connected open-ended integration remains a separate acceptance gate.

The [attended direct result](CONTROL-PLANE-ACCEPTANCE.md#adr-020-disposable-capture-and-review) completed the five-file mission through signed-in handoffs, named operator checks, direct acceptance, successor validation, retirement and cleanup. The trial used static inspection. Compilation, runtime tests and connected open-ended integration remain separate evidence.
