@echo off
setlocal
cd /d "%~dp0stage_mgr_go"

rem Log what Stage For Daryl decides to
rem %LOCALAPPDATA%\Stage For Daryl\debug.log (debug.prev.log for the run before).
set "STAGEMANAGER_DEBUG=1"
rem MyGo logs each frame of its windows that takes over 8 ms to the same
rem log: how long building, laying out, painting and presenting it took.
set "MYGO_FRAME_STATS=1"

set "OUT=build\windows-amd64\Stage For Daryl.exe"
set "TASKLIST=%SystemRoot%\System32\tasklist.exe"
set "FIND=%SystemRoot%\System32\find.exe"

rem An instance is already running: ask it to quit first so parked windows go home.
"%TASKLIST%" /fi "imagename eq Stage For Daryl.exe" /fo csv 2>nul | "%FIND%" /i "Stage For Daryl.exe" >nul
if not errorlevel 1 (
    echo Stopping the running Stage For Daryl...
    if exist "%OUT%" "%OUT%" --quit
    timeout /t 2 >nul 2>&1
)

rem mygo build embeds the icon, manifest and version (a temporary .syso that
rem plain "go build" never sees) and writes the installer next to the exe.
echo Packaging Stage For Daryl...
go tool mygo build
if errorlevel 1 (
    echo.
    echo Build failed. See the errors above.
    pause
    exit /b 1
)

echo.
echo Exe:   %CD%\%OUT%
for %%f in ("%OUT%\..\*Setup*.exe") do echo Setup: %%~ff

start "" "%OUT%"
echo Started: %CD%\%OUT%
timeout /t 2 >nul 2>&1
exit /b 0
