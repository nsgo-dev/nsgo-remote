@echo off
rem Builds the driver package into ..\amd64: nsgoremotehid.dll, its INF and
rem an unsigned catalog, which each machine signs as it installs them.
rem Needs Visual Studio's C++ build tools, the Windows SDK and the WDK.
setlocal
set UMDF=2.25
set HERE=%~dp0
set OUT=%HERE%..\amd64
set OBJ=%TEMP%\nsgoremotehid-build

set VSWHERE=%ProgramFiles(x86)%\Microsoft Visual Studio\Installer\vswhere.exe
for /f "usebackq delims=" %%i in (`"%VSWHERE%" -latest -products * -requires Microsoft.VisualStudio.Component.VC.Tools.x86.x64 -property installationPath`) do set VS=%%i
if not defined VS (echo Visual Studio's C++ build tools are missing & exit /b 1)
call "%VS%\VC\Auxiliary\Build\vcvars64.bat" >nul || exit /b 1

set KITS=%ProgramFiles(x86)%\Windows Kits\10
for /f "delims=" %%v in ('dir /b /ad /o-n "%KITS%\Include\10.*"') do if not defined SDK if exist "%KITS%\Lib\%%v\um\x64\vhfum.lib" set SDK=%%v
if not defined SDK (echo the WDK, with vhfum.lib, is missing & exit /b 1)

if exist "%OBJ%" rmdir /s /q "%OBJ%"
mkdir "%OBJ%" || exit /b 1

cl /nologo /c /W4 /WX /external:anglebrackets /external:W0 /O2 /GS /guard:cf /Gy /MT /Zi /std:c17 ^
  /DUNICODE /D_UNICODE /DWIN32_LEAN_AND_MEAN /DUMDF_USING_NTSTATUS ^
  /D_WIN32_WINNT=0x0A00 /DNTDDI_VERSION=0x0A000004 ^
  /DUMDF_VERSION_MAJOR=2 /DUMDF_VERSION_MINOR=25 ^
  /I"%KITS%\Include\wdf\umdf\%UMDF%" /I"%KITS%\Include\%SDK%\um" /I"%KITS%\Include\%SDK%\shared" ^
  /I"%KITS%\Include\%SDK%\ucrt" ^
  /Fo"%OBJ%\\" /Fd"%OBJ%\\" "%HERE%nsgoremotehid.c" || exit /b 1

link /nologo /DLL /MACHINE:X64 /SUBSYSTEM:WINDOWS /DYNAMICBASE /NXCOMPAT /HIGHENTROPYVA ^
  /GUARD:CF /OPT:REF /OPT:ICF /DEBUG /PDBALTPATH:%%_PDB%% /BREPRO ^
  /OUT:"%OBJ%\nsgoremotehid.dll" /PDB:"%OBJ%\nsgoremotehid.pdb" "%OBJ%\nsgoremotehid.obj" ^
  /LIBPATH:"%KITS%\Lib\wdf\umdf\x64\%UMDF%" /LIBPATH:"%KITS%\Lib\%SDK%\um\x64" /LIBPATH:"%KITS%\Lib\%SDK%\ucrt\x64" ^
  WdfDriverStubUm.lib vhfum.lib ntdll.lib kernel32.lib || exit /b 1

if exist "%OUT%" rmdir /s /q "%OUT%"
mkdir "%OUT%" || exit /b 1
copy /y "%OBJ%\nsgoremotehid.dll" "%OUT%\" >nul || exit /b 1
copy /y "%HERE%nsgoremotehid.inf" "%OUT%\" >nul || exit /b 1

set INF2CAT=%KITS%\bin\%SDK%\x86\Inf2Cat.exe
if not exist "%INF2CAT%" set INF2CAT=%KITS%\bin\x86\Inf2Cat.exe
"%INF2CAT%" /driver:"%OUT%" /os:10_RS3_X64 /uselocaltime || exit /b 1
echo built %OUT%
