; Inno Setup script for the Tsukuru desktop app. Build it with
; `./build.ps1 -Installer` from desktop/, which builds the exe first and passes
; the version. The rules installer_test.go pins: a per-user install that never
; asks for elevation, a wait on the running app instead of a kill, and an
; uninstall that leaves the user's data alone.

#ifndef AppVersion
  #define AppVersion "0.0.0-dev"
#endif

[Setup]
; Never change the AppId: it is how an upgrade finds the installed copy.
AppId={{423BBE86-B279-4095-9154-3CE8B1F14674}
AppName=Tsukuru
AppVersion={#AppVersion}
AppVerName=Tsukuru {#AppVersion}
AppPublisher=Tsukuru
; Per user: %LOCALAPPDATA%\Programs\Tsukuru, no UAC prompt.
PrivilegesRequired=lowest
DefaultDirName={autopf}\Tsukuru
DisableProgramGroupPage=yes
DisableDirPage=auto
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
; The mutex Wails' single-instance lock holds while the app runs. Setup and
; uninstall ask the user to quit from the tray, so the Node drains its agents
; instead of being killed mid-run.
AppMutex=wails-app-dev.tsukuru.desktop-sim
CloseApplications=no
SetupIconFile=..\internal\brand\assets\tsukuru.ico
UninstallDisplayIcon={app}\tsukuru-desktop.exe
UninstallDisplayName=Tsukuru
OutputDir=..\dist
OutputBaseFilename=tsukuru-setup
Compression=lzma2
SolidCompression=yes
WizardStyle=modern

[Tasks]
Name: "desktopicon"; Description: "{cm:CreateDesktopIcon}"; GroupDescription: "{cm:AdditionalIcons}"; Flags: unchecked

[Files]
Source: "..\tsukuru-desktop.exe"; DestDir: "{app}"; Flags: ignoreversion

[Icons]
Name: "{autoprograms}\Tsukuru"; Filename: "{app}\tsukuru-desktop.exe"
Name: "{autodesktop}\Tsukuru"; Filename: "{app}\tsukuru-desktop.exe"; Tasks: desktopicon

[Run]
Filename: "{app}\tsukuru-desktop.exe"; Description: "{cm:LaunchProgram,Tsukuru}"; Flags: nowait postinstall skipifsilent

[Code]
const
  ToastKey = 'Software\Classes\AppUserModelId\Tsukuru';

// The app registers its toast activator per user each time it runs (Wails'
// notification service): an AppUserModelId key whose CustomActivator names a
// CLSID, whose LocalServer32 is this exe. Remove both once the exe is gone. The
// CLSID is read from the key, never guessed, and only a {GUID} is deleted.
procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
var
  Clsid: String;
begin
  if CurUninstallStep <> usPostUninstall then
    Exit;
  if RegQueryStringValue(HKCU, ToastKey, 'CustomActivator', Clsid) and
     (Length(Clsid) = 38) and (Clsid[1] = '{') and (Clsid[38] = '}') then
    RegDeleteKeyIncludingSubkeys(HKCU, 'Software\Classes\CLSID\' + Clsid);
  RegDeleteKeyIncludingSubkeys(HKCU, ToastKey);
end;
