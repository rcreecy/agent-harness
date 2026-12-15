$ErrorActionPreference = 'Stop'
$notice = Read-Host 'Paste only the JSON after HARNESS_ATTENDED_OPERATOR_GATE' | ConvertFrom-Json
if (-not $notice.path -or -not $notice.deadline_unix_ms) { throw 'Supply the JSON object from the live operator gate.' }
if ([DateTimeOffset]::UtcNow.ToUnixTimeMilliseconds() -ge [long]$notice.deadline_unix_ms) { throw 'The trial expired.' }
$gate = Get-Content -LiteralPath $notice.path -Raw -Encoding utf8 | ConvertFrom-Json
if ([DateTimeOffset]::UtcNow.ToUnixTimeMilliseconds() -ge [long]$gate.deadline_unix_ms) { throw 'The trial expired.' }
if ($gate.deadline_unix_ms -ne $notice.deadline_unix_ms -or -not $gate.local_app_data -or -not $gate.review_text) {
    throw 'The operator gate does not match the live notice.'
}
$previousAppData = $env:LOCALAPPDATA
$env:LOCALAPPDATA = $gate.local_app_data
try {
    $harness = (Resolve-Path -LiteralPath (Join-Path $PSScriptRoot '../bin/agent-harness.exe')).Path
    $display = $gate.review_text.Replace([string][char]13 + [char]10, [string][char]10)
    [regex]::Replace($display, '[\p{Cf}\x00-\x08\x0B-\x1F\x7F-\x9F]', [System.Text.RegularExpressions.MatchEvaluator] {
        param($character)
        '\u{0:X4}' -f [int][char]$character.Value
    })
    $checkFlags = @()
    if ($gate.open_ended_scope) {
        if ($gate.open_ended_measurement.revision -ne $gate.revision -or -not $gate.open_ended_measurement.files) {
            throw 'The open-ended measurement does not match the operator gate revision.'
        }
        foreach ($file in $gate.open_ended_measurement.files) {
            Write-Host "$($file.path) ($($file.sha256))"
            $content = & $gate.git -C $gate.project_root show ($gate.revision + ':' + $file.path)
            if ($LASTEXITCODE -ne 0) { throw 'Exact candidate readback failed.' }
            foreach ($line in $content) {
                [regex]::Replace($line, '[\p{Cf}\x00-\x08\x0B-\x1F\x7F-\x9F]', [System.Text.RegularExpressions.MatchEvaluator] {
                    param($character)
                    '\u{0:X4}' -f [int][char]$character.Value
                })
            }
        }
        foreach ($check in $gate.open_ended_scope.checks) {
            Write-Host "Check $($check.id) - $($check.requirement)"
            do {
                if ([DateTimeOffset]::UtcNow.ToUnixTimeMilliseconds() -ge [long]$gate.deadline_unix_ms) { throw 'The trial expired.' }
                $confirmed = (Read-Host "Independently verified $($check.id) on $($gate.revision)? Type yes to attest, or press Enter to stop").Trim()
                if ([DateTimeOffset]::UtcNow.ToUnixTimeMilliseconds() -ge [long]$gate.deadline_unix_ms) { throw 'The trial expired.' }
                if (-not $confirmed -or $confirmed -ieq 'no') { throw 'Required Git check was not attested.' }
                if ($confirmed -ine 'yes') { Write-Host 'Enter yes or no for the displayed check.' }
            } until ($confirmed -ieq 'yes')
            $checkFlags += '--passed-git-check', $check.id
        }
    } else {
        & $gate.git -C $gate.project_root show ($gate.revision + ':calculator.go')
        if ($LASTEXITCODE -ne 0) { throw 'Exact candidate readback failed.' }
    }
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
    $reason = Read-Host "Independent verification observed on revision $($gate.revision)"
    if (-not $reason -or [DateTimeOffset]::UtcNow.ToUnixTimeMilliseconds() -ge [long]$gate.deadline_unix_ms) { throw 'The operator gate is incomplete or expired.' }
    $mentionedRevisions = [regex]::Matches($reason, '(?i)(?<![0-9a-f])(?:[0-9a-f]{64}|[0-9a-f]{40})(?![0-9a-f])')
    foreach ($mentioned in $mentionedRevisions) {
        if ($mentioned.Value -ne $gate.revision) {
            throw 'The explanation names a different revision. Verify the current report and candidate before attesting.'
        }
    }
    & $harness task approve-review --project-root $gate.project_root --git $gate.git --task $gate.task_id --expected-version $gate.expected_version --evidence $gate.evidence_id --reviewer $reviewer --revision $gate.revision --review-sha256 $gate.report_sha256 --submitted-artifact --explanation $reason --confirm @checkFlags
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
