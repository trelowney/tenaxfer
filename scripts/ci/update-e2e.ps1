# End-to-end test of the in-app update, exactly as a user does it: the real window offers the new version,
# "Update and restart" is clicked, and the new version must be running with every setting, server and password kept.
# Covers the installed copy (installer → %LOCALAPPDATA%\Programs, data in %APPDATA%) and the portable exe,
# a damaged download (must change nothing) and switching the automatic check off.
param(
  [Parameter(Mandatory)] [string] $OldSetup,   # installer of the old version
  [Parameter(Mandatory)] [string] $OldExe,     # the same old version as a portable exe
  [string] $NewExe,                            # the version offered as the update (local test)
  [Parameter(Mandatory)] [string] $OldVersion, # e.g. v0.0.1
  [Parameter(Mandatory)] [string] $NewVersion, # e.g. v0.0.2
  [switch] $Live                               # no local server: the real GitHub release (latest) is the update
)
$ErrorActionPreference = 'Stop'
$cdp = Join-Path $PSScriptRoot 'cdp.mjs'
$port = 9222
$work = New-Item -ItemType Directory -Force (Join-Path $env:RUNNER_TEMP 'update-e2e')
$srv = New-Item -ItemType Directory -Force (Join-Path $work 'srv')
$env:TENAXFER_UPDATE_URL = if ($Live) { $null } else { 'http://127.0.0.1:8765/latest.json' }
# open the WebView2 DevTools port for Tenaxfer.exe (Wails passes its own browser arguments, so the
# WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS variable is ignored; the WebView2 policy per exe name is not)
$pol = 'HKCU:\Software\Policies\Microsoft\Edge\WebView2\AdditionalBrowserArguments'
New-Item -Path $pol -Force | Out-Null
New-ItemProperty -Path $pol -Name 'Tenaxfer.exe' -Value "--remote-debugging-port=$port" -PropertyType String -Force | Out-Null
$env:WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS = "--remote-debugging-port=$port"

function Js([string] $expr, [int] $timeout = 60) {
  $out = node $cdp $port $timeout $expr
  if ($LASTEXITCODE -ne 0) {
    Get-CimInstance Win32_Process -Filter "Name='msedgewebview2.exe'" | Select-Object -First 3 | ForEach-Object { "webview2: $($_.CommandLine)" }
    Get-NetTCPConnection -State Listen -ErrorAction SilentlyContinue | Where-Object LocalPort -gt 9000 | Format-Table LocalAddress, LocalPort, OwningProcess | Out-String
    throw "in the window: $expr did not happen within $timeout s"
  }
  return $out
}
function Sha([string] $f) { (Get-FileHash $f -Algorithm SHA256).Hash.ToLower() }
function Manifest([string] $ver, [string] $sha, [long] $size) {
  if ($Live) { return }
  @{ version = $ver; notes = "**New in $ver**`n- Test update"; exe = @{ url = 'http://127.0.0.1:8765/Tenaxfer.exe'; sha256 = $sha; size = $size } } |
    ConvertTo-Json -Depth 4 | Set-Content (Join-Path $srv 'latest.json') -Encoding utf8NoBOM
}
function Running { @(Get-Process Tenaxfer -ErrorAction SilentlyContinue) }
function WaitNoApp([int] $sec = 60) {
  for ($i = 0; $i -lt $sec * 2 -and (Running).Count -gt 0; $i++) { Start-Sleep -Milliseconds 500 }
  if ((Running).Count -gt 0) { throw "Tenaxfer did not quit" }
  Start-Sleep 3 # WebView2 helper processes release the data folder
}
function Launch([string] $exe) {
  if ((Running).Count -gt 0) { throw "an instance is already running" }
  Start-Process $exe | Out-Null
  Js 'window.go && go.main.App.Version()' | Out-Null
}
function Quit { Js '(go.main.App.Quit(), "ok")' | Out-Null; WaitNoApp }
function UpdateThroughWindow([string] $expect) {
  # the automatic check runs 8 s after start and opens the offer
  $title = Js "document.querySelector('#updGo') && document.querySelector('#modal h2').textContent" 90
  "offer in the window: $title"
  if (-not $title.Contains($expect)) { throw "the window offers '$title', expected $expect" }
  Js "(document.querySelector('#updGo').click(), 'clicked')" | Out-Null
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
}

try {
  # ---------- 1) installed copy ----------
  $p = Start-Process $OldSetup -ArgumentList '/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART', '/SP-' -PassThru -Wait
  if ($p.ExitCode -ne 0) { throw "installer exit code $($p.ExitCode)" }
  $inst = Join-Path $env:LOCALAPPDATA 'Programs\Tenaxfer\Tenaxfer.exe'
  $unKey = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Uninstall\{6E0B7A52-3C1D-4F8E-9A27-5D4C8B1E2F63}_is1'
  if (-not (Test-Path $inst)) { throw "the installer did not install $inst" }
  if (-not (Test-Path (Join-Path $env:APPDATA 'Microsoft\Windows\Start Menu\Programs\Tenaxfer.lnk'))) { throw "no Start menu shortcut" }
  if ((Get-ItemProperty $unKey).DisplayVersion -ne $OldVersion.TrimStart('v')) { throw "Apps & features shows a wrong version" }
  "installed $OldVersion into $inst"

  # the user sets the app up: own settings, a server with a password
  Launch $inst
  $ver = Js 'go.main.App.Version()'
  if ($ver -ne $OldVersion) { throw "installed version is $ver" }
  Js 'go.main.App.GetSettings().then(s => go.main.App.SetSettings({...s, maxFiles: 5, segments: 2, theme: "dark", lang: "cs", limitDownKB: 2048})).then(() => "ok")' | Out-Null
  Js 'go.main.App.SaveServer({id: "", name: "Test NAS", host: "nas.example.invalid", port: 22, user: "alex", auth: "password", remoteDir: "/data", localDir: "", interface: "", ifaceDesc: ""}, "pa55-word", true).then(() => "ok")' | Out-Null
  Quit
  $data = Join-Path $env:APPDATA 'Tenaxfer'
  if (-not (Test-Path (Join-Path $data 'servers.json'))) { throw "the installed copy does not keep its data in $data" }
  if (Test-Path (Join-Path (Split-Path $inst) 'Tenaxfer-data')) { throw "the installed copy put data next to the exe" }
  $keep = 'settings.json', 'servers.json', 'secrets.json' | ForEach-Object { @{ f = $_; h = Sha (Join-Path $data $_) } }

  # a new version appears → the window offers it → update
  Manifest $NewVersion $newSha $newSize
  Launch $inst
  UpdateThroughWindow $NewVersion
  $ver = Js "go.main.App.Version().then(v => v === '$NewVersion' && v)" 120
  "after the update the window runs $ver"
  if ((Running).Count -ne 1) { throw "$((Running).Count) instances are running after the update" }
  if ((Sha $inst) -ne $newSha) { throw "the installed exe is not the new version" }
  if (Test-Path "$inst.old") { throw "the old exe was left behind" }
  if (Test-Path "$inst.new") { throw "the download was left behind" }
  if ((Get-ItemProperty $unKey).DisplayVersion -ne $NewVersion.TrimStart('v')) { throw "Apps & features still shows the old version" }
  foreach ($k in $keep) { if ((Sha (Join-Path $data $k.f)) -ne $k.h) { throw "$($k.f) changed in the update" } }
  $s = Js 'go.main.App.GetSettings().then(s => JSON.stringify(s))' | ConvertFrom-Json
  if ($s.maxFiles -ne 5 -or $s.segments -ne 2 -or $s.theme -ne 'dark' -or $s.lang -ne 'cs' -or $s.limitDownKB -ne 2048 -or $s.noUpdateCheck) { throw "settings changed in the update" }
  Js 'go.main.App.Servers().then(l => l.some(s => s.name === "Test NAS" && s.host === "nas.example.invalid") && "ok")' | Out-Null
  Js 'document.documentElement.lang === "cs" && document.documentElement.dataset.theme === "dark" && "ok"' | Out-Null
  "installed: $OldVersion → $NewVersion, settings, server and password kept"

  if (-not $Live) {
  # a damaged download is refused and changes nothing
  Manifest 'v99.0.0' ('0' * 64) $newSize
  Quit; Launch $inst
  UpdateThroughWindow 'v99.0.0'
  $err = Js "(e => !e.hidden && e.textContent)(document.querySelector('#updErr'))" 120
  "damaged download → '$err'"
  if ((Sha $inst) -ne $newSha -or (Test-Path "$inst.new") -or (Test-Path "$inst.old")) { throw "a damaged download changed the program" }
  if ((Js 'go.main.App.Version()') -ne $NewVersion) { throw "a damaged download changed the version" }

  # automatic check switched off → no offer; "Check now" in Settings still finds it
  Js 'go.main.App.GetSettings().then(s => go.main.App.SetSettings({...s, noUpdateCheck: true})).then(() => "ok")' | Out-Null
  Quit; Launch $inst
  Start-Sleep 20
  if ((Js "String(!!document.querySelector('#updGo')) + ',' + document.querySelector('#updChip').hidden") -ne 'false,true') { throw "an update was offered although the check is off" }
  Js "(openSettings('app'), 'ok')" | Out-Null
  Js "(b => b && (b.click(), 'ok'))(document.querySelector('#s-updnow'))" | Out-Null
  Js "document.querySelector('#updGo') && 'offered'" 60 | Out-Null
  "check off: nothing offered by itself, Check now works"
  }
  Quit

  # uninstall keeps the user's data
  $p = Start-Process (Join-Path (Split-Path $inst) 'unins000.exe') -ArgumentList '/VERYSILENT', '/SUPPRESSMSGBOXES', '/NORESTART' -PassThru -Wait
  for ($i = 0; $i -lt 30 -and (Test-Path $inst); $i++) { Start-Sleep 1 }
  if (Test-Path $inst) { throw "uninstall left the program" }
  if (Test-Path $unKey) { throw "uninstall left the Apps & features entry" }
  if (-not (Test-Path (Join-Path $data 'servers.json'))) { throw "uninstall deleted the user's data" }
  "uninstalled; data in %APPDATA% kept"

  # ---------- 2) portable exe ----------
  Manifest $NewVersion $newSha $newSize
  $pdir = New-Item -ItemType Directory -Force (Join-Path $work 'portable')
  $pexe = Join-Path $pdir 'Tenaxfer.exe'
  Copy-Item $OldExe $pexe
  Launch $pexe
  UpdateThroughWindow $NewVersion
  Js "go.main.App.Version().then(v => v === '$NewVersion' && v)" 120 | Out-Null
  if ((Sha $pexe) -ne $newSha -or (Test-Path "$pexe.old") -or (Test-Path "$pexe.new")) { throw "portable: the exe was not replaced cleanly" }
  if (-not (Test-Path (Join-Path $pdir 'Tenaxfer-data\settings.json')) -and -not (Test-Path (Join-Path $pdir 'Tenaxfer-data\webview'))) { throw "portable: the data folder next to the exe is gone" }
  Quit
  "portable: $OldVersion → $NewVersion"
} finally {
  Get-Process Tenaxfer -ErrorAction SilentlyContinue | Stop-Process -Force
  if ($web) { Stop-Process $web -Force -ErrorAction SilentlyContinue }
  Remove-Item $pol -Recurse -Force -ErrorAction SilentlyContinue
  foreach ($l in (Join-Path $env:APPDATA 'Tenaxfer\tenaxfer.log'), (Join-Path $work 'portable\Tenaxfer-data\tenaxfer.log')) {
    if (Test-Path $l) { "--- $l"; Get-Content $l -Tail 25 }
  }
}
