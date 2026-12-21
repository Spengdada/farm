# farm hub one-click installer for Windows (PowerShell 5.1+). ASCII only: PS 5.1 reads .ps1 as ANSI.
#
# Usage (Administrator PowerShell):
#   irm https://github.com/Spengdada/farm/releases/latest/download/install-hub.ps1 | iex
#
# Optional environment variables:
#   FARM_VERSION           e.g. 1.0.0 (default: latest release)
#   FARM_DIR               state dir, default C:\ProgramData\farm
#   FARM_LISTEN            listen address, default 0.0.0.0:8710
#   FARM_FORCE             1 = redo an existing nodes.yaml (rotates the admin token)
#   FARM_ALLOW_DYNAMIC_IP  1 = continue when the fixed public IP self-check fails
#   FARM_PUBLIC_URL        address advertised to agents, e.g. https://1.2.3.4:8710
#   FARM_MESH_SECRET       optional EasyTier network secret
#   FARM_MESH_NAME         optional mesh name, default farm
#   FARM_PEER              optional mesh peers, separate multiple with ';'

$ErrorActionPreference = 'Stop'

function Write-Step([string]$msg) { Write-Host "[farm] $msg" }

try { [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12 } catch {}

Write-Step 'checking environment (PowerShell 5.1+, x64 Windows, Administrator)'
if ($PSVersionTable.PSVersion -lt [Version]'5.1') { throw 'PowerShell 5.1 or newer is required.' }
if (-not (Get-Command New-NetFirewallRule -ErrorAction SilentlyContinue)) {
  throw 'NetSecurity module is required (New-NetFirewallRule not found).'
}

$me = [Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()
if (-not $me.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
  throw 'Run this in an elevated PowerShell (Run as Administrator).'
}
if ($env:PROCESSOR_ARCHITECTURE -ne 'AMD64') { throw 'Only x64 Windows is supported.' }
Write-Step 'environment ok (prebuilt binary, no Go required)'

$version = $env:FARM_VERSION
if ([string]::IsNullOrWhiteSpace($version)) {
  $base = 'https://github.com/Spengdada/farm/releases/latest/download'
} else {
  $version = $version.TrimStart('v')
  $base = "https://github.com/Spengdada/farm/releases/download/v$version"
}
$dir = if ([string]::IsNullOrWhiteSpace($env:FARM_DIR)) { Join-Path $env:ProgramData 'farm' } else { $env:FARM_DIR }
$listen = if ([string]::IsNullOrWhiteSpace($env:FARM_LISTEN)) { '0.0.0.0:8710' } else { $env:FARM_LISTEN }

$tmp = Join-Path ([IO.Path]::GetTempPath()) ('farm-hub-' + [Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Force -Path $tmp | Out-Null
$exe = Join-Path $tmp 'farm-windows-amd64.exe'

try {
  Write-Step "downloading $base/farm-windows-amd64.exe"
  Invoke-WebRequest -UseBasicParsing -Uri "$base/farm-windows-amd64.exe" -OutFile $exe

  Write-Step "downloading $base/SHA256SUMS"
  $sumsPath = Join-Path $tmp 'SHA256SUMS'
  Invoke-WebRequest -UseBasicParsing -Uri "$base/SHA256SUMS" -OutFile $sumsPath
  $line = Get-Content -LiteralPath $sumsPath -ErrorAction Stop |
    Where-Object { $_ -match '\*?farm-windows-amd64\.exe\s*$' } | Select-Object -First 1
  if (-not $line) { throw 'SHA256SUMS has no entry for farm-windows-amd64.exe' }
  $want = (($line.Trim() -split '\s+')[0]).ToLower()
  if ($want -notmatch '^[0-9a-f]{64}$') { throw 'SHA256SUMS entry is malformed' }
  $got = (Get-FileHash -LiteralPath $exe -Algorithm SHA256).Hash.ToLower()
  if ($want -ne $got) { throw "SHA256 mismatch: expected $want got $got" }
  Write-Step 'SHA256 verified'

  $installDir = Join-Path $env:ProgramFiles 'farm'
  New-Item -ItemType Directory -Force -Path $installDir | Out-Null
  $dst = Join-Path $installDir 'farm.exe'
  $svc = Get-Service -Name farm-hub -ErrorAction SilentlyContinue
  if ($svc -and $svc.Status -ne 'Stopped') {
    Write-Step 'stopping existing farm-hub service'
    Stop-Service -Name farm-hub -Force
  }
  Copy-Item -LiteralPath $exe -Destination $dst -Force

  $cfg = Join-Path $dir 'nodes.yaml'
  if ((Test-Path -LiteralPath $cfg) -and ($env:FARM_FORCE -ne '1')) {
    Write-Step "existing $cfg, skip init (set FARM_FORCE=1 to redo)"
  } else {
    $initArgs = @('hub', 'init', '--dir', $dir, '--listen', $listen)
    if ($env:FARM_FORCE -eq '1') { $initArgs += '--force' }
    if ($env:FARM_ALLOW_DYNAMIC_IP -eq '1') { $initArgs += '--allow-dynamic-ip' }
    if (-not [string]::IsNullOrWhiteSpace($env:FARM_PUBLIC_URL)) {
      $initArgs += @('--public-url', $env:FARM_PUBLIC_URL.Trim())
    }
    if (-not [string]::IsNullOrWhiteSpace($env:FARM_MESH_SECRET)) {
      $meshName = if ([string]::IsNullOrWhiteSpace($env:FARM_MESH_NAME)) { 'farm' } else { $env:FARM_MESH_NAME.Trim() }
      $initArgs += @('--mesh-secret', $env:FARM_MESH_SECRET, '--mesh-name', $meshName)
      if (-not [string]::IsNullOrWhiteSpace($env:FARM_PEER)) {
        foreach ($p in ($env:FARM_PEER -split ';')) {
          if (-not [string]::IsNullOrWhiteSpace($p)) { $initArgs += @('--peer', $p.Trim()) }
        }
      }
    }
    & $dst @initArgs
    if ($LASTEXITCODE -ne 0) { throw "hub init failed (exit $LASTEXITCODE)" }
  }

  if (-not (Get-NetFirewallRule -DisplayName 'Farm Hub 8710' -ErrorAction SilentlyContinue)) {
    New-NetFirewallRule -DisplayName 'Farm Hub 8710' -Direction Inbound -Action Allow -Protocol TCP -LocalPort 8710 | Out-Null
  }

  & $dst hub --config $cfg --service install
  if ($LASTEXITCODE -ne 0) { throw "service install failed (exit $LASTEXITCODE)" }
  & $dst hub --config $cfg --service start
  if ($LASTEXITCODE -ne 0) { throw "service start failed (exit $LASTEXITCODE)" }
  Start-Sleep -Seconds 2
  Get-Service -Name farm-hub -ErrorAction SilentlyContinue | Format-Table -AutoSize

  Write-Host ''
  Write-Host 'Done. Verify:'
  Write-Host '  curl.exe -k https://127.0.0.1:8710/v1/healthz'
  Write-Host '  Get-Service farm-hub'
} finally {
  Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue
}
