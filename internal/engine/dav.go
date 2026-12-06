package engine

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

// WebDAV (Nextcloud, ownCloud, NAS, Apache/nginx dav). Čtení s Range → segmenty a navázání
// stahování fungují jako u SFTP. Nahrávání je jeden proud (PUT) bez navázání: po výpadku od
// začátku. Kontrola: server hash neposkytuje → velikost + vzorky dat.

type davFS struct {
	base   string // scheme://host:port + kořen (bez / na konci)
	root   string // kořenová cesta na serveru (url, bez / na konci)
	user   string
	pass   string
	cl     *http.Client
	ctx    context.Context
	cancel context.CancelFunc
}

func dialDAV(ctx context.Context, s Server, sec Secrets, hk *hostKeys, tm timeouts) (*Conn, error) {
	pass, err := sec.Get(s.ID)
	if errors.Is(err, ErrLocked) {
		return nil, err
	}
	scheme, port := "https", s.Port
	if s.Proto == "dav" {
		scheme = "http"
	}
	if port == 0 {
		port = map[string]int{"http": 80, "https": 443}[scheme]
	}
	hostport := net.JoinHostPort(s.Host, strconv.Itoa(port))
	k := &sockets{tm: tm, tr: &traffic{}}
	label := s.User + "@" + hostport
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, a string) (net.Conn, error) {
			return k.dial(ctx, label, a, true)
		},
		TLSClientConfig:     hk.tlsConfig(s.Host, hostport),
		TLSHandshakeTimeout: tm.dial,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     30 * time.Second,
		DisableCompression:  true, // Range a počítání bajtů musí sedět se souborem
	}
	root := strings.TrimRight("/"+strings.Trim(s.Path, "/"), "/")
	cctx, cancel := context.WithCancel(context.Background())
	f := &davFS{base: scheme + "://" + hostport, root: root, user: s.User, pass: pass, cl: &http.Client{Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, ctx: cctx, cancel: cancel}
	// přihlášení ověří PROPFIND kořene (s tvrdým limitem – na mrtvé síti by visel)
	t := time.AfterFunc(tm.dial+5*time.Second, k.closeAll)
	stop := context.AfterFunc(ctx, k.closeAll)
	_, err = f.Stat("/")
	stop()
	if !t.Stop() && err != nil {
		err = fmt.Errorf("server neodpověděl do %v: %w", tm.dial+5*time.Second, err)
	}
	if err != nil {
		cancel()
		k.closeAll()
		tr.CloseIdleConnections()
		var uh *UnknownHostError
		if errors.As(err, &uh) {
			return nil, uh
		}
		if errors.Is(err, os.ErrPermission) {
			return nil, fatal(errors.New("přihlášení odmítnuto – špatné jméno nebo heslo"))
		}
		if errors.Is(err, os.ErrNotExist) {
			return nil, fatal(fmt.Errorf("kořenová složka %s na serveru neexistuje", s.Path))
		}
		if ctx.Err() == nil {
			logf("WebDAV k %s selhalo: %v", label, err)
		}
		return nil, err
	}
	if tm.primary && tm.result != nil {
		tm.result(nil)
	}
	logf("připojeno %s (WebDAV)", label)
	c := newConn(s, label, tm, k)
	c.FS = f
	return c, nil
}

func (f *davFS) url(p string) string {
	p = path.Clean("/" + p)
	u := url.URL{Path: f.root + p}
	return f.base + u.EscapedPath()
}

func (f *davFS) do(method, p string, hdr map[string]string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(f.ctx, method, f.url(p), body)
	if err != nil {
		return nil, err
	}
	if f.user != "" || f.pass != "" {
		req.SetBasicAuth(f.user, f.pass)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	return f.cl.Do(req)
}

// statusErr převede HTTP stav na chybu (404 → neexistuje, 401/403 → práva = fatální).
func statusErr(op, p string, r *http.Response) error {
	switch {
	case r.StatusCode < 300:
		return nil
	case r.StatusCode == 404 || r.StatusCode == 410:
		return notExist(op, p)
	case r.StatusCode == 401 || r.StatusCode == 403:
		return denied(op, p)
	case r.StatusCode == 507:
		return fatal(fmt.Errorf("%s %s: na serveru došlo místo", op, p))
	}
	b, _ := io.ReadAll(io.LimitReader(r.Body, 300))
	msg := strings.TrimSpace(string(b))
	if i := strings.Index(msg, "<s:message>"); i >= 0 { // Nextcloud/Sabre
		msg = strings.SplitN(msg[i+11:], "<", 2)[0]
	} else if len(msg) > 120 || strings.HasPrefix(msg, "<") {
		msg = ""
	}
	return fmt.Errorf("%s %s: server vrátil %s %s", op, p, r.Status, msg)
}

func drain(r *http.Response) {
	io.Copy(io.Discard, io.LimitReader(r.Body, 64<<10))
	r.Body.Close()
}

type davMS struct {
	Resp []struct {
		Href  string `xml:"href"`
		Props []struct {
			Status string `xml:"status"`
			Prop   struct {
				Type struct {
					Coll *struct{} `xml:"collection"`
				} `xml:"resourcetype"`
				Len   string `xml:"getcontentlength"`
				Mod   string `xml:"getlastmodified"`
				Quota string `xml:"quota-available-bytes"`
			} `xml:"prop"`
		} `xml:"propstat"`
	} `xml:"response"`
}

const davProps = `<?xml version="1.0" encoding="utf-8"?><d:propfind xmlns:d="DAV:"><d:prop><d:resourcetype/><d:getcontentlength/><d:getlastmodified/><d:quota-available-bytes/></d:prop></d:propfind>`

type davEntry struct {
	p     string
	fi    *finfo
	quota int64
}

func (f *davFS) propfind(p, depth string) ([]davEntry, error) {
	r, err := f.do("PROPFIND", p, map[string]string{"Depth": depth, "Content-Type": "application/xml; charset=utf-8"}, strings.NewReader(davProps))
	if err != nil {
		return nil, err
	}
	defer drain(r)
	if r.StatusCode != 207 {
		if err := statusErr("výpis", p, r); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("výpis %s: server neumí WebDAV (%s)", p, r.Status)
	}
	var ms davMS
	if err := xml.NewDecoder(io.LimitReader(r.Body, 64<<20)).Decode(&ms); err != nil {
		return nil, fmt.Errorf("výpis %s: %w", p, err)
	}
	var out []davEntry
	for _, rs := range ms.Resp {
		hp := rs.Href
		if u, err := url.Parse(hp); err == nil {
			hp = u.Path // i absolutní URL v href
		}
		hp = strings.TrimPrefix(path.Clean("/"+hp), f.root)
		hp = path.Clean("/" + hp)
		e := davEntry{p: hp, fi: &finfo{name: path.Base(hp)}, quota: -1}
		for _, ps := range rs.Props {
			if !strings.Contains(ps.Status, " 200") {
				continue
			}
			pr := ps.Prop
			if pr.Type.Coll != nil {
				e.fi.dir = true
			}
			if n, err := strconv.ParseInt(strings.TrimSpace(pr.Len), 10, 64); err == nil {
				e.fi.size = n
			}
			if t, err := http.ParseTime(strings.TrimSpace(pr.Mod)); err == nil {
				e.fi.mtime = t
			}
			if n, err := strconv.ParseInt(strings.TrimSpace(pr.Quota), 10, 64); err == nil {
				e.quota = n
			}
		}
		out = append(out, e)
	}
	return out, nil
}

func (f *davFS) Getwd() (string, error) { return "/", nil }

func (f *davFS) ReadDir(p string) ([]os.FileInfo, error) {
	l, err := f.propfind(p, "1")
	if err != nil {
		return nil, err
	}
	self := path.Clean("/" + p)
	var out []os.FileInfo
	for _, e := range l {
		if e.p == self {
			continue
		}
		out = append(out, e.fi)
	}
	return out, nil
}

func (f *davFS) Stat(p string) (os.FileInfo, error) {
	l, err := f.propfind(p, "0")
	if err != nil {
		return nil, err
	}
	if len(l) == 0 {
		return nil, notExist("stat", p)
	}
	fi := l[0].fi
	fi.name = path.Base(path.Clean("/" + p))
	return fi, nil
}

func (f *davFS) Lstat(p string) (os.FileInfo, error) { return f.Stat(p) }

func (f *davFS) Mkdir(p string) error {
	r, err := f.do("MKCOL", p, nil, nil)
	if err != nil {
		return err
	}
	defer drain(r)
	if r.StatusCode == 405 {
		return &os.PathError{Op: "mkdir", Path: p, Err: os.ErrExist}
	}
	if r.StatusCode == 409 {
		return notExist("mkdir", path.Dir(p))
	}
	return statusErr("mkdir", p, r)
}

func (f *davFS) MkdirAll(p string) error { return mkdirAll(f, p) }

func (f *davFS) move(from, to string, overwrite bool) error {
	ow := "F"
	if overwrite {
		ow = "T"
	}
	r, err := f.do("MOVE", from, map[string]string{"Destination": f.url(to), "Overwrite": ow}, nil)
	if err != nil {
		return err
	}
	defer drain(r)
	if r.StatusCode == 412 {
		return fmt.Errorf("%s už existuje", path.Base(to))
	}
	return statusErr("přejmenování", from, r)
}

func (f *davFS) Rename(from, to string) error      { return f.move(from, to, false) }
func (f *davFS) PosixRename(from, to string) error { return f.move(from, to, true) }
func (f *davFS) Chmod(string, os.FileMode) error   { return ErrUnsupported }
func (f *davFS) Truncate(string, int64) error      { return ErrUnsupported }

// Chtimes: Nextcloud/ownCloud umí PROPPATCH lastmodified; jinde se tiše nic nestane.
func (f *davFS) Chtimes(p string, _, mt time.Time) error {
	body := `<?xml version="1.0"?><d:propertyupdate xmlns:d="DAV:"><d:set><d:prop><d:lastmodified>` + strconv.FormatInt(mt.Unix(), 10) + `</d:lastmodified></d:prop></d:set></d:propertyupdate>`
	r, err := f.do("PROPPATCH", p, map[string]string{"Content-Type": "application/xml; charset=utf-8"}, strings.NewReader(body))
	if err != nil {
		return err
	}
	drain(r)
	return nil
}

func (f *davFS) Remove(p string) error {
	r, err := f.do("DELETE", p, nil, nil)
	if err != nil {
		return err
	}
	defer drain(r)
	return statusErr("mazání", p, r)
}

func (f *davFS) RemoveAll(p string) error {
	err := f.Remove(p) // DELETE na složce maže celý obsah
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (f *davFS) Walk(root string) Walker { return newWalker(f, root) }

func (f *davFS) FreeSpace(p string) (int64, error) {
	l, err := f.propfind(p, "0")
	if err != nil {
		return 0, err
	}
	if len(l) == 0 || l[0].quota < 0 {
		return 0, ErrUnsupported
	}
	return l[0].quota, nil
}

func (f *davFS) Caps() Caps { return protoCaps("dav") }

func (f *davFS) Close() error {
	f.cancel()
	f.cl.CloseIdleConnections()
	return nil
}

func (f *davFS) Open(p string) (RFile, error) {
	fi, err := f.Stat(p)
	if err != nil {
		return nil, err
	}
	if fi.IsDir() {
		return nil, fmt.Errorf("%s je složka", p)
	}
	return &rangeFile{fi: fi, open: func(off int64) (io.ReadCloser, error) {
		r, err := f.do("GET", p, map[string]string{"Range": "bytes=" + strconv.FormatInt(off, 10) + "-", "Accept-Encoding": "identity"}, nil)
		if err != nil {
			return nil, err
		}
		if r.StatusCode == 416 {
			drain(r)
			return io.NopCloser(strings.NewReader("")), nil // za koncem souboru
		}
		if err := statusErr("čtení", p, r); err != nil {
			drain(r)
			return nil, err
		}
		if r.StatusCode == 200 && off > 0 { // server Range ignoruje → přeskočit začátek
			if _, err := io.CopyN(io.Discard, r.Body, off); err != nil {
				r.Body.Close()
				return nil, err
			}
		}
		return r.Body, nil
	}}, nil
}

func (f *davFS) Create(p string, _ bool) (WFile, error) {
	return newPipeWriter(func(body io.Reader) error {
		r, err := f.do("PUT", p, map[string]string{"Content-Type": "application/octet-stream"}, body)
		if err != nil {
			return err
		}
		defer drain(r)
		if r.StatusCode == 409 {
			return notExist("nahrávání", path.Dir(p))
		}
		return statusErr("nahrávání", p, r)
	}), nil
}

// --- čtení po proudech: ReadAt drží otevřený proud od offsetu; skok jinam = nový proud ---

type rangeFile struct {
	fi   os.FileInfo
	open func(off int64) (io.ReadCloser, error)
	mu   sync.Mutex
	rc   io.ReadCloser
	pos  int64
}

func (r *rangeFile) Stat() (os.FileInfo, error) { return r.fi, nil }

func (r *rangeFile) ReadAt(b []byte, off int64) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rc != nil && off != r.pos {
		r.rc.Close()
		r.rc = nil
	}
	if r.rc == nil {
		rc, err := r.open(off)
		if err != nil {
			return 0, err
		}
		r.rc, r.pos = rc, off
	}
	n, err := io.ReadFull(r.rc, b)
	r.pos += int64(n)
	if errors.Is(err, io.ErrUnexpectedEOF) {
		err = io.EOF
	}
	if err != nil {
		r.rc.Close()
		r.rc = nil
	}
	return n, err
}

func (r *rangeFile) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rc != nil {
		r.rc.Close()
		r.rc = nil
	}
	return nil
}

// --- zápis jedním proudem: WriteAt jen navazuje na předchozí; výsledek až Close ---

type pipeWriter struct {
	pw   *io.PipeWriter
	pos  int64
	done chan error
	err  error
}

func newPipeWriter(send func(io.Reader) error) *pipeWriter {
	pr, pw := io.Pipe()
	w := &pipeWriter{pw: pw, done: make(chan error, 1)}
	go func() {
		err := send(pr)
		pr.CloseWithError(errors.Join(err, io.ErrClosedPipe))
		w.done <- err
	}()
	return w
}

func (w *pipeWriter) WriteAt(b []byte, off int64) (int, error) {
	if off != w.pos {
		return 0, fmt.Errorf("zápis od %d: %w", off, ErrUnsupported)
	}
	if w.done == nil {
		return 0, w.err
	}
	n, err := w.pw.Write(b)
	w.pos += int64(n)
	if err != nil {
		w.pw.Close()
		if e := <-w.done; e != nil {
			err = e // skutečná chyba od serveru, ne „zavřená roura“
		}
		w.done, w.err = nil, err
	}
	return n, err
}

// Close dokončí nahrávání a vrátí výsledek od serveru.
func (w *pipeWriter) Close() error {
	if w.done == nil {
		if w.err == nil {
			return errors.New("nahrávání už skončilo")
		}
		return w.err
	}
	w.pw.Close()
	err := <-w.done
	w.done = nil
	w.err = err
	return err
}
