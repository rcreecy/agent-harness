[CmdletBinding()]
param(
    [string]$ProjectRoot = '',
    [string]$GoPath = 'C:\dev\adguard-classifier\.tools\go\bin\go.exe',
    [string]$CodexPath = ''
)

$ErrorActionPreference = 'Stop'
$harnessRoot = Split-Path -Parent $PSScriptRoot
$exe = Join-Path $harnessRoot 'bin\agent-harness.exe'
$runId = [guid]::NewGuid().ToString('N')
if ([string]::IsNullOrWhiteSpace($ProjectRoot)) {
    $ProjectRoot = Join-Path $harnessRoot "lab\automated-dogfood-$runId"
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

$results.gates.tests = Invoke-Checked $GoPath @('test', './...', '-count=1')
$results.gates.vet = Invoke-Checked $GoPath @('vet', './...')
$results.gates.build = Invoke-Checked $GoPath @('build', '-trimpath', '-o', '.\bin\agent-harness.exe', '.\cmd\agent-harness')

$bootstrap = Invoke-Json $exe @('bootstrap', '--project-root', $ProjectRoot, '--profile', 'dogfood')
$manifest = $bootstrap.result.manifest
$projectId = [string]$manifest.project_id
$stateRoot = [string]$manifest.state_root
$results.gates.bootstrap = $bootstrap

$sessionId = "automation-session-$runId"
$pending = Invoke-Json $exe @('enroll', 'self', '--project-root', $ProjectRoot, '--session', $sessionId, '--role', 'coordinator')
$approved = Invoke-Json $exe @('activate', 'approve', '--project-root', $ProjectRoot, '--code', [string]$pending.approval_code)
$results.gates.enrollment = [ordered]@{ pending = $pending; approved = $approved }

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
$schedulerOutput = Invoke-Checked 'powershell.exe' @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', 'C:\tools\agent-scheduler\agent-scheduler.ps1', 'health')
$results.gates.scheduler = $schedulerOutput | ConvertFrom-Json

$preflight = Invoke-Json $exe @('activate', 'preflight', '--project-root', $ProjectRoot)
$results.gates.preflight = $preflight

$pause = Invoke-Json $exe @('activate', 'pause', '--project-root', $ProjectRoot)
$results.gates.pause = $pause
$results.finished_at = [DateTimeOffset]::UtcNow.ToString('o')
$results.disposition = 'LOCAL_AUTOMATION_PASS_NATIVE_AND_PRODUCTION_GATES_PENDING'

$reportPath = Join-Path $ProjectRoot 'agent-harness-verification.json'
$results | ConvertTo-Json -Depth 12 | Set-Content -LiteralPath $reportPath -Encoding UTF8
$results.report_path = $reportPath
$results | ConvertTo-Json -Depth 12
