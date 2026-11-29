; Inno Setup 6.3+. Per-user installation; settings and bindings survive uninstall.
#ifndef AppVersion
 #error AppVersion is required
#endif
#ifndef Architecture
 #define Architecture "amd64"
#endif
[Setup]
AppId={{D04D8562-5A09-45CF-9918-3F2B3CD9A7D4}
AppName=OpenPlayX Connector
AppVersion={#AppVersion}
AppPublisher=OpenPlayX
AppPublisherURL=https://openplayx.com
AppSupportURL=https://github.com/openplayx/openplayx-connector/issues
DefaultDirName={localappdata}\Programs\OpenPlayX Connector
DisableProgramGroupPage=yes
PrivilegesRequired=lowest
#if Architecture == "arm64"
ArchitecturesAllowed=arm64
ArchitecturesInstallIn64BitMode=arm64
#else
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
#endif
OutputDir={#OutputDir}
OutputBaseFilename={#OutputBaseFilename}
SetupIconFile={#SetupIconFile}
UninstallDisplayIcon={app}\app_icon.ico
Compression=lzma2
SolidCompression=yes
WizardStyle=modern
LicenseFile={#SourceDir}\COPYING
AppMutex=Local\OpenPlayXConnector
CloseApplications=yes
RestartApplications=no

[Languages]
Name: "english"; MessagesFile: "compiler:Default.isl"

[Tasks]
Name: "desktopicon"; Description: "{cm:CreateDesktopIcon}"; Flags: unchecked
Name: "startup"; Description: "Start Connector in the background when I sign in"; Flags: unchecked

[Files]
Source: "{#SourceDir}\*"; DestDir: "{app}"; Flags: ignoreversion recursesubdirs createallsubdirs

[Icons]
Name: "{userprograms}\OpenPlayX Connector"; Filename: "{app}\OpenPlayX Connector.exe"; IconFilename: "{app}\app_icon.ico"
Name: "{userdesktop}\OpenPlayX Connector"; Filename: "{app}\OpenPlayX Connector.exe"; IconFilename: "{app}\app_icon.ico"; Tasks: desktopicon

[Registry]
Root: HKCU; Subkey: "Software\Microsoft\Windows\CurrentVersion\Run"; ValueType: string; ValueName: "OpenPlayXConnector"; ValueData: """{app}\OpenPlayX Connector.exe"" --no-browser"; Tasks: startup; Flags: uninsdeletevalue

[Run]
Filename: "{app}\OpenPlayX Connector.exe"; Description: "{cm:LaunchProgram,OpenPlayX Connector}"; Flags: nowait postinstall skipifsilent
