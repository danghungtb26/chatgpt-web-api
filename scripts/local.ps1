param(
    [ValidateSet('setup','install','start','doctor','status','stop','uninstall')]
    [string]$Action = 'status',
    [string]$CookieFile,
    [string]$CredentialFile,
    [string]$BrokerUrl,
    [Alias('BrowserRelay')]
    [switch]$EmbeddedFrontend,
    [string]$Listen = '127.0.0.1:8788'
)

$ErrorActionPreference = 'Stop'
$projectRoot = Split-Path $PSScriptRoot -Parent
$configPath = Join-Path $projectRoot '.env'
$runtimeDir = Join-Path ([IO.Path]::GetTempPath()) 'gptweb2api-local'
$pidPath = Join-Path $runtimeDir 'gateway.pid'
$stdoutPath = Join-Path $runtimeDir 'gateway.out.log'
$stderrPath = Join-Path $runtimeDir 'gateway.err.log'
$binaryPath = Join-Path $runtimeDir 'gptweb2api.exe'
$relayPidPath = Join-Path $runtimeDir 'browser-relay.pid'
$relaySupervisorPidPath = Join-Path $runtimeDir 'browser-relay-supervisor.pid'
$relayStdoutPath = Join-Path $runtimeDir 'browser-relay.out.log'
$relayStderrPath = Join-Path $runtimeDir 'browser-relay.err.log'
$relayRoot = Join-Path $projectRoot 'tools\browser-relay'
$hiddenDesktopLauncherPath = Join-Path $relayRoot 'HiddenDesktopProcess.cs'
$scheduledTaskName = 'gptweb2api-local'

function New-LocalSecret {
    $bytes = New-Object byte[] 24
    [Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($bytes)
    return [Convert]::ToBase64String($bytes).TrimEnd('=').Replace('+','-').Replace('/','_')
}

function Import-LocalConfig {
    if (-not (Test-Path -LiteralPath $configPath)) { throw "Missing $configPath. Run setup first." }
    foreach ($line in Get-Content -LiteralPath $configPath) {
        $trimmed = $line.Trim()
        if (-not $trimmed -or $trimmed.StartsWith('#')) { continue }
        $pair = $trimmed.Split('=',2)
        if ($pair.Count -eq 2) { [Environment]::SetEnvironmentVariable($pair[0].Trim(), $pair[1].Trim().Trim('"').Trim("'"), 'Process') }
    }
}

function Get-RelayRequestHeaders {
	$headers = @{}
	if ($env:GPTWEB_BROWSER_RELAY_KEY) {
		$headers['Authorization'] = 'Bearer ' + $env:GPTWEB_BROWSER_RELAY_KEY
	}
	return $headers
}

function Test-RelayHealthReady {
	param($Health)
	if (-not $Health -or -not $Health.authenticated) { return $false }
	if ($Health.PSObject.Properties.Name -contains 'frontend_ready') { return [bool]$Health.frontend_ready }
	return $true
}

function Get-GatewayProcess {
    $process = $null
    if (Test-Path -LiteralPath $pidPath) {
        $savedPid = (Get-Content -LiteralPath $pidPath -Raw).Trim()
        if ($savedPid -match '^\d+$') {
            $candidate = Get-Process -Id ([int]$savedPid) -ErrorAction SilentlyContinue
            if ($candidate -and $candidate.ProcessName -eq 'gptweb2api' -and $candidate.Path -eq $binaryPath) { $process = $candidate }
        }
    }
    if (-not $process) {
        $process = Get-Process -Name 'gptweb2api' -ErrorAction SilentlyContinue |
            Where-Object { $_.Path -eq $binaryPath } |
            Select-Object -First 1
        if ($process) { Set-Content -LiteralPath $pidPath -Value $process.Id -NoNewline }
    }
    return $process
}

function Get-ManagedNodeProcess {
	param([string]$PidFile, [string]$EntryPoint)
	if (-not (Test-Path -LiteralPath $PidFile)) { return $null }
	$savedPid = (Get-Content -LiteralPath $PidFile -Raw).Trim()
	if ($savedPid -notmatch '^\d+$') { return $null }
	$candidate = Get-Process -Id ([int]$savedPid) -ErrorAction SilentlyContinue
	if (-not $candidate -or $candidate.ProcessName -ne 'node') { return $null }
	$nodePath = (Get-Command node -ErrorAction SilentlyContinue).Source
	$candidatePath = try { $candidate.Path } catch { $null }
	if ($nodePath -and $candidatePath -and -not [IO.Path]::GetFullPath($candidatePath).Equals([IO.Path]::GetFullPath($nodePath), [StringComparison]::OrdinalIgnoreCase)) { return $null }
	return $candidate
}

function Test-EnabledValue {
	param([string]$Value, [bool]$Default = $false)
	if ([string]::IsNullOrWhiteSpace($Value)) { return $Default }
	return @('1','true','yes','on') -contains $Value.Trim().ToLowerInvariant()
}

function Get-HttpStatusCode {
	param($ErrorRecord)
	if ($ErrorRecord -and $ErrorRecord.Exception -and $ErrorRecord.Exception.Response) {
		try { return [int]$ErrorRecord.Exception.Response.StatusCode } catch { return 0 }
	}
	return 0
}

function Invoke-GatewayCredentialBootstrap {
	param([string]$BaseUrl)
	if (-not $env:GPTWEB_OAUTH_TOKEN_FILE) { return }
	if (-not $env:GPTWEB_API_KEY) { throw 'Gateway API key is missing; credential bootstrap cannot run.' }

	$headers = @{ Authorization = 'Bearer ' + $env:GPTWEB_API_KEY }
	$lastStatus = 0
	for ($attempt = 1; $attempt -le 3; $attempt++) {
		try {
			$response = Invoke-WebRequest -Uri ($BaseUrl + '/v1/models') -Headers $headers -UseBasicParsing -TimeoutSec 30
			$lastStatus = [int]$response.StatusCode
			if ($lastStatus -eq 200) { return }
		} catch {
			$lastStatus = Get-HttpStatusCode $_
		}

		$retryable = $lastStatus -eq 0 -or $lastStatus -eq 401 -or $lastStatus -eq 408 -or $lastStatus -eq 425 -or $lastStatus -eq 429 -or $lastStatus -ge 500
		if ($attempt -ge 3 -or -not $retryable) { break }
		Start-Sleep -Milliseconds (250 * $attempt)
	}

	$statusText = if ($lastStatus -eq 0) { 'connection error' } else { 'HTTP ' + $lastStatus }
	throw "Gateway credential bootstrap failed ($statusText); no credential contents were logged."
}

function Start-RelaySupervisor {
	$nodePath = (Get-Command node -ErrorAction Stop).Source
	$hiddenDesktop = Test-EnabledValue -Value $env:GPTWEB_BROWSER_HIDDEN_DESKTOP -Default $false
	if (-not $hiddenDesktop) {
		return Start-Process -FilePath $nodePath -ArgumentList 'supervisor.mjs' -WorkingDirectory $relayRoot -RedirectStandardOutput $relayStdoutPath -RedirectStandardError $relayStderrPath -WindowStyle Hidden -PassThru
	}
	if (-not (Test-Path -LiteralPath $hiddenDesktopLauncherPath)) { throw "Missing hidden desktop launcher: $hiddenDesktopLauncherPath" }
	if (-not ('GptWeb2Api.Windows.HiddenDesktopProcess' -as [type])) {
		Add-Type -Path $hiddenDesktopLauncherPath
	}
	$desktopName = 'gptweb2api-relay-hidden'
	$launchedPid = [GptWeb2Api.Windows.HiddenDesktopProcess]::Start(
		$nodePath,
		'"supervisor.mjs"',
		$relayRoot,
		$relayStdoutPath,
		$relayStderrPath,
		$desktopName
	)
	return Get-Process -Id $launchedPid -ErrorAction Stop
}

function Get-RelayProcess {
	return Get-ManagedNodeProcess -PidFile $relayPidPath -EntryPoint 'guarded-server.mjs'
}

function Get-RelaySupervisorProcess {
	return Get-ManagedNodeProcess -PidFile $relaySupervisorPidPath -EntryPoint 'supervisor.mjs'
}

function Stop-ManagedProcess {
	param(
		[Diagnostics.Process]$Process,
		[string]$Label = 'managed process'
	)
	if (-not $Process) { return }
	try {
		Stop-Process -Id $Process.Id -ErrorAction Stop
	} catch {
		# Some locked-down Windows hosts deny Stop-Process to PowerShell while the
		# same user can still terminate its own process through the Node runtime.
		$nodePath = (Get-Command node -ErrorAction Stop).Source
		$killScript = "const pid=Number(process.argv[1]);if(!Number.isSafeInteger(pid)||pid<=0)process.exit(2);try{process.kill(pid,'SIGTERM')}catch(error){if(error.code!=='ESRCH')process.exit(3)}"
		& $nodePath -e $killScript ([string]$Process.Id)
		if ($LASTEXITCODE -ne 0) { throw "Could not stop $Label (PID $($Process.Id))." }
	}
	try { $Process.WaitForExit(5000) | Out-Null } catch {}
	$stillRunning = Get-Process -Id $Process.Id -ErrorAction SilentlyContinue
	if ($stillRunning) { throw "$Label did not exit within 5 seconds (PID $($Process.Id))." }
}

function Get-ManagedBrowserProfileProcesses {
	if (-not $env:GPTWEB_BROWSER_PROFILE) { return @() }
	$profile = [IO.Path]::GetFullPath($env:GPTWEB_BROWSER_PROFILE)
	try {
		return @(Get-CimInstance Win32_Process -Filter "Name = 'chrome.exe'" -ErrorAction Stop | Where-Object {
			$commandLine = [string]$_.CommandLine
			$commandLine -and $commandLine.IndexOf('--user-data-dir=' + $profile, [StringComparison]::OrdinalIgnoreCase) -ge 0
		})
	} catch {
		return @()
	}
}

function Stop-OrphanedBrowserProfileProcesses {
	foreach ($browser in @(Get-ManagedBrowserProfileProcesses)) {
		Stop-Process -Id ([int]$browser.ProcessId) -Force -ErrorAction SilentlyContinue
	}
}

switch ($Action) {
    'setup' {
        if (-not $CookieFile -and -not $CredentialFile) { throw 'Provide -CookieFile (browser JSON works directly) or -CredentialFile.' }
        if ($CookieFile) { $CookieFile = (Resolve-Path -LiteralPath $CookieFile).Path }
        if ($CredentialFile) { $CredentialFile = (Resolve-Path -LiteralPath $CredentialFile).Path }
        $lines = @("GPTWEB_LISTEN=$Listen", "GPTWEB_API_KEY=$(New-LocalSecret)", 'GPTWEB_CHATGPT_BASE=https://chatgpt.com', 'GPTWEB_TIMEOUT_SECONDS=180', 'GPTWEB_LANGUAGE=zh-TW', 'GPTWEB_TIMEZONE=Asia/Taipei', 'GPTWEB_TIMEZONE_OFFSET_MIN=-480')
        if ($CookieFile) { $lines += "GPTWEB_COOKIE_FILE=$CookieFile" }
		if ($CredentialFile) { $lines += "GPTWEB_OAUTH_TOKEN_FILE=$CredentialFile" }
		if ($CredentialFile) { $lines += 'GPTWEB_OAUTH_REFRESH_ON_START=false' }
        if ($BrokerUrl) { $lines += "GPTWEB_REQUIREMENTS_BROKER=$BrokerUrl"; $lines += "GPTWEB_REQUIREMENTS_BROKER_KEY=$(New-LocalSecret)" }
		if ($EmbeddedFrontend) {
			if (-not $CredentialFile) { throw '-EmbeddedFrontend requires -CredentialFile.' }
			$dataRoot = Join-Path ([Environment]::GetFolderPath('LocalApplicationData')) 'gptweb2api'
			New-Item -ItemType Directory -Path $dataRoot -Force | Out-Null
			$lines += "GPTWEB_RESPONSE_STATE_FILE=$(Join-Path $dataRoot 'responses.json')"
			$lines += "GPTWEB_FILE_STORE_DIR=$(Join-Path $dataRoot 'files')"
			$lines += "GPTWEB_API_STORE_DIR=$(Join-Path $dataRoot 'api')"
			$lines += 'GPTWEB_BROWSER_RELAY_URL=http://127.0.0.1:8790'
			$lines += "GPTWEB_BROWSER_RELAY_KEY=$(New-LocalSecret)"
			$lines += "GPTWEB_BROWSER_AUTH_FILE=$CredentialFile"
			$lines += 'GPTWEB_BROWSER_AUTH_MODE=bearer'
			$lines += "GPTWEB_BROWSER_PROFILE=$(Join-Path $dataRoot 'browser-profile')"
			$lines += "GPTWEB_BROWSER_RELIABILITY_STATE_FILE=$(Join-Path $dataRoot 'browser-relay-reliability.json')"
			$lines += 'GPTWEB_BROWSER_HEADLESS=false'
			$lines += 'GPTWEB_BROWSER_HIDDEN_DESKTOP=true'
			$lines += 'GPTWEB_BROWSER_CONCURRENCY=3'
			$lines += 'GPTWEB_BROWSER_STABLE_CONCURRENCY=2'
			$lines += 'GPTWEB_BROWSER_THROTTLED_CONCURRENCY=2'
			$lines += 'GPTWEB_BROWSER_DEGRADED_CONCURRENCY=1'
			$lines += 'GPTWEB_BROWSER_DEGRADE_SECONDS=120'
			$lines += 'GPTWEB_BROWSER_RECOVERY_SUCCESSES=8'
			$lines += 'GPTWEB_BROWSER_DEGRADED_MIN_INTERVAL_MS=30000'
			$lines += 'GPTWEB_BROWSER_THROTTLED_MIN_INTERVAL_MS=1000'
			$lines += 'GPTWEB_BROWSER_FRONTEND_ERROR_GRACE_SECONDS=2'
			$lines += 'GPTWEB_BROWSER_STREAM_HOLDBACK_CHARS=16'
			$lines += 'GPTWEB_BROWSER_ASSISTANT_START_TIMEOUT_SECONDS=45'
			$lines += 'GPTWEB_BROWSER_ASSISTANT_EMPTY_TIMEOUT_SECONDS=30'
			$lines += 'GPTWEB_BROWSER_ASSISTANT_OVERALL_TIMEOUT_SECONDS=210'
			$lines += 'GPTWEB_BROWSER_MAX_OUTPUT_CHARS=524288'
			$lines += 'GPTWEB_BROWSER_RELIABILITY_WINDOW=10000'
			$lines += 'GPTWEB_BROWSER_TARGET_FAILURE_PPM=100'
			$lines += 'GPTWEB_BROWSER_MIN_WARM_WORKERS=1'
			$lines += 'GPTWEB_BROWSER_IDLE_PAGE_SECONDS=60'
			$lines += 'GPTWEB_BROWSER_CONVERSATION_ID_GRACE_MS=250'
			$lines += 'GPTWEB_BROWSER_MAX_QUEUE_DEPTH=24'
			$lines += 'GPTWEB_BROWSER_MAX_BUFFERED_MIB=128'
		}
        [IO.File]::WriteAllLines($configPath, $lines, [Text.UTF8Encoding]::new($false))
		if ($EmbeddedFrontend -and -not (Test-Path -LiteralPath (Join-Path $relayRoot 'node_modules\playwright-core'))) {
			Push-Location $relayRoot
			try { npm install --ignore-scripts } finally { Pop-Location }
		}
        Write-Output 'Configuration created: .env'
        Write-Output ('Authentication source: ' + $(if ($CookieFile) { 'cookie file' } else { 'credential file' }))
        Write-Output ('Requirements broker: ' + $(if ($BrokerUrl) { 'configured' } else { 'not configured; models may work while chat remains blocked' }))
		Write-Output ('Embedded frontend: ' + $(if ($EmbeddedFrontend) { 'configured with a persistent operator browser profile' } else { 'not configured' }))
    }
    'install' {
        Import-LocalConfig
        $powerShellPath = Join-Path $env:SystemRoot 'System32\WindowsPowerShell\v1.0\powershell.exe'
		$arguments = '-WindowStyle Hidden -NoProfile -NonInteractive -ExecutionPolicy Bypass -File "' + $PSCommandPath + '" start'
        $taskAction = New-ScheduledTaskAction -Execute $powerShellPath -Argument $arguments -WorkingDirectory $projectRoot
        $logonTrigger = New-ScheduledTaskTrigger -AtLogOn -User ([Security.Principal.WindowsIdentity]::GetCurrent().Name)
		$watchdogTrigger = New-ScheduledTaskTrigger -Once -At (Get-Date).AddMinutes(1) -RepetitionInterval (New-TimeSpan -Minutes 1)
        $settings = New-ScheduledTaskSettingsSet -StartWhenAvailable -MultipleInstances IgnoreNew -ExecutionTimeLimit (New-TimeSpan -Minutes 10)
        Register-ScheduledTask -TaskName $scheduledTaskName -Action $taskAction -Trigger @($logonTrigger,$watchdogTrigger) -Settings $settings -Description 'Keeps the local gptweb2api gateway and embedded frontend running.' -Force | Out-Null
        & $PSCommandPath start
        Write-Output "Installed per-user watchdog task: $scheduledTaskName"
    }
    'start' {
		$startLock = [Threading.Mutex]::new($false, 'Local\gptweb2api-local-start')
		$startLockHeld = $false
		try {
			try {
				$startLockHeld = $startLock.WaitOne([TimeSpan]::FromSeconds(90))
			} catch [Threading.AbandonedMutexException] {
				$startLockHeld = $true
			}
			if (-not $startLockHeld) { throw 'Timed out waiting for another local start operation.' }
        Import-LocalConfig
        New-Item -ItemType Directory -Path $runtimeDir -Force | Out-Null
		$baseUrl = 'http://' + $env:GPTWEB_LISTEN
        $process = Get-GatewayProcess
		if ($process) {
			try {
				$null = Invoke-WebRequest -Uri "$baseUrl/healthz" -UseBasicParsing -TimeoutSec 3
			} catch {
				Stop-ManagedProcess -Process $process -Label 'gateway'
				Remove-Item -LiteralPath $pidPath -Force -ErrorAction SilentlyContinue
				$process = $null
			}
		}
        if (-not $process) {
            Push-Location $projectRoot
            try { go build -o $binaryPath ./cmd/gptweb2api } finally { Pop-Location }
			$process = Start-Process -FilePath $binaryPath -WorkingDirectory $projectRoot -RedirectStandardOutput $stdoutPath -RedirectStandardError $stderrPath -WindowStyle Hidden -PassThru
            Set-Content -LiteralPath $pidPath -Value $process.Id -NoNewline
        }
		$gatewayHealth = $null
		$gatewayDeadline = [DateTime]::UtcNow.AddSeconds(20)
		do {
			if ($process.HasExited) { throw "Gateway exited during startup. See $stderrPath" }
			try {
				$gatewayHealth = Invoke-WebRequest -Uri "$baseUrl/healthz" -UseBasicParsing -TimeoutSec 3
				if ([int]$gatewayHealth.StatusCode -eq 200) { break }
			} catch {
				$gatewayHealth = $null
			}
			Start-Sleep -Milliseconds 250
		} while ([DateTime]::UtcNow -lt $gatewayDeadline)
		if (-not $gatewayHealth) { throw "Gateway health check did not respond. Log: $stderrPath" }

		if ($env:GPTWEB_BROWSER_RELAY_URL) {
			# The gateway owns OAuth refresh and atomically updates the shared credential
			# file. Bootstrap it before starting the browser so unattended restarts cannot
			# deadlock on an expired access token.
			if ($env:GPTWEB_BROWSER_AUTH_MODE -ne 'profile' -and (Test-EnabledValue -Value $env:GPTWEB_OAUTH_REFRESH_ON_START -Default $false)) {
				Invoke-GatewayCredentialBootstrap -BaseUrl $baseUrl
			}

			$relaySupervisor = Get-RelaySupervisorProcess
			if (-not $relaySupervisor) {
				$orphanedRelay = Get-RelayProcess
				if ($orphanedRelay) {
					Stop-ManagedProcess -Process $orphanedRelay -Label 'orphaned embedded frontend'
				}
				Stop-OrphanedBrowserProfileProcesses
				$env:GPTWEB_BROWSER_RELAY_PID_FILE = $relayPidPath
				$relaySupervisor = Start-RelaySupervisor
				Set-Content -LiteralPath $relaySupervisorPidPath -Value $relaySupervisor.Id -NoNewline
			}
			$relayHealth = $null
			$relayHealthError = $null
			$credentialRecoveryAttempted = $false
			$relayDeadline = [DateTime]::UtcNow.AddSeconds(60)
			do {
				if ($relaySupervisor.HasExited) { throw "Embedded frontend supervisor exited during startup. See $relayStderrPath" }
				try {
					$relayHealth = Invoke-RestMethod -Uri ($env:GPTWEB_BROWSER_RELAY_URL.TrimEnd('/') + '/healthz') -Headers (Get-RelayRequestHeaders) -TimeoutSec 5
					$relayHealthError = $null
					if (Test-RelayHealthReady $relayHealth) { break }
					if (-not $credentialRecoveryAttempted -and $env:GPTWEB_BROWSER_AUTH_MODE -eq 'bearer' -and [int]$relayHealth.auth_status -eq 401) {
						$credentialRecoveryAttempted = $true
						Invoke-GatewayCredentialBootstrap -BaseUrl $baseUrl
					}
				} catch {
					$relayHealthError = $_.Exception.Message
				}
				Start-Sleep -Seconds 1
			} while ([DateTime]::UtcNow -lt $relayDeadline)
			if (-not $relayHealth) {
				throw "Embedded frontend health check did not respond: $relayHealthError. Log: $relayStderrPath"
			} elseif (-not (Test-RelayHealthReady $relayHealth)) {
				$status = if ($null -eq $relayHealth.auth_status) { 'none' } else { [string]$relayHealth.auth_status }
				throw "Embedded frontend is not ready (model probe HTTP $status, challenge=$($relayHealth.challenge), frontend_ready=$($relayHealth.frontend_ready)). Log: $relayStderrPath"
			}
		}
		try {
			$ready = Invoke-WebRequest -Uri "$baseUrl/readyz" -UseBasicParsing -TimeoutSec 10
			Write-Output ("Gateway running: $baseUrl (ready HTTP $($ready.StatusCode))")
		} catch {
			throw "Gateway started but readiness failed. Run doctor; log: $stderrPath"
		}
		} finally {
			if ($startLockHeld) { $startLock.ReleaseMutex() }
			$startLock.Dispose()
		}
    }
    'doctor' {
        Import-LocalConfig
        if (-not (Get-GatewayProcess)) { throw 'Gateway is not running. Run start first.' }
        $env:GPTWEB_SMOKE_BASE_URL = 'http://' + $env:GPTWEB_LISTEN
        $env:GPTWEB_SMOKE_API_KEY = $env:GPTWEB_API_KEY
        $env:GPTWEB_SMOKE_MODEL = 'auto'
        try {
			$readiness = Invoke-RestMethod -Uri ($env:GPTWEB_SMOKE_BASE_URL + '/readyz') -TimeoutSec 5
            Write-Output ('Readiness: auth=' + $readiness.checks.chatgpt_auth_configured + ', requirements_provider=' + $readiness.checks.requirements_provider_configured + ', browser_transport=' + $readiness.checks.browser_transport_configured)
            if (-not $readiness.checks.requirements_provider_configured -and -not $readiness.checks.browser_transport_configured) {
                Write-Output 'Warning: model discovery can succeed, but real chat may require an operator-controlled requirements broker.'
            }
        } catch {
            Write-Output 'Readiness request failed; smoke report follows.'
        }
		if ($env:GPTWEB_BROWSER_RELAY_URL) {
			$relayHealth = Invoke-RestMethod -Uri ($env:GPTWEB_BROWSER_RELAY_URL.TrimEnd('/') + '/healthz') -Headers (Get-RelayRequestHeaders) -TimeoutSec 5
			if (-not (Test-RelayHealthReady $relayHealth)) {
				$status = if ($null -eq $relayHealth.auth_status) { 'none' } else { [string]$relayHealth.auth_status }
				throw "Embedded frontend is not ready: model probe HTTP $status; challenge=$($relayHealth.challenge); frontend_ready=$($relayHealth.frontend_ready). Log: $relayStderrPath"
			}
		}
        Push-Location $projectRoot
        try { go run ./cmd/gptweb2api-smoke } finally { Pop-Location }
    }
    'status' {
        $process = Get-GatewayProcess
		$relay = Get-RelayProcess
		$relaySupervisor = Get-RelaySupervisorProcess
        if ($process) { Write-Output ("gateway running (PID $($process.Id))") } else { Write-Output 'gateway stopped' }
		if ($relay) { Write-Output ("embedded frontend running (PID $($relay.Id))") } else { Write-Output 'embedded frontend stopped' }
		if ($relaySupervisor) { Write-Output ("embedded frontend supervisor running (PID $($relaySupervisor.Id))") } else { Write-Output 'embedded frontend supervisor stopped' }
    }
    'stop' {
        $process = Get-GatewayProcess
		if ($process) { Stop-ManagedProcess -Process $process -Label 'gateway' }
		$relaySupervisor = Get-RelaySupervisorProcess
		if ($relaySupervisor) { Stop-ManagedProcess -Process $relaySupervisor -Label 'embedded frontend supervisor' }
		$relay = Get-RelayProcess
		if ($relay) { Stop-ManagedProcess -Process $relay -Label 'embedded frontend' }
		Start-Sleep -Milliseconds 250
		Stop-OrphanedBrowserProfileProcesses
		Remove-Item -LiteralPath $relaySupervisorPidPath,$relayPidPath -Force -ErrorAction SilentlyContinue
		if ($process -or $relay -or $relaySupervisor) { Write-Output 'stopped' } else { Write-Output 'already stopped' }
    }
    'uninstall' {
        & $PSCommandPath stop
        if (Get-ScheduledTask -TaskName $scheduledTaskName -ErrorAction SilentlyContinue) {
            Unregister-ScheduledTask -TaskName $scheduledTaskName -Confirm:$false
            Write-Output "Removed scheduled task: $scheduledTaskName"
        } else {
            Write-Output 'Scheduled task was not installed.'
        }
    }
}
