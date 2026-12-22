@echo off
rem Double-click entry for the farm install package: checks for admin, then runs install.ps1.
rem Deliberately does NOT self-elevate: a UAC popup is exactly what we forbid on these
rem boxes, so YOU launch it elevated (right-click -> Run as administrator).
setlocal
cd /d "%~dp0"

net session >nul 2>&1
if errorlevel 1 (
  echo.
  echo   [!] Need administrator.
  echo.
  echo   Close this window, then RIGHT-CLICK this file and pick
  echo   "Run as administrator".
  echo.
  pause
  exit /b 9
)

where powershell >nul 2>&1
if errorlevel 1 (
  echo   [!] powershell.exe not found. This box cannot run the install package.
  pause
  exit /b 8
)

powershell -NoProfile -ExecutionPolicy Bypass -File "%~dp0install.ps1" %*
set RC=%errorlevel%

echo.
if "%RC%"=="0" (
  echo   Finished. Press any key to close.
) else (
  echo   Exited with %RC%. Scroll up for the reason.
)
pause >nul
exit /b %RC%
