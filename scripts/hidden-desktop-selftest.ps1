$ErrorActionPreference = 'Stop'
$projectRoot = Split-Path $PSScriptRoot -Parent
$relayRoot = Join-Path $projectRoot 'tools\browser-relay'
$launcher = Join-Path $relayRoot 'HiddenDesktopProcess.cs'
$tempRoot = [IO.Path]::GetTempPath()
$stdoutPath = Join-Path $tempRoot 'gptweb2api-hidden-desktop-selftest.out.log'
$stderrPath = Join-Path $tempRoot 'gptweb2api-hidden-desktop-selftest.err.log'

Remove-Item -LiteralPath $stdoutPath,$stderrPath -Force -ErrorAction SilentlyContinue
Add-Type -Path $launcher
$nodePath = (Get-Command node -ErrorAction Stop).Source
$launchedPid = [GptWeb2Api.Windows.HiddenDesktopProcess]::Start(
	$nodePath,
	'"hidden-desktop-fixture.mjs"',
	$relayRoot,
	$stdoutPath,
	$stderrPath,
	'gptweb2api-hidden-desktop-selftest'
)

$deadline = [DateTime]::UtcNow.AddSeconds(10)
do {
	Start-Sleep -Milliseconds 50
	$process = Get-Process -Id $launchedPid -ErrorAction SilentlyContinue
} while ($process -and [DateTime]::UtcNow -lt $deadline)

$stdout = (@(Get-Content -LiteralPath $stdoutPath -ErrorAction SilentlyContinue) -join "`n").Trim()
$stderr = (@(Get-Content -LiteralPath $stderrPath -ErrorAction SilentlyContinue) -join "`n").Trim()
$result = [pscustomobject]@{
	ok = (-not $process) -and $stdout -eq 'HIDDEN_DESKTOP_OK' -and -not $stderr
	process_exited = -not [bool]$process
	stdout_ok = $stdout -eq 'HIDDEN_DESKTOP_OK'
	stderr_empty = -not [bool]$stderr
}
$result | ConvertTo-Json -Compress
if (-not $result.ok) { exit 1 }
