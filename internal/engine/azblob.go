package engine

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Azure Blob Storage over its REST API (no SDK: the engine drives retries, sockets and the flow watchdog).
// Path = /container/blob; folders are "/"-prefixes, an empty folder is a zero-byte blob with the metadata
// hdi_isfolder=true (the convention of Azure Storage Explorer, ADLS and BlobFuse). Sign-in: the storage account
// name + an account key (Shared Key) or a SAS token. Reads with Range → segments and resumable downloads;
// uploads are one stream of blocks committed at the end; the content MD5 is stored, so files verify by MD5.

const azVersion = "2023-11-03"

type azFS struct {
	cl      *http.Client
	base    *url.URL // https://account.blob.core.windows.net or, path-style (emulators), http://host:port/account
	account string
	key     []byte     // Shared Key; nil = SAS
	sas     url.Values // SAS token; nil = Shared Key
	ctx     context.Context
	cancel  context.CancelFunc
}

// azEndpoint: the server field may be the account name, the blob host or a full URL. An IP / localhost
// = an emulator (Azurite) addressed path-style: http://127.0.0.1:10000/account.
func azEndpoint(s Server) (*url.URL, error) {
	h := strings.TrimSpace(s.Host)
	if !strings.Contains(h, "://") {
		if !strings.Contains(h, ".") && !strings.Contains(h, ":") && h != "localhost" {
			h += ".blob.core.windows.net"
		}
		h = "https://" + h
	}
	u, err := url.Parse(strings.TrimSuffix(h, "/"))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, Errf("invalid server address %q", s.Host)
	}
	if s.Port != 0 && s.Port != 22 { // 22 = saved by versions before 0.8 for an empty port
		u.Host = net.JoinHostPort(u.Hostname(), strconv.Itoa(s.Port))
	}
	if u.Path == "" && (net.ParseIP(u.Hostname()) != nil || u.Hostname() == "localhost") {
		u.Path = "/" + s.User
	}
	u.RawQuery, u.Fragment = "", ""
	return u, nil
}

func azCreds(secret string) (key []byte, sas url.Values, err error) {
	secret = strings.TrimSpace(secret)
	if strings.Contains(secret, "sig=") {
		if i := strings.Index(secret, "?"); i >= 0 {
			secret = secret[i+1:]
		}
		sas, err = url.ParseQuery(secret)
		if err != nil {
			return nil, nil, Err("the SAS token is not valid")
		}
		return nil, sas, nil
	}
	key, err = base64.StdEncoding.DecodeString(secret)
	if err != nil || len(key) == 0 {
		return nil, nil, Err("the account key is not valid (base64 from Access keys) – or paste a SAS token")
	}
	return key, nil, nil
}

func dialAzure(ctx context.Context, s Server, sec Secrets, hk *hostKeys, tm timeouts) (*Conn, error) {
	secret, err := sec.Get(s.ID)
	if errors.Is(err, ErrLocked) {
		return nil, err
	}
	base, err := azEndpoint(s)
	if err != nil {
		return nil, fatal(err)
	}
	key, sas, err := azCreds(secret)
	if err != nil {
		return nil, fatal(err)
	}
	k := &sockets{tm: tm, tr: &traffic{}}
	label := s.User + "@" + base.Host
	hostport := base.Host
	if base.Port() == "" {
		hostport = net.JoinHostPort(base.Hostname(), map[bool]string{true: "443", false: "80"}[base.Scheme == "https"])
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, a string) (net.Conn, error) {
			return k.dial(ctx, label, a, true)
		},
		TLSClientConfig:     hk.tlsConfig(base.Hostname(), hostport),
		TLSHandshakeTimeout: tm.dial,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     30 * time.Second,
		DisableCompression:  true,
	}
	cctx, cancel := context.WithCancel(context.Background())
	f := &azFS{cl: &http.Client{Transport: tr}, base: base, account: s.User, key: key, sas: sas, ctx: cctx, cancel: cancel}
	t := time.AfterFunc(tm.dial+10*time.Second, k.closeAll)
	stop := context.AfterFunc(ctx, k.closeAll)
	// a SAS for one container may not list containers → check the container of the default folder
	root := "/"
	if c, _ := s3split(s.RemoteDir); c != "" {
		root = "/" + c
	}
	if root == "/" {
		_, err = f.listContainers()
	} else {
		_, err = f.Stat(root)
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
		if errors.Is(err, os.ErrPermission) {
			return nil, fatal(Err("access denied – check the storage account name and the key or SAS (and its permissions)"))
		}
		if errors.Is(err, os.ErrNotExist) {
			return nil, fatal(Errf("the root folder %s does not exist", root))
		}
		if timedOut {
			err = Errf("the server did not answer within %v: %w", tm.dial+10*time.Second, err)
		}
		if ctx.Err() == nil {
			logf("Azure to %s failed: %v", label, err)
		}
		return nil, err
	}
	if tm.primary && tm.result != nil {
		tm.result(nil)
	}
	logf("connected %s (Azure Blob)", label)
	c := newConn(s, label, tm, k)
	c.FS = f
	return c, nil
}

// --- requests ---

// azURL: /container/blob (+ query) → URL; every path segment escaped.
func (f *azFS) url(container, blob string, q url.Values) *url.URL {
	u := *f.base
	p := u.Path
	if container != "" {
		p += "/" + container
	}
	if blob != "" {
		p += "/" + blob
	}
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	u.Path, u.RawPath = p, strings.Join(segs, "/")
	all := url.Values{}
	for k, v := range q {
		all[k] = v
	}
	for k, v := range f.sas {
		all[k] = v
	}
	u.RawQuery = all.Encode()
	return &u
}

func (f *azFS) do(method string, u *url.URL, hdr http.Header, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(f.ctx, method, u.String(), nil)
	if err != nil {
		return nil, err
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	if len(body) > 0 {
		req.Body = io.NopCloser(bytes.NewReader(body))
		req.ContentLength = int64(len(body))
		req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	} else if method == http.MethodPut {
		req.ContentLength = 0
		req.Body = http.NoBody
	}
	req.Header.Set("x-ms-version", azVersion)
	req.Header.Set("x-ms-date", time.Now().UTC().Format(http.TimeFormat))
	if f.key != nil {
		req.Header.Set("Authorization", "SharedKey "+f.account+":"+f.sign(req))
	}
	return f.cl.Do(req)
}

// sign: Shared Key (Blob service, version 2015-02-21+).
func (f *azFS) sign(r *http.Request) string {
	h := r.Header.Get
	cl := ""
	if r.ContentLength > 0 {
		cl = strconv.FormatInt(r.ContentLength, 10)
	}
	var ms []string
	for k := range r.Header {
		if lk := strings.ToLower(k); strings.HasPrefix(lk, "x-ms-") {
			ms = append(ms, lk)
		}
	}
	sort.Strings(ms)
	var b strings.Builder
	for _, s := range []string{r.Method, h("Content-Encoding"), h("Content-Language"), cl, h("Content-MD5"), h("Content-Type"),
		"", h("If-Modified-Since"), h("If-Match"), h("If-None-Match"), h("If-Unmodified-Since"), h("Range")} {
		b.WriteString(s + "\n")
	}
	for _, k := range ms {
		b.WriteString(k + ":" + strings.TrimSpace(r.Header.Get(k)) + "\n")
	}
	b.WriteString("/" + f.account + r.URL.EscapedPath())
	q := r.URL.Query()
	var qs []string
	for k := range q {
		qs = append(qs, k)
	}
	sort.Strings(qs)
	for _, k := range qs {
		v := append([]string(nil), q[k]...)
		sort.Strings(v)
		b.WriteString("\n" + strings.ToLower(k) + ":" + strings.Join(v, ","))
	}
	m := hmac.New(sha256.New, f.key)
	m.Write([]byte(b.String()))
	return base64.StdEncoding.EncodeToString(m.Sum(nil))
}

// call: a request whose answer must be 2xx; the body is read and closed unless keep.
func (f *azFS) call(op, p, method string, u *url.URL, hdr http.Header, body []byte) (*http.Response, []byte, error) {
	r, err := f.do(method, u, hdr, body)
	if err != nil {
		return nil, nil, azNetErr(op, p, err)
	}
	defer r.Body.Close()
	b, err := io.ReadAll(io.LimitReader(r.Body, 64<<20))
	if r.StatusCode/100 != 2 {
		return r, b, azErr(op, p, r, b)
	}
	if err != nil {
		return r, nil, fmt.Errorf("%s %s: %w", op, p, err)
	}
	return r, b, nil
}

// azNetErr: never the request URL in the message – it carries the SAS signature.
func azNetErr(op, p string, err error) error {
	var uh *UnknownHostError
	if errors.As(err, &uh) {
		return uh
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return fmt.Errorf("%s %s: %w", op, p, err)
}

// azRel: a blob name below a folder as a safe relative path (no "", ".", ".." segments).
func azRel(name, prefix string) (string, bool) {
	rel := strings.TrimPrefix(name, prefix)
	for _, s := range strings.Split(rel, "/") {
		if s == "" || s == "." || s == ".." {
			return "", false
		}
	}
	return rel, true
}

func azErr(op, p string, r *http.Response, body []byte) error {
	code := r.Header.Get("x-ms-error-code")
	var x struct {
		Code    string
		Message string
	}
	if xml.Unmarshal(body, &x) == nil && code == "" {
		code = x.Code
	}
	switch code {
	case "BlobNotFound", "ContainerNotFound", "ResourceNotFound":
		return notExist(op, p)
	case "AuthenticationFailed", "AuthorizationFailure", "AuthorizationPermissionMismatch", "AuthorizationResourceTypeMismatch",
		"InsufficientAccountPermissions", "AccountIsDisabled", "AuthorizationSourceIPMismatch", "AuthorizationProtocolMismatch":
		return denied(op, p)
	case "ContainerAlreadyExists", "BlobAlreadyExists":
		return &os.PathError{Op: op, Path: p, Err: os.ErrExist}
	case "ContainerBeingDeleted":
		return fmt.Errorf("%s %s: %s", op, p, T("the container is being deleted – try again in a minute"))
	}
	switch r.StatusCode {
	case 404:
		return notExist(op, p)
	case 401, 403:
		return denied(op, p)
	case 409:
		return &os.PathError{Op: op, Path: p, Err: os.ErrExist}
	case 413:
		return fatal(fmt.Errorf("%s %s: %s", op, p, strings.TrimSpace(x.Message)))
	}
	msg := strings.TrimSpace(x.Message)
	if i := strings.IndexByte(msg, '\n'); i > 0 {
		msg = msg[:i]
	}
	if msg == "" {
		msg = r.Status
	}
	return fmt.Errorf("%s %s: %s (%s)", op, p, msg, code)
}

// --- listings ---

type azList struct {
	Containers []struct {
		Name       string
		Properties struct {
			LastModified string `xml:"Last-Modified"`
		}
	} `xml:"Containers>Container"`
	Blobs []struct {
		Name       string
		Properties struct {
			LastModified  string `xml:"Last-Modified"`
			ContentLength int64  `xml:"Content-Length"`
		}
		Metadata struct {
			Items []struct {
				XMLName xml.Name
				Value   string `xml:",chardata"`
			} `xml:",any"`
		}
	} `xml:"Blobs>Blob"`
	Prefixes []struct {
		Name string
	} `xml:"Blobs>BlobPrefix"`
	NextMarker string
}

func azTime(s string) time.Time {
	t, _ := time.Parse(http.TimeFormat, s)
	return t
}

func azIsFolder(h http.Header) bool {
	return strings.EqualFold(h.Get("x-ms-meta-hdi_isfolder"), "true")
}

func (f *azFS) listContainers() ([]os.FileInfo, error) {
	var out []os.FileInfo
	marker := ""
	for {
		q := url.Values{"comp": {"list"}}
		if marker != "" {
			q.Set("marker", marker)
		}
		_, b, err := f.call(T("list"), "/", http.MethodGet, f.url("", "", q), nil, nil)
		if err != nil {
			return nil, err
		}
		var l azList
		if err := xml.Unmarshal(b, &l); err != nil {
			return nil, fmt.Errorf("%s /: %w", T("list"), err)
		}
		for _, c := range l.Containers {
			out = append(out, &finfo{name: c.Name, dir: true, mtime: azTime(c.Properties.LastModified)})
		}
		if marker = l.NextMarker; marker == "" {
			return out, nil
		}
	}
}

// listBlobs: everything under prefix (flat = recursive); fn gets each page.
func (f *azFS) listBlobs(container, prefix string, flat bool, max int, fn func(*azList) bool) error {
	marker := ""
	for {
		q := url.Values{"restype": {"container"}, "comp": {"list"}, "include": {"metadata"}}
		if prefix != "" {
			q.Set("prefix", prefix)
		}
		if !flat {
			q.Set("delimiter", "/")
		}
		if max > 0 {
			q.Set("maxresults", strconv.Itoa(max))
		}
		if marker != "" {
			q.Set("marker", marker)
		}
		p := "/" + container + "/" + prefix
		_, b, err := f.call(T("list"), p, http.MethodGet, f.url(container, "", q), nil, nil)
		if err != nil {
			return err
		}
		var l azList
		if err := xml.Unmarshal(b, &l); err != nil {
			return fmt.Errorf("%s %s: %w", T("list"), p, err)
		}
		if !fn(&l) {
			return nil
		}
		if marker = l.NextMarker; marker == "" {
			return nil
		}
	}
}

func (f *azFS) Getwd() (string, error) { return "/", nil }

func (f *azFS) ReadDir(p string) ([]os.FileInfo, error) {
	c, key := s3split(p)
	if c == "" {
		return f.listContainers()
	}
	prefix := ""
	if key != "" {
		prefix = key + "/"
	}
	var out []os.FileInfo
	seen := map[string]bool{}
	n := 0
	err := f.listBlobs(c, prefix, false, 0, func(l *azList) bool {
		for _, x := range l.Prefixes {
			n++
			name := strings.TrimSuffix(strings.TrimPrefix(x.Name, prefix), "/")
			if name != "" && !seen[name] {
				seen[name] = true
				out = append(out, &finfo{name: name, dir: true})
			}
		}
		for _, x := range l.Blobs {
			n++
			name := strings.TrimPrefix(x.Name, prefix)
			folder := false
			for _, m := range x.Metadata.Items {
				if strings.EqualFold(m.XMLName.Local, "hdi_isfolder") && strings.EqualFold(m.Value, "true") {
					folder = true
				}
			}
			if name == "" || strings.HasSuffix(name, "/") {
				continue
			}
			if folder {
				if !seen[name] {
					seen[name] = true
					out = append(out, &finfo{name: name, dir: true, mtime: azTime(x.Properties.LastModified)})
				}
				continue
			}
			out = append(out, &finfo{name: name, size: x.Properties.ContentLength, mtime: azTime(x.Properties.LastModified)})
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	if n == 0 && key != "" { // empty listing: does not exist, or an empty folder (its marker blob)
		if _, err := f.Stat(p); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// head: the blob's properties (nil + ErrNotExist when there is none).
func (f *azFS) head(op, p, container, blob string) (http.Header, error) {
	r, _, err := f.call(op, p, http.MethodHead, f.url(container, blob, nil), nil, nil)
	if err != nil {
		if r != nil && r.StatusCode == 404 {
			return nil, notExist(op, p)
		}
		return nil, err
	}
	return r.Header, nil
}

func (f *azFS) Stat(p string) (os.FileInfo, error) {
	c, key := s3split(p)
	name := path.Base(path.Clean("/" + p))
	if c == "" {
		return &finfo{name: "/", dir: true}, nil
	}
	if key == "" {
		r, _, err := f.call("stat", p, http.MethodHead, f.url(c, "", url.Values{"restype": {"container"}}), nil, nil)
		if err != nil {
			if r != nil && r.StatusCode == 404 {
				return nil, notExist("stat", p)
			}
			return nil, err
		}
		return &finfo{name: name, dir: true, mtime: azTime(r.Header.Get("Last-Modified"))}, nil
	}
	h, err := f.head("stat", p, c, key)
	if err == nil {
		mt := azTime(h.Get("Last-Modified"))
		if azIsFolder(h) {
			return &finfo{name: name, dir: true, mtime: mt}, nil
		}
		size, _ := strconv.ParseInt(h.Get("Content-Length"), 10, 64)
		return &finfo{name: name, size: size, mtime: mt}, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	// a folder = something exists with the prefix key/
	found := false
	if err := f.listBlobs(c, key+"/", true, 1, func(l *azList) bool { found = len(l.Blobs) > 0; return false }); err != nil {
		return nil, err
	}
	if found {
		return &finfo{name: name, dir: true}, nil
	}
	return nil, notExist("stat", p)
}

func (f *azFS) Lstat(p string) (os.FileInfo, error) { return f.Stat(p) }

func (f *azFS) Mkdir(p string) error {
	c, key := s3split(p)
	if c == "" {
		return &os.PathError{Op: "mkdir", Path: p, Err: os.ErrExist}
	}
	if key == "" {
		_, _, err := f.call("mkdir", p, http.MethodPut, f.url(c, "", url.Values{"restype": {"container"}}), nil, nil)
		return err
	}
	if _, err := f.Stat(p); err == nil {
		return &os.PathError{Op: "mkdir", Path: p, Err: os.ErrExist}
	}
	_, _, err := f.call("mkdir", p, http.MethodPut, f.url(c, key, nil),
		http.Header{"X-Ms-Blob-Type": {"BlockBlob"}, "X-Ms-Meta-Hdi_isfolder": {"true"}}, nil)
	return err
}

func (f *azFS) MkdirAll(p string) error {
	c, _ := s3split(p)
	if c == "" {
		return nil
	}
	// folders appear with their blobs; it is enough that the container exists
	_, err := f.Stat("/" + c)
	return err
}

// copyBlob: a server-side copy within the account; a big blob may copy asynchronously → wait for it.
func (f *azFS) copyBlob(from, to string) error {
	fc, fk := s3split(from)
	tc, tk := s3split(to)
	src := f.url(fc, fk, nil) // with the SAS when signing in by SAS
	r, _, err := f.call(T("copy"), from, http.MethodPut, f.url(tc, tk, nil), http.Header{"X-Ms-Copy-Source": {src.String()}}, nil)
	if err != nil {
		return err
	}
	st := r.Header.Get("x-ms-copy-status")
	for wait := 200 * time.Millisecond; st == "pending"; wait = min(wait*2, 5*time.Second) {
		select {
		case <-f.ctx.Done():
			return f.ctx.Err()
		case <-time.After(wait):
		}
		h, err := f.head(T("copy"), to, tc, tk)
		if err != nil {
			return err
		}
		st = h.Get("x-ms-copy-status")
	}
	if st != "" && st != "success" {
		return Errf("%s %s: the copy ended with %q", T("copy"), from, st)
	}
	return nil
}

func (f *azFS) Rename(from, to string) error {
	if _, err := f.Stat(to); err == nil {
		return Errf("%s already exists", path.Base(to))
	}
	return f.PosixRename(from, to)
}

// PosixRename: Blob storage cannot rename → server-side copy + delete (a folder = everything with the prefix).
func (f *azFS) PosixRename(from, to string) error {
	fi, err := f.Stat(from)
	if err != nil {
		return err
	}
	fc, fk := s3split(from)
	if fk == "" {
		return Errf("a container cannot be renamed: %w", ErrUnsupported)
	}
	if !fi.IsDir() {
		if err := f.copyBlob(from, to); err != nil {
			return err
		}
		return f.Remove(from)
	}
	var keys []string
	if err := f.listBlobs(fc, fk+"/", true, 0, func(l *azList) bool {
		for _, x := range l.Blobs {
			keys = append(keys, x.Name)
		}
		return true
	}); err != nil {
		return err
	}
	if h, err := f.head(T("rename"), from, fc, fk); err == nil && azIsFolder(h) {
		keys = append(keys, fk) // the folder's own marker
	}
	for _, k := range keys {
		dst := to
		if k != fk {
			rel, ok := azRel(k, fk+"/")
			if !ok {
				return Errf("%s cannot be moved safely (a blob named %q) – rename it in the Azure portal", path.Base(from), k)
			}
			dst = to + "/" + rel
		}
		if err := f.copyBlob("/"+fc+"/"+k, dst); err != nil {
			return err
		}
		if err := f.del("/"+fc+"/"+k, fc, k); err != nil {
			return err
		}
	}
	return nil
}

func (f *azFS) Chmod(string, os.FileMode) error            { return ErrUnsupported }
func (f *azFS) Truncate(string, int64) error               { return ErrUnsupported }
func (f *azFS) Chtimes(string, time.Time, time.Time) error { return nil }

func (f *azFS) del(p, c, key string) error {
	_, _, err := f.call(T("delete"), p, http.MethodDelete, f.url(c, key, nil), nil, nil)
	return err
}

func (f *azFS) Remove(p string) error {
	c, key := s3split(p)
	if key == "" {
		_, _, err := f.call(T("delete"), p, http.MethodDelete, f.url(c, "", url.Values{"restype": {"container"}}), nil, nil)
		return err
	}
	err := f.del(p, c, key)
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// a folder without its own marker: gone once empty
	fi, serr := f.Stat(p)
	if serr != nil {
		return serr
	}
	if fi.IsDir() {
		return Errf("%s is not empty", path.Base(p))
	}
	return err
}

func (f *azFS) RemoveAll(p string) error { return f.RemoveAllCount(p, nil) }

func (f *azFS) RemoveAllCount(p string, n func()) error {
	if n == nil {
		n = func() {}
	}
	c, key := s3split(p)
	if key == "" {
		return f.Remove(p) // deleting a container deletes its blobs (one request – nothing to count)
	}
	fi, err := f.Stat(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if !fi.IsDir() {
		if err := f.Remove(p); err != nil {
			return err
		}
		n()
		return nil
	}
	var keys []string
	if err := f.listBlobs(c, key+"/", true, 0, func(l *azList) bool {
		for _, x := range l.Blobs {
			keys = append(keys, x.Name)
		}
		return true
	}); err != nil {
		return err
	}
	files := len(keys)
	keys = append(keys, key)
	for i, k := range keys {
		if err := f.del("/"+c+"/"+k, c, k); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if i < files {
			n()
		}
	}
	return nil
}

func (f *azFS) Walk(root string) Walker         { return newWalker(f, root) }
func (f *azFS) FreeSpace(string) (int64, error) { return 0, ErrUnsupported }
func (f *azFS) Caps() Caps                      { return protoCaps("azure") }

func (f *azFS) Close() error {
	f.cancel()
	return nil
}

// Hash: the content MD5 – stored by Tenaxfer's uploads and by most tools; missing → data samples.
func (f *azFS) Hash(p string) (string, string, error) {
	c, key := s3split(p)
	h, err := f.head(T("verification"), p, c, key)
	if err != nil {
		return "", "", err
	}
	if b, err := base64.StdEncoding.DecodeString(h.Get("Content-MD5")); err == nil && len(b) == md5.Size {
		return "md5", hex.EncodeToString(b), nil
	}
	return "", "", ErrUnsupported
}

func (f *azFS) Open(p string) (RFile, error) {
	fi, err := f.Stat(p)
	if err != nil {
		return nil, err
	}
	if fi.IsDir() {
		return nil, Errf("%s is a folder", p)
	}
	c, key := s3split(p)
	return &rangeFile{fi: fi, open: func(off int64) (io.ReadCloser, error) {
		if off >= fi.Size() {
			return io.NopCloser(strings.NewReader("")), nil
		}
		var hdr http.Header
		if off > 0 {
			hdr = http.Header{"X-Ms-Range": {fmt.Sprintf("bytes=%d-", off)}}
		}
		r, err := f.do(http.MethodGet, f.url(c, key, nil), hdr, nil)
		if err != nil {
			return nil, azNetErr(T("read"), p, err)
		}
		if r.StatusCode/100 != 2 {
			b, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			r.Body.Close()
			return nil, azErr(T("read"), p, r, b)
		}
		if off > 0 && r.StatusCode != http.StatusPartialContent {
			r.Body.Close()
			return nil, Errf("%s %s: the server ignored the range", T("read"), p)
		}
		return r.Body, nil
	}}, nil
}

const azBlock = 8 << 20

// Create: a streamed upload of 8 MB blocks committed at the end (the blob appears only when finished),
// with the content MD5 stored for verification.
func (f *azFS) Create(p string, _ bool) (WFile, error) {
	c, key := s3split(p)
	if key == "" {
		return nil, Errf("the file must be in a container: %w", ErrUnsupported)
	}
	return newPipeWriter(func(body io.Reader) error {
		return f.upload(p, c, key, body)
	}), nil
}

func (f *azFS) upload(p, c, key string, body io.Reader) error {
	sum := md5.New()
	buf := make([]byte, azBlock)
	var ids []string
	for {
		n, err := io.ReadFull(body, buf)
		if n > 0 {
			sum.Write(buf[:n])
			if len(ids) == 0 && n < azBlock { // small: one request
				return f.putBlob(p, c, key, buf[:n], sum)
			}
			id := base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf("tenaxfer-%08d", len(ids))))
			bm := md5.Sum(buf[:n])
			if _, _, err := f.call(T("upload"), p, http.MethodPut, f.url(c, key, url.Values{"comp": {"block"}, "blockid": {id}}),
				http.Header{"Content-Md5": {base64.StdEncoding.EncodeToString(bm[:])}}, buf[:n]); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			break
		}
		if err != nil {
			return err
		}
	}
	if len(ids) == 0 {
		return f.putBlob(p, c, key, nil, sum)
	}
	var x strings.Builder
	x.WriteString(`<?xml version="1.0" encoding="utf-8"?><BlockList>`)
	for _, id := range ids {
		x.WriteString("<Latest>" + id + "</Latest>")
	}
	x.WriteString("</BlockList>")
	_, _, err := f.call(T("upload"), p, http.MethodPut, f.url(c, key, url.Values{"comp": {"blocklist"}}),
		http.Header{"X-Ms-Blob-Content-Md5": {base64.StdEncoding.EncodeToString(sum.Sum(nil))},
			"X-Ms-Blob-Content-Type": {"application/octet-stream"}}, []byte(x.String()))
	return err
}

func (f *azFS) putBlob(p, c, key string, b []byte, sum hash.Hash) error {
	if b == nil {
		b = []byte{}
	}
	_, _, err := f.call(T("upload"), p, http.MethodPut, f.url(c, key, nil), http.Header{
		"X-Ms-Blob-Type": {"BlockBlob"}, "Content-Md5": {base64.StdEncoding.EncodeToString(sum.Sum(nil))},
		"Content-Type": {"application/octet-stream"}}, b)
	return err
}
