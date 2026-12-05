package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
)

var errRestart = errors.New("restart")

var hexRe = regexp.MustCompile(`^[0-9a-fA-F]{64}`)

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func hashLocal(ctx context.Context, p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 4<<20)
	for {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		n, err := f.Read(buf)
		h.Write(buf[:n])
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// verify porovná sha256 lokálního a vzdáleného souboru. Vzdálený hash přes `sha256sum` (exec),
// server bez shellu (jen sftp) → "skipped" (není chyba). Nesoulad → 1x znovu od nuly, pak chyba.
func (e *Engine) verify(ctx context.Context, it *Item, srv Server) (string, error) {
	localPath, remotePath := it.TempLocal(), it.Remote
	if it.Dir == Upload {
		localPath, remotePath = it.Local, it.TempRemote()
	}
	type res struct {
		h   string
		err error
	}
	lc := make(chan res, 1)
	go func() { h, err := hashLocal(ctx, localPath); lc <- res{h, err} }()

	var remote string
	unsupported := false
	// hash na serveru trvá podle velikosti; limit velkoryse (min 50 MB/s)
	limit := 2*time.Minute + time.Duration(it.Size/(50<<20))*time.Second
	err := e.withConnT(ctx, srv, limit, func(c *Conn) error {
		out, err := c.Exec("sha256sum -- " + shQuote(remotePath))
		if c.Dead() {
			return fmt.Errorf("spojení přerušeno při kontrole: %w", err)
		}
		m := hexRe.FindString(strings.TrimSpace(out))
		if err != nil || m == "" {
			unsupported = true
			return nil
		}
		remote = strings.ToLower(m)
		return nil
	})
	l := <-lc
	if err != nil {
		return "", err
	}
	if l.err != nil {
		return "", fatal(fmt.Errorf("hash lokálního souboru: %w", l.err))
	}
	e.mu.Lock()
	it.Hash = l.h
	e.mu.Unlock()
	if unsupported {
		logf("%s: kontrola SHA-256 přeskočena (server neumí sha256sum)", it.Remote)
		return "skipped", nil
	}
	if remote == l.h {
		logf("%s: SHA-256 sedí (%s…)", it.Remote, l.h[:16])
		return "ok", nil
	}
	logf("%s: SHA-256 NESEDÍ – lokálně %s, server %s", it.Remote, l.h, remote)
	e.mu.Lock()
	defer e.mu.Unlock()
	if it.Restarts < 1 {
		it.Restarts++
		it.Note = "kontrolní součet nesouhlasil – přenáším znovu od začátku"
		it.Segments = nil
		return "", errRestart
	}
	return "", fatal(fmt.Errorf("kontrolní součet nesouhlasí ani po novém přenosu (lokálně %s…, server %s…)", l.h[:12], remote[:12]))
}
