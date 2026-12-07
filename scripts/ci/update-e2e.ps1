# End-to-end test of the in-app update, exactly as a user does it: the real window offers the new version,
# "Update and restart" is clicked, and the new version must be running with every setting and server kept.
# The window is driven through Windows UI Automation (what screen readers use) – buttons are found by their
# visible name and pressed. Covers the installed copy (installer → %LOCALAPPDATA%\Programs, data in %APPDATA%)
# and the portable exe; locally also a damaged download (must change nothing) and switching the check off.
param(
  [Parameter(Mandatory)] [string] $OldSetup,   # installer of the old version
  [Parameter(Mandatory)] [string] $OldExe,     # the same old version as a portable exe
  [string] $NewExe,                            # the version offered as the update (local test)
  [Parameter(Mandatory)] [string] $OldVersion, # e.g. v0.0.1
  [Parameter(Mandatory)] [string] $NewVersion, # e.g. v0.0.2
  [switch] $Live                               # no local server: the real GitHub release (latest) is the update
)
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName UIAutomationClient, UIAutomationTypes
$AE = [System.Windows.Automation.AutomationElement]
$work = New-Item -ItemType Directory -Force (Join-Path $env:RUNNER_TEMP 'update-e2e')
$srv = New-Item -ItemType Directory -Force (Join-Path $work 'srv')
$env:TENAXFER_UPDATE_URL = if ($Live) { $null } else { 'http://127.0.0.1:8765/latest.json' }

# names of the buttons in both UI languages (the test switches the app to Czech)
$UPDATE = 'Update and restart', 'Aktualizovat a restartovat'
$SETTINGS = 'Settings', 'Nastavení'
$ABOUTTAB = 'About and updates', 'O aplikaci a aktualizace'
$CHECKNOW = 'Check now', 'Zkontrolovat teď'

function Sha([string] $f) { (Get-FileHash $f -Algorithm SHA256).Hash.ToLower() }
function Manifest([string] $ver, [string] $sha, [long] $size) {
  if ($Live) { return }
  @{ version = $ver; notes = "**New in $ver**`n- Test update"; exe = @{ url = 'http://127.0.0.1:8765/Tenaxfer.exe'; sha256 = $sha; size = $size } } |
    ConvertTo-Json -Depth 4 | Set-Content (Join-Path $srv 'latest.json') -Encoding utf8NoBOM
}
function Running { @(Get-Process Tenaxfer -ErrorAction SilentlyContinue) }
function Window {
  foreach ($p in Running) { $p.Refresh(); if ($p.MainWindowHandle -ne 0) { return $AE::FromHandle($p.MainWindowHandle) } }
}
# the first element whose name is one of $names (exact) or contains $part
function Find([string[]] $names, [string] $part = '') {
  $w = Window
  if (-not $w) { return $null }
  foreach ($e in $w.FindAll([System.Windows.Automation.TreeScope]::Descendants, [System.Windows.Automation.Condition]::TrueCondition)) {
    $n = $e.Current.Name
    if ($n -and (($names -contains $n.Trim()) -or ($part -and $n.Contains($part)))) { return $e }
  }
}
function WaitFor([string] $what, [scriptblock] $cond, [int] $timeout = 60) {
  $end = (Get-Date).AddSeconds($timeout)
  while ((Get-Date) -lt $end) {
    try { $r = & $cond; if ($r) { return $r } } catch { }
    Start-Sleep -Milliseconds 500
  }
  throw "in the window: $what did not happen within $timeout s"
}
function Press([string[]] $names, [int] $timeout = 30) {
  $e = WaitFor "button '$($names[0])'" { Find $names } $timeout
  $e.GetCurrentPattern([System.Windows.Automation.InvokePattern]::Pattern).Invoke()
}
function LogHas([string] $log, [string] $text) { (Test-Path $log) -and (Select-String -Path $log -SimpleMatch $text -Quiet) }
function WaitNoApp([int] $sec = 60) {
  for ($i = 0; $i -lt $sec * 2 -and (Running).Count -gt 0; $i++) { Start-Sleep -Milliseconds 500 }
  if ((Running).Count -gt 0) { throw "Tenaxfer did not quit" }
  Start-Sleep 3 # WebView2 helper processes release the data folder
}
function Launch([string] $exe) {
  if ((Running).Count -gt 0) { throw "an instance is already running" }
  Start-Process $exe | Out-Null
  WaitFor 'the window' { Find $SETTINGS } 60 | Out-Null
}
# like clicking the window's X: WM_CLOSE to the main window; repeated, and reported, so a close that does
# not end the app is told apart from a message that went to the wrong window
function Quit {
  for ($i = 0; $i -lt 12 -and (Running).Count -gt 0; $i++) {
    foreach ($p in Running) {
      $p.Refresh()
      if ($i -gt 0) { "close attempt $($i + 1): pid $($p.Id) window 0x$('{0:X}' -f [long]$p.MainWindowHandle) '$($p.MainWindowTitle)'" | Write-Host }
      if ($p.MainWindowHandle -ne 0) { $p.CloseMainWindow() | Out-Null }
    }
    for ($j = 0; $j -lt 10 -and (Running).Count -gt 0; $j++) { Start-Sleep -Milliseconds 500 }
  }
  if ((Running).Count -gt 0) { throw "Tenaxfer did not quit when its window was closed" }
  Start-Sleep 3 # WebView2 helper processes release the data folder
}
# the automatic check runs 8 s after start and opens the offer; click it like a user
function UpdateThroughWindow([string] $expect) {
  $t = WaitFor "the offer of $expect" { Find @() $expect } 90
  "offer in the window: $($t.Current.Name)"
  Press $UPDATE
}
# after "Update and restart": the old process quits, the new one starts and logs its version
function WaitNewVersion([string] $log, [int[]] $oldPids) {
  WaitFor "the restart into $NewVersion" { (LogHas $log "=== Tenaxfer $NewVersion start") -and ((Running).Count -eq 1) -and -not ($oldPids -contains (Running)[0].Id) -and (Find $SETTINGS) } 120 | Out-Null
}
# no admin rights: the exe must not ask for elevation (manifest level asInvoker, or none = asInvoker)
function AsInvoker([string] $exe) {
  $txt = [System.Text.Encoding]::UTF8.GetString([IO.File]::ReadAllBytes($exe))
  if ($txt -match 'requestedExecutionLevel\s+level="(\w+)"' -and $Matches[1] -ne 'asInvoker') { throw "$exe asks for $($Matches[1]) (admin)" }
}

if ($Live) {
  # what the published release says the new exe is
  $m = Invoke-RestMethod "https://github.com/trelowney/tenaxfer/releases/download/$NewVersion/latest.json"
  $newSha = $m.exe.sha256; $newSize = $m.exe.size; $web = $null
  "live: $OldVersion from GitHub → $NewVersion (latest), exe $newSha"
} else {
  # a local "GitHub release" with the new version
  Copy-Item $NewExe (Join-Path $srv 'Tenaxfer.exe')
  $newSha = Sha $NewExe; $newSize = (Get-Item $NewExe).Length
  Manifest $OldVersion $newSha $newSize # for now: no newer version
  $web = Start-Process python -ArgumentList '-m', 'http.server', '8765', '--bind', '127.0.0.1', '--directory', $srv -PassThru -WindowStyle Hidden
  Start-Sleep 2
  AsInvoker $OldSetup; AsInvoker $OldExe; AsInvoker $NewExe
  "installer and app run without admin rights (asInvoker)"
}

try {
  # ---------- 1) installed copy ----------
  $p = Start-Process $OldSetup -ArgumentList '/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART', '/SP-' -PassThru -Wait
  if ($p.ExitCode -ne 0) { throw "installer exit code $($p.ExitCode)" }
  $inst = Join-Path $env:LOCALAPPDATA 'Programs\Tenaxfer\Tenaxfer.exe'
  $unKey = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Uninstall\{6E0B7A52-3C1D-4F8E-9A27-5D4C8B1E2F63}_is1'
  if (-not (Test-Path $inst)) { throw "the installer did not install $inst" }
  if ((Test-Path "$env:ProgramFiles\Tenaxfer", "${env:ProgramFiles(x86)}\Tenaxfer") -contains $true) { throw "the installer wrote into Program Files" }
  if (Test-Path 'HKLM:\Software\Microsoft\Windows\CurrentVersion\Uninstall\{6E0B7A52-3C1D-4F8E-9A27-5D4C8B1E2F63}_is1') { throw "the installer registered machine-wide (admin)" }
  if (-not (Test-Path (Join-Path $env:APPDATA 'Microsoft\Windows\Start Menu\Programs\Tenaxfer.lnk'))) { throw "no Start menu shortcut" }
  if ((Get-ItemProperty $unKey).DisplayVersion -ne $OldVersion.TrimStart('v')) { throw "Apps & features shows a wrong version" }
  "installed $OldVersion into $inst (per user)"

  # the user's own setup: Czech, dark, own limits, a saved server
  $data = Join-Path $env:APPDATA 'Tenaxfer'
  $log = Join-Path $data 'tenaxfer.log'
  New-Item -ItemType Directory -Force $data | Out-Null
  '{"maxFiles":5,"segments":2,"limitDownKB":2048,"lang":"cs","theme":"dark"}' | Set-Content (Join-Path $data 'settings.json') -NoNewline
  '[{"id":"s1","name":"Test NAS","host":"nas.example.invalid","port":22,"user":"alex","auth":"password","remoteDir":"/data"}]' | Set-Content (Join-Path $data 'servers.json') -NoNewline
  Launch $inst
  if (-not (LogHas $log "=== Tenaxfer $OldVersion start")) { throw "the installed copy is not $OldVersion or does not keep its data in $data" }
  if (Test-Path (Join-Path (Split-Path $inst) 'Tenaxfer-data')) { throw "the installed copy put data next to the exe" }
  Quit
  $keep = 'settings.json', 'servers.json' | ForEach-Object { @{ f = $_; h = Sha (Join-Path $data $_) } }

  # a new version appears → the window offers it → "Update and restart"
  Manifest $NewVersion $newSha $newSize
  Launch $inst
  $old = (Running).Id
  UpdateThroughWindow $NewVersion
  WaitNewVersion $log $old
  "after the update the window runs $NewVersion"
  if ((Sha $inst) -ne $newSha) { throw "the installed exe is not the new version" }
  if (Test-Path "$inst.old") { throw "the old exe was left behind" }
  if (Test-Path "$inst.new") { throw "the download was left behind" }
  if ((Get-ItemProperty $unKey).DisplayVersion -ne $NewVersion.TrimStart('v')) { throw "Apps & features still shows the old version" }
  foreach ($k in $keep) { if ((Sha (Join-Path $data $k.f)) -ne $k.h) { throw "$($k.f) changed in the update" } }
  if (-not (Find @('Nastavení'))) { throw "the UI is no longer Czech after the update" }
  "installed: $OldVersion → $NewVersion, settings and servers kept"

  if (-not $Live) {
    # a damaged download is refused and changes nothing
    Manifest 'v99.0.0' ('0' * 64) $newSize
    Quit; Launch $inst
    UpdateThroughWindow 'v99.0.0'
    $e = WaitFor 'the error about the damaged download' { Find @() 'poškozená' } 120
    "damaged download → '$($e.Current.Name)'"
    if ((Sha $inst) -ne $newSha -or (Test-Path "$inst.new") -or (Test-Path "$inst.old")) { throw "a damaged download changed the program" }
    if ((Running).Count -ne 1) { throw "the app quit after a damaged download" }
    Quit

    # automatic check switched off → no offer; "Check now" in Settings still finds it
    $s = Get-Content (Join-Path $data 'settings.json') -Raw | ConvertFrom-Json
    $s | Add-Member noUpdateCheck $true -Force
    $s | ConvertTo-Json -Depth 6 | Set-Content (Join-Path $data 'settings.json') -Encoding utf8NoBOM
    Launch $inst
    Start-Sleep 20
    if (Find $UPDATE) { throw "an update was offered although the check is off" }
    Press $SETTINGS; Press $ABOUTTAB; Press $CHECKNOW
    WaitFor 'the offer after Check now' { Find $UPDATE } 60 | Out-Null
    "check off: nothing offered by itself, Check now works"
  }
  Quit

  # uninstall keeps the user's data
  Start-Process (Join-Path (Split-Path $inst) 'unins000.exe') -ArgumentList '/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART' -Wait
  # the uninstaller copies itself to %TEMP% and the started process ends at once → wait for the real result
  for ($i = 0; $i -lt 60 -and ((Test-Path $inst) -or (Test-Path $unKey)); $i++) { Start-Sleep 1 }
  if (Test-Path $inst) { throw "uninstall left the program" }
  if (Test-Path $unKey) { throw "uninstall left the Apps & features entry" }
  if (-not (Test-Path (Join-Path $data 'servers.json'))) { throw "uninstall deleted the user's data" }
  "uninstalled; data in %APPDATA% kept"

  # ---------- 2) portable exe ----------
  Manifest $NewVersion $newSha $newSize
  $pdir = New-Item -ItemType Directory -Force (Join-Path $work 'portable')
  $pexe = Join-Path $pdir 'Tenaxfer.exe'
  $plog = Join-Path $pdir 'Tenaxfer-data\tenaxfer.log'
  Copy-Item $OldExe $pexe
  Launch $pexe
  $old = (Running).Id
  UpdateThroughWindow $NewVersion
  WaitNewVersion $plog $old
  if ((Sha $pexe) -ne $newSha -or (Test-Path "$pexe.old") -or (Test-Path "$pexe.new")) { throw "portable: the exe was not replaced cleanly" }
  Quit
  "portable: $OldVersion → $NewVersion"
} finally {
  Get-Process Tenaxfer -ErrorAction SilentlyContinue | Stop-Process -Force
  if ($web) { Stop-Process $web -Force -ErrorAction SilentlyContinue }
  foreach ($l in (Join-Path $env:APPDATA 'Tenaxfer\tenaxfer.log'), (Join-Path $work 'portable\Tenaxfer-data\tenaxfer.log')) {
    if (Test-Path $l) { "--- $l"; Get-Content $l -Tail 25 }
  }
}
