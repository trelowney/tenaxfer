package engine

// MEGA (mega.nz): end-to-end encrypted cloud storage. The account is signed in to once per server and the
// session (with the decrypted folder tree, kept current by MEGA's event stream) is shared by all of that
// server's connections – MEGA limits sign-ins. Data travels over each connection's own sockets, so stall
// detection and the speed limit work as for any other protocol. Reads are random-access (AES-CTR), so a
// download resumes from any offset; uploads go in one stream and are verified by MEGA's own file MAC.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"tenaxfer/internal/megac"
)

// megaSession: one signed-in account shared by the connections of a server; closed 2 min after the last one.
type megaSession struct {
	key  string
	m    *megac.Mega
	refs int
	idle *time.Timer
}

var (
	megaMu       sync.Mutex
	megaSessions = map[string]*megaSession{}
	megaLogin    sync.Mutex // one sign-in at a time (also keeps parallel dials from signing in N times)
	megaIdle     = 2 * time.Minute
	megaAPIURL   = "" // tests: a fake API server
)

func megaKey(s Server, secret string) string {
	h := sha256.Sum256([]byte(s.ID + "\x00" + strings.ToLower(s.User) + "\x00" + secret))
	return fmt.Sprintf("%x", h[:])
}

// Two-factor sign-in: the code from the authenticator app is valid ~30 s, but Tenaxfer signs in again and
// again (every connection after a pause). So after any sign-in the MEGA session (its id + the account key)
// is kept with the server's secrets, encrypted like the password; the next sign-ins resume it – no code,
// no password check, one request less. The code is asked for only when MEGA ends the session.

// ErrMegaCode: MEGA wants the two-factor code (the UI asks for it). ErrMegaCodeWrong: the code given was
// wrong or expired.
var (
	ErrMegaCode      error = tErr("this MEGA account uses two-factor authentication – enter the code from your authenticator app")
	ErrMegaCodeWrong error = tErr("the two-factor code is wrong or expired – enter the current one")
)

type megaCodeKey struct{}

// withMegaCode: a sign-in with this two-factor code (from the UI).
func withMegaCode(ctx context.Context, code string) context.Context {
	return context.WithValue(ctx, megaCodeKey{}, strings.ReplaceAll(strings.TrimSpace(code), " ", ""))
}

type megaStored struct {
	User string `json:"user"`
	Sid  string `json:"sid"`
	Key  string `json:"key"`
}

func megaSessionID(id string) string { return id + "#mega-session" }

func megaLoadSession(sec Secrets, s Server) *megaStored {
	v, err := sec.Get(megaSessionID(s.ID))
	if err != nil || v == "" {
		return nil
	}
	var st megaStored
	if json.Unmarshal([]byte(v), &st) != nil || !strings.EqualFold(st.User, s.User) || st.Sid == "" {
		return nil
	}
	return &st
}

func megaSaveSession(sec Secrets, s Server, m *megac.Mega) {
	if s.ID == TestHostID {
		return // a test of unsaved settings
	}
	b, _ := json.Marshal(megaStored{User: s.User, Sid: m.GetSessionID(), Key: base64.StdEncoding.EncodeToString(m.GetMasterKey())})
	sec.Set(megaSessionID(s.ID), string(b))
}

// megaPasswordSignIns: tests – sign-ins with the password (not a resumed session).
var megaPasswordSignIns atomic.Int64

// megaWantsCode: servers whose last sign-in stopped at the two-factor code.
var megaWantsCode sync.Map

// MegaNeedsCode: the last sign-in to this server (""= the server being tested) needs the two-factor code.
func MegaNeedsCode(id string) bool {
	if id == "" {
		id = TestHostID
	}
	_, ok := megaWantsCode.Load(id)
	return ok
}

func newMegaClient(tm timeouts) *megac.Mega {
	m := megac.New().SetLogger(nil).SetHTTPS(true).SetRetries(2)
	m.SetClient(&http.Client{Transport: &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: tm.dial, KeepAlive: 10 * time.Second}).DialContext,
		TLSHandshakeTimeout: tm.dial,
		IdleConnTimeout:     30 * time.Second,
	}, Timeout: 2 * time.Minute})
	if megaAPIURL != "" {
		m.SetAPIUrl(megaAPIURL)
	}
	return m
}

// megaSignIn: resumes the saved session, or signs in with the password (+ the code, when given).
func megaSignIn(ctx context.Context, s Server, secret string, sec Secrets, tm timeouts) (*megac.Mega, error) {
	code, _ := ctx.Value(megaCodeKey{}).(string)
	if st := megaLoadSession(sec, s); st != nil && code == "" {
		if k, err := base64.StdEncoding.DecodeString(st.Key); err == nil {
			m := newMegaClient(tm)
			stop := context.AfterFunc(ctx, m.Close)
			err = m.LoginWithKeys(st.Sid, k)
			stop()
			if err == nil {
				return m, nil
			}
			m.Close()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if !errors.Is(err, megac.ESID) && !errors.Is(err, megac.ENOENT) && !errors.Is(err, megac.EACCESS) {
				return nil, megaLoginErr(err) // network etc. – the session may still be good
			}
			logf("MEGA %s: the saved session has ended – signing in again", s.User)
			sec.Delete(megaSessionID(s.ID))
		}
	}
	m := newMegaClient(tm)
	stop := context.AfterFunc(ctx, m.Close)
	var err error
	megaPasswordSignIns.Add(1)
	if code != "" {
		err = m.MultiFactorLogin(s.User, secret, code)
	} else {
		err = m.Login(s.User, secret)
	}
	stopped := stop()
	if err != nil {
		m.Close()
		if !stopped || ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, megac.EMFAREQUIRED) || (code != "" && (errors.Is(err, megac.EFAILED) || errors.Is(err, megac.EEXPIRED))) { // a wrong / old code: -5 / -8 (as MEGA's web app reads it)
			megaWantsCode.Store(s.ID, true)
			if code != "" {
				return nil, fatal(ErrMegaCodeWrong)
			}
			return nil, fatal(ErrMegaCode)
		}
		return nil, megaLoginErr(err)
	}
	megaWantsCode.Delete(s.ID)
	megaSaveSession(sec, s, m)
	return m, nil
}

// megaAcquire: the shared session for the server, signing in when there is none.
func megaAcquire(ctx context.Context, s Server, secret string, sec Secrets, tm timeouts) (*megaSession, error) {
	key := megaKey(s, secret)
	megaLogin.Lock()
	defer megaLogin.Unlock()
	megaMu.Lock()
	if ss := megaSessions[key]; ss != nil {
		ss.refs++
		if ss.idle != nil {
			ss.idle.Stop()
			ss.idle = nil
		}
		megaMu.Unlock()
		return ss, nil
	}
	megaMu.Unlock()
	m, err := megaSignIn(ctx, s, secret, sec, tm)
	if err != nil {
		return nil, err
	}
	ss := &megaSession{key: key, m: m, refs: 1}
	megaMu.Lock()
	megaSessions[key] = ss
	megaMu.Unlock()
	return ss, nil
}

func (ss *megaSession) release() {
	megaMu.Lock()
	defer megaMu.Unlock()
	ss.refs--
	if ss.refs > 0 {
		return
	}
	ss.idle = time.AfterFunc(megaIdle, func() {
		megaMu.Lock()
		defer megaMu.Unlock()
		if ss.refs == 0 && megaSessions[ss.key] == ss {
			delete(megaSessions, ss.key)
			ss.m.Close()
		}
	})
}

func megaLoginErr(err error) error {
	switch {
	case errors.Is(err, megac.ENOENT), errors.Is(err, megac.EARGS), errors.Is(err, megac.EKEY):
		return fatal(Err("sign-in failed – check the e-mail and password"))
	case errors.Is(err, megac.EBLOCKED):
		return fatal(Err("MEGA has blocked this account"))
	case errors.Is(err, megac.ERATELIMIT), errors.Is(err, megac.ETOOMANY):
		return Err("MEGA refuses more sign-ins for now (too many) – try again later")
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return Errf("MEGA sign-in: %w", err)
}

func dialMEGA(ctx context.Context, s Server, sec Secrets, hk *hostKeys, tm timeouts) (*Conn, error) {
	secret, err := sec.Get(s.ID)
	if errors.Is(err, ErrLocked) {
		return nil, err
	}
	if s.User == "" || secret == "" {
		return nil, fatal(Err("enter the e-mail and password of the MEGA account"))
	}
	ss, err := megaAcquire(ctx, s, secret, sec, tm)
	if err != nil {
		if ctx.Err() == nil {
			logf("MEGA %s: %v", s.User, err)
		}
		return nil, err
	}
	k := &sockets{tm: tm, tr: &traffic{}}
	label := s.User + "@mega"
	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: func(ctx context.Context, _, a string) (net.Conn, error) {
			return k.dial(ctx, label, a, true)
		},
		TLSHandshakeTimeout: tm.dial,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     30 * time.Second,
		DisableCompression:  true,
	}
	cctx, cancel := context.WithCancel(context.Background())
	f := &megaFS{ss: ss, m: ss.m, cl: &http.Client{Transport: tr}, ctx: cctx, cancel: cancel}
	if d := strings.Trim(s.RemoteDir, "/"); d != "" {
		if _, err := f.node(s.RemoteDir); errors.Is(err, os.ErrNotExist) {
			f.Close()
			return nil, fatal(Errf("the root folder %s does not exist", s.RemoteDir))
		}
	}
	if tm.primary && tm.result != nil {
		tm.result(nil)
	}
	logf("connected %s (MEGA)", label)
	c := newConn(s, label, tm, k)
	c.FS = f
	return c, nil
}

type megaFS struct {
	ss     *megaSession
	m      *megac.Mega
	cl     *http.Client // this connection's sockets – data only
	ctx    context.Context
	cancel context.CancelFunc
	once   sync.Once
}

func megaParts(p string) []string {
	p = strings.Trim(path.Clean("/"+p), "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

// node: the node at path p ("/" = Cloud Drive).
func (f *megaFS) node(p string) (*megac.Node, error) {
	parts := megaParts(p)
	root := f.m.Root()
	if root == nil {
		return nil, Err("MEGA did not send the folder tree")
	}
	if len(parts) == 0 {
		return root, nil
	}
	ns, err := f.m.FS.PathLookup(root, parts)
	if err != nil || len(ns) != len(parts) {
		return nil, &os.PathError{Op: "stat", Path: p, Err: os.ErrNotExist}
	}
	return ns[len(ns)-1], nil
}

// megaErr: MEGA's error codes → the engine's (not found, no access, quota…).
func megaErr(op, p string, err error) error {
	if err == nil {
		return nil
	}
	var he *megac.HTTPError
	switch {
	case errors.Is(err, megac.ENOENT):
		return &os.PathError{Op: op, Path: p, Err: os.ErrNotExist}
	case errors.Is(err, megac.EACCESS):
		return &os.PathError{Op: op, Path: p, Err: os.ErrPermission}
	case errors.Is(err, megac.EEXIST):
		return &os.PathError{Op: op, Path: p, Err: os.ErrExist}
	case errors.Is(err, megac.EOVERQUOTA), errors.Is(err, megac.EGOINGOVERQUOTA):
		return fatal(Errf("%s %s: the MEGA account is full (storage quota)", op, p))
	case errors.As(err, &he) && he.Status == 509:
		return Errf("%s %s: MEGA's transfer quota is used up – it renews after a few hours", op, p)
	case errors.Is(err, megac.EMACMISMATCH):
		return Errf("%s %s: the data does not match MEGA's checksum", op, p)
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err // the temporary data address is a capability – never in an error text or the log
	}
	return Errf("%s %s: %w", op, p, err)
}

// megaBadName: a name that cannot be a single path element here or on Windows.
func megaBadName(n string) bool {
	return n == "" || n == "." || n == ".." || strings.ContainsAny(n, "/\\\x00")
}

func megaInfo(n *megac.Node) os.FileInfo {
	return &finfo{name: n.GetName(), dir: n.IsDir(), size: n.GetSize(), mtime: n.GetTimeStamp()}
}

func (f *megaFS) Getwd() (string, error) { return "/", nil }

func (f *megaFS) ReadDir(p string) ([]os.FileInfo, error) {
	n, err := f.node(p)
	if err != nil {
		return nil, err
	}
	if !n.IsDir() {
		return nil, Errf("%s is not a folder", p)
	}
	kids, err := f.m.FS.GetChildren(n)
	if err != nil {
		return nil, megaErr(T("list"), p, err)
	}
	out := make([]os.FileInfo, 0, len(kids))
	for _, k := range kids {
		if megaBadName(k.GetName()) {
			continue // names come from the account's (possibly shared) data: never one that could act as a path
		}
		out = append(out, megaInfo(k))
	}
	return out, nil
}

func (f *megaFS) Stat(p string) (os.FileInfo, error) {
	n, err := f.node(p)
	if err != nil {
		return nil, err
	}
	fi := megaInfo(n)
	if len(megaParts(p)) == 0 {
		fi = &finfo{name: "/", dir: true}
	}
	return fi, nil
}

func (f *megaFS) Lstat(p string) (os.FileInfo, error) { return f.Stat(p) }

func (f *megaFS) Mkdir(p string) error {
	if _, err := f.node(p); err == nil {
		return &os.PathError{Op: "mkdir", Path: p, Err: os.ErrExist}
	}
	parent, err := f.node(path.Dir(path.Clean("/" + p)))
	if err != nil {
		return err
	}
	_, err = f.m.CreateDir(path.Base(p), parent)
	return megaErr(T("create folder"), p, err)
}

func (f *megaFS) MkdirAll(p string) error {
	cur := "/"
	for _, part := range megaParts(p) {
		cur = path.Join(cur, part)
		n, err := f.node(cur)
		if err == nil {
			if !n.IsDir() {
				return Errf("%s is a file, not a folder", cur)
			}
			continue
		}
		if err := f.Mkdir(cur); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	return nil
}

// sameName: other nodes in parent called name (MEGA allows duplicates – an overwrite removes them).
func (f *megaFS) sameName(parent *megac.Node, name string, except *megac.Node) []*megac.Node {
	kids, _ := f.m.FS.GetChildren(parent)
	var out []*megac.Node
	for _, k := range kids {
		if k.GetName() == name && (except == nil || k.GetHash() != except.GetHash()) {
			out = append(out, k)
		}
	}
	return out
}

func (f *megaFS) move(from, to string, overwrite bool) error {
	src, err := f.node(from)
	if err != nil {
		return err
	}
	to = path.Clean("/" + to)
	dstDir, err := f.node(path.Dir(to))
	if err != nil {
		return err
	}
	old := f.sameName(dstDir, path.Base(to), src)
	if len(old) > 0 && !overwrite {
		return &os.PathError{Op: "rename", Path: to, Err: os.ErrExist}
	}
	if p := src.Parent(); p == nil || p.GetHash() != dstDir.GetHash() {
		if err := f.m.Move(src, dstDir); err != nil {
			return megaErr(T("rename"), from, err)
		}
	}
	if src.GetName() != path.Base(to) {
		if err := f.m.Rename(src, path.Base(to)); err != nil {
			return megaErr(T("rename"), from, err)
		}
	}
	for _, o := range old { // replaced only after the new one is in place
		if o.IsDir() {
			continue
		}
		if err := f.m.Delete(o, true); err != nil && !errors.Is(err, megac.ENOENT) {
			return megaErr(T("delete"), to, err)
		}
	}
	return nil
}

func (f *megaFS) Rename(from, to string) error      { return f.move(from, to, false) }
func (f *megaFS) PosixRename(from, to string) error { return f.move(from, to, true) }

func (f *megaFS) Chmod(string, os.FileMode) error            { return ErrUnsupported }
func (f *megaFS) Truncate(string, int64) error               { return ErrUnsupported }
func (f *megaFS) Chtimes(string, time.Time, time.Time) error { return nil }

func (f *megaFS) Remove(p string) error {
	n, err := f.node(p)
	if err != nil {
		return err
	}
	if len(megaParts(p)) == 0 {
		return Err("the root folder cannot be deleted")
	}
	if n.IsDir() {
		if kids, _ := f.m.FS.GetChildren(n); len(kids) > 0 {
			return Errf("%s: the folder is not empty", p)
		}
	}
	return megaErr(T("delete"), p, f.m.Delete(n, true))
}

// RemoveAll: a folder is deleted with everything in it by one request.
func (f *megaFS) RemoveAll(p string) error { return f.RemoveAllCount(p, nil) }

// megaFiles: the number of files in n's subtree (from the session's tree – no request).
func (f *megaFS) megaFiles(n *megac.Node) int {
	if !n.IsDir() {
		return 1
	}
	kids, _ := f.m.FS.GetChildren(n)
	c := 0
	for _, k := range kids {
		c += f.megaFiles(k)
	}
	return c
}

// RemoveAllCount: one request, so the files are counted all at once when it is done.
func (f *megaFS) RemoveAllCount(p string, cnt func()) error {
	n, err := f.node(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(megaParts(p)) == 0 {
		return Err("the root folder cannot be deleted")
	}
	files := f.megaFiles(n)
	err = f.m.Delete(n, true)
	if errors.Is(err, megac.ENOENT) {
		return nil
	}
	if err == nil && cnt != nil {
		for range files {
			cnt()
		}
	}
	return megaErr(T("delete"), p, err)
}

func (f *megaFS) Walk(root string) Walker         { return newWalker(f, root) }
func (f *megaFS) FreeSpace(string) (int64, error) { return 0, ErrUnsupported }
func (f *megaFS) Caps() Caps                      { return protoCaps("mega") }

func (f *megaFS) Close() error {
	f.once.Do(func() {
		f.cancel()
		f.ss.release()
	})
	return nil
}

// Open: random-access reads of the decrypted file (a range request from any offset).
func (f *megaFS) Open(p string) (RFile, error) {
	n, err := f.node(p)
	if err != nil {
		return nil, err
	}
	if n.IsDir() {
		return nil, Errf("%s is a folder", p)
	}
	fi := megaInfo(n)
	if fi.Size() == 0 {
		return &rangeFile{fi: fi, open: func(int64) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("")), nil }}, nil
	}
	d, err := f.m.NewDownload(n)
	if err != nil {
		return nil, megaErr(T("read"), p, err)
	}
	return &rangeFile{fi: fi, open: func(off int64) (io.ReadCloser, error) {
		if off >= fi.Size() {
			return io.NopCloser(strings.NewReader("")), nil
		}
		req, err := http.NewRequestWithContext(f.ctx, http.MethodGet, fmt.Sprintf("%s/%d-%d", d.URL(), off, fi.Size()-1), nil)
		if err != nil {
			return nil, err
		}
		r, err := f.cl.Do(req)
		if err != nil {
			return nil, megaErr(T("read"), p, err)
		}
		if r.StatusCode != http.StatusOK {
			r.Body.Close()
			return nil, megaErr(T("read"), p, &megac.HTTPError{Status: r.StatusCode, Text: r.Status})
		}
		s, err := d.Decrypter(off)
		if err != nil {
			r.Body.Close()
			return nil, err
		}
		return &ctrReader{rc: r.Body, s: s}, nil
	}}, nil
}

type ctrReader struct {
	rc io.ReadCloser
	s  interface{ XORKeyStream(dst, src []byte) }
}

func (c *ctrReader) Read(b []byte) (int, error) {
	n, err := c.rc.Read(b)
	c.s.XORKeyStream(b[:n], b[:n])
	return n, err
}

func (c *ctrReader) Close() error { return c.rc.Close() }

// Create without the size: only an empty file is possible (MEGA needs the size before the first byte).
func (f *megaFS) Create(p string, _ bool) (WFile, error) {
	return f.CreateSized(p, 0)
}

// CreateSized: a streamed upload of exactly size bytes. The file appears only when complete; an older file
// of the same name is then replaced.
func (f *megaFS) CreateSized(p string, size int64) (WFile, error) {
	p = path.Clean("/" + p)
	parent, err := f.node(path.Dir(p))
	if err != nil {
		return nil, err
	}
	if !parent.IsDir() {
		return nil, Errf("%s is not a folder", path.Dir(p))
	}
	return newPipeWriter(func(body io.Reader) error {
		return f.upload(p, parent, size, body)
	}), nil
}

const megaInFlight = 4 // chunks sent at once (MEGA chunks are ≤1 MB – one at a time is slow on a long link)

func (f *megaFS) upload(p string, parent *megac.Node, size int64, body io.Reader) error {
	u, err := f.m.NewUpload(parent, path.Base(p), size)
	if err != nil {
		return megaErr(T("upload"), p, err)
	}
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	sem := make(chan struct{}, megaInFlight)
	errc := make(chan error, u.Chunks())
	var wg sync.WaitGroup
	var first error
	for id := 0; id < u.Chunks(); id++ {
		_, n, _ := u.ChunkLocation(id)
		buf := make([]byte, n)
		if _, err := io.ReadFull(body, buf); err != nil {
			first = err
			break
		}
		select {
		case sem <- struct{}{}:
		case err := <-errc:
			first = err
		}
		if first != nil {
			break
		}
		wg.Add(1)
		go func(id int, b []byte) {
			defer wg.Done()
			defer func() { <-sem }()
			if err := u.PutChunk(ctx, f.cl, id, b); err != nil {
				errc <- err
				cancel()
			}
		}(id, buf)
	}
	wg.Wait()
	if first == nil {
		select {
		case first = <-errc:
		default:
		}
	}
	if first != nil {
		return megaErr(T("upload"), p, first)
	}
	if n, _ := io.Copy(io.Discard, io.LimitReader(body, 1)); n > 0 {
		return Errf("%s: more data than announced", p)
	}
	node, err := u.Finish()
	if err != nil {
		return megaErr(T("upload"), p, err)
	}
	for _, o := range f.sameName(parent, path.Base(p), node) {
		if !o.IsDir() {
			f.m.Delete(o, true)
		}
	}
	return nil
}

// VerifyMAC: compares a local file with MEGA's stored MAC of the file at p (key-dependent CBC-MAC
// over every byte – a real integrity check, unlike size and samples).
func (f *megaFS) VerifyMAC(ctx context.Context, p, local string) (bool, error) {
	n, err := f.node(p)
	if err != nil {
		return false, err
	}
	lf, err := os.Open(local)
	if err != nil {
		return false, fatal(Errf("local file: %w", err))
	}
	defer lf.Close()
	fi, err := lf.Stat()
	if err != nil {
		return false, err
	}
	if fi.Size() != n.GetSize() {
		return false, nil
	}
	if fi.Size() == 0 {
		return true, nil
	}
	got, err := n.FileMAC(ctxReader{ctx, lf}, fi.Size())
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, err
	}
	return megac.SameMAC(got, n.MetaMAC()), nil
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(b []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(b)
}

// MegaSignIn: signs a saved MEGA server in with the two-factor code; the next connections resume that session.
func (e *Engine) MegaSignIn(id, code string) error {
	s, ok := e.server(id)
	if !ok || s.Proto != "mega" {
		return Err("unknown server")
	}
	secret, err := e.secrets.Get(id)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(withMegaCode(e.ctx, code), 2*time.Minute)
	defer cancel()
	ss, err := megaAcquire(ctx, s, secret, e.secrets, e.dialOpts(s))
	if err != nil {
		return err
	}
	ss.release()
	return nil
}
