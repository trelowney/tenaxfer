package engine

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"io/fs"
	"os"
	"path"
	"strings"
	"sync"
	"time"
)

// Shared pieces for protocols other than SFTP.

// finfo: os.FileInfo for FTP / WebDAV / S3 listings.
type finfo struct {
	name  string
	size  int64
	dir   bool
	mtime time.Time
	perm  os.FileMode
	link  bool // symbolic link (Lstat) – never entered when deleting/walking
}

func (f *finfo) Name() string { return f.name }
func (f *finfo) Size() int64  { return f.size }
func (f *finfo) Mode() os.FileMode {
	if f.link {
		return fs.ModeSymlink | 0o777
	}
	if f.dir {
		return fs.ModeDir | f.permOr(0o755)
	}
	return f.permOr(0o644)
}
func (f *finfo) permOr(d os.FileMode) os.FileMode {
	if f.perm != 0 {
		return f.perm
	}
	return d
}
func (f *finfo) ModTime() time.Time { return f.mtime }
func (f *finfo) IsDir() bool        { return f.dir }
func (f *finfo) Sys() any           { return nil }

func notExist(op, p string) error { return &os.PathError{Op: op, Path: p, Err: os.ErrNotExist} }
func denied(op, p string) error   { return &os.PathError{Op: op, Path: p, Err: os.ErrPermission} }

// walker: tree walk like kr/fs.Walker (used by SFTP) – on top of ReadDir/Stat.
type walker struct {
	fs    RemoteFS
	stack []wItem
	cur   wItem
	first bool
}

type wItem struct {
	p   string
	fi  os.FileInfo
	err error
}

func newWalker(f RemoteFS, root string) *walker {
	return &walker{fs: f, stack: []wItem{{p: root}}, first: true}
}

func (w *walker) Step() bool {
	// folder from the previous step → add its contents
	if !w.first && w.cur.err == nil && w.cur.fi != nil && w.cur.fi.IsDir() {
		list, err := w.fs.ReadDir(w.cur.p)
		if err != nil {
			w.cur.err = err
			w.cur.fi = nil
			w.stack = append(w.stack, w.cur)
		} else {
			for i := len(list) - 1; i >= 0; i-- {
				w.stack = append(w.stack, wItem{p: path.Join(w.cur.p, list[i].Name()), fi: list[i]})
			}
		}
	}
	w.first = false
	if len(w.stack) == 0 {
		return false
	}
	w.cur = w.stack[len(w.stack)-1]
	w.stack = w.stack[:len(w.stack)-1]
	if w.cur.fi == nil && w.cur.err == nil {
		w.cur.fi, w.cur.err = w.fs.Stat(w.cur.p)
	}
	return true
}

func (w *walker) Err() error   { return w.cur.err }
func (w *walker) Path() string { return w.cur.p }
func (w *walker) Stat() os.FileInfo {
	if w.cur.fi == nil {
		return &finfo{name: path.Base(w.cur.p)}
	}
	return w.cur.fi
}

// mkdirAll on top of Mkdir + Stat (protocols without their own MkdirAll).
func mkdirAll(f RemoteFS, p string) error {
	p = path.Clean("/" + p)
	if p == "/" {
		return nil
	}
	if fi, err := f.Stat(p); err == nil {
		if fi.IsDir() {
			return nil
		}
		return Errf("%s: not a folder", p)
	}
	if err := mkdirAll(f, path.Dir(p)); err != nil {
		return err
	}
	if err := f.Mkdir(p); err != nil {
		if fi, err2 := f.Stat(p); err2 == nil && fi.IsDir() {
			return nil // another segment created it meanwhile
		}
		return err
	}
	return nil
}

// removeAll on top of ReadDir/Remove/rmdir. A link (symlink) is deleted itself – its target is NOT entered.
// The type of entries inside comes from the folder listing, not another query: some servers (MLST)
// follow links and report them as folders – the delete would then walk into the link target.
func removeAll(f RemoteFS, p string, rmdir func(string) error) error {
	return removeAllN(f, p, rmdir, nil)
}

// removeAllN: removeAll that calls n once for every deleted file (n may be nil).
func removeAllN(f RemoteFS, p string, rmdir func(string) error, n func()) error {
	fi, err := f.Lstat(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return removeTree(f, p, fi, rmdir, n)
}

func removeTree(f RemoteFS, p string, fi os.FileInfo, rmdir func(string) error, n func()) error {
	if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		if err := f.Remove(p); err != nil {
			return err
		}
		if n != nil {
			n()
		}
		return nil
	}
	list, err := f.ReadDir(p)
	if err != nil {
		return err
	}
	for _, e := range list {
		if err := removeTree(f, path.Join(p, e.Name()), e, rmdir, n); err != nil {
			return err
		}
	}
	return rmdir(p)
}

// --- TLS: a certificate the system trusts passes; otherwise (own/self-signed) the UI asks like
// for an SSH fingerprint and the confirmed fingerprint is remembered in known_certs.

var certMu sync.Mutex

func certFingerprint(c *x509.Certificate) string {
	s := sha256.Sum256(c.Raw)
	return "SHA256:" + strings.TrimRight(base64.StdEncoding.EncodeToString(s[:]), "=")
}

func (h *hostKeys) certPath() string { return h.path + "_certs" }

func (h *hostKeys) certKnown(hostport, fp string) (known, changed bool) {
	certMu.Lock()
	defer certMu.Unlock()
	b, _ := os.ReadFile(h.certPath())
	for _, ln := range strings.Split(string(b), "\n") {
		f := strings.Fields(ln)
		if len(f) == 2 && f[0] == hostport {
			if f[1] == fp {
				return true, false
			}
			changed = true
		}
	}
	return false, changed
}

func (h *hostKeys) addCert(hostport, fp string) error {
	certMu.Lock()
	defer certMu.Unlock()
	b, _ := os.ReadFile(h.certPath())
	var out []string
	for _, ln := range strings.Split(string(b), "\n") {
		if f := strings.Fields(ln); len(f) == 2 && f[0] != hostport {
			out = append(out, ln)
		}
	}
	out = append(out, hostport+" "+fp)
	return os.WriteFile(h.certPath(), []byte(strings.Join(out, "\n")+"\n"), 0o600)
}

func (h *hostKeys) tlsConfig(serverName, hostport string) *tls.Config {
	return &tls.Config{
		ServerName:         serverName,
		InsecureSkipVerify: true, // checked by VerifyConnection below (system, or a confirmed fingerprint)
		ClientSessionCache: tls.NewLRUClientSessionCache(8),
		MinVersion:         tls.VersionTLS12,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return Err("the server sent no certificate")
			}
			leaf := cs.PeerCertificates[0]
			opts := x509.VerifyOptions{DNSName: serverName, Intermediates: x509.NewCertPool()}
			for _, c := range cs.PeerCertificates[1:] {
				opts.Intermediates.AddCert(c)
			}
			if _, err := leaf.Verify(opts); err == nil {
				return nil
			}
			fp := certFingerprint(leaf)
			known, changed := h.certKnown(hostport, fp)
			if known {
				return nil
			}
			if changed {
				return fatal(Errf("WARNING: the certificate of server %s has changed (%s) – it may be an impostor server, connection refused", hostport, fp))
			}
			return &UnknownHostError{Host: hostport, Fingerprint: fp, Cert: true}
		},
	}
}
