package engine

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/time/rate"
)

// Usenet (NNTP) news server: only downloads of files listed in an .nzb file. A file is split into
// articles (~700 kB each, yEnc encoded, each with its own CRC32) – every article is fetched separately,
// so resuming after an outage loses at most the articles that were in flight.
//
// The connection has no keepalive command: NNTP has no way to ask "alive?" while an article is being
// read on the same connection. The data-flow watchdog (watchStall) does that job, as for FTP.

// errNoArticle: the server does not have the article (removed / never propagated) – another news server may.
var errNoArticle = errors.New("no such article")

// errBadArticle: the article arrived but is damaged (CRC mismatch, broken yEnc) – another news server may have it intact.
var errBadArticle = errors.New("damaged article")

type nntpClient struct {
	nc  net.Conn
	r   *bufio.Reader
	src *nntpSource
}

// nntpSource: the reader under bufio – applies the download speed limit and reports progress for the current item.
type nntpSource struct {
	nc   net.Conn
	c    *Conn
	ctx  context.Context
	lim  *rate.Limiter
	prog *progress
}

func (s *nntpSource) Read(p []byte) (int, error) {
	if s.lim != nil && s.lim.Limit() != rate.Inf {
		n := min(int64(len(p)), limChunk(s.lim))
		p = p[:n]
		if err := limWait(s.ctx, s.c, s.lim, n); err != nil {
			return 0, err
		}
	}
	n, err := s.nc.Read(p)
	if n > 0 && s.prog != nil {
		s.prog.add(n)
	}
	return n, err
}

// nntpFS: a news server has no folders to browse – the remote panel only says how to open an .nzb file.
type nntpFS struct{ proto string }

func (f nntpFS) Getwd() (string, error)                     { return "/", nil }
func (f nntpFS) ReadDir(string) ([]os.FileInfo, error)      { return nil, nil }
func (f nntpFS) Stat(p string) (os.FileInfo, error)         { return f.Lstat(p) }
func (f nntpFS) Mkdir(string) error                         { return ErrUnsupported }
func (f nntpFS) MkdirAll(string) error                      { return ErrUnsupported }
func (f nntpFS) Rename(string, string) error                { return ErrUnsupported }
func (f nntpFS) PosixRename(string, string) error           { return ErrUnsupported }
func (f nntpFS) Chmod(string, os.FileMode) error            { return ErrUnsupported }
func (f nntpFS) Chtimes(string, time.Time, time.Time) error { return ErrUnsupported }
func (f nntpFS) Remove(string) error                        { return ErrUnsupported }
func (f nntpFS) RemoveAll(string) error                     { return ErrUnsupported }
func (f nntpFS) Truncate(string, int64) error               { return ErrUnsupported }
func (f nntpFS) Open(p string) (RFile, error)               { return nil, ErrUnsupported }
func (f nntpFS) Create(string, bool) (WFile, error)         { return nil, ErrUnsupported }
func (f nntpFS) Walk(root string) Walker                    { return newWalker(f, root) }
func (f nntpFS) FreeSpace(string) (int64, error)            { return 0, ErrUnsupported }
func (f nntpFS) Caps() Caps                                 { return protoCaps(f.proto) }
func (f nntpFS) Close() error                               { return nil }

func (f nntpFS) Lstat(p string) (os.FileInfo, error) {
	if p == "/" || p == "" {
		return &finfo{name: "/", dir: true}, nil
	}
	return nil, notExist("stat", p)
}

func nntpPort(s Server) int {
	if s.Port != 0 {
		return s.Port
	}
	if s.Proto == "nntp" {
		return 119
	}
	return 563
}

func dialNNTP(ctx context.Context, s Server, sec Secrets, hk *hostKeys, tm timeouts) (*Conn, error) {
	pass, err := sec.Get(s.ID)
	if errors.Is(err, ErrLocked) {
		return nil, err
	}
	hostport := net.JoinHostPort(s.Host, strconv.Itoa(nntpPort(s)))
	label := hostport
	if s.User != "" {
		label = s.User + "@" + hostport
	}
	k := &sockets{tm: tm, tr: &traffic{}}
	raw, err := k.dial(ctx, label, hostport, true)
	if err != nil {
		return nil, err
	}
	var nc net.Conn = raw
	// greeting + TLS + login with a hard limit (on a dead network it would hang otherwise)
	raw.SetDeadline(time.Now().Add(tm.dial + 5*time.Second))
	stop := context.AfterFunc(ctx, k.closeAll)
	defer stop()
	fail := func(err error) (*Conn, error) {
		k.closeAll()
		var uh *UnknownHostError
		var fe *FatalError
		if errors.As(err, &uh) {
			return nil, uh
		}
		if !errors.As(err, &fe) && ctx.Err() == nil {
			logf("NNTP to %s failed: %v", label, err)
		}
		return nil, err
	}
	if s.Proto != "nntp" {
		tc := tls.Client(raw, hk.tlsConfig(s.Host, hostport))
		if err := tc.Handshake(); err != nil {
			var uh *UnknownHostError
			var fe *FatalError
			if errors.As(err, &uh) || errors.As(err, &fe) {
				return fail(err)
			}
			if ctx.Err() == nil && !isNetErr(err) {
				// a plain-text greeting instead of TLS → the port is for unencrypted NNTP
				return fail(fatal(Errf("TLS with the news server failed (%v) – is the port right? Encrypted NNTP usually uses port 563 (or 443)", err)))
			}
			return fail(err)
		}
		nc = tc
	}
	cl := &nntpClient{nc: nc}
	cl.src = &nntpSource{nc: nc}
	cl.r = bufio.NewReaderSize(cl.src, 64<<10)
	code, msg, err := cl.status()
	if err != nil {
		return fail(err)
	}
	if code != 200 && code != 201 {
		// 400 = service temporarily unavailable, 502 = too many connections / not permitted right now
		return fail(Errf("the news server refused the connection: %d %s", code, msg))
	}
	if s.User != "" {
		code, msg, err = cl.cmd("AUTHINFO USER " + s.User)
		if err == nil && code == 381 {
			code, msg, err = cl.cmd("AUTHINFO PASS " + pass)
		}
		if err != nil {
			return fail(err)
		}
		switch {
		case code == 281:
		case code == 481 || code == 482 || code == 452:
			return fail(fatal(Err("login rejected – wrong user name or password")))
		default:
			// 502 here usually means "too many connections" (all allowed connections are in use) → try again later
			return fail(Errf("the news server did not accept the login: %d %s", code, msg))
		}
	}
	raw.SetDeadline(time.Time{})
	logf("connected %s via %s (%s)", label, ifaceOfLocal(raw.LocalAddr()), raw.LocalAddr())
	c := newConn(s, label+" via "+ifaceOfLocal(raw.LocalAddr()), tm, k)
	c.FS = nntpFS{proto: s.Proto}
	c.nntp = cl
	cl.src.c = c
	return c, nil
}

func isNetErr(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed)
}

// injection guard: commands are single lines
func cleanArg(s string) bool { return !strings.ContainsAny(s, "\r\n\x00") }

// quit: a polite goodbye (best effort, never blocks for long).
func (cl *nntpClient) quit() {
	cl.nc.SetWriteDeadline(time.Now().Add(300 * time.Millisecond))
	io.WriteString(cl.nc, "QUIT\r\n")
}

func (cl *nntpClient) cmd(line string) (int, string, error) {
	if !cleanArg(line) {
		return 0, "", fatal(Err("invalid characters in the user name or password"))
	}
	if _, err := io.WriteString(cl.nc, line+"\r\n"); err != nil {
		return 0, "", err
	}
	return cl.status()
}

func (cl *nntpClient) status() (int, string, error) {
	ln, err := cl.r.ReadString('\n')
	if err != nil {
		return 0, "", err
	}
	if cl.src.c != nil {
		cl.src.c.replies.Add(1)
	}
	ln = strings.TrimRight(ln, "\r\n")
	if len(ln) < 3 {
		return 0, "", fmt.Errorf("invalid NNTP reply %q", ln)
	}
	code, err := strconv.Atoi(ln[:3])
	if err != nil {
		return 0, "", fmt.Errorf("invalid NNTP reply %q", ln)
	}
	return code, strings.TrimSpace(ln[3:]), nil
}

// maxPart: no real article is anywhere near this – protects memory from a broken / hostile server.
const maxPart = 32 << 20

// yPart: one decoded article.
type yPart struct {
	begin int64 // offset in the file (0-based)
	data  []byte
	size  int64 // size of the whole file (from =ybegin)
	name  string
}

// body downloads one article and decodes it. The connection stays usable after errNoArticle / errBadArticle.
func (cl *nntpClient) body(ctx context.Context, c *Conn, msgID string, lim *rate.Limiter, prog *progress) (*yPart, error) {
	msgID = strings.Trim(strings.TrimSpace(msgID), "<>")
	if msgID == "" || !cleanArg(msgID) || strings.ContainsAny(msgID, " \t<>") {
		return nil, errBadArticle
	}
	cl.src.ctx, cl.src.lim, cl.src.prog = ctx, lim, prog
	defer func() { cl.src.ctx, cl.src.lim, cl.src.prog = nil, nil, nil }()
	code, msg, err := cl.cmd("BODY <" + msgID + ">")
	if err != nil {
		return nil, err
	}
	switch {
	case code == 222:
	case code == 430 || code == 423:
		return nil, errNoArticle
	case code == 480 || code == 481:
		return nil, fatal(Errf("the news server wants a login: %d %s", code, msg))
	default:
		// 400 (service discontinued / idle timeout), 502, 503 … – the connection is not usable, reconnect
		c.Close()
		return nil, Errf("the news server answered %d %s", code, msg)
	}
	d := yDecoder{}
	var lerr error
	for {
		ln, err := cl.r.ReadSlice('\n')
		if err == bufio.ErrBufferFull { // an overlong line (not yEnc) – read it whole
			full := append([]byte(nil), ln...)
			for err == bufio.ErrBufferFull {
				ln, err = cl.r.ReadSlice('\n')
				full = append(full, ln...)
				if len(full) > maxPart {
					c.Close()
					return nil, errBadArticle
				}
			}
			ln = full
		}
		if err != nil {
			return nil, err
		}
		ln = bytes.TrimRight(ln, "\r\n")
		if len(ln) == 1 && ln[0] == '.' {
			break // end of the article
		}
		if len(ln) > 1 && ln[0] == '.' && ln[1] == '.' {
			ln = ln[1:] // dot-stuffing
		}
		if lerr == nil {
			lerr = d.line(ln)
		}
	}
	if lerr != nil {
		return nil, lerr
	}
	return d.result()
}

// yDecoder: yEnc (=ybegin / =ypart / data / =yend), line by line.
type yDecoder struct {
	state      int // 0 before =ybegin, 1 header read, 2 data, 3 after =yend
	part       bool
	size       int64
	name       string
	begin, end int64
	data       []byte
	endSize    int64
	pcrc       uint32
	hasPcrc    bool
	crc        uint32
	hasCrc     bool
	partNo     int
}

func yAttrs(line string) map[string]string {
	m := map[string]string{}
	// name= is always last and may contain spaces
	if i := strings.Index(line, " name="); i >= 0 {
		m["name"] = strings.TrimSpace(line[i+len(" name="):])
		line = line[:i]
	}
	for _, f := range strings.Fields(line) {
		if k, v, ok := strings.Cut(f, "="); ok {
			m[k] = v
		}
	}
	return m
}

func (d *yDecoder) line(ln []byte) error {
	switch {
	case d.state == 0:
		if bytes.HasPrefix(ln, []byte("=ybegin ")) {
			a := yAttrs(string(ln))
			n, err := strconv.ParseInt(a["size"], 10, 64)
			if err != nil || n < 0 || n > 1<<42 {
				return errBadArticle
			}
			d.size, d.name = n, a["name"]
			_, d.part = a["part"]
			d.partNo, _ = strconv.Atoi(a["part"])
			d.state = 1
			if !d.part {
				if n > maxPart { // a single-part article this big is not real – never held in memory
					return errBadArticle
				}
				d.begin, d.end, d.state = 1, n, 2
			}
		}
		return nil // text before =ybegin is ignored
	case d.state == 1:
		if !bytes.HasPrefix(ln, []byte("=ypart ")) {
			return errBadArticle
		}
		a := yAttrs(string(ln))
		b, err1 := strconv.ParseInt(a["begin"], 10, 64)
		e, err2 := strconv.ParseInt(a["end"], 10, 64)
		if err1 != nil || err2 != nil || b < 1 || e < b || e > d.size || e-b+1 > maxPart {
			return errBadArticle
		}
		d.begin, d.end, d.state = b, e, 2
		return nil
	case d.state == 2:
		if bytes.HasPrefix(ln, []byte("=yend")) {
			a := yAttrs(string(ln))
			if v, ok := a["size"]; ok {
				d.endSize, _ = strconv.ParseInt(v, 10, 64)
			} else {
				d.endSize = -1
			}
			if v, ok := a["pcrc32"]; ok {
				if x, err := strconv.ParseUint(v, 16, 32); err == nil {
					d.pcrc, d.hasPcrc = uint32(x), true
				}
			}
			if v, ok := a["crc32"]; ok {
				if x, err := strconv.ParseUint(v, 16, 32); err == nil {
					d.crc, d.hasCrc = uint32(x), true
				}
			}
			d.state = 3
			return nil
		}
		esc := false
		for _, c := range ln {
			if esc {
				d.data = append(d.data, c-64-42)
				esc = false
				continue
			}
			if c == '=' {
				esc = true
				continue
			}
			d.data = append(d.data, c-42)
		}
		if int64(len(d.data)) > d.end-d.begin+1 || len(d.data) > maxPart {
			return errBadArticle // more data than the part may have
		}
		return nil
	}
	return nil // after =yend
}

func (d *yDecoder) result() (*yPart, error) {
	if d.state != 3 {
		return nil, errBadArticle // no yEnc or cut off
	}
	n := int64(len(d.data))
	if n != d.end-d.begin+1 || (d.endSize >= 0 && d.endSize != n) {
		return nil, errBadArticle
	}
	sum := crc32.ChecksumIEEE(d.data)
	if d.hasPcrc && sum != d.pcrc {
		return nil, errBadArticle
	}
	if !d.part && d.hasCrc && sum != d.crc {
		return nil, errBadArticle
	}
	return &yPart{begin: d.begin - 1, data: d.data, size: d.size, name: d.name}, nil
}
