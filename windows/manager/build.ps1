# Build the Windows desktop layer for the farm console.
#
#   powershell -ExecutionPolicy Bypass -File farm\windows\manager\build.ps1
#
# Outputs:
#   dist\FarmManager.exe   tray + control center (asInvoker)
#   dist\FarmSetup.exe     single-file installer (requireAdministrator)
#   payload\Uninstall.exe  standalone uninstaller
#
# Requires: go on PATH (or C:\env\go\bin\go.exe), .NET Framework 4.x csc.
# The installer embeds farm.exe, FarmManager.exe, Uninstall.exe and farm.ico.

[CmdletBinding()]
param(
  [switch]$SkipGo
)

$ErrorActionPreference = 'Stop'
$root = $PSScriptRoot
$farmRoot = (Resolve-Path (Join-Path $root '..\..')).Path
$src = Join-Path $root 'src'
$assets = Join-Path $root 'assets'
$payload = Join-Path $root 'payload'
$dist = Join-Path $root 'dist'

New-Item -ItemType Directory -Force $payload | Out-Null
New-Item -ItemType Directory -Force $dist | Out-Null

$csc = Join-Path $env:WINDIR 'Microsoft.NET\Framework64\v4.0.30319\csc.exe'
if (-not (Test-Path $csc)) {
  $csc = Join-Path $env:WINDIR 'Microsoft.NET\Framework\v4.0.30319\csc.exe'
}
if (-not (Test-Path $csc)) { throw 'csc.exe not found (.NET Framework 4.x required)' }

function Compile([string]$out, [string]$manifest, [string[]]$files, [string[]]$resources) {
  $cargs = @(
    '/nologo', '/target:winexe', '/platform:anycpu', '/optimize+', '/codepage:65001',
    ('/win32icon:' + (Join-Path $assets 'farm.ico')),
    ('/win32manifest:' + $manifest),
    '/r:System.dll', '/r:System.Drawing.dll', '/r:System.Windows.Forms.dll', '/r:System.Core.dll'
  )
  foreach ($r in $resources) { $cargs += ('/resource:' + $r) }
  $cargs += ('/out:' + $out)
  $cargs += $files
  & $csc @cargs
  if ($LASTEXITCODE -ne 0) { throw "compile failed: $out" }
}

if (-not $SkipGo) {
  $go = 'go'
  $goExe = 'C:\env\go\bin\go.exe'
  if (Test-Path $goExe) { $go = $goExe }
  Push-Location $farmRoot
  try {
    & $go build -trimpath -ldflags '-s -w' -o (Join-Path $payload 'farm.exe') .\cmd\farm
    if ($LASTEXITCODE -ne 0) { throw 'go build failed' }
  } finally { Pop-Location }
}

$managerFiles = @(
  (Join-Path $src 'Theme.cs'), (Join-Path $src 'Ui.cs'), (Join-Path $src 'ServiceApi.cs'),
  (Join-Path $src 'AppConfig.cs'), (Join-Path $src 'ManagerForm.cs'), (Join-Path $src 'TrayApp.cs'),
  (Join-Path $src 'Program.cs')
)
$managerResources = @(
  ((Join-Path $assets 'farm.ico') + ',farm.ico')
)
Compile (Join-Path $dist 'FarmManager.exe') (Join-Path $src 'manager.manifest') $managerFiles $managerResources

$setupFiles = @(
  (Join-Path $src 'Theme.cs'), (Join-Path $src 'Ui.cs'), (Join-Path $src 'ServiceApi.cs'),
  (Join-Path $src 'AppConfig.cs'), (Join-Path $src 'SystemPath.cs'), (Join-Path $src 'SetupEngine.cs'),
  (Join-Path $src 'SetupForm.cs'), (Join-Path $src 'SetupProgram.cs')
)
$noResources = @()
Compile (Join-Path $payload 'Uninstall.exe') (Join-Path $src 'setup.manifest') $setupFiles $noResources

Copy-Item (Join-Path $dist 'FarmManager.exe') (Join-Path $payload 'FarmManager.exe') -Force

$setupResources = @(
  ((Join-Path $payload 'farm.exe') + ',farm.exe'),
  ((Join-Path $payload 'FarmManager.exe') + ',FarmManager.exe'),
  ((Join-Path $payload 'Uninstall.exe') + ',Uninstall.exe'),
  ((Join-Path $assets 'farm.ico') + ',farm.ico')
)
Compile (Join-Path $dist 'FarmSetup.exe') (Join-Path $src 'setup.manifest') $setupFiles $setupResources

Write-Host ''
Write-Host 'Built:'
Get-ChildItem $dist -Filter '*.exe' | ForEach-Object {
  Write-Host ('  ' + $_.FullName + '  ' + [math]::Round($_.Length / 1MB, 2) + ' MB')
}




