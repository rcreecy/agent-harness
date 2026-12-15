# Attended calculator trial

Run only after the Director explicitly says they are ready at the Windows workstation. Use the current Agent Harness checkout, Windows Terminal, the installed Codex and Git executables, and the already authorized disposable local Codex profile signed in natively. Use an absolute profile directory separate from the ordinary `.codex` home. Enter the profile path locally. Keep credentials in Codex. Use a fresh PowerShell session with other Harness probe overrides unset.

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
$env:AGENT_HARNESS_PRODUCTIVE_MCP_WRITER = 'fresh-handoff'
$env:AGENT_HARNESS_PRODUCTIVE_MCP_APPROVAL_TRIAL = 'direct'
go test ./internal/activation -run '^TestProductiveHarnessTask$' -count=1 -v
```

1. Wait for `HARNESS_FRESH_WRITER_APPROVAL_WAIT`. It provides the actual thread, original turn, verified window title, observed request kind and UTC deadline. A client process marker alone does not identify a live approval.
2. Locate `Agent Harness calculator handoff <last eight characters of the turn ID>`. Review the exact `task_complete_native_handoff` request in that window. If you authorize it, select one-time **Allow** before the reported deadline. Leave chat input empty and report the decision. If the title, request or timing differs, stop and report what appeared. The run has a six-minute inner budget from probe startup. The marker reports the remaining deadline.
3. The probe observes the original writer turn complete, binds its native handoff, verifies the model-produced calculator bytes against the pinned digest and preserves the exact Git candidate.
4. If the fresh reviewer requests native handoff approval, wait for `HARNESS_FRESH_REVIEWER_APPROVAL_WAIT`. Locate `Agent Harness calculator review <last eight characters of the turn ID>`. Use one-time **Allow** only for the exact `task_complete_native_handoff` request before the same trial deadline. Leave chat input empty.
5. Record `HARNESS_ATTENDED_REVIEW_REPORT` with the original reviewer turn, capture revision, review evidence ID, digest and verdict. A passing probe must settle the report on the original independent reviewer turn at the preserved revision.

The pass boundary is the original writer handoff and an exact, settled independent reviewer report. Protected operator attestation, successor execution and connected mission completion remain outside this command. The disposable anonymous probes cover those transitions with fixture evidence. Both attended native windows are unverified on the current revision.


On timeout or client exit, record the last observation and let the probe clean up its disposable workspace. Close an expired tab without restarting it. An unresolved approval is not a denial. Check the original lab disposition before a fresh authorized attempt. Do not resubmit in the old tab or schedule a retry. [Writer capture boundary](../../internal/activation/fresh_writer_windows_test.go#L318) · [Terminal restart guard](../../internal/activation/reviewer_readiness_windows_test.go#L150)
