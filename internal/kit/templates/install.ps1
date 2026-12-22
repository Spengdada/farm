#Requires -Version 5.1
<#
  install.ps1 -- put this machine on the farm mesh and install the agent, in one shot.

  Run it ON the new machine, ELEVATED, from inside the package folder
  (or just double-click the .cmd next to it). Everything it needs sits here:

      node.txt      node id
      token.txt     per-node bearer token
      farm.exe      agent binary
      farm.toml     EasyTier config for this node (hostname + ipv4 already filled in)
      easytier\     easytier-core.exe, easytier-cli.exe, wintun.dll, Packet.dll, WinDivert64.sys

  It does, in order:
      1. sanity checks (admin, files, id shape)
      2. install EasyTier to Program Files, config to ProgramData, register service easytier-farm
      3. wait for the hub from hub.txt to answer, print peers + our mesh address
      4. install farm.exe, register service farm-agent, self-check
      5. print what to run on the control box

  Switches:
      -ReuseToken   take the token from the farm-agent service already installed here
                    (token.txt can also just say "reuse"). Use this to reinstall or move
                    the workdir without minting anything new.
      -MeshOnly     configure the mesh and stop; never touches farm-agent.
      -WorkDir X    agent work dir (default D:\farm-work, or C:\farm-work without a D:)

  Idempotent: safe to run twice. Reinstalls both services, does not mint a new identity.

  This file must stay pure ASCII: Windows PowerShell 5.1 reads .ps1 as ANSI and CJK
  turns into mojibake that breaks the parser.
#>
[CmdletBinding()]
param(
  [string]$WorkDir = '',
  [switch]$SkipMesh,
  [switch]$MeshOnly,
  [switch]$ReuseToken,
  [int]$MeshWaitSeconds = 120
)

$ErrorActionPreference = 'Stop'
$Root = if ($PSScriptRoot) { $PSScriptRoot } else { (Get-Location).Path }

$HubUrl  = 'https://hub.example.com:8710'
$HubIp   = 'hub.example.com'
$HubPort = 8710
$Fp      = ''
# Kit-generated hub.txt is "<url>|<sha256 fingerprint>"; overrides the defaults above.
$hubFile = Join-Path $Root 'hub.txt'
if (Test-Path -LiteralPath $hubFile) {
  $parts = (Get-Content -LiteralPath $hubFile -Raw).Trim() -split '\|'
  if ($parts.Count -ge 2 -and $parts[0]) {
    $HubUrl = $parts[0].Trim()
    $Fp     = $parts[1].Trim()
    $u = [Uri]$HubUrl
    $HubIp = $u.Host
    $HubPort = if ($u.Port -gt 0) { $u.Port } else { 8710 }
  }
}
if (-not $Fp) {
  Write-Host '[install] FAILED: hub.txt is missing or empty - regenerate the package with farm node kit' -ForegroundColor Red
  exit 1
}

$SvcEt   = 'easytier-farm'
$SvcFarm = 'farm-agent'

# The double-click entry keeps a Chinese name (an zhuang .cmd), spelled here with code
# points so this file stays pure ASCII.
$CmdName = [string]::Join('', @([char]0x5B89, [char]0x88C5)) + '.cmd'

function Say([string]$m)  { Write-Host "[install] $m" }
function Step([string]$m) { Write-Host ''; Write-Host "== $m" -ForegroundColor Cyan }
function Die([string]$m)  { Write-Host "[install] FAILED: $m" -ForegroundColor Red; exit 1 }
function Ok([string]$m)   { Write-Host "[install] OK: $m" -ForegroundColor Green }

# Make "farm" available from any folder, for every user on this machine.
# Machine PATH only; preserves REG_EXPAND_SZ; idempotent; broadcasts WM_SETTINGCHANGE.
function Add-MachinePath([string]$dir) {
  if (-not $dir) { return }
  $dir = $dir.TrimEnd('\')
  $base = $null
  $key = $null
  try {
    $base = [Microsoft.Win32.RegistryKey]::OpenBaseKey(
      [Microsoft.Win32.RegistryHive]::LocalMachine,
      [Microsoft.Win32.RegistryView]::Registry64)
    $key = $base.OpenSubKey('SYSTEM\CurrentControlSet\Control\Session Manager\Environment', $true)
    if (-not $key) { throw 'cannot open machine environment key' }
    $old = [string]$key.GetValue('Path', [string]::Empty,
      [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
    $parts = @()
    if ($old) { $parts = @($old -split ';' | Where-Object { $_ -and $_.Trim() }) }
    foreach ($p in $parts) {
      if ($p.TrimEnd('\') -ieq $dir) { return }
    }
    $kind = [Microsoft.Win32.RegistryValueKind]::ExpandString
    try {
      if ($key.GetValueKind('Path') -eq [Microsoft.Win32.RegistryValueKind]::String) {
        $kind = [Microsoft.Win32.RegistryValueKind]::String
      }
    } catch { }
    $key.SetValue('Path', ((@($dir) + $parts) -join ';'), $kind)
    Say "PATH      $dir"
  } finally {
    if ($key) { $key.Close() }
    if ($base) { $base.Close() }
  }
  try {
    Add-Type -Namespace FarmSetup -Name Native -MemberDefinition @'
[DllImport("user32.dll", SetLastError = true, CharSet = CharSet.Auto)]
public static extern IntPtr SendMessageTimeout(IntPtr hWnd, uint Msg, UIntPtr wParam, string lParam, uint fuFlags, uint uTimeout, out UIntPtr lpdwResult);
'@ -ErrorAction SilentlyContinue
    $r = [UIntPtr]::Zero
    [FarmSetup.Native]::SendMessageTimeout([IntPtr]0xffff, 0x001A, [UIntPtr]::Zero, 'Environment', 2, 5000, [ref]$r) | Out-Null
  } catch { }
}

function Test-Admin {
  $id = [Security.Principal.WindowsIdentity]::GetCurrent()
  (New-Object Security.Principal.WindowsPrincipal $id).IsInRole(
    [Security.Principal.WindowsBuiltInRole]::Administrator)
}

# TcpClient beats Test-NetConnection here: ~0.1 s instead of ~2 s per probe, and the
# mesh answers ICMP locally so ping tells us nothing.
function Test-Tcp([string]$ip, [int]$port, [int]$timeoutMs = 1200) {
  $c = New-Object Net.Sockets.TcpClient
  try {
    $t = $c.ConnectAsync($ip, $port)
    if (-not $t.Wait($timeoutMs)) { return $false }
    return $c.Connected
  } catch {
    return $false
  } finally {
    try { $c.Dispose() } catch { }
  }
}

function Wait-Hub([int]$seconds) {
  $deadline = (Get-Date).AddSeconds($seconds)
  while ((Get-Date) -lt $deadline) {
    if (Test-Tcp $HubIp $HubPort) { return $true }
    Start-Sleep -Seconds 2
  }
  return $false
}

function Wait-ServiceGone([string]$name, [int]$seconds = 20) {
  $deadline = (Get-Date).AddSeconds($seconds)
  while ((Get-Date) -lt $deadline) {
    $s = Get-Service -Name $name -ErrorAction SilentlyContinue
    if (-not $s -or $s.Status -eq 'Stopped') { return $true }
    Start-Sleep -Milliseconds 400
  }
  return $false
}

function Invoke-Native {
  param([Parameter(Mandatory)][string]$Exe, [string[]]$Arguments = @())
  $old = $ErrorActionPreference
  $ErrorActionPreference = 'Continue'
  try {
    $out = & $Exe @Arguments 2>&1
    $code = $LASTEXITCODE
    [pscustomobject]@{
      Code = $code
      Out  = (($out | ForEach-Object { "$_" }) -join "`n").Trim()
    }
  } finally {
    $ErrorActionPreference = $old
  }
}

# ---------------------------------------------------------------- 0. sanity
Step 'preflight'

if (-not [Environment]::Is64BitOperatingSystem) { Die '64-bit Windows is required.' }
Say 'environment ok: 64-bit Windows, PowerShell 5.1+ (prebuilt binary, no Go required)'

if (-not (Test-Admin)) {
  Write-Host ''
  Write-Host '  [!] Need administrator.' -ForegroundColor Yellow
  Write-Host "      Close this window, right-click $CmdName, Run as administrator." -ForegroundColor Yellow
  Write-Host ''
  exit 9
}

$NodeFile  = Join-Path $Root 'node.txt'
$TokenFile = Join-Path $Root 'token.txt'
$SrcFarm   = Join-Path $Root 'farm.exe'
$SrcToml   = Join-Path $Root 'farm.toml'
$SrcEt     = Join-Path $Root 'easytier'

foreach ($p in @($NodeFile, $TokenFile, $SrcFarm, $SrcToml)) {
  if (-not (Test-Path -LiteralPath $p)) {
    Die "install package is incomplete, missing $p (copy the whole package folder, not just some files)"
  }
}

$Node = (Get-Content -LiteralPath $NodeFile -Raw).Trim()
if ($Node -notmatch '^[A-Za-z0-9_-]{1,32}$') { Die "bad node id in node.txt: '$Node'" }

$Token = (Get-Content -LiteralPath $TokenFile -Raw).Trim()
if ($Token -eq 'reuse' -or $ReuseToken) {
  # Reinstalling a node that is already here: take the token out of the current service
  # registration instead of carrying it around. Never printed.
  $svcObj = Get-CimInstance Win32_Service -Filter "Name='$SvcFarm'" -ErrorAction SilentlyContinue
  if (-not $svcObj -or -not $svcObj.PathName) {
    Die 'token.txt says reuse, but there is no existing farm-agent service to read a token from'
  }
  $m = [regex]::Match($svcObj.PathName, '--token\s+"?([^"\s]+)"?')
  if (-not $m.Success) {
    Die 'existing farm-agent command line has no --token; put a real token in token.txt'
  }
  $Token = $m.Groups[1].Value
  Say 'token     reused from the existing service registration'
}
if (-not $Token) { Die 'token.txt is empty' }

if ((Get-Item -LiteralPath $SrcFarm).Length -lt 1MB) { Die "farm.exe looks wrong: $SrcFarm" }

$SumsFile = Join-Path $Root 'SHA256SUMS'
if (-not (Test-Path -LiteralPath $SumsFile)) {
  Die 'install package is incomplete, missing SHA256SUMS'
}
$wantFarm = ''
foreach ($sline in (Get-Content -LiteralPath $SumsFile)) {
  if ($sline -match '^([0-9a-fA-F]{64})\s+\*?(.+)$' -and $Matches[2].Trim() -eq 'farm.exe') {
    $wantFarm = $Matches[1].ToLower()
  }
}
if (-not $wantFarm) { Die 'SHA256SUMS has no entry for farm.exe' }
$gotFarm = (Get-FileHash -LiteralPath $SrcFarm -Algorithm SHA256).Hash.ToLower()
if ($gotFarm -ne $wantFarm) { Die "SHA256 mismatch for farm.exe (expected $wantFarm, got $gotFarm)" }
Say 'sha256    farm.exe ok'

$needEt = -not $SkipMesh
if ($needEt) {
  foreach ($f in 'easytier-core.exe', 'easytier-cli.exe', 'wintun.dll') {
    if (-not (Test-Path -LiteralPath (Join-Path $SrcEt $f))) {
      Die "easytier payload incomplete, missing easytier\$f"
    }
  }
}

if (-not $WorkDir) {
  $WorkDir = if (Test-Path -LiteralPath 'D:\') { 'D:\farm-work' } else { 'C:\farm-work' }
}

Say "node      $Node"
Say "work dir  $WorkDir"
Say "source    $Root"

# ---------------------------------------------------------------- 1. mesh
if ($needEt) {
  Step 'mesh (EasyTier)'

  $EtDir   = Join-Path $env:ProgramFiles 'EasyTier'
  $DataDir = Join-Path $env:ProgramData  'EasyTier'
  $TomlPath = Join-Path $DataDir 'farm.toml'
  $CliExe  = Join-Path $EtDir 'easytier-cli.exe'
  $CoreExe = Join-Path $EtDir 'easytier-core.exe'

  # uninstall first, otherwise the running core.exe holds a lock and the copy dies
  if (Test-Path -LiteralPath $CliExe) {
    Say 'removing old easytier service'
    (Invoke-Native -Exe $CliExe -Arguments @('service', '--name', $SvcEt, 'uninstall')) | Out-Null
    Wait-ServiceGone $SvcEt | Out-Null
  } elseif (Get-Service -Name $SvcEt -ErrorAction SilentlyContinue) {
    (Invoke-Native -Exe 'sc.exe' -Arguments @('stop', $SvcEt)) | Out-Null
    (Invoke-Native -Exe 'sc.exe' -Arguments @('delete', $SvcEt)) | Out-Null
    Start-Sleep -Seconds 1
  }
  Get-Process easytier-core -ErrorAction SilentlyContinue |
    Where-Object { $_.Path -and $_.Path.StartsWith($EtDir, 'OrdinalIgnoreCase') } |
    ForEach-Object {
      Say "stopping leftover core pid $($_.Id)"
      Stop-Process -Id $_.Id -Force -ErrorAction SilentlyContinue
    }

  New-Item -ItemType Directory -Force -Path $EtDir   | Out-Null
  New-Item -ItemType Directory -Force -Path $DataDir | Out-Null
  foreach ($f in 'easytier-core.exe', 'easytier-cli.exe', 'wintun.dll', 'Packet.dll', 'WinDivert64.sys') {
    $s = Join-Path $SrcEt $f
    if (Test-Path -LiteralPath $s) { Copy-Item -LiteralPath $s -Destination $EtDir -Force }
  }
  Get-ChildItem $EtDir | Unblock-File -ErrorAction SilentlyContinue
  Say "binaries   $((Invoke-Native -Exe $CoreExe -Arguments @('-V')).Out)"

  Copy-Item -LiteralPath $SrcToml -Destination $TomlPath -Force
  Say "config     $TomlPath"

  $i = Invoke-Native -Exe $CliExe -Arguments @(
    'service', '--name', $SvcEt, 'install',
    '--core-path', $CoreExe,
    '--service-work-dir', $DataDir,
    '--display-name', 'EasyTier farm mesh',
    '--disable-autostart', 'false',
    '--disable-restart-on-failure', 'false',
    '--', '-c', $TomlPath
  )
  if ($i.Code -ne 0) { Die "easytier service install failed (code $($i.Code))`n$($i.Out)" }

  (Invoke-Native -Exe $CliExe -Arguments @('service', '--name', $SvcEt, 'start')) | Out-Null

  $svc = Get-Service -Name $SvcEt -ErrorAction SilentlyContinue
  $deadline = (Get-Date).AddSeconds(20)
  while ((Get-Date) -lt $deadline -and (-not $svc -or $svc.Status -ne 'Running')) {
    Start-Sleep -Milliseconds 500
    $svc = Get-Service -Name $SvcEt -ErrorAction SilentlyContinue
  }
  if (-not $svc -or $svc.Status -ne 'Running') {
    Die "easytier service not running (last state $($svc.Status)); see $DataDir"
  }
  Ok "service $SvcEt $($svc.Status) / $($svc.StartType)"

  Say "waiting for $HubIp`:$HubPort (up to $MeshWaitSeconds s)"
  if (-not (Wait-Hub $MeshWaitSeconds)) {
    Write-Host ''
    Say 'peers:'
    Write-Host ((Invoke-Native -Exe $CliExe -Arguments @('peer', 'list')).Out)
    Die "mesh did not come up. Check outbound UDP/TCP 11010 and 11011, and that farm.toml has this node's ipv4."
  }
  Ok 'hub reachable'

  $addr = Get-NetIPAddress -AddressFamily IPv4 -ErrorAction SilentlyContinue |
          Where-Object { $_.IPAddress -like '10.144.*' } |
          Select-Object -First 1
  if ($addr) { Say "mesh address $($addr.IPAddress) on $($addr.InterfaceAlias)" }

  $peers = (Invoke-Native -Exe $CliExe -Arguments @('peer', 'list')).Out
  if ($peers) {
    Write-Host '--- peers ---' -ForegroundColor DarkGray
    Write-Host $peers
  }
} else {
  Step 'mesh (skipped by -SkipMesh)'
  if (-not (Test-Tcp $HubIp $HubPort 2000)) { Die "$HubIp`:$HubPort unreachable and -SkipMesh was set" }
}

if ($MeshOnly) {
  Step 'mesh only -- agent left alone'
  Write-Host ''
  Write-Host '  Mesh is configured. Nothing was done to farm-agent.' -ForegroundColor Green
  Write-Host ''
  exit 0
}

# ---------------------------------------------------------------- 2. agent
Step 'agent (farm)'

if (-not (Test-Path -LiteralPath $WorkDir)) {
  New-Item -ItemType Directory -Force -Path $WorkDir | Out-Null
}

$Dst = Join-Path $WorkDir 'farm.exe'

$svc = Get-Service -Name $SvcFarm -ErrorAction SilentlyContinue
if ($svc -and $svc.Status -ne 'Stopped') {
  Say 'stopping old agent'
  Stop-Service -Name $SvcFarm -Force -ErrorAction SilentlyContinue
  Wait-ServiceGone $SvcFarm | Out-Null
}

# the old process may still hold the image even after the service reports Stopped
$locked = $true
for ($i = 0; $i -lt 12 -and $locked; $i++) {
  try {
    Copy-Item -LiteralPath $SrcFarm -Destination $Dst -Force
    $locked = $false
  } catch {
    Start-Sleep -Milliseconds 500
  }
}
if ($locked) { Die "cannot overwrite $Dst (still in use?)" }

if ((Get-Item -LiteralPath $Dst).Length -ne (Get-Item -LiteralPath $SrcFarm).Length) {
  Die "copy mismatch at $Dst"
}
Say "installed  $Dst"
Add-MachinePath $WorkDir

$common = @('agent', '--hub', $HubUrl, '--node', $Node, '--token', $Token,
            '--workdir', $WorkDir, '--fp', $Fp)

(& $Dst @common '--service' 'uninstall' 2>$null) | Out-Null
Wait-ServiceGone $SvcFarm | Out-Null

& $Dst @common '--service' 'install'
if ($LASTEXITCODE -ne 0) { Die "agent service install failed (exit $LASTEXITCODE)" }

$svc = $null
$deadline = (Get-Date).AddSeconds(30)
while ((Get-Date) -lt $deadline) {
  Start-Sleep -Seconds 1
  $svc = Get-Service -Name $SvcFarm -ErrorAction SilentlyContinue
  if ($svc -and $svc.Status -eq 'Running') { break }
}
if (-not $svc -or $svc.Status -ne 'Running') {
  Die "agent service not running (state $($svc.Status)); check $WorkDir\logs"
}
Ok "service $SvcFarm Running"

$ver = (& $Dst version 2>&1 | Out-String).Trim()
Say "local version $ver"

# ---------------------------------------------------------------- 3. wrap up
Step 'done'
Write-Host ''
Write-Host "  $Node is on the mesh and the agent is up." -ForegroundColor Green
Write-Host ''
Write-Host '  On the control box:'
Write-Host "      farm ls --specs"
Write-Host "      farm run --node $Node `"echo ok`""
Write-Host ''
Write-Host '  This folder still holds token.txt. Delete it once the node shows ONLINE.'
Write-Host ''
