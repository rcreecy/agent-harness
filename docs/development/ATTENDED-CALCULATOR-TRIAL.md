# Attended calculator trial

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
3. The probe observes the original writer turn complete, binds its native handoff, verifies the model-produced calculator bytes against the pinned digest and preserves the exact Git candidate.
4. If the fresh reviewer requests native handoff approval, wait for `HARNESS_FRESH_REVIEWER_APPROVAL_WAIT`. Locate `Agent Harness calculator review <last eight characters of the turn ID>`. Use one-time **Allow** only for the exact `task_complete_native_handoff` request before the same trial deadline. Leave chat input empty.
5. At `HARNESS_ATTENDED_OPERATOR_GATE`, inspect the exact submitted report and candidate. Use a second PowerShell pane to submit protected acceptance. Use the isolated `local_app_data` from the marker in that pane. The attester MUST use a separately approved reviewer enrollment in this disposable project. It MUST differ from the report author. The JSON file named by the marker contains the exact report text and its digest. The command below can enroll and explicitly approve the observed reviewer for this lab. Do this once per trial.
6. When the gate file includes `integration`, verify and promote the exact candidate using the same review evidence. The branch is dedicated to the disposable trial. The coordinator then accepts the promoted result, archives the first reviewer and writer, removes their workspaces and starts a fresh validator at the accepted revision.
7. If the validator requests approval, use the same exact reviewer marker and deadline. The final operator gate has no integration object. Inspect and attest the validator report. The coordinator retires the validator, removes its snapshot and emits `HARNESS_ATTENDED_DELIVERY_COMPLETED` only after mission completion.

Use the exact values from the live marker. Run these commands only after independently confirming the report and revision.

```powershell
$notice = Read-Host 'Paste only the JSON after HARNESS_ATTENDED_OPERATOR_GATE' | ConvertFrom-Json
if ([DateTimeOffset]::UtcNow.ToUnixTimeMilliseconds() -ge [long]$notice.deadline_unix_ms) { throw 'The trial expired.' }
$gate = Get-Content -LiteralPath $notice.path -Raw -Encoding utf8 | ConvertFrom-Json
if ([DateTimeOffset]::UtcNow.ToUnixTimeMilliseconds() -ge [long]$gate.deadline_unix_ms) { throw 'The trial expired.' }
$previousAppData = $env:LOCALAPPDATA
$env:LOCALAPPDATA = $gate.local_app_data
try {
    $harness = (Resolve-Path ./bin/agent-harness.exe).Path
    $display = $gate.review_text.Replace([string][char]13 + [char]10, [string][char]10)
    [regex]::Replace($display, '[\p{Cf}\x00-\x08\x0B-\x1F\x7F-\x9F]', [System.Text.RegularExpressions.MatchEvaluator] {
        param($character)
        '\u{0:X4}' -f [int][char]$character.Value
    })
    & $gate.git -C $gate.project_root show ($gate.revision + ':calculator.go')
    if ($LASTEXITCODE -ne 0) { throw 'Exact candidate readback failed.' }
    $reviewer = Read-Host 'Observed independent reviewer session for the disposable project'
    if (-not $reviewer -or $reviewer -eq $gate.review_worker) { throw 'Supply the separately observed reviewer.' }
    if ((Read-Host 'Type enroll to approve this reviewer for the disposable project, or press Enter if already approved') -eq 'enroll') {
        if ([DateTimeOffset]::UtcNow.ToUnixTimeMilliseconds() -ge [long]$gate.deadline_unix_ms) { throw 'The trial expired.' }
        $pending = & $harness enroll self --project-root $gate.project_root --session $reviewer --role reviewer
        if ($LASTEXITCODE -ne 0) { throw 'Reviewer enrollment failed.' }
        $enrollment = $pending | ConvertFrom-Json
        if ([DateTimeOffset]::UtcNow.ToUnixTimeMilliseconds() -ge [long]$gate.deadline_unix_ms) { throw 'The trial expired.' }
        & $harness activate approve --project-root $gate.project_root --code $enrollment.approval_code | Out-Null
        if ($LASTEXITCODE -ne 0) { throw 'Reviewer enrollment approval failed.' }
    }
    $reason = Read-Host 'Independent verification observed on this exact revision'
    if (-not $reason -or [DateTimeOffset]::UtcNow.ToUnixTimeMilliseconds() -ge [long]$gate.deadline_unix_ms) { throw 'The operator gate is incomplete or expired.' }
    & $harness task approve-review --project-root $gate.project_root --git $gate.git --task $gate.task_id --expected-version $gate.expected_version --evidence $gate.evidence_id --reviewer $reviewer --revision $gate.revision --review-sha256 $gate.report_sha256 --submitted-artifact --explanation $reason --confirm
    if ($LASTEXITCODE -ne 0) { throw 'Review approval failed.' }
    if ($gate.integration) {
        if ([DateTimeOffset]::UtcNow.ToUnixTimeMilliseconds() -ge [long]$gate.deadline_unix_ms) { throw 'The trial expired.' }
        $candidate = $gate.integration
        & $harness integration verify --project-root $gate.project_root --git $gate.git --id $candidate.id --revision $candidate.candidate_revision --evidence $gate.evidence_id --pass --confirm
        if ($LASTEXITCODE -ne 0) { throw 'Independent verification failed.' }
        if ([DateTimeOffset]::UtcNow.ToUnixTimeMilliseconds() -ge [long]$gate.deadline_unix_ms) { throw 'The trial expired.' }
        & $harness integration promote --project-root $gate.project_root --git $gate.git --id $candidate.id --target $candidate.target_ref --base $candidate.target_revision --revision $candidate.candidate_revision --confirm-exclusive-git-custody --confirm
        if ($LASTEXITCODE -ne 0) { throw 'Protected promotion failed.' }
    }
} finally {
    $env:LOCALAPPDATA = $previousAppData
}
```

The selected route is designed to prove one complete signed-in known-answer software delivery, from fresh writer to accepted result, independent successor validation, retirement and cleanup. Disposable fixture activation does not exercise connected writing, scheduler delivery or sustained continuation. The signed-in result remains pending.

On timeout or client exit, record the last observation and let the probe clean up its disposable workspace. Close an expired tab without restarting it. An unresolved approval is not a denial. Check the original lab disposition before a fresh authorized attempt. Do not resubmit in the old tab or schedule a retry. [Writer capture boundary](../../internal/activation/fresh_writer_windows_test.go#L318) · [Terminal restart guard](../../internal/activation/reviewer_readiness_windows_test.go#L150)
