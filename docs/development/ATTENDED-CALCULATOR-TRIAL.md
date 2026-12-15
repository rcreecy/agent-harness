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
$env:AGENT_HARNESS_PRODUCTIVE_MCP_WRITER = 'fresh-writer'
$env:AGENT_HARNESS_PRODUCTIVE_MCP_APPROVAL_TRIAL = 'direct'
go test ./internal/activation -run '^TestProductiveHarnessTask$' -count=1 -v
```

1. Wait for `HARNESS_FRESH_WRITER_APPROVAL_WAIT`. It provides the actual thread, original turn, verified window title, observed request kind and UTC deadline. A client process marker alone does not identify a live approval.
2. Locate `Agent Harness calculator handoff <last eight characters of the turn ID>`. Review the exact `task_complete_native_handoff` request in that window. If you authorize it, select one-time **Allow** before the reported deadline. Leave chat input empty and report the decision. If the title, request or timing differs, stop and report what appeared. The run has a six-minute inner budget from probe startup. The marker reports the remaining deadline.
3. A passing test must observe the original turn complete, bind its native handoff, verify the model-produced calculator bytes against the pinned digest, preserve the exact Git candidate, and read back settlement on the original turn. Record the actual turn, digest, revision and result before disposable cleanup.

This direct mode stops after capture and settlement. The `fresh-handoff` mode can prepare a pinned snapshot and start a distinct reviewer, but it is a separate probe and currently has no direct attended approval path for its writer. Neither mode completes a signed-in independent review, records protected acceptance or launches a successor as part of this one command. Treat review, attestation and successor evidence as a later explicitly bounded trial. The direct probe uses fixture activation, so it does not prove connected writing, scheduler delivery or sustained continuation.

On timeout or client exit, record the last observation and let the probe clean up its disposable workspace. Close an expired tab without restarting it. An unresolved approval is not a denial. Check the original lab disposition before a fresh authorized attempt. Do not resubmit in the old tab or schedule a retry. [Writer capture boundary](../../internal/activation/fresh_writer_windows_test.go#L318) · [Terminal restart guard](../../internal/activation/reviewer_readiness_windows_test.go#L150)
