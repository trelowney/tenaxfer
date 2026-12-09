# Tenaxfer

**A file transfer client for Windows, macOS and Linux that never gets stuck.** Every transfer resumes exactly where it stopped – after a dropped connection, a silent link that just stops sending data, a sleeping laptop, a crash or a restart. Made for mobile hotspots, flaky Wi-Fi and huge files.

Supports **SFTP**, **FTP / FTPS**, **WebDAV**, **S3**, **Azure Blob Storage**, **MEGA**, **OneDrive**, **Dropbox**, **Google Drive**, **Box**, **pCloud** (and 12 more clouds), **SMB**, **Usenet** (`.nzb` downloads) and **web links** – plain HTTP/HTTPS file links, file-hosting services and JDownloader `.dlc` lists. Free and open source (GPL-3.0).

![Tenaxfer – downloading a folder from a NAS, light theme](docs/screenshots/main-light.png)

## Download

From the [latest release](https://github.com/trelowney/tenaxfer/releases/latest).

**Windows** 11 or 10, 64-bit:

- **`Tenaxfer-Setup.exe`** – installs Tenaxfer for your Windows user (no admin rights needed), with a Start menu shortcut and an uninstaller. Data are kept in `%APPDATA%\Tenaxfer`.
- **`Tenaxfer.exe`** – portable: run it from any folder; everything is stored in the `Tenaxfer-data` folder next to it.

**Both update themselves.** Tenaxfer checks for a new version shortly after it starts and then once a day, shows what is new and offers *Update and restart* – it downloads the update, verifies its SHA-256, replaces itself and restarts; transfers continue where they stopped and all settings stay. The automatic check can be switched off in Settings → App and passwords → About and updates.

Windows SmartScreen may warn about an unknown publisher (the exe is not code-signed): *More info → Run anyway*.

**macOS** 12 Monterey or later, Intel or Apple Silicon:

- **`Tenaxfer-macOS.zip`** – open it and drag **Tenaxfer** into *Applications*. The app is not signed by Apple, so the first start needs *right-click (or Control-click) → Open → Open*; on macOS 15 and later, if there is no Open button: *System Settings → Privacy & Security → Open Anyway*. Data are kept in `~/Library/Application Support/Tenaxfer`.

**Linux**, 64-bit (x86_64), any desktop distribution from 2022 on (Ubuntu 22.04+, Debian 12+, Fedora 36+, Arch…):

- **`Tenaxfer-x86_64.AppImage`** – one file: make it executable (`chmod +x Tenaxfer-x86_64.AppImage`, or Properties → Allow executing) and run it. It uses the system's GTK 3 and WebKitGTK 4.1 (`libwebkit2gtk-4.1-0`, present on most desktops). Data are kept in `~/.config/Tenaxfer`.

The macOS and Linux versions update themselves the same way (the app / the AppImage is replaced where it is). Deleting local files moves them to the Trash; keyboard shortcuts use ⌘ on a Mac. The Windows-only extras – the icon by the clock and the progress on the taskbar button – are not there.

(Up to v0.4.1 the app was called Spojka; put the portable `Tenaxfer.exe` into the same folder as `Spojka.exe` and it takes over Spojka's data, including half-finished transfers.)

## Why Tenaxfer

Most clients notice a dead connection only when the operating system gives up – on a hotspot that can take many minutes, and a transfer often has to start again. Tenaxfer watches the data itself:

- **No data flowing → reconnect.** When nothing arrives for 30 s (configurable) the connection is dropped and the transfer continues from the last byte that was safely written – not from the start.
- **Keepalive checks** detect a server that stopped responding within seconds.
- **Retries forever** by default, with a growing delay (1, 2, 4… s up to a cap you choose).
- **Survives closing the app, a crash or a reboot.** The queue and the exact progress of every part of every file are saved; on the next start it simply continues.
- **Partial files are never mistaken for complete ones**: data goes to a `.tenaxfer-part` file that gets its real name only when complete and verified.
- **Verification after the transfer**: SHA-256 computed on the server (or the hash the server offers, MD5 for S3 and Azure, MEGA's own file checksum, the cloud's MD5 / SHA-1), otherwise data samples. A mismatching file is transferred again.
- Every file shows how many outages it survived and how long they took.

## Features

### Transfers
- Downloads and uploads of files and whole folders; drag & drop between the panels and from Explorer / Finder / your file manager
- Server manager: all saved servers in one list, each one editable, with a **Test** button that checks the settings before saving
- Queue order: drag rows with the mouse, or move them to the top / up / down / bottom – folders and the files in them
- Info on a folder counts its total size (server or this PC), only while the Info window is open
- Several files at once, and **segmented transfers** – one big file over several connections at the same time; a server's connections are **shared evenly** among the files transferring at once (a file added later gets its part within a second)
- Speed limits for download and upload, changeable on the fly right in the window
- Folders are queued and transferred one after another (or in parallel)
- **Files already at the destination are verified and finished, not duplicated**: a complete one is skipped, a partial one continues from its end, a different one is downloaded again (or kept and saved under a new name – your choice)
- Folder **synchronization** in either direction – transfers only what is missing or different, never deletes anything
- **Edit in editor**: open a file from the server in its usual app; every save is uploaded back automatically
- Queue with tabs (queue / finished / errors / edits), search, “Start now”, “Transfer again”, per-folder groups with total progress
- Average speed and time left for each file, folder and the whole queue; a 5-minute speed graph with outages marked in red
- Progress on the taskbar icon and in the window title; a notification when everything is done
- After finishing: shut down, sleep or hibernate the PC (with a countdown you can cancel)

### Network
- **Choice of network interface** by adapter name, not IP – an iPhone hotspot gets a new IP on every connection, Tenaxfer still uses it
- A **fallback interface** used automatically while the main one is down
- **Data counter and data limit** per day or month (warn, or stop all transfers) – handy on a metered connection
- **Schedule**: pause transfers or limit their speed at chosen times and days of the week

### Servers and files
- **SFTP** (password or OpenSSH key), **FTP / FTPS** (explicit and implicit TLS), **WebDAV** (Nextcloud, ownCloud, NAS), **S3** (AWS, Backblaze B2, Wasabi, Cloudflare R2, MinIO…), **Azure Blob Storage** (account key or SAS), **MEGA** (e-mail and password, two-factor sign-in supported; data encrypted on your PC), **OneDrive, Dropbox, Google Drive, Box, pCloud, Yandex Disk, HiDrive, Put.io, premiumize.me** (sign-in in your browser) and **Koofr, Mail.ru Cloud, OpenDrive, PikPak, 1Fichier, Pixeldrain, Gofile, Internet Archive** (app password or key) – the clouds through [rclone](https://rclone.org), downloaded on first use and checked by its checksum and **SMB** (Windows / NAS shared folders). **Google Cloud Storage** works as S3: server `storage.googleapis.com` and an HMAC key (Cloud Storage → Settings → Interoperability).
- **Usenet**: open an `.nzb` file (button, drag & drop, or double-click in Explorer) and its files download from your news server – article by article, each checked by CRC32, resuming after every outage. Articles your main server lacks come from your backup servers (order set in Settings). The release is checked and repaired with its `.par2` files (built-in par2cmdline-turbo): recovery files are downloaded only when needed, a repaired file keeps its name, obfuscated files get their real names back; a release that cannot be repaired is given up instead of downloaded for nothing. No unpacking
- **Web links**: *Add links…* takes pasted links (one per line, or any text with links in it), `.txt` lists and JDownloader **`.dlc`** containers (also dropped onto the window). Before anything is queued, every file is listed with its size and service, and whether Tenaxfer can download it – so a list someone sent you shows right away what will work. Downloads go **in segments with resuming** like every other transfer:
  - **direct links to files** on any web server (nginx, Apache, a NAS…), segmented when the server supports Range requests, otherwise one connection;
  - **file-hosting services**: **filekeeper.net** and **gofile.io** (folders too, verified by MD5) with segments, **catbox.moe** direct; other services built on XFileSharing are tried automatically (countdown and download form handled) – but most of them now ask for a captcha (filespace, katfile, ddownload…), which ends with a clear message, **1fichier** with one connection and one file at a time (free downloads wait a minute first);
  - services that need a **captcha**, a browser check or a premium account (Rapidgator, Nitroflare, Turbobit, Katfile, DDownload, BuzzHeavier…) are marked *cannot* in the list and left out;
  - web links have their own *files at once* and *segments per file* (Settings → Transfers, or right in the dialog); when a service refuses more connections Tenaxfer notices, continues with fewer and remembers it for the next files, so it does not trigger the service's captcha
- Two panels – this PC and the server – with **panel comparison** (only here / different size / same), filter, hidden files, favourite and recent folders, free space on both sides
- Rename, delete, new folder, permissions (chmod), copy paths, properties
- Remembers the last opened folder for each server
- Server keys and self-signed certificates are shown on first connect and remembered; a changed key or certificate is refused
- Passwords stored encrypted in `Tenaxfer-data`, optionally protected by a **master password**

### App
- English and Czech UI; light and dark theme (follows the system by default)
- Optional tray icon – closing the window keeps transfers running in the background
- The window remembers its size, position and monitor
- Light on the CPU: an idle or hidden window does nothing

## Google Drive

Google no longer lets rclone sign in through its shared app, so Google Drive needs **your own Google app** – free, about 10 minutes, once:

1. Open [console.cloud.google.com](https://console.cloud.google.com) and create a project (any name).
2. **APIs & Services → Library** → *Google Drive API* → **Enable**.
3. **APIs & Services → OAuth consent screen** (Google Auth Platform): user type **External**, fill in the app name and your e-mail. Under **Audience**, click **Publish app** (in *Testing* mode Google ends the sign-in after 7 days). No review is needed for your own use – Google only shows "Google hasn't verified this app" at sign-in: click *Advanced → Go to … (unsafe)*.
4. **APIs & Services → Credentials → Create credentials → OAuth client ID**, application type **Desktop app**.
5. Copy the **Client ID** and **Client secret** into Tenaxfer (Servers… → Cloud → Google Drive) and click **Sign in**.

## Screenshots

| | |
|---|---|
| ![Dark theme](docs/screenshots/main-dark.png) | ![Servers](docs/screenshots/servers.png) |
| Dark theme | All servers in one list – SFTP, FTPS, S3, WebDAV, Azure, MEGA, clouds, Usenet |
| ![Cloud server](docs/screenshots/cloud.png) | ![Usenet download](docs/screenshots/news.png) |
| Cloud (OneDrive, Google Drive, Dropbox…) – sign-in in the browser | Usenet: an `.nzb` downloading, with .par2 repair |
| ![Transfer settings](docs/screenshots/settings.png) | ![Network and outages settings](docs/screenshots/network.png) |
| Transfer settings | Network interface, fallback and outage detection |
| ![Add links](docs/screenshots/links.png) | ![Update offer](docs/screenshots/update.png) |
| Web links: a checked list – what can be downloaded, from where, how big | The app updates itself – Windows, macOS and Linux |

*(Screenshots use invented demo data – [`docs/screenshots/demo.js`](docs/screenshots/demo.js), rendered by the [screenshots workflow](.github/workflows/screenshots.yml).)*

## Building and tests

- Go + [Wails v2](https://wails.io) (WebView2 on Windows, WebKit on macOS, WebKitGTK 4.1 on Linux), plain JavaScript UI in `frontend/dist`; Go 1.26 (the last Go that supports macOS 12)
- `go test ./...` – the resume logic is tested against in-process SFTP / FTP / WebDAV / S3 / Azure / NNTP (Usenet) servers and stand-in file hosts (direct links with and without Range, XFileSharing, expiring and single-use download addresses, connection limits, captcha / Cloudflare / deleted-file pages, gofile folders, `.dlc` decryption) over a deliberately broken network (dropped connections, silent links, throttling, app crashes and restarts); SMB, OpenSSH and Azurite (Azure's emulator) against real servers; MEGA against a real account (`MEGA_EMAIL` / `MEGA_PASS`); the clouds against a real rclone (its in-memory and folder storage, killed mid-transfer) and its browser sign-in against a stand-in sign-in page
- Every build runs in CI: Windows (`wails build`, installer via Inno Setup), Linux (AppImage, built on Ubuntu 22.04) and macOS (universal app, checked to run on macOS 12); the real window is clicked through on Windows, Linux, an Apple Silicon and an Intel Mac (SFTP upload and download, Trash, menus, keys); every release is built and published by CI
- The in-app update is tested end to end in CI on every build – installed and portable on Windows, the AppImage and the Mac app, clicked in the real window – and after every release the previous release must update itself from GitHub to the new one, otherwise the release is withdrawn

## License

Tenaxfer is free software: you can redistribute it and/or modify it under the terms of the [GNU General Public License v3.0](LICENSE) (or, at your option, any later version).
It is distributed in the hope that it will be useful, but WITHOUT ANY WARRANTY; see the license for details.

`internal/ftpc` is a modified fork of [jlaffaye/ftp](https://github.com/jlaffaye/ftp) under the ISC license (see `internal/ftpc/LICENSE`).

Every build contains [par2cmdline-turbo](https://github.com/animetosho/par2cmdline-turbo) 1.5.0 (GPL-2.0-or-later) for the `.nzb` check and repair; its complete source code and license are in `third_party/par2cmdline-turbo`.
