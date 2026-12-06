# Tenaxfer

A file transfer client for Windows 11 built around one thing: **a transfer never gets stuck and always resumes where it stopped** – even on a mobile hotspot where the connection keeps dropping.

- Servers: **SFTP** (default), **FTP / FTPS** (explicit and implicit), **WebDAV** (Nextcloud, ownCloud, NAS), **S3** (AWS, Backblaze B2, Wasabi, Cloudflare R2, MinIO…) and **SMB** (Windows / NAS shared folders)
- Resuming after outages: watches the data flow and keepalives; when no data flows, it drops the connection and resumes from the last confirmed position
- Stop / Resume, continues even after closing the app or a crash
- Several files at once, segmented transfers (one file over several connections), speed limit – all right in the window
- Choice of network interface (by adapter name, not IP), fallback interface, schedule, data limit
- Verification after transfer: SHA-256 (or the hash the server offers), otherwise data samples
- File browser: server tabs, password or SSH key, drag & drop from Explorer, rename, delete, permissions
- English and Czech UI, light and dark theme (follows Windows by default)

Portable: `Tenaxfer.exe` + the `Tenaxfer-data` folder next to it. (Up to v0.4.1 the app was called Spojka; its data is taken over automatically.)

Development: `go test ./internal/...` (resume tests against in-process servers over a deliberately broken network), builds in CI (`wails build`).

## License

Tenaxfer is free software: you can redistribute it and/or modify it under the terms of the [GNU General Public License v3.0](LICENSE) (or, at your option, any later version).
It is distributed in the hope that it will be useful, but WITHOUT ANY WARRANTY; see the license for details.

`internal/ftpc` is a modified fork of [jlaffaye/ftp](https://github.com/jlaffaye/ftp) under the ISC license (see `internal/ftpc/LICENSE`).
