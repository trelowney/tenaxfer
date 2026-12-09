**Windows:** **Tenaxfer-Setup.exe** installs Tenaxfer for your Windows user (no admin rights needed), **Tenaxfer.exe** is the portable version (its data in the `Tenaxfer-data` folder next to it). **macOS 12+ (Intel and Apple Silicon):** **Tenaxfer-macOS.zip** – drag Tenaxfer into Applications; first start: right-click → Open (the app is not signed by Apple). **Linux (x86_64):** **Tenaxfer-x86_64.AppImage** – make it executable and run it. All of them update themselves.

**New in v0.12.2**
- **.dlc files from JDownloader open again**: lists whose encrypted part ends with a full padding block (most of them) were reported as "could not be decrypted". Tested on a real 30-file list: decrypted, checked, and the download starts with all segments.
- When a list cannot be read, the Add links window now shows why – before it stayed on "Checking…".
- A list without a real package name no longer suggests a subfolder called "_".
- **1fichier** downloads work: the download address was sometimes taken from one of the site's own images (an error "the file is not on img.1fichier.com"). Tested with a real file: downloaded and verified. Between free downloads 1fichier asks to wait (up to an hour) – Tenaxfer now waits exactly that long and shows it, instead of asking again every few seconds (which looked like an outage and could get you blocked). The same for other services that name their waiting time.
- **Check links** shows its progress (Checking… 12/30), and direct links to unknown servers get their size and name right away – and whether they download in segments or over one connection; a missing file shows *cannot* before anything is queued.
- The list of services is more exact: **catbox.moe** works; **send.now**, **filespace.com** and **fast-down.com** ask for a captcha and are shown as *cannot*. Other services built on XFileSharing are still tried, but most of them now ask for a captcha too – such a download ends with a clear message.
- A link to a server with an invalid security certificate (e.g. the 1fichier mirror dfichiers.com today) ends at once with a clear message instead of being retried forever.
- While checking, links from a `.txt` or `.dlc` list are never sent to addresses in your local network (router, NAS) – a list from someone else cannot make Tenaxfer knock on your devices. Links you paste yourself still are; list links into your network download once you queue them.
- Nothing changes for your existing servers, queue and settings.

**New in v0.12.0 – download from web links and link lists**
- **Add links…** (top bar): paste links – one per line, or any text that contains them – or open a **`.txt` list** or a JDownloader **`.dlc`** file (or drop a `.dlc` onto the window). **Check links** lists every file with its size, service and whether Tenaxfer can download it (*works* / *1 connection* / *will try* / *cannot*, with the reason), so a list someone sent you shows what will work before anything is queued. *What can Tenaxfer download from?* in the same window lists the services. The files go into the folder open on the left, into a subfolder named after the list if you want.
- **Direct links to files on any web server** (nginx, Apache, a NAS – no sign-in): in segments with resuming, like every other transfer, when the server supports it (Range requests); a server that does not gets one connection and Tenaxfer verifies the size instead of reading samples again.
- **File-hosting services**: **filekeeper.net** and **gofile.io** (folder links become their files; verified by gofile's MD5) download in segments; most other services built on XFileSharing are tried automatically (countdown and download form handled). **1fichier** works with one connection and one file at a time (free downloads wait about a minute first). An expired download address is replaced by itself and the download continues where it was. Services that need a captcha, a Cloudflare browser check or a premium account (Rapidgator, Nitroflare, Turbobit, Katfile, DDownload, BuzzHeavier…) are shown as *cannot* and left out; a link that breaks later ends with a clear message instead of retrying forever.
- When a service refuses more connections, Tenaxfer continues with as many as it accepts and starts the next files from that service with the same number for a while – no storm of refused connections (services answer that with a captcha).
- **Settings → Transfers → Web links**: their own *files at once* and *segments per file* (also right in the Add links window). Empty = the same as other transfers, which is how existing installs stay. A service that allows one connection always gets one file and one connection.
- Web links connect over IPv4 first – file-hosting services often refuse IPv6 tunnels and VPN ranges.
- Nothing changes for your existing servers, queue and settings.

**New in v0.11.2**
- **Connections are shared evenly for every server type**, not only Usenet: when several files transfer from (or to) one server at the same time, its connections are split among them – e.g. 4 connections and 3 files = 2+1+1, not 4 for the first file while the others wait. A file added later gets its part within about a second: the running ones hand connections over at a safely saved position and continue from there (nothing is downloaded twice, no outage is counted). A small file that needs fewer connections leaves the rest to the others. Uploads that cannot resume (one stream: FTP, WebDAV, S3) are never interrupted for this.
- Settings → Data and schedule: each schedule rule now has two lines – the days and times on the first, the mode and the download/upload speed on the second – so the speeds you enter are readable (before, their fields were only a few pixels wide). The time fields fit the AM/PM format too.
- The queue bar now shows how much is left in total next to the time ("avg 15 MB/s · 12 min 30 s left in total (11 GB)").
- Nothing changes for your existing servers, schedule and settings.

**New in v0.11.1**
- **Usenet:** a news server's connections are now split evenly among the files downloading from it at the same time – e.g. 15 connections and 3 files = 5+5+5, 16 = 6+5+5. Before, the file that started first kept all of them and the others waited. When a file starts or finishes, the connections are shared out again within a moment.
- The update offer no longer shows an empty progress bar before you click **Update**.
- Nothing changes for your existing servers and settings.

**New in v0.11.0 – Tenaxfer for macOS and Linux, MEGA two-factor sign-in, more clouds**
- **macOS** 12 Monterey and later, one app for Intel and Apple Silicon (`Tenaxfer-macOS.zip`), and **Linux** as one AppImage file (`Tenaxfer-x86_64.AppImage`). Everything works as on Windows – all server types, the clouds, Usenet with the .par2 repair, the queue that survives everything, the self-update. The texts use the system's own words (Finder / the file manager, the Trash), the shortcuts use ⌘ on a Mac (⌘A, ⌘C, ⌘⌫ to delete), deleted files go to the Trash, and the computer does not sleep while transfers run.
- **MEGA with two-factor sign-in**: when connecting (or on Test) Tenaxfer asks for the code from your authenticator app. The MEGA session is then kept encrypted, so the code is needed again only when MEGA ends the session (or after you change the password).
- **More cloud services** in the Cloud type, sorted so the list stays short: *Most used* (OneDrive, Dropbox, Google Drive, Box, pCloud), *More – sign-in in the browser* (Yandex Disk, HiDrive, Put.io, premiumize.me) and *More – name and password or a key* (Koofr, Mail.ru Cloud, OpenDrive, PikPak, 1Fichier, Pixeldrain, Gofile, Internet Archive). Each shows only the fields it needs, with a hint where to find its app password or key. A name and password are tried right away – a wrong one is reported at sign-in, not later.
- Servers… → **New server** no longer adds a second empty entry when one is already waiting to be filled in, an empty one never blocks saving the others, and what you type is no longer lost on a slow computer when the dialog is still opening.
- Cloud sign-in in the browser: one at a time, and when another program holds the port it needs (53682), Tenaxfer says so clearly.
- Nothing changes for your existing servers and settings.

**New in v0.9.0 – OneDrive, Dropbox, Google Drive, Box and pCloud**
- New server type **Cloud**: pick the service and click **Sign in** – the service's page opens in your browser, you allow access there and Tenaxfer never sees your password. The sign-in is stored encrypted like every password and renewed by itself.
- It works through [rclone](https://rclone.org), a free tool that Tenaxfer downloads on first use (about 32 MB, a fixed version checked by its checksum) and runs only inside your PC. If it stops or crashes, Tenaxfer starts it again: an interrupted download resumes where it stopped, an interrupted upload starts over. Files are verified by the service's own checksum (MD5 or SHA-1).
- **Google Drive** needs your own Google app (free, about 10 minutes, once) – Google no longer allows the shared one. The README has a step-by-step guide.
- **Google Cloud Storage** works with the existing **S3** type: server `storage.googleapis.com` and an HMAC key.
- Nothing changes for your existing servers.

**New in v0.8.0 – two more server types**
- **Azure Blob Storage**: sign in with the storage account name and an access key, or a SAS token. Folders are containers and their prefixes; uploads go in 8 MB blocks and are verified by MD5.
- **MEGA** (mega.nz): sign in with the e-mail and password of your account. Data is encrypted and decrypted on your PC, as in MEGA's own apps. A dropped download resumes where it stopped; every file is verified by MEGA's own checksum of the whole file. Uploading a file that already exists replaces it. Accounts with two-factor sign-in are not supported yet.
- Deleting a big folder now shows how many files are gone so far, next to the time ("Deleting Movies on the server… · deleted files: 1 234 · 12 s") – on the server (except WebDAV, which deletes a folder in one step) and on this PC when the Recycle Bin is off. Moving to the Recycle Bin is one Windows operation, so it shows only the time.
- Fix: an S3 server saved with an empty port no longer gets port 22 (SSH's) – such saved servers work again without changes.

**New in v0.7.6**
- Connections: every server now has its own **Connections** number (Servers… → the server), not only news servers – some servers allow just a few. Empty = as before (12; a news server 8).
- Settings → Transfers: **Max. connections in total** – all transfers together, on every server (empty = no limit, as before). Raising it applies at once, even to transfers already waiting.
- Settings: **About and updates** (version, updates, log and data folder) is now its own tab.
- Servers → Test on a news server now says "signed in to the news server" (it has no folders to read).
- Every dialog (Settings, Servers, Info, …) has a **×** in its corner – the same as Cancel.
- Your current settings stay as they are: nothing changes until you set the new numbers.

**New in v0.7.5**
- **Info** on a folder (right-click) counts its total size and the number of files and folders – on the server and on this PC alike. You see the numbers grow while it counts ("still counting…"); closing the window stops the counting. On a server it uses one extra connection and lists one folder at a time, so the server is barely loaded.
- A slow operation in a panel – loading a big folder, deleting, renaming, a new folder, permissions – now shows a line above the panel's footer ("Deleting Movies on the server… 12 s") until it is done, so a slow server or disk never looks like nothing is happening.
- Servers: **Test** is now next to Cancel / Save / Save and connect on the right.
- **Info** is now also in the left panel's menu (this PC).
- Deleting on this PC: when the Recycle Bin is off for the drive (switched off in Windows, or a network / USB drive), Tenaxfer now says the files will be deleted permanently and asks for that – before, it offered "Move to Recycle Bin" while Windows deleted them for good.

**New in v0.7.4**
- **Servers…** (top bar) is now a server manager like FileZilla's Site Manager: all your saved servers in a list on the left, the selected one's settings on the right. Pick any server to edit it – several SFTP or Usenet servers alike. New server, Duplicate and Delete are there too (the ＋ button on the top bar is gone). Changes to several servers are kept until **Save** / **Save and connect**; **Cancel** drops them.
- **Test** in the server manager tries the settings before you save them: signs in and reads the default folder (a news server: signs in), and says what is wrong if it fails. A new server's key or certificate is shown to trust first. Nothing is saved by a test.
- Queue: drag rows with the mouse to change the order – a line shows where they go. Works with several selected rows and whole folders.

**Fixes in v0.7.3**
- Dragging a file from Explorer into the window works again everywhere in it: an `.nzb` dropped anywhere starts its download (before, it opened as text in a new window); other files dropped on the right panel upload into the folder open there.
- **Open .nzb…** in the right panel of a news server opens the file picker again (the click was lost).

**Fix in v0.7.2 – the cause of the empty window**
- The cause found: the window starts loading at the same time as the program loads its saved state. With a big queue (or a disk that is just waking up) that takes longer, and the window's first questions (settings, servers) came too early – they were never answered, so the window stayed empty and did not even offer updates. Now every question from the window waits until the program is ready. v0.7.1 already got around it after 5 seconds; v0.7.2 removes the cause.
- Tested on Windows in CI with a 1500-item queue and a deliberately slow start.

**Fix in v0.7.1 – the window always loads**
- Fixed: on some starts the window stayed empty – no servers, an empty queue and empty panels – while transfers kept running in the background. The window now loads the servers and the queue on their own, independently of this PC's disks and folders; a disk, folder or Windows call that does not answer can delay only the left panel, never the rest.
- The queue is saved to disk outside the engine lock, so a slow disk can no longer hold up the window.
- Errors in the window and slow steps of its start are written to `tenaxfer.log`, so a problem like this can never again go unnoticed.

**New in v0.7.0 – Usenet (.nzb) downloads**
- **Usenet news servers:** add one under ＋ → type *Usenet* (encrypted or not, with the number of connections your provider allows). Open an `.nzb` file with **Open .nzb…** at the top, drag it into the window, or double-click it in Explorer (the installer offers Tenaxfer for `.nzb` files without taking them over from another app). Its files download into the folder open on the left, in a subfolder named after the `.nzb`. Different files with the same name in one `.nzb` are kept side by side as `name (1).ext`.
- **Resumes like everything else:** every article is fetched and checked (CRC32) on its own and counts as done only once it is on disk – after a dropped connection, a silent hotspot, closing the app or a crash the download continues from the articles already there. Speed limits, the data counter, the network interface choice and the schedule apply as for other servers.
- **Main and backup servers:** Settings → Transfers → *News servers in order*: the 1st server, then the 2nd and 3rd (or *none*). What the 1st lacks (or has damaged) comes from the 2nd, then the 3rd; a news server not chosen there is never used for `.nzb`. Left on *automatic*, the server chosen at the top goes first, then all the others.
- **Checks and repairs with the `.par2` files** (on by default, like SABnzbd): the recovery files wait *in reserve* and are downloaded only when the check finds something to repair – and then only as many as needed. A repaired file keeps its name; files posted under random names get their real names back. Afterwards the `.par2` files are deleted. Built in (par2cmdline-turbo), nothing to install.
- **Gives up what cannot be repaired** (on by default): as soon as more is missing than the release's recovery files can replace, the download stops – during the download, not after it.
- No unpacking – that stays with your archive tool.
- Fixed: closing the app at the very moment a file finished could leave it queued, and the next start downloaded it again.
- Fixed: fast clicking on `..` – four quick clicks now go two folders up (before, the second double-click was ignored until you paused for a moment).

**Fix in v0.6.1**
- The “what is new” text in the update window is cleaned of Windows line endings.
- This is also the first release that v0.6.0 installs by itself. Right after every release, CI on Windows installs the previous release and lets it update itself from GitHub; if that fails, the release is withdrawn.

**New in v0.6.0 – installer and automatic updates**
- **Updates itself:** Tenaxfer checks for a new version shortly after it starts and then once a day. When there is one, it shows what is new and offers **Update and restart** – it downloads the update, verifies its checksum, replaces itself and restarts. Transfers continue where they stopped; servers, passwords and settings stay as they are. Works the same for the installed and the portable version.
- **Installer** (`Tenaxfer-Setup.exe`): installs for the current Windows user without admin rights, adds a Start menu shortcut (desktop icon optional) and an entry in Apps & features for uninstalling. The installed version keeps its data in `%APPDATA%\Tenaxfer`; uninstalling leaves the data there.
- Settings → App and passwords → **About and updates**: the version, “Check now”, and the automatic check can be switched off.
- In English, numbers and dates follow your Windows regional format; sorting follows the chosen language.
- Fixed: a new install where no setting was ever changed switched on its second start to Czech, the dark theme and hiding next to the clock (it was mistaken for an old Spojka install). Settings are now saved on the first start.
- Fixed: the queue showed “z” instead of “of” and “za” instead of “in” in the English UI.

**New in v0.5.0 – a new name (Tenaxfer), English UI and light theme**
- The app has a new name: **Tenaxfer** (it was Spojka).
- **Updating from Spojka:** quit Spojka, put `Tenaxfer.exe` into the **same folder** as `Spojka.exe` and start it. It takes over everything – servers, saved passwords, the queue including half-finished transfers, settings, favourite folders and the window layout (the `Spojka-data` folder becomes `Tenaxfer-data`). Then `Spojka.exe` can be deleted.
- Half-finished transfers continue where they stopped, including partial files on the server.
- The app is now in **English** by default. Existing installs stay in Czech; the language can be switched any time in Settings → App and passwords → Language.
- **Light theme**: new installs follow the Windows light/dark setting; existing installs keep the dark look. Settings → App and passwords → Appearance switches between “As in Windows”, light and dark.
- Error messages from servers and transfers follow the chosen language too.
- Fixed: when the connection dropped exactly while an upload was being finished (renamed on the server), the uploaded file could be deleted from the server and the transfer ended with “file does not exist”. Now the next attempt recognises the upload is already complete.
- Security: the SMB library was switched to its maintained fork, which fixes a crash when listing a folder on a malicious SMB server (GO-2026-5051).
- The tray icon next to the clock exists only while “Closing the window → hide next to the clock” is on; on new installs it is off.

**Fixes in v0.3.1**
- FTP: deleting a folder that contained a link (symlink) to another folder could also delete the contents of that other folder. Now only the link itself is deleted – whether it is selected directly or inside the deleted folder. Other server types were not affected.

**New in v0.3.0 – more server types**
- Besides SFTP (still the default and unchanged), Spojka supports **FTP, FTPS** (explicit and implicit), **WebDAV** (Nextcloud, ownCloud, NAS), **S3** (AWS, Backblaze B2, Wasabi, Cloudflare R2, MinIO…) and **SMB** (Windows / NAS shared folders). The type is chosen in the server window.
- All types support segmented downloads, detection of outages and silent links, and resuming where the transfer stopped.
- File verification depends on the server: FTP by hash when the server supports it (otherwise data samples), S3 by MD5 (ETag), WebDAV and SMB by data samples. What was done is shown at the file as before.
- Uploads: SMB like SFTP (segmented, resumable); FTP in one stream, resumable; WebDAV and S3 in one stream – from the start after an outage.
- A server with its own (self-signed) certificate: Spojka shows the fingerprint and remembers it once confirmed, just like an SSH key. If the certificate changes later, it refuses to connect and warns.
- Files already in the destination folder (complete or partial) are verified and finished **first** – before entirely new ones.
- The “Permissions…” menu appears only for servers that support permissions.

**New in v0.2.7**
- Both panels show **free space** in the footer on the right (on the PC's disk and on the server). It refreshes roughly every 10 s during transfers and right after they finish. When the server cannot report free space, nothing is shown.
- The listing has a **“..”** row at the top (like in Total Commander) – double-clicking it opens the parent folder. It cannot be selected or transferred; Backspace still works.

**Fix in v0.2.6 – verifying the next file hung**
- Fixed: while one file was being verified and another was finishing, verification of the other did not start until yet another file finished (and so on; the last file was never verified). Verification waited for a free connection that a running transfer always took first. Verification now has its own connection and does not wait for transfers (still only one file per server is verified at a time).
- A file waiting for another file's verification shows “waiting for verification” instead of “verifying”. A file being verified no longer shows a stale speed or connection count.
- The connection count of a transfer matches the configured segments (previously it could show e.g. 0/9 with 5 segments).

**New in v0.2.5**
- Spojka remembers the last opened folder on the server (separately for each server) and returns to it after connecting. If it no longer exists, it opens the nearest existing parent (even across several deleted levels). The folder on the PC behaves the same way.
- The queue toolbar (Queue / Done / Errors, summary, controls) no longer jumps between one and two rows depending on what is being transferred. It uses one row when it fits; in a narrower window two rows, consistently – only the window width decides.

**Important fix in v0.2.3 – server overload from SHA-256 verification**
- Fixed: the hash computation (`sha256sum`) could keep running on the server after a dropped connection, a timeout or an app restart, and every further attempt started a new one. During a longer outage dozens piled up and swamped the server's disk and CPU.
- Only **one file at a time** is now verified per server.
- The computation on the server always ends together with the connection (outage, Stop, closing the app) – it never stays behind.
- An old forgotten computation of the same file (e.g. from a previous version) is ended before a new verification.
- The verification limit is much more generous (10 min + 1 min per 120 MB, e.g. 200 GB ≈ 28 h), so even huge files finish on a slow disk. A real connection outage is detected separately within seconds. The server itself enforces the same limit and ends the computation even if it never learns about the outage.

**New in v0.2.2**
- Finished files no longer stay in the queue – they are only in the “Done” tab. Folder progress and remaining time still count them.

**New in v0.2.1**
- Fixed: the app crashed after roughly 25 minutes (window tracking and the taskbar progress indicator exhausted a Windows system limit).
- Fixed: closing a stuck connection was logged with a misleading “the file on the server is shorter than it was”.
- Fixed: “outages N×” and “reconnecting” were reported even while data flowed – when just one segment failed to connect. Now it is an outage only when no data flows at all; an unconnected segment keeps retrying quietly (shown as “3/5 connections”).
- Fixed: during hash verification (minutes for big files) one file fewer was downloading – verification no longer takes a slot.
- Fixed: folders “one at a time” – when the first folder is finishing its last files, the next folder fills the free slots.
- Fixed: double-clicking a folder sometimes did not open it.
- New: the up arrow from a drive leads to “This PC” (drives and known folders).
- New: Settings → Transfers → “When resuming is not possible” – overwrite / keep the original and save the new one as “name (1)” / keep it and report.
- More compact look: the queue row on a single line, smaller margins, fewer colours; no empty progress bar for waiting files.
- Fixed: a connection outage exactly during hash computation no longer downgrades verification from SHA-256 to samples.
