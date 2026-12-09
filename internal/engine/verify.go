package engine

import (
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var errRestart = errors.New("restart")

var (
	hex64 = regexp.MustCompile(`[0-9a-fA-F]{64}`)
	hex32 = regexp.MustCompile(`\b[0-9a-fA-F]{32}\b`)
	hex40 = regexp.MustCompile(`\b[0-9a-fA-F]{40}\b`)
)

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

type localHashes struct{ sha, md5 string }

// hashLocal: SHA-256 and MD5 in one read (MD5 only for servers without SHA-256).
func hashLocal(ctx context.Context, p string) (localHashes, error) {
	f, err := os.Open(p)
	if err != nil {
		return localHashes{}, err
	}
	defer f.Close()
	hs, hm := sha256.New(), md5.New()
	w := io.MultiWriter(hs, hm)
	buf := make([]byte, 4<<20)
	for {
		if ctx.Err() != nil {
			return localHashes{}, ctx.Err()
		}
		n, err := f.Read(buf)
		w.Write(buf[:n])
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return localHashes{}, err
		}
	}
	return localHashes{hex.EncodeToString(hs.Sum(nil)), hex.EncodeToString(hm.Sum(nil))}, nil
}

// Commands for hashing on the server, in order. Linux: sha256sum; macOS/BSD: shasum / sha256;
// anything with OpenSSL; MD5 last. A server without a shell (SFTP only) → data samples.
type hashCmd struct {
	kind string   // "sha256" | "md5"
	cmd  []string // the path is appended as the last argument
	last bool     // the hash is at the end of the output (openssl: "SHA2-256(path)= hash")
}

var hashCmds = []hashCmd{
	{"sha256", []string{"sha256sum", "--"}, false},
	{"sha256", []string{"shasum", "-a", "256", "--"}, false},
	{"sha256", []string{"sha256", "-q", "--"}, false},
	{"sha256", []string{"openssl", "dgst", "-sha256"}, true},
	{"md5", []string{"md5sum", "--"}, false},
	{"md5", []string{"md5", "-q", "--"}, false},
}

func parseHash(out string, kind string, last bool) string {
	re := hex64
	if kind == "md5" {
		re = hex32
	} else if kind == "sha1" { // only clouds through rclone offer SHA-1
		re = hex40
	}
	m := re.FindAllString(strings.TrimSpace(out), -1)
	if len(m) == 0 {
		return ""
	}
	if last {
		return strings.ToLower(m[len(m)-1])
	}
	return strings.ToLower(m[0])
}

// remoteHash: tries the commands (first the one that worked on this server last time).
// Returns ("", "", nil) when the server cannot hash at all.
//
// At most ONE hash runs on a server at a time (hashSlot): reading the whole file loads the
// server disk and several concurrent hashes (every finished file, retries after outages…) would
// swamp it. The process on the server ends when the connection closes (execWrapper in Conn.Exec).
func (e *Engine) remoteHash(ctx context.Context, it *Item, srv Server, p string) (kind, sum string, err error) {
	release, err := e.hashSlot(ctx, srv.ID)
	if err != nil {
		return "", "", err
	}
	defer release()
	e.mu.Lock()
	first, known := e.hashIdx[srv.ID]
	e.mu.Unlock()
	order := make([]int, 0, len(hashCmds))
	if known {
		order = append(order, first)
	}
	for i := range hashCmds {
		if !known || i != first {
			order = append(order, i)
		}
	}
	// generous limit (10 min + 2 MB/s; 200 GB ≈ 28 h): a real outage is caught by keepalive; after the limit the
	// connection closes and the hash on the server ends with it – no second concurrent one appears
	limit := 10*time.Minute + time.Duration(it.Size/(2<<20))*time.Second
	if !protoCaps(srv.Proto).ServerExec {
		// FTP (HASH), S3 (ETag/checksum): the server provides the hash itself, or nothing → samples
		err := e.withConnX(ctx, srv, limit, true, func(c *Conn) error {
			h, ok := c.FS.(serverHasher)
			if !ok {
				return nil
			}
			var err error
			kind, sum, err = h.Hash(p)
			if errors.Is(err, ErrUnsupported) {
				kind, sum, err = "", "", nil
			}
			return err
		})
		if err != nil {
			return "", "", err
		}
		return kind, strings.ToLower(sum), nil
	}
	for _, i := range order {
		hc := hashCmds[i]
		var out string
		var xerr error
		err := e.withConnX(ctx, srv, limit, true, func(c *Conn) error { // own connection – does not wait for transfers
			// a hard limit on the server slightly longer than ours – it ends by itself even without the connection
			out, xerr = c.Exec(limit+time.Minute, append(append([]string{}, hc.cmd...), p)...)
			// a command error ≠ "the server cannot do it" until we know the connection is alive –
			// otherwise an outage during the computation would silently downgrade verification from SHA-256 to samples
			if xerr != nil && !c.Alive(c.tm.keepWait) {
				c.Close()
			}
			if c.Dead() {
				return Errf("connection interrupted during verification: %w", xerr)
			}
			return nil
		})
		if err != nil {
			return "", "", err
		}
		if h := parseHash(out, hc.kind, hc.last); xerr == nil && h != "" {
			e.mu.Lock()
			e.hashIdx[srv.ID] = i
			e.mu.Unlock()
			return hc.kind, h, nil
		}
	}
	return "", "", nil
}

// serverHasher: a protocol where the server computes/knows the file hash (FTP HASH, S3 ETag).
// kind "sha256" | "md5"; ErrUnsupported = cannot.
type serverHasher interface {
	Hash(p string) (kind, sum string, err error)
}

// hashSlot: semaphore of 1 hash per server; waits until the previous one ends (or ctx is cancelled).
func (e *Engine) hashSlot(ctx context.Context, id string) (func(), error) {
	e.mu.Lock()
	ch := e.hashSem[id]
	if ch == nil {
		ch = make(chan struct{}, 1)
		e.hashSem[id] = ch
	}
	e.mu.Unlock()
	select {
	case ch <- struct{}{}: // free right away
		return func() { <-ch }, nil
	default:
	}
	e.markHashWait(ctx, true) // the UI shows "waiting for verification", not a false "verifying"
	defer e.markHashWait(ctx, false)
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (e *Engine) markHashWait(ctx context.Context, on bool) {
	id, _ := ctx.Value(ctxKey{}).(string)
	e.mu.Lock()
	rs := e.running[id]
	e.mu.Unlock()
	if rs != nil {
		rs.hashWait.Store(on)
		e.emit()
	}
}

// verify: compares the transferred file with the source. Result "ok" (SHA-256), "md5", "sample" (the server
// cannot hash → data samples compared); mismatch → once more from zero, then an error.
func (e *Engine) verify(ctx context.Context, it *Item, srv Server) (string, error) {
	localPath, remotePath := it.TempLocal(), it.Remote
	if it.Dir == Upload {
		localPath, remotePath = it.Local, it.TempRemote()
	}
	type res struct {
		h   localHashes
		err error
	}
	lc := make(chan res, 1)
	go func() { h, err := hashLocal(ctx, localPath); lc <- res{h, err} }()
	var kind, remote string
	var err error
	if srv.Proto == "mega" {
		kind, remote, err = e.megaMAC(ctx, it, srv, localPath, remotePath)
	} else {
		kind, remote, err = e.remoteHash(ctx, it, srv, remotePath)
	}
	l := <-lc
	if err != nil {
		return "", err
	}
	if l.err != nil {
		return "", fatal(Errf("hash of the local file: %w", l.err))
	}
	e.mu.Lock()
	it.Hash = l.h.sha
	e.mu.Unlock()
	var local, label string
	switch kind {
	case "sha256":
		local, label = l.h.sha, "ok"
	case "md5":
		local, label = l.h.md5, "md5"
	case "mac": // MEGA: compared on our side against the MAC stored with the file
		local, label = "the MEGA file MAC", "mac"
	case "size": // web link: a single-use address (1fichier free) / no Range – samples would cost a new download
		if fi, err := os.Stat(localPath); err == nil && fi.Size() == it.Size {
			logf("%s: the host gives no hash and reading samples again is not possible – size matches", it.Remote)
			return "skipped", nil
		}
		local, remote, label = "size", "different", "size"
	case "sha1": // some clouds through rclone keep only SHA-1: one more read of the local file, only then
		h, err := sha1File(ctx, localPath)
		if err != nil {
			return "", fatal(Errf("hash of the local file: %w", err))
		}
		local, label = h, "sha1"
	default:
		// the server cannot hash → at least size + data samples (start, middle, end)
		release, err := e.hashSlot(ctx, srv.ID) // samples too: one verification per server, on its own connection
		if err != nil {
			return "", err
		}
		ok, err := e.samplesMatchX(ctx, srv, localPath, remotePath, it.Size, true, true)
		release()
		if err != nil {
			return "", err
		}
		if fi, err := os.Stat(localPath); err != nil || fi.Size() != it.Size {
			ok = false
		}
		if ok {
			logf("%s: server cannot hash – size and data samples match", it.Remote)
			return "sample", nil
		}
		local, remote, label = "samples", "different", "sample"
	}
	if local == remote {
		logf("%s: %s matches (%s…)", it.Remote, strings.ToUpper(map[string]string{"ok": "sha-256", "md5": "md5", "mac": "mega mac", "sha1": "sha-1"}[label]), local[:min(16, len(local))])
		return label, nil
	}
	logf("%s: verification MISMATCH (%s) – local %s, server %s", it.Remote, label, local, remote)
	e.mu.Lock()
	defer e.mu.Unlock()
	// the user's adopted file does not match → per settings keep it (restore under the original name)
	if mode := e.settings.Mismatch; it.Dir == Download && it.Adopted > 0 && mode != "overwrite" {
		why := T("the file on this PC differs from the server") + " (" + label + ")"
		if !e.restoreOriginalLocked(it) {
			return "", fatal(Errf("%s and cannot be restored under its original name – it is left as %s", why, filepath.Base(it.TempLocal())))
		}
		it.Existing, it.Adopted, it.Segments = false, 0, nil
		e.dirty = true
		if mode == "keep" {
			return "", fatal(Errf("%s – leaving it as it is (Settings → Transfers; or “Transfer again”)", why))
		}
		it.Local = e.freeLocalLocked(it)
		it.Note = Tf("%s – keeping the original, downloading as %s", why, filepath.Base(it.Local))
		return "", errRestart
	}
	if it.Restarts < 1 {
		it.Restarts++
		it.Note = T("verification failed – transferring again from the start")
		it.Segments = nil
		it.Existing, it.Adopted = false, 0
		return "", errRestart
	}
	return "", fatal(Errf("verification fails even after a new transfer (%s)", label))
}

// megaMAC: MEGA keeps a MAC (keyed CBC-MAC over all data) with every file; the local file's MAC is computed
// under the same key. Returns ("mac", local-label, nil) on a match, ("mac", "different", nil) otherwise.
func (e *Engine) megaMAC(ctx context.Context, it *Item, srv Server, local, remote string) (string, string, error) {
	release, err := e.hashSlot(ctx, srv.ID)
	if err != nil {
		return "", "", err
	}
	defer release()
	limit := 10*time.Minute + time.Duration(it.Size/(20<<20))*time.Second
	var ok bool
	err = e.withConnX(ctx, srv, limit, true, func(c *Conn) error {
		mv, isMega := c.FS.(*megaFS)
		if !isMega {
			return fatal(errors.New("internal: not a MEGA connection"))
		}
		var err error
		ok, err = mv.VerifyMAC(ctx, remote, local)
		return err
	})
	if err != nil {
		return "", "", err
	}
	if ok {
		return "mac", "the MEGA file MAC", nil
	}
	return "mac", "different", nil
}

func sha1File(ctx context.Context, p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha1.New()
	if _, err := io.Copy(h, ctxReader{ctx, f}); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
