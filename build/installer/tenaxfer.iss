; Tenaxfer installer (Inno Setup 6). Built by CI: iscc /DMyVersion=0.6.0 build/installer/tenaxfer.iss
; Per-user install without admin rights, so the app can update itself (it replaces its own exe).
#ifndef MyVersion
  #define MyVersion "0.0.0"
#endif
; numeric only (file properties); MyVersion may be e.g. "dev-1a2b3c4" or "0.6.0-rc1"
#ifndef MyVersionInfo
  #define MyVersionInfo "0.0.0"
#endif

[Setup]
; never change the AppId – the app updates "Apps & features" through it (update_windows.go)
AppId={{6E0B7A52-3C1D-4F8E-9A27-5D4C8B1E2F63}
AppName=Tenaxfer
AppVersion={#MyVersion}
AppPublisher=trelowney
AppPublisherURL=https://github.com/trelowney/tenaxfer
AppSupportURL=https://github.com/trelowney/tenaxfer/issues
AppUpdatesURL=https://github.com/trelowney/tenaxfer/releases
VersionInfoVersion={#MyVersionInfo}
PrivilegesRequired=lowest
DefaultDirName={localappdata}\Programs\Tenaxfer
DisableDirPage=yes
DisableProgramGroupPage=yes
DisableReadyPage=yes
UninstallDisplayName=Tenaxfer
UninstallDisplayIcon={app}\Tenaxfer.exe
SetupIconFile=..\windows\icon.ico
OutputDir=..\bin
OutputBaseFilename=Tenaxfer-Setup
Compression=lzma2/max
SolidCompression=yes
WizardStyle=modern
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
CloseApplications=yes
RestartApplications=no

[Languages]
Name: "en"; MessagesFile: "compiler:Default.isl"
Name: "cs"; MessagesFile: "compiler:Languages\Czech.isl"

[Tasks]
Name: "desktopicon"; Description: "{cm:CreateDesktopIcon}"; GroupDescription: "{cm:AdditionalIcons}"; Flags: unchecked

[Files]
Source: "..\bin\Tenaxfer.exe"; DestDir: "{app}"; Flags: ignoreversion

[INI]
; marks the installed copy: data go to %APPDATA%\Tenaxfer instead of next to the exe
Filename: "{app}\tenaxfer-installed.ini"; Section: "Tenaxfer"; Key: "installed"; String: "1"

[Registry]
; .nzb files: Tenaxfer is offered in "Open with" (and opens them when nothing else is set) – an existing
; default app for .nzb is left alone
Root: HKCU; Subkey: "Software\Classes\Tenaxfer.nzb"; ValueType: string; ValueName: ""; ValueData: "NZB file"; Flags: uninsdeletekey
Root: HKCU; Subkey: "Software\Classes\Tenaxfer.nzb\DefaultIcon"; ValueType: string; ValueName: ""; ValueData: "{app}\Tenaxfer.exe,0"
Root: HKCU; Subkey: "Software\Classes\Tenaxfer.nzb\shell\open\command"; ValueType: string; ValueName: ""; ValueData: """{app}\Tenaxfer.exe"" ""%1"""
Root: HKCU; Subkey: "Software\Classes\.nzb\OpenWithProgids"; ValueType: string; ValueName: "Tenaxfer.nzb"; ValueData: ""; Flags: uninsdeletevalue

[Icons]
Name: "{userprograms}\Tenaxfer"; Filename: "{app}\Tenaxfer.exe"
Name: "{userdesktop}\Tenaxfer"; Filename: "{app}\Tenaxfer.exe"; Tasks: desktopicon

[Run]
Filename: "{app}\Tenaxfer.exe"; Description: "{cm:LaunchProgram,Tenaxfer}"; Flags: nowait postinstall skipifsilent

[UninstallDelete]
; leftovers of self-updates; the user's data in %APPDATA%\Tenaxfer stay
Type: files; Name: "{app}\Tenaxfer.exe.old"
Type: files; Name: "{app}\Tenaxfer.exe.new"
Type: files; Name: "{app}\tenaxfer-installed.ini"
Type: dirifempty; Name: "{app}"
