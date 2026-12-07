[CmdletBinding()]
param(
    [string]$ProjectRoot = '',
    [string]$GoPath = '',
    [string]$CodexPath = '',
    [ValidateSet('disposable', 'dogfood', 'production-like')]
    [string]$Profile = 'dogfood'
)

$ErrorActionPreference = 'Stop'
$harnessRoot = Split-Path -Parent $PSScriptRoot
$labRoot = [IO.Path]::GetFullPath((Join-Path $harnessRoot 'lab'))
$approvedSchedulerSha256 = '847C855E6AA5D2A7F94C389C1D4B1943B1F20EE8C8D3A4542216B4FFDC353DC1'
$goCommand = if ([string]::IsNullOrWhiteSpace($GoPath)) { Get-Command go.exe -ErrorAction SilentlyContinue } else { $null }
if ([string]::IsNullOrWhiteSpace($GoPath) -and $null -ne $goCommand) {
    $GoPath = $goCommand.Source
}
if ([string]::IsNullOrWhiteSpace($GoPath)) {
    $knownGoPaths = @(
        'C:\dev\adguard-classifier\.tools\go\bin\go.exe',
        (Join-Path ${env:ProgramFiles} 'Go\bin\go.exe')
    )
    $GoPath = $knownGoPaths | Where-Object { Test-Path -LiteralPath $_ } | Select-Object -First 1
}
if ([string]::IsNullOrWhiteSpace($GoPath) -or -not (Test-Path -LiteralPath $GoPath)) {
    throw 'Go executable was not found. Pass -GoPath <path> or put go.exe on PATH.'
}
$runId = [guid]::NewGuid().ToString('N')
$exe = Join-Path $env:TEMP "agent-harness-verification-$runId.exe"
if ([string]::IsNullOrWhiteSpace($ProjectRoot)) {
    $ProjectRoot = Join-Path $harnessRoot "lab\automated-$Profile-$runId"
}
$projectFullPath = [IO.Path]::GetFullPath($ProjectRoot)
if (Test-Path -LiteralPath $labRoot) {
    $labItem = Get-Item -LiteralPath $labRoot -Force
    if (($labItem.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) {
        throw "Disposable lab root is a reparse point: $labRoot"
    }
}
if (-not $projectFullPath.StartsWith($labRoot.TrimEnd('\') + '\', [StringComparison]::OrdinalIgnoreCase)) {
    throw "ProjectRoot must be a new disposable child of $labRoot"
}
$ProjectRoot = $projectFullPath
$relativeParts = $ProjectRoot.Substring($labRoot.Length).TrimStart('\').Split('\')
$existingPath = $labRoot
foreach ($part in $relativeParts) {
    $existingPath = Join-Path $existingPath $part
    if (-not (Test-Path -LiteralPath $existingPath)) { break }
    $existingItem = Get-Item -LiteralPath $existingPath -Force
    if (($existingItem.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) {
        throw "ProjectRoot traverses a reparse point: $existingPath"
    }
}
if (Test-Path -LiteralPath $ProjectRoot) {
    throw "Refusing to reuse existing project root: $ProjectRoot"
}

function Invoke-Checked {
    param([string]$FilePath, [string[]]$Arguments)
    $output = @(& $FilePath @Arguments 2>&1 | ForEach-Object { $_.ToString() })
    if ($LASTEXITCODE -ne 0) {
        throw "Command failed ($LASTEXITCODE): $FilePath $($Arguments -join ' ')`n$($output -join "`n")"
    }
    return ($output -join "`n")
}

function Invoke-Json {
    param([string]$FilePath, [string[]]$Arguments)
    return (Invoke-Checked $FilePath $Arguments | ConvertFrom-Json)
}

New-Item -ItemType Directory -Force -Path $ProjectRoot | Out-Null

$results = [ordered]@{
    schema_version = 1
    run_id = $runId
    project_root = $ProjectRoot
    started_at = [DateTimeOffset]::UtcNow.ToString('o')
    gates = [ordered]@{}
    human_gates = @(
        'native runtime session binding and native MCP readback',
        'production handoff authority',
        'autostart and reboot validation',
        'live-agent scope approval'
    )
}

$reportPath = Join-Path $ProjectRoot 'agent-harness-verification.json'
trap {
    if ($null -eq $results) { throw $_.Exception }
    try {
        if ($null -ne $manifest) {
            $results.gates.pause_on_failure = Invoke-Json $exe @('activate', 'pause', '--project-root', $ProjectRoot)
        }
    } catch {
        $results.gates.pause_on_failure_error = $_.Exception.Message
    }
    $results['finished_at'] = [DateTimeOffset]::UtcNow.ToString('o')
    $results['disposition'] = 'LOCAL_AUTOMATION_BLOCKED'
    $results['failure'] = $_.Exception.Message
    $results['report_path'] = $reportPath
    try { $results | ConvertTo-Json -Depth 12 | Set-Content -LiteralPath $reportPath -Encoding UTF8 } catch { }
    throw
}

Push-Location $harnessRoot
try {
    $results.gates.tests = Invoke-Checked $GoPath @('test', './...', '-count=1')
    $results.gates.vet = Invoke-Checked $GoPath @('vet', './...')
    $results.gates.build = Invoke-Checked $GoPath @('build', '-trimpath', '-o', $exe, '.\cmd\agent-harness')
}
finally {
    Pop-Location
}

$bootstrap = Invoke-Json $exe @('bootstrap', '--project-root', $ProjectRoot, '--profile', $Profile)
$manifest = $bootstrap.result.manifest
$projectId = [string]$manifest.project_id
$stateRoot = [string]$manifest.state_root
$results.profile = $Profile
$results.gates.bootstrap = $bootstrap

$sessionId = "automation-session-$runId"
$pending = Invoke-Json $exe @('enroll', 'self', '--project-root', $ProjectRoot, '--session', $sessionId, '--role', 'coordinator')
$approved = Invoke-Json $exe @('activate', 'approve', '--project-root', $ProjectRoot, '--code', [string]$pending.approval_code)
$results.gates.enrollment = [ordered]@{
    mode = 'synthetic_fixture_self_approval'
    pending = $pending
    approved = $approved
}

$env:AGENT_HARNESS_DB = Join-Path $stateRoot 'agent-harness.db'
$env:AGENT_HARNESS_STATE_ROOT = $stateRoot
$hookInput = '{"turn_id":"automated-dogfood-hook"}'
$hookOutput = $hookInput | & $exe hook --db $env:AGENT_HARNESS_DB --instance "automated-dogfood-$runId" --project $projectId --session $sessionId --event UserPromptSubmit --source-version automated 2>&1
if ($LASTEXITCODE -ne 0) { throw "Hook gate failed: $hookOutput" }
$results.gates.hook = ($hookOutput -join "`n") | ConvertFrom-Json

$demo = Invoke-Json $exe @('demo', '--project', $projectId)
$results.gates.synthetic_task = $demo

if (-not [string]::IsNullOrWhiteSpace($CodexPath)) {
    $codexDir = Split-Path -Parent $CodexPath
    $env:Path = "$codexDir;$env:Path"
}
$schedulerScript = 'C:\tools\agent-scheduler\agent-scheduler.ps1'
if (-not (Test-Path -LiteralPath $schedulerScript -PathType Leaf)) {
    throw "Reviewed scheduler script not found: $schedulerScript"
}
$schedulerHash = (Get-FileHash -LiteralPath $schedulerScript -Algorithm SHA256).Hash
if ($schedulerHash -ne $approvedSchedulerSha256) {
    throw "Scheduler script hash is not approved: $schedulerHash"
}
$schedulerOutputPath = Join-Path $ProjectRoot 'scheduler-health.txt'
$schedulerJob = Start-Job -ScriptBlock {
    param($scriptPath, $outputPath)
    $lines = 0
    $bytes = 0
    & powershell.exe -NoProfile -ExecutionPolicy Bypass -File $scriptPath health 2>&1 |
        ForEach-Object {
            $line = $_.ToString()
            $lines++
            $bytes += [Text.Encoding]::UTF8.GetByteCount($line) + 2
            if ($lines -gt 128 -or $line.Length -gt 65536 -or $bytes -gt 65536) {
                throw 'Scheduler health output exceeded the 128-line/64 KiB bound'
            }
            $line
        } | Out-File -LiteralPath $outputPath -Encoding utf8
} -ArgumentList $schedulerScript, $schedulerOutputPath
try {
    $deadline = (Get-Date).AddSeconds(30)
    while ($schedulerJob.State -eq 'Running') {
        if ((Get-Date) -gt $deadline) {
            Stop-Job -Job $schedulerJob -ErrorAction SilentlyContinue
            throw 'Scheduler health probe exceeded 30 seconds'
        }
        Start-Sleep -Milliseconds 100
    }
    if ($schedulerJob.State -ne 'Completed') {
        $jobError = (Receive-Job -Job $schedulerJob -ErrorAction SilentlyContinue | Out-String).Trim()
        throw "Scheduler health probe failed: $($schedulerJob.State) $jobError"
    }
    if (-not (Test-Path -LiteralPath $schedulerOutputPath)) { throw 'Scheduler health produced no output' }
    if ((Get-Item -LiteralPath $schedulerOutputPath).Length -gt 65536) { throw 'Scheduler health output exceeded the 64 KiB bound' }
    $schedulerOutput = Get-Content -LiteralPath $schedulerOutputPath -Raw
    $results.gates.scheduler = [ordered]@{
        script = $schedulerScript
        sha256 = $schedulerHash
        result = $schedulerOutput | ConvertFrom-Json
    }
}
finally {
    Remove-Job -Job $schedulerJob -Force -ErrorAction SilentlyContinue
}

$preflight = Invoke-Json $exe @('activate', 'preflight', '--project-root', $ProjectRoot)
$results.gates.preflight = $preflight

$pause = Invoke-Json $exe @('activate', 'pause', '--project-root', $ProjectRoot)
$results.gates.pause = $pause
$results.finished_at = [DateTimeOffset]::UtcNow.ToString('o')
$results.disposition = 'LOCAL_AUTOMATION_PARTIAL_NATIVE_AND_PRODUCTION_GATES_PENDING'
$results.report_path = $reportPath
$results | ConvertTo-Json -Depth 12 | Set-Content -LiteralPath $reportPath -Encoding UTF8
$results | ConvertTo-Json -Depth 12
