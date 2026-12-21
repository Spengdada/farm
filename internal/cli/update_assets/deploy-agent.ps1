param(
  [Parameter(Mandatory = $true)][string]$Src,
  [Parameter(Mandatory = $true)][string]$Dst,
  [string]$StatusFile = 'D:\farm-work\_deploy\deploy-agent-status.txt',
  [int]$DelaySec = 2
)
# Deploy a new agent binary on a live Windows node. Launched by the running agent
# (LocalSystem, hidden window): wait -> stop service -> backup -> swap -> start -> self-check.
# Rolls back to <Dst>.prev on any failure and writes the verdict into $StatusFile.
#
# -Dst is mandatory: read the real ImagePath from the service, never guess it.
# Stop-Service returning does NOT mean the process has released the exe. Wait for
# the process from this exact path to disappear, retry the copy, and verify its size.
#
# NOTE: this file must stay pure ASCII. Windows PowerShell 5.1 reads .ps1 as ANSI
# unless there is a UTF-8 BOM, and CJK text turns into mojibake that breaks the parser.
$ErrorActionPreference = 'Stop'
Start-Sleep -Seconds $DelaySec

$dir = Split-Path -Parent $StatusFile
if (-not (Test-Path -LiteralPath $dir)) { New-Item -ItemType Directory -Force -Path $dir | Out-Null }
$log = Join-Path $dir 'deploy-agent.log'

function Note([string]$m) {
  $line = "$(Get-Date -Format s) $m"
  try { Add-Content -LiteralPath $log -Value $line } catch { }
  try { Set-Content -LiteralPath $StatusFile -Value $line } catch { }
}

# Wait until no process is running from this exact exe path.
function Wait-AgentGone([string]$exe, [int]$seconds) {
  $deadline = (Get-Date).AddSeconds($seconds)
  while ((Get-Date) -lt $deadline) {
    $alive = $false
    foreach ($p in @(Get-Process -Name farm -ErrorAction SilentlyContinue)) {
      try { if ($p.Path -ieq $exe) { $alive = $true; break } } catch { }
    }
    if (-not $alive) { return $true }
    Start-Sleep -Milliseconds 300
  }
  return $false
}

$bak = "$Dst.prev"
$bakTmp = "$bak.tmp"
$backedUp = $false
$zipSrc = $null
# A previous successful update may have left <Dst>.prev behind. It is not a valid
# backup for this run, so clear it before any failure path can observe it.
try {
  Remove-Item -LiteralPath $bak -Force -ErrorAction SilentlyContinue
  Remove-Item -LiteralPath $bakTmp -Force -ErrorAction SilentlyContinue
} catch { }
try {
  # Accept a .zip payload: the CLI ships farm.zip to halve the transfer time.
  if ($Src -like '*.zip') {
    $zipSrc = $Src
    $tmpDir = Join-Path ([System.IO.Path]::GetTempPath()) ('farm-update-' + [guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Force -Path $tmpDir | Out-Null
    Expand-Archive -LiteralPath $zipSrc -DestinationPath $tmpDir -Force
    $inner = @(Get-ChildItem -LiteralPath $tmpDir -Filter '*.exe' | Select-Object -First 1)
    if ($inner.Count -eq 0) { throw "zip has no exe: $zipSrc" }
    $Src = $inner[0].FullName
  }
  if (-not (Test-Path -LiteralPath $Src)) { throw "src missing: $Src" }
  if (-not (Test-Path -LiteralPath $Dst)) { throw "dst missing, check service ImagePath first: $Dst" }
  $newLen = (Get-Item -LiteralPath $Src).Length
  if ($newLen -lt 1MB) { throw "src too small, not a complete binary: $newLen" }
  if ($newLen -eq (Get-Item -LiteralPath $Dst).Length) {
    $same = (Get-FileHash -LiteralPath $Src -Algorithm SHA256).Hash -eq `
            (Get-FileHash -LiteralPath $Dst -Algorithm SHA256).Hash
    if ($same) { Note "skip: target already identical ($newLen bytes)"; return }
  }

  Stop-Service farm-agent -Force -NoWait -ErrorAction Stop
  if (-not (Wait-AgentGone -exe $Dst -seconds 20)) {
    # SCM recovery (5s/15s/60s) restarts the exe right after Stop-Service, so waiting
    # alone never succeeds. Kill that leftover by PID (never by name), then wait again.
    foreach ($p in @(Get-Process -Name farm -ErrorAction SilentlyContinue)) {
      try {
        if ($p.Path -ieq $Dst) {
          Note "killing leftover pid $($p.Id) (SCM recovery respawned it)"
          Stop-Process -Id $p.Id -Force -ErrorAction Stop
        }
      } catch { }
    }
    Stop-Service farm-agent -Force -NoWait -ErrorAction SilentlyContinue
    if (-not (Wait-AgentGone -exe $Dst -seconds 15)) { throw "process still alive after stop + kill, aborting swap" }
  }

  Copy-Item -LiteralPath $Dst -Destination $bakTmp -Force -ErrorAction Stop
  Move-Item -LiteralPath $bakTmp -Destination $bak -Force -ErrorAction Stop
  $backedUp = $true
  # Only now is the backup safe for the watchdog or this script to restore.
  Note 'start'
  $copied = $false
  for ($i = 0; $i -lt 12; $i++) {
    try {
      Copy-Item -LiteralPath $Src -Destination $Dst -Force -ErrorAction Stop
      $copied = $true
      break
    } catch {
      Start-Sleep -Milliseconds 500
    }
  }
  if (-not $copied) { throw "copy failed: target stayed locked" }

  $gotLen = (Get-Item -LiteralPath $Dst).Length
  if ($gotLen -ne $newLen) { throw "size mismatch after swap: want $newLen got $gotLen" }

  Start-Service farm-agent -ErrorAction Stop
  Start-Sleep -Seconds 4
  if ((Get-Service farm-agent).Status -ne 'Running') { throw "service is not Running" }
  Note "ok $Dst $newLen"
  try { Remove-Item -LiteralPath $Src -Force -ErrorAction SilentlyContinue } catch { }
  if ($zipSrc) { try { Remove-Item -LiteralPath $zipSrc -Force -ErrorAction SilentlyContinue } catch { } }
}
catch {
  $why = $_.Exception.Message
  Note "fail: $why"
  if ($backedUp -and (Test-Path -LiteralPath $bak)) {
    try {
      Copy-Item -LiteralPath $bak -Destination $Dst -Force
      Start-Service farm-agent -ErrorAction SilentlyContinue
      Note "rolled back: $why"
    } catch { }
  }
  throw
}
