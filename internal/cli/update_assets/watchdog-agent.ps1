param(
  [Parameter(Mandatory = $true)][string]$Dst,
  [Parameter(Mandatory = $true)][string]$Bak,
  [Parameter(Mandatory = $true)][string]$StatusFile,
  [int]$TimeoutSec = 45
)
# Independent watchdog for a Windows agent update.
# It is launched as its own scheduled task BEFORE the deploy script. If the deploy
# script has started but has not reached a terminal state within $TimeoutSec, put the
# backup binary back and start the service. This caps a failed update's downtime.
# Must stay pure ASCII (Windows PowerShell 5.1 reads .ps1 as ANSI).
$ErrorActionPreference = 'Stop'
Start-Sleep -Seconds $TimeoutSec

$dir = Split-Path -Parent $StatusFile
$log = Join-Path $dir 'deploy-agent.log'
function Note([string]$m) {
  $line = "$(Get-Date -Format s) $m"
  try { Add-Content -LiteralPath $log -Value $line } catch { }
  try { Set-Content -LiteralPath $StatusFile -Value $line } catch { }
}
function Log([string]$m) {
  try { Add-Content -LiteralPath $log -Value "$(Get-Date -Format s) $m" } catch { }
}

$content = ''
try {
  if (Test-Path -LiteralPath $StatusFile) {
    $content = (Get-Content -Raw -LiteralPath $StatusFile).Trim()
  }
} catch { }

if ($content -match '^(ok|rolled back)') {
  Log 'watchdog: terminal state, no action'
  exit 0
}
if ($content -notmatch '(?m)^(start|fail)') {
  Log 'watchdog: deploy did not start, no action'
  exit 0
}
if (-not (Test-Path -LiteralPath $Bak)) {
  Note 'watchdog: backup missing, cannot rollback'
  exit 1
}

try {
  Stop-Service farm-agent -Force -NoWait -ErrorAction SilentlyContinue
  Start-Sleep -Milliseconds 500
  foreach ($p in @(Get-Process -Name farm -ErrorAction SilentlyContinue)) {
    try {
      if ($p.Path -ieq $Dst) { Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue }
    } catch { }
  }
  $copied = $false
  for ($i = 0; $i -lt 20; $i++) {
    try {
      Copy-Item -LiteralPath $Bak -Destination $Dst -Force -ErrorAction Stop
      $copied = $true
      break
    } catch { Start-Sleep -Milliseconds 500 }
  }
  if (-not $copied) { throw 'target stayed locked' }
  Start-Service farm-agent -ErrorAction SilentlyContinue
  if ((Get-Service farm-agent).Status -ne 'Running') { throw 'service did not start after rollback' }
  Note "watchdog rolled back after ${TimeoutSec}s"
  exit 0
} catch {
  Note "watchdog rollback failed: $($_.Exception.Message)"
  exit 1
}
