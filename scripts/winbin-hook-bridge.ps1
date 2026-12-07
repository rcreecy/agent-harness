[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)]
    [ValidateSet('UserPromptSubmit', 'SessionStart')]
    [string]$Event,
    [Parameter(ValueFromPipeline = $true)]
    [string]$InputObject
)

$ErrorActionPreference = 'Stop'
$harness = 'C:\dev\agent-harness\bin\agent-harness.exe'
$db = 'C:\Users\ryanc\AppData\Local\AgentHarness\instances\winbin-mcp\agent-harness.db'
$instance = 'winbin-mcp'
$project = 'a39c4eb2-ba26-4336-ad49-5c2e9c2a1047'
$session = '01a2514c-4c52-77c2-abf8-42ac016297f5'
$payload = $InputObject
$payload | & $harness hook --db $db --instance $instance --project $project --session $session --event $Event --source-version codex
exit $LASTEXITCODE
