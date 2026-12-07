package engine

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"tenaxfer/internal/ftpc"
)

// FTP / FTPS (explicit "AUTH TLS" and implicit on 990). Reads via REST → segments and resumable
// downloads like SFTP (every segment = its own control + data connection). Uploads use one
// stream, resuming from the file size on the server (REST + STOR). Verification: HASH / XSHA256 /
// XMD5 when the server supports them (FileZilla Server, ProFTPD mod_digest…), otherwise samples.

// ftpDataAddr: tests redirect data connections through a faulty proxy (nil in production).
var ftpDataAddr func(addr string) string

type ftpFS struct {
	mu     sync.Mutex // the control connection is serial; a transfer holds it until it ends
	c      *ftpc.ServerConn
	feat   map[string]string
	kill   func() // closes the whole connection (a desynchronized control connection is unusable)
	ctx    context.Context
	cancel context.CancelFunc
	proto  string
}

func dialFTP(ctx context.Context, s Server, sec Secrets, hk *hostKeys, tm timeouts) (*Conn, error) {
	pass, err := sec.Get(s.ID)
	if errors.Is(err, ErrLocked) {
		return nil, err
	}
	port := s.Port
	if port == 0 {
		port = 21
		if s.Proto == "ftpsi" {
			port = 990
		}
	}
	hostport := net.JoinHostPort(s.Host, strconv.Itoa(port))
	label := s.User + "@" + hostport
	k := &sockets{tm: tm, tr: &traffic{}}
	cctx, cancel := context.WithCancel(context.Background())
	var tcfg *tls.Config
	if s.Proto != "ftp" {
		tcfg = hk.tlsConfig(s.Host, hostport)
	}
	first := true
	dialFn := func(_, a string) (net.Conn, error) {
		main := first
		first = false
		if !main && ftpDataAddr != nil {
			a = ftpDataAddr(a)
		}
		dctx, dcancel := context.WithTimeout(cctx, tm.dial)
		defer dcancel()
		nc, err := k.dial(dctx, label, a, main)
		if err != nil {
			return nil, err
		}
		if main && s.Proto == "ftpsi" { // implicit TLS: encrypted from the very start
			tc := tls.Client(nc, tcfg)
			nc.SetDeadline(time.Now().Add(tm.dial))
			if err := tc.Handshake(); err != nil {
				nc.Close()
				return nil, err
			}
			nc.SetDeadline(time.Time{})
			return tc, nil
		}
		return nc, nil
	}
	opts := []ftpc.DialOption{ftpc.DialWithDialFunc(dialFn), ftpc.DialWithShutTimeout(tm.dial + 10*time.Second)}
	switch s.Proto {
	case "ftps":
		opts = append(opts, ftpc.DialWithExplicitTLS(tcfg))
	case "ftpsi":
		opts = append(opts, ftpc.DialWithTLS(tcfg))
	}
	// login with a hard limit (on a dead network it would hang otherwise)
	t := time.AfterFunc(tm.dial+10*time.Second, k.closeAll)
	stop := context.AfterFunc(ctx, k.closeAll)
	var c *ftpc.ServerConn
	c, err = ftpc.Dial(hostport, opts...)
	if err == nil {
		if err = c.Login(s.User, pass); err != nil {
			c.Quit()
		}
	}
	stop()
	timedOut := !t.Stop()
	if err != nil {
		cancel()
		k.closeAll()
		var uh *UnknownHostError
		if errors.As(err, &uh) {
			return nil, uh
		}
		var fe *FatalError
		if errors.As(err, &fe) {
			return nil, err
		}
		var te *textproto.Error
		if errors.As(err, &te) {
			switch {
			case te.Code == 530 || te.Code == 430:
				return nil, fatal(Err("login rejected – wrong user name or password"))
			case s.Proto == "ftps" && (te.Code == 500 || te.Code == 502 || te.Code == 504 || te.Code == 534):
				return nil, fatal(Errf("the server does not support FTPS (AUTH TLS): %s – choose plain FTP or another encryption type", te.Msg))
			case te.Code == 421:
				// "too many connections" / server shutting down → try again
			}
		}
		if timedOut {
			err = Errf("the server did not answer within %v: %w", tm.dial+10*time.Second, err)
		}
		if ctx.Err() == nil {
			logf("FTP to %s failed: %v", label, err)
		}
		return nil, err
	}
	if tm.primary && tm.result != nil {
		tm.result(nil)
	}
	f := &ftpFS{c: c, feat: map[string]string{}, ctx: cctx, cancel: cancel, proto: s.Proto}
	if code, msg, err := c.Cmd(-1, "FEAT"); err == nil && code == 211 {
		for _, ln := range strings.Split(msg, "\n") {
			ln = strings.TrimSpace(ln)
			if ln == "" || strings.HasPrefix(ln, "Features") || strings.HasPrefix(ln, "End") {
				continue
			}
			k, v, _ := strings.Cut(ln, " ")
			f.feat[strings.ToUpper(k)] = v
		}
	}
	logf("connected %s (%s)", label, strings.ToUpper(s.Proto))
	cn := newConn(s, label, tm, k)
	cn.FS = f
	f.kill = cn.Close
	cn.ping = func() error {
		if !f.mu.TryLock() {
			return nil // a transfer is running – the data flow proves liveness
		}
		defer f.mu.Unlock()
		return f.c.NoOp()
	}
	go cn.keepalive()
	return cn, nil
}

// ftpErr: FTP codes → errors the engine understands (not found / permissions = fatal).
func ftpErr(op, p string, err error) error {
	var te *textproto.Error
	if !errors.As(err, &te) {
		return err
	}
	switch te.Code {
	case 550, 450:
		m := strings.ToLower(te.Msg)
		if strings.Contains(m, "permission") || strings.Contains(m, "denied") || strings.Contains(m, "access") {
			return denied(op, p)
		}
		return notExist(op, p)
	case 530, 532:
		return denied(op, p)
	case 552:
		return fatal(Errf("%s %s: the server is out of space (quota)", op, p))
	case 553:
		return fatal(Errf("%s %s: the server does not allow that name", op, p))
	case 500, 502, 504:
		return ErrUnsupported
	}
	return fmt.Errorf("%s %s: %w", op, p, err)
}

func (f *ftpFS) Getwd() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, err := f.c.CurrentDir()
	if err != nil {
		return "/", nil
	}
	return d, nil
}

// entryInfo: a link stays a link (like Lstat on SFTP); where it points is Stat's job.
func entryInfo(e *ftpc.Entry) *finfo {
	return &finfo{name: e.Name, size: int64(e.Size), mtime: e.Time, dir: e.Type == ftpc.EntryTypeFolder, link: e.Type == ftpc.EntryTypeLink}
}

// isDirLocked: can the path be entered (= a folder, also via a link)? Call under f.mu.
func (f *ftpFS) isDirLocked(p string) bool {
	if f.c.ChangeDir(p) == nil {
		f.c.ChangeDir("/")
		return true
	}
	return false
}

func (f *ftpFS) ReadDir(p string) ([]os.FileInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	l, err := f.c.List(p)
	if err != nil {
		return nil, ftpErr(T("list"), p, err)
	}
	// LIST on a non-existent path returns empty on some servers – check that it is a folder
	if len(l) == 0 && p != "/" {
		if err := f.c.ChangeDir(p); err != nil {
			return nil, ftpErr(T("list"), p, err)
		}
		f.c.ChangeDir("/")
	}
	var out []os.FileInfo
	for _, e := range l {
		if e.Name == "." || e.Name == ".." || e.Name == "" {
			continue
		}
		e.Name = path.Base(e.Name) // some servers return the full path
		out = append(out, entryInfo(e))
	}
	return out, nil
}

// Stat: follows links like SFTP (size/type of the target).
func (f *ftpFS) Stat(p string) (os.FileInfo, error) {
	p = path.Clean("/" + p)
	if p == "/" {
		return &finfo{name: "/", dir: true}, nil
	}
	// fast path: MLST (may follow links – fine for Stat, never used for deletes)
	f.mu.Lock()
	if e, err := f.c.GetEntry(p); err == nil && e.Type != ftpc.EntryTypeLink {
		f.mu.Unlock()
		e.Name = path.Base(p)
		return entryInfo(e), nil
	}
	f.mu.Unlock()
	fi, err := f.Lstat(p)
	if err != nil {
		return nil, err
	}
	if l, ok := fi.(*finfo); ok && l.link {
		f.mu.Lock()
		dir := f.isDirLocked(p)
		var size int64 = -1
		if !dir {
			if n, err := f.c.FileSize(p); err == nil {
				size = n
			}
		}
		f.mu.Unlock()
		r := *l
		r.link, r.dir = false, dir
		if size >= 0 {
			r.size = size
		}
		return &r, nil
	}
	return fi, nil
}

// Lstat: type ALWAYS from the parent folder listing – MLST on some servers follows links and
// reports them as folders, which would make a delete walk into the link target.
func (f *ftpFS) Lstat(p string) (os.FileInfo, error) {
	p = path.Clean("/" + p)
	if p == "/" {
		return &finfo{name: "/", dir: true}, nil
	}
	l, err := f.ReadDir(path.Dir(p))
	if err != nil {
		return nil, err
	}
	for _, fi := range l {
		if fi.Name() == path.Base(p) {
			return fi, nil
		}
	}
	return nil, notExist("stat", p)
}

func (f *ftpFS) Mkdir(p string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return ftpErr("mkdir", p, f.c.MakeDir(p))
}

func (f *ftpFS) MkdirAll(p string) error { return mkdirAll(f, p) }

func (f *ftpFS) Rename(from, to string) error {
	if _, err := f.Stat(to); err == nil {
		return Errf("%s already exists", path.Base(to))
	}
	return f.PosixRename(from, to)
}

func (f *ftpFS) PosixRename(from, to string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return ftpErr(T("rename"), from, f.c.Rename(from, to))
}

func (f *ftpFS) Chmod(p string, m os.FileMode) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	code, msg, err := f.c.Cmd(-1, "SITE CHMOD %o %s", m.Perm(), p)
	if err != nil {
		return ftpErr(T("permissions"), p, err)
	}
	if code/100 != 2 {
		return ftpErr(T("permissions"), p, &textproto.Error{Code: code, Msg: msg})
	}
	return nil
}

func (f *ftpFS) Chtimes(p string, _, mt time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.c.IsSetTimeSupported() {
		return nil
	}
	return ftpErr(T("time"), p, f.c.SetTime(p, mt))
}

func (f *ftpFS) Remove(p string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return ftpErr(T("delete"), p, f.c.Delete(p))
}

func (f *ftpFS) RemoveAll(p string) error { return f.RemoveAllCount(p, nil) }

func (f *ftpFS) RemoveAllCount(p string, n func()) error {
	return removeAllN(f, p, func(d string) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		return ftpErr(T("delete"), d, f.c.RemoveDir(d))
	}, n)
}

func (f *ftpFS) Truncate(string, int64) error { return ErrUnsupported }

func (f *ftpFS) Walk(root string) Walker { return newWalker(f, root) }

// FreeSpace: AVBL (draft-peterson-streamlined-ftp-command-extensions) – only some servers support it.
func (f *ftpFS) FreeSpace(p string) (int64, error) {
	if _, ok := f.feat["AVBL"]; !ok {
		return 0, ErrUnsupported
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	code, msg, err := f.c.Cmd(-1, "AVBL %s", p)
	if err != nil || code != 213 {
		return 0, ErrUnsupported
	}
	n, err := strconv.ParseInt(strings.TrimSpace(msg), 10, 64)
	if err != nil {
		return 0, ErrUnsupported
	}
	return n, nil
}

func (f *ftpFS) Caps() Caps { return protoCaps(f.proto) }

func (f *ftpFS) Close() error {
	f.cancel()
	if f.mu.TryLock() {
		go func(c *ftpc.ServerConn) { c.Quit() }(f.c) // Conn.Close already closed the sockets
		f.mu.Unlock()
	}
	return nil
}

// Hash: HASH (draft-bryan-ftpext-hash) → XSHA256 → XMD5. ErrUnsupported = the server cannot.
func (f *ftpFS) Hash(p string) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	try := func(kind, cmd string) (string, error) {
		code, msg, err := f.c.Cmd(-1, "%s %s", cmd, p)
		if err != nil {
			return "", err
		}
		if code/100 != 2 {
			if code == 550 {
				return "", notExist(T("verification"), p)
			}
			return "", nil
		}
		return parseHash(msg, kind, cmd == "HASH"), nil
	}
	if algos, ok := f.feat["HASH"]; ok {
		up := strings.ToUpper(algos)
		for _, a := range []struct{ name, kind string }{{"SHA-256", "sha256"}, {"MD5", "md5"}} {
			if !strings.Contains(up, a.name) {
				continue
			}
			if code, _, err := f.c.Cmd(-1, "OPTS HASH %s", a.name); err != nil {
				return "", "", err
			} else if code/100 != 2 {
				continue
			}
			h, err := try(a.kind, "HASH")
			if err != nil || h != "" {
				return a.kind, h, err
			}
		}
	}
	for _, x := range []struct{ cmd, kind string }{{"XSHA256", "sha256"}, {"XMD5", "md5"}} {
		if _, ok := f.feat[x.cmd]; !ok {
			continue
		}
		h, err := try(x.kind, x.cmd)
		if err != nil || h != "" {
			return x.kind, h, err
		}
	}
	return "", "", ErrUnsupported
}

func (f *ftpFS) Open(p string) (RFile, error) {
	fi, err := f.Stat(p)
	if err != nil {
		return nil, err
	}
	if fi.IsDir() {
		return nil, Errf("%s is a folder", p)
	}
	return &rangeFile{fi: fi, open: func(off int64) (io.ReadCloser, error) {
		f.mu.Lock()
		r, err := f.c.RetrFrom(p, uint64(off))
		if err != nil {
			f.mu.Unlock()
			return nil, ftpErr(T("read"), p, err)
		}
		return &ftpStream{f: f, r: r}, nil
	}}, nil
}

// ftpStream holds the control connection until the stream closes. Closing before the end of the file
// = Abort (resynchronization); if that fails, the whole connection is discarded.
type ftpStream struct {
	f    *ftpFS
	r    *ftpc.Response
	eof  bool
	done bool
}

func (s *ftpStream) Read(b []byte) (int, error) {
	n, err := s.r.Read(b)
	if errors.Is(err, io.EOF) {
		s.eof = true
	}
	return n, err
}

func (s *ftpStream) Close() error {
	if s.done {
		return nil
	}
	s.done = true
	defer s.f.mu.Unlock()
	var err error
	if s.eof {
		err = s.r.Close()
	} else {
		err = s.r.Abort(10 * time.Second)
	}
	if err != nil && s.f.kill != nil {
		go s.f.kill()
	}
	return err
}

func (f *ftpFS) Create(p string, trunc bool) (WFile, error) {
	return &ftpWriter{f: f, p: p, trunc: trunc, pos: -1}, nil
}

// ftpWriter: the first WriteAt decides the start (0 = STOR, otherwise REST + STOR); then it only appends.
type ftpWriter struct {
	f     *ftpFS
	p     string
	trunc bool
	pos   int64
	w     *pipeWriter
}

func (w *ftpWriter) start(off int64) {
	w.pos = off
	w.w = newPipeWriter(func(body io.Reader) error {
		w.f.mu.Lock()
		defer w.f.mu.Unlock()
		var err error
		if off == 0 {
			err = w.f.c.Stor(w.p, body)
		} else {
			err = w.f.c.StorFrom(w.p, body, uint64(off))
		}
		if err != nil {
			return ftpErr(T("upload"), w.p, err) // the pipe closes with an error → WriteAt fails right away
		}
		return nil
	})
	w.w.pos = off
}

func (w *ftpWriter) WriteAt(b []byte, off int64) (int, error) {
	if w.w == nil {
		w.start(off)
	}
	return w.w.WriteAt(b, off)
}

func (w *ftpWriter) Close() error {
	if w.w == nil {
		if !w.trunc {
			return nil
		}
		w.start(0) // empty file
	}
	return w.w.Close()
}
