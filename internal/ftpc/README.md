Fork of github.com/jlaffaye/ftp v0.2.4 (ISC license, see LICENSE).

Changes for Tenaxfer:
- data connections through a custom dial func are TLS-wrapped too (FTPS with DialWithDialFunc)
- exported `Cmd` for raw commands (HASH, AVBL, SITE CHMOD)
- `Response.Abort` – end a download early and resynchronise the control connection
