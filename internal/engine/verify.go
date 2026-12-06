package engine

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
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
)

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

type localHashes struct{ sha, md5 string }

// hashLocal: SHA-256 i MD5 jedním čtením (MD5 jen pro servery, které SHA-256 neumí).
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

// Příkazy pro hash na serveru, v pořadí. Linux: sha256sum; macOS/BSD: shasum / sha256;
// cokoli s OpenSSL; nakonec MD5. Server bez shellu (jen SFTP) → vzorky dat.
type hashCmd struct {
	kind string   // "sha256" | "md5"
	cmd  []string // cesta se přidá jako poslední argument
	last bool     // hash je na konci výstupu (openssl: "SHA2-256(cesta)= hash")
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

// remoteHash: zkusí příkazy (nejdřív ten, který na tomhle serveru fungoval minule).
// Vrací ("", "", nil), když server hash neumí vůbec.
//
// Na jednom serveru běží vždy nejvýš JEDEN hash (hashSlot): čtení celého souboru zatíží disk
// serveru a víc souběžných hashů (každý dokončený soubor, opakování po výpadku…) by ho
// zahltilo. Proces na serveru po zavření spojení skončí (execWrapper v Conn.Exec).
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
	// štědrý limit (10 min + 2 MB/s; 200 GB ≈ 28 h): skutečný výpadek pozná keepalive; po limitu se spojení
	// zavře a hash na serveru tím skončí – nevzniká další souběžný
	limit := 10*time.Minute + time.Duration(it.Size/(2<<20))*time.Second
	if !protoCaps(srv.Proto).ServerExec {
		// FTP (HASH), S3 (ETag/checksum): hash dává server sám, nebo nic → vzorky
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
		err := e.withConnX(ctx, srv, limit, true, func(c *Conn) error { // vlastní spojení – nečeká na přenosy
			// na serveru tvrdý limit o chlup delší než náš – i bez spojení skončí sám
			out, xerr = c.Exec(limit+time.Minute, append(append([]string{}, hc.cmd...), p)...)
			// chyba příkazu ≠ „server ho neumí“, dokud se neověří, že spojení žije –
			// jinak by výpadek během výpočtu potichu shodil kontrolu ze SHA-256 na vzorky
			if xerr != nil && !c.Alive(c.tm.keepWait) {
				c.Close()
			}
			if c.Dead() {
				return fmt.Errorf("spojení přerušeno při kontrole: %w", xerr)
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

// serverHasher: protokol, kde hash souboru spočítá/zná server (FTP HASH, S3 ETag).
// kind "sha256" | "md5"; ErrUnsupported = neumí.
type serverHasher interface {
	Hash(p string) (kind, sum string, err error)
}

// hashSlot: semafor 1 hash na server; čeká, dokud předchozí neskončí (nebo do zrušení ctx).
func (e *Engine) hashSlot(ctx context.Context, id string) (func(), error) {
	e.mu.Lock()
	ch := e.hashSem[id]
	if ch == nil {
		ch = make(chan struct{}, 1)
		e.hashSem[id] = ch
	}
	e.mu.Unlock()
	select {
	case ch <- struct{}{}: // volno hned
		return func() { <-ch }, nil
	default:
	}
	e.markHashWait(ctx, true) // v UI „čeká na kontrolu“, ne falešné „kontroluji“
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

// verify: porovná přenesený soubor se zdrojem. Výsledek "ok" (SHA-256), "md5", "sample" (server
// hash neumí → porovnány vzorky dat), nesoulad → 1× znovu od nuly, pak chyba.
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
	kind, remote, err := e.remoteHash(ctx, it, srv, remotePath)
	l := <-lc
	if err != nil {
		return "", err
	}
	if l.err != nil {
		return "", fatal(fmt.Errorf("hash lokálního souboru: %w", l.err))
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
	default:
		// server hash neumí → aspoň velikost + vzorky dat (začátek, střed, konec)
		release, err := e.hashSlot(ctx, srv.ID) // i vzorky jen jedna kontrola na server, vlastním spojením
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
			logf("%s: server neumí hash – velikost a vzorky dat sedí", it.Remote)
			return "sample", nil
		}
		local, remote, label = "vzorky", "jiné", "sample"
	}
	if local == remote {
		logf("%s: %s sedí (%s…)", it.Remote, strings.ToUpper(map[string]string{"ok": "sha-256", "md5": "md5"}[label]), local[:16])
		return label, nil
	}
	logf("%s: kontrola NESEDÍ (%s) – lokálně %s, server %s", it.Remote, label, local, remote)
	e.mu.Lock()
	defer e.mu.Unlock()
	// převzatý soubor uživatele nesedí → podle nastavení ho nechat (vrátit pod původní jméno)
	if mode := e.settings.Mismatch; it.Dir == Download && it.Adopted > 0 && mode != "overwrite" {
		why := "soubor v počítači se liší od serveru (" + label + ")"
		if !e.restoreOriginalLocked(it) {
			return "", fatal(fmt.Errorf("%s a nejde vrátit pod původní jméno – leží jako %s", why, filepath.Base(it.TempLocal())))
		}
		it.Existing, it.Adopted, it.Segments = false, 0, nil
		e.dirty = true
		if mode == "keep" {
			return "", fatal(fmt.Errorf("%s – nechávám ho, jak je (Nastavení → Přenosy; nebo „Přenést znovu“)", why))
		}
		it.Local = e.freeLocalLocked(it)
		it.Note = fmt.Sprintf("%s – původní nechávám, stahuji jako %s", why, filepath.Base(it.Local))
		return "", errRestart
	}
	if it.Restarts < 1 {
		it.Restarts++
		it.Note = "kontrola nesouhlasila – přenáším znovu od začátku"
		it.Segments = nil
		it.Existing, it.Adopted = false, 0
		return "", errRestart
	}
	return "", fatal(fmt.Errorf("kontrola nesouhlasí ani po novém přenosu (%s)", label))
}
