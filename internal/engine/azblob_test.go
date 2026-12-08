package engine

import (
	"bytes"
	"crypto/md5"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// A small in-process Azure Blob service: path-style /account/container/blob, Shared Key checked on every
// request (or a SAS sig), block uploads, server-side copy (first poll "pending"), ranges, listings.
// The real service is covered by TestAzureAzurite (CI runs Azurite).

type azBlob struct {
	data  []byte
	md5   string
	meta  map[string]string
	mtime time.Time
}

type azFake struct {
	mu      sync.Mutex
	acct    string
	key     []byte
	sas     string // the expected sig= when signing in by SAS
	c       map[string]map[string]*azBlob
	blocks  map[string][]byte // container/blob/blockid → data
	pending map[string]int    // copies still "pending" on the next HEADs
	badSig  int
}

const azTestKey = "dGVuYXhmZXItdGVzdC1rZXktMDEyMzQ1Njc4OWFiY2RlZg=="

func newAzFake(acct string) *azFake {
	k, _ := base64.StdEncoding.DecodeString(azTestKey)
	return &azFake{acct: acct, key: k, c: map[string]map[string]*azBlob{}, blocks: map[string][]byte{}, pending: map[string]int{}}
}

func (z *azFake) put(c, name string, b []byte) {
	z.mu.Lock()
	defer z.mu.Unlock()
	if z.c[c] == nil {
		z.c[c] = map[string]*azBlob{}
	}
	s := md5.Sum(b)
	z.c[c][name] = &azBlob{data: append([]byte(nil), b...), md5: base64.StdEncoding.EncodeToString(s[:]), mtime: time.Now().UTC()}
}

func (z *azFake) get(c, name string) []byte {
	z.mu.Lock()
	defer z.mu.Unlock()
	if b := z.c[c][name]; b != nil {
		return b.data
	}
	return nil
}

func azFail(w http.ResponseWriter, st int, code string) {
	w.Header().Set("x-ms-error-code", code)
	w.WriteHeader(st)
	fmt.Fprintf(w, `<?xml version="1.0" encoding="utf-8"?><Error><Code>%s</Code><Message>%s</Message></Error>`, code, code)
}

func (z *azFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	q := r.URL.Query()
	if z.sas != "" {
		if q.Get("sig") != z.sas {
			azFail(w, 403, "AuthenticationFailed")
			return
		}
	} else {
		r.ContentLength = int64(len(body))
		f := &azFS{account: z.acct, key: z.key}
		if r.Header.Get("Authorization") != "SharedKey "+z.acct+":"+f.sign(r) {
			z.mu.Lock()
			z.badSig++
			z.mu.Unlock()
			azFail(w, 403, "AuthenticationFailed")
			return
		}
	}
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 3)
	if parts[0] != z.acct {
		azFail(w, 400, "InvalidUri")
		return
	}
	cont, name := "", ""
	if len(parts) > 1 {
		cont = parts[1]
	}
	if len(parts) > 2 {
		name = parts[2]
	}
	z.mu.Lock()
	defer z.mu.Unlock()
	switch {
	case cont == "" && q.Get("comp") == "list":
		var names []string
		for c := range z.c {
			names = append(names, c)
		}
		sort.Strings(names)
		var b strings.Builder
		b.WriteString(`<?xml version="1.0" encoding="utf-8"?><EnumerationResults><Containers>`)
		for _, c := range names {
			fmt.Fprintf(&b, "<Container><Name>%s</Name><Properties><Last-Modified>%s</Last-Modified></Properties></Container>", c, time.Now().UTC().Format(http.TimeFormat))
		}
		b.WriteString("</Containers><NextMarker/></EnumerationResults>")
		io.WriteString(w, b.String())
	case name == "" && q.Get("restype") == "container" && q.Get("comp") == "list":
		z.list(w, cont, q)
	case name == "" && q.Get("restype") == "container":
		switch r.Method {
		case http.MethodHead, http.MethodGet:
			if z.c[cont] == nil {
				azFail(w, 404, "ContainerNotFound")
				return
			}
			w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
		case http.MethodPut:
			if z.c[cont] != nil {
				azFail(w, 409, "ContainerAlreadyExists")
				return
			}
			z.c[cont] = map[string]*azBlob{}
			w.WriteHeader(201)
		case http.MethodDelete:
			if z.c[cont] == nil {
				azFail(w, 404, "ContainerNotFound")
				return
			}
			delete(z.c, cont)
			w.WriteHeader(202)
		}
	case name != "":
		blobs := z.c[cont]
		if blobs == nil {
			azFail(w, 404, "ContainerNotFound")
			return
		}
		z.blob(w, r, q, cont, name, blobs, body)
	default:
		azFail(w, 400, "UnsupportedQueryParameter")
	}
}

func (z *azFake) list(w http.ResponseWriter, cont string, q url.Values) {
	blobs := z.c[cont]
	if blobs == nil {
		azFail(w, 404, "ContainerNotFound")
		return
	}
	prefix, delim := q.Get("prefix"), q.Get("delimiter")
	max, _ := strconv.Atoi(q.Get("maxresults"))
	var names []string
	for n := range blobs {
		if strings.HasPrefix(n, prefix) {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?><EnumerationResults><Blobs>`)
	seen := map[string]bool{}
	cnt := 0
	for _, n := range names {
		if max > 0 && cnt >= max {
			break
		}
		rest := strings.TrimPrefix(n, prefix)
		if i := strings.Index(rest, delim); delim != "" && i >= 0 {
			pf := prefix + rest[:i+1]
			if !seen[pf] {
				seen[pf] = true
				cnt++
				fmt.Fprintf(&b, "<BlobPrefix><Name>%s</Name></BlobPrefix>", xmlEsc(pf))
			}
			continue
		}
		cnt++
		x := blobs[n]
		meta := ""
		for k, v := range x.meta {
			meta += "<" + k + ">" + v + "</" + k + ">"
		}
		fmt.Fprintf(&b, "<Blob><Name>%s</Name><Properties><Last-Modified>%s</Last-Modified><Content-Length>%d</Content-Length></Properties><Metadata>%s</Metadata></Blob>",
			xmlEsc(n), x.mtime.Format(http.TimeFormat), len(x.data), meta)
	}
	b.WriteString("</Blobs><NextMarker/></EnumerationResults>")
	io.WriteString(w, b.String())
}

func xmlEsc(s string) string {
	var b bytes.Buffer
	xml.EscapeText(&b, []byte(s))
	return b.String()
}

func (z *azFake) blob(w http.ResponseWriter, r *http.Request, q url.Values, cont, name string, blobs map[string]*azBlob, body []byte) {
	x := blobs[name]
	key := cont + "/" + name
	switch r.Method {
	case http.MethodHead, http.MethodGet:
		if x == nil {
			azFail(w, 404, "BlobNotFound")
			return
		}
		h := w.Header()
		h.Set("Last-Modified", x.mtime.Format(http.TimeFormat))
		if x.md5 != "" {
			h.Set("Content-MD5", x.md5)
		}
		for k, v := range x.meta {
			h.Set("x-ms-meta-"+k, v)
		}
		if z.pending[key] > 0 {
			z.pending[key]--
			h.Set("x-ms-copy-status", "pending")
		} else if x.meta["copied"] != "" {
			h.Set("x-ms-copy-status", "success")
		}
		data := x.data
		st := 200
		if rg := r.Header.Get("x-ms-range"); rg != "" && r.Method == http.MethodGet {
			off, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(rg, "bytes="), "-"), 10, 64)
			data, st = data[min(off, int64(len(data))):], 206
		}
		h.Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(st)
		if r.Method == http.MethodGet {
			// the body without the lock, like a real server: a slow download must not hold up every other
			// request (blob data is never changed in place – uploads put a new slice)
			z.mu.Unlock()
			w.Write(data)
			z.mu.Lock()
		}
	case http.MethodDelete:
		if x == nil {
			azFail(w, 404, "BlobNotFound")
			return
		}
		delete(blobs, name)
		w.WriteHeader(202)
	case http.MethodPut:
		switch {
		case q.Get("comp") == "block":
			if m := r.Header.Get("Content-MD5"); m != "" {
				s := md5.Sum(body)
				if m != base64.StdEncoding.EncodeToString(s[:]) {
					azFail(w, 400, "Md5Mismatch")
					return
				}
			}
			z.blocks[key+"/"+q.Get("blockid")] = body
			w.WriteHeader(201)
		case q.Get("comp") == "blocklist":
			var l struct {
				Latest []string
			}
			if xml.Unmarshal(body, &l) != nil {
				azFail(w, 400, "InvalidXmlDocument")
				return
			}
			var data []byte
			for _, id := range l.Latest {
				b, ok := z.blocks[key+"/"+id]
				if !ok {
					azFail(w, 400, "InvalidBlockList")
					return
				}
				data = append(data, b...)
			}
			for k := range z.blocks {
				if strings.HasPrefix(k, key+"/") {
					delete(z.blocks, k)
				}
			}
			blobs[name] = &azBlob{data: data, md5: r.Header.Get("x-ms-blob-content-md5"), mtime: time.Now().UTC()}
			w.WriteHeader(201)
		case r.Header.Get("x-ms-copy-source") != "":
			u, _ := url.Parse(r.Header.Get("x-ms-copy-source"))
			p := strings.SplitN(strings.TrimPrefix(u.Path, "/"), "/", 3)
			if len(p) < 3 || z.c[p[1]][p[2]] == nil {
				azFail(w, 404, "CannotVerifyCopySource")
				return
			}
			src := z.c[p[1]][p[2]]
			meta := map[string]string{"copied": "1"}
			for k, v := range src.meta {
				meta[k] = v
			}
			blobs[name] = &azBlob{data: src.data, md5: src.md5, meta: meta, mtime: time.Now().UTC()}
			z.pending[key] = 2
			w.Header().Set("x-ms-copy-status", "pending")
			w.WriteHeader(202)
		default:
			if r.Header.Get("x-ms-blob-type") != "BlockBlob" {
				azFail(w, 400, "MissingRequiredHeader")
				return
			}
			meta := map[string]string{}
			for k, v := range r.Header {
				if lk := strings.ToLower(k); strings.HasPrefix(lk, "x-ms-meta-") {
					meta[strings.TrimPrefix(lk, "x-ms-meta-")] = v[0]
				}
			}
			blobs[name] = &azBlob{data: body, md5: r.Header.Get("Content-MD5"), meta: meta, mtime: time.Now().UTC()}
			w.WriteHeader(201)
		}
	}
}

type azEnv struct {
	*protoEnv
	fk *azFake
}

func newAzEnv(t *testing.T) *azEnv {
	ev := newEnv(t)
	fk := newAzFake("tenaxfer")
	fk.c["data"] = map[string]*azBlob{}
	srv := httptest.NewServer(fk)
	t.Cleanup(srv.Close)
	ev.px = startProxy(t, strings.TrimPrefix(srv.URL, "http://"))
	ev.sv = Server{Name: "az", Proto: "azure", Host: "http://127.0.0.1", Port: ev.px.port(), User: "tenaxfer"}
	return &azEnv{protoEnv: &protoEnv{env: ev, root: "/data", secret: azTestKey}, fk: fk}
}

func TestAzureEndpoint(t *testing.T) {
	for _, c := range []struct {
		host string
		port int
		want string
	}{
		{"mystore", 0, "https://mystore.blob.core.windows.net"},
		{"mystore.blob.core.windows.net", 0, "https://mystore.blob.core.windows.net"},
		{"https://mystore.blob.core.windows.net/", 0, "https://mystore.blob.core.windows.net"},
		{"http://127.0.0.1", 10000, "http://127.0.0.1:10000/mystore"},
		{"http://localhost:10000/devstoreaccount1", 0, "http://localhost:10000/devstoreaccount1"},
	} {
		u, err := azEndpoint(Server{Host: c.host, Port: c.port, User: "mystore"})
		if err != nil || u.String() != c.want {
			t.Errorf("%q:%d → %v %v, want %s", c.host, c.port, u, err, c.want)
		}
	}
	if _, _, err := azCreds("not base64!"); err == nil {
		t.Error("a bad key without an error")
	}
	if k, s, err := azCreds("?sv=2023-11-03&ss=b&sig=abc%2Bd"); err != nil || k != nil || s.Get("sig") != "abc+d" {
		t.Errorf("SAS: %v %v %v", k, s, err)
	}
}

func TestAzureBrowse(t *testing.T) {
	ae := newAzEnv(t)
	e := ae.engine(settings(1, 1))
	defer e.Close()
	ae.fk.put("data", "a/x.txt", []byte("data"))
	ae.fk.put("data", "a/b/c.bin", []byte("123"))
	ae.fk.put("data", "a/ž mezera+%.txt", []byte("utf"))
	l, err := e.ListDir(ae.sv.ID, "/")
	if err != nil || len(l) != 1 || l[0].Name != "data" || !l[0].IsDir {
		t.Fatalf("containers: %+v %v", l, err)
	}
	l, err = e.ListDir(ae.sv.ID, "/data/a")
	if err != nil {
		t.Fatal(err)
	}
	if len(l) != 3 || !l[0].IsDir || l[0].Name != "b" || l[1].Name != "x.txt" || l[1].Size != 4 || l[2].Name != "ž mezera+%.txt" {
		t.Fatalf("list: %+v", l)
	}
	if err := e.Mkdir(ae.sv.ID, "/data/a/new"); err != nil {
		t.Fatal(err)
	}
	if err := e.Rename(ae.sv.ID, "/data/a/x.txt", "/data/a/y.txt"); err != nil {
		t.Fatal(err)
	}
	if err := e.Rename(ae.sv.ID, "/data/a/b", "/data/a/bb"); err != nil {
		t.Fatal(err)
	}
	if err := e.Rename(ae.sv.ID, "/data/a/ž mezera+%.txt", "/data/a/new/ž.txt"); err != nil {
		t.Fatal(err)
	}
	if string(ae.fk.get("data", "a/bb/c.bin")) != "123" || string(ae.fk.get("data", "a/y.txt")) != "data" || string(ae.fk.get("data", "a/new/ž.txt")) != "utf" {
		t.Fatal("content after renaming")
	}
	if err := e.Delete(ae.sv.ID, []string{"/data/a/bb", "/data/a/y.txt"}); err != nil {
		t.Fatal(err)
	}
	l, _ = e.ListDir(ae.sv.ID, "/data/a")
	if len(l) != 1 || l[0].Name != "new" || !l[0].IsDir {
		t.Fatalf("after changes: %+v", l)
	}
	if err := e.Mkdir(ae.sv.ID, "/data/empty"); err != nil {
		t.Fatal(err)
	}
	if l, err := e.ListDir(ae.sv.ID, "/data/empty"); err != nil || len(l) != 0 {
		t.Fatalf("an empty folder: %+v %v", l, err)
	}
	if err := e.Delete(ae.sv.ID, []string{"/data/empty"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ListDir(ae.sv.ID, "/data/missing"); err == nil {
		t.Fatal("a non-existent folder without an error")
	}
	if ae.fk.badSig != 0 {
		t.Fatalf("%d requests with a bad signature", ae.fk.badSig)
	}
}

func TestAzureWrongKey(t *testing.T) {
	ae := newAzEnv(t)
	ae.secret = base64.StdEncoding.EncodeToString([]byte("wrong key"))
	e := ae.engine(settings(1, 1))
	defer e.Close()
	_, err := e.ListDir(ae.sv.ID, "/")
	if err == nil || !strings.Contains(err.Error(), "access denied") {
		t.Fatalf("a wrong key: %v", err)
	}
}

func TestAzureSAS(t *testing.T) {
	ae := newAzEnv(t)
	ae.fk.sas = "s3cr3t+/="
	ae.secret = "https://tenaxfer.blob.core.windows.net/?sv=2023-11-03&ss=b&srt=sco&sp=rwdlac&sig=" + url.QueryEscape("s3cr3t+/=")
	ae.sv.RemoteDir = "/data"
	ae.fk.put("data", "f.bin", []byte("sas"))
	e := ae.engine(settings(1, 1))
	defer e.Close()
	l, err := e.ListDir(ae.sv.ID, "/data")
	if err != nil || len(l) != 1 || l[0].Name != "f.bin" {
		t.Fatalf("SAS list: %+v %v", l, err)
	}
	if err := e.Rename(ae.sv.ID, "/data/f.bin", "/data/g.bin"); err != nil || string(ae.fk.get("data", "g.bin")) != "sas" {
		t.Fatalf("SAS copy: %v", err)
	}
}

func TestAzureDownloadChaos(t *testing.T) {
	ae := newAzEnv(t)
	data := rnd(48 << 20)
	ae.fk.put("data", "film.mkv", data)
	e := ae.engine(settings(4, 1))
	defer e.Close()
	ae.px.rate.Store(12 << 20)
	if _, err := e.EnqueueDownload(ae.sv.ID, []string{"/data/film.mkv"}, ae.ldir, false); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	go chaos(ae.px, stop)
	waitDone(t, e, 120*time.Second)
	close(stop)
	checkFile(t, filepath.Join(ae.ldir, "film.mkv"), data)
	v := item(e, 0)
	if v.Attempts == 0 {
		t.Fatal("chaos did nothing")
	}
	if v.Verified != "md5" {
		t.Fatalf("verified=%q (Content-MD5)", v.Verified)
	}
	t.Logf("reconnects %d, from the server %d MB (file 48 MB)", v.Attempts, ae.px.fromSrv.Load()>>20)
}

func TestAzureUploadRestartsAfterKill(t *testing.T) {
	ae := newAzEnv(t)
	src := filepath.Join(ae.ldir, "backup.bin")
	data := randFile(t, src, 40<<20)
	small := filepath.Join(ae.ldir, "small.txt")
	randFile(t, small, 1000)
	e := ae.engine(settings(4, 1))
	defer e.Close()
	ae.px.rate.Store(12 << 20)
	if _, err := e.EnqueueUpload(ae.sv.ID, []string{src, small}, "/data/up"); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	go killsUntilRetry(e, ae.px, "backup.bin", 700*time.Millisecond, 8, stop)
	waitDone(t, e, 120*time.Second)
	close(stop)
	if !bytes.Equal(ae.fk.get("data", "up/backup.bin"), data) {
		t.Fatal("content on the server does not match")
	}
	for _, v := range e.Snapshot() {
		if v.Verified != "md5" {
			t.Fatalf("%s verified=%q (the uploaded content MD5)", v.Name, v.Verified)
		}
	}
	for _, v := range e.Snapshot() {
		if v.Name == "backup.bin" && v.Attempts == 0 {
			t.Fatal("the outage did nothing")
		}
	}
	if ae.fk.get("data", "up/backup.bin.tenaxfer-part") != nil {
		t.Fatal(".tenaxfer-part left behind")
	}
}

// Against Azurite (Microsoft's emulator, which checks Shared Key signatures for real): CI starts it and sets
// TENAXFER_AZURITE=http://127.0.0.1:10000.
func TestAzureAzurite(t *testing.T) {
	ep := os.Getenv("TENAXFER_AZURITE")
	if ep == "" {
		t.Skip("TENAXFER_AZURITE not set")
	}
	ev := newEnv(t)
	pe := &protoEnv{env: ev, root: "/tenaxfer-test", secret: "Eby8vdM02xNOcqFlqUwJPLlmEtlCDXJ1OUzFT50uSRZ6IFsuFq2UVErCz4I6tq/K1SZFPTOtr/KBHBeksoGMGw=="}
	pe.sv = Server{Name: "azurite", Proto: "azure", Host: ep, User: "devstoreaccount1"}
	e := pe.engine(settings(4, 1))
	defer e.Close()
	if err := e.Mkdir(pe.sv.ID, "/tenaxfer-test"); err != nil && !strings.Contains(err.Error(), "exist") {
		t.Fatal(err)
	}
	big := filepath.Join(ev.ldir, "velký soubor+%.bin")
	data := randFile(t, big, 20<<20+12345)
	small := filepath.Join(ev.ldir, "malý.txt")
	sd := randFile(t, small, 1000)
	if _, err := e.EnqueueUpload(pe.sv.ID, []string{big, small}, "/tenaxfer-test/up dir"); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e, 120*time.Second)
	for _, v := range e.Snapshot() {
		if v.Status != StDone || v.Verified != "md5" {
			t.Fatalf("upload %s: %s verified=%q %s", v.Name, v.Status, v.Verified, v.Error)
		}
	}
	e.ClearDone()
	if err := e.Mkdir(pe.sv.ID, "/tenaxfer-test/up dir/empty"); err != nil {
		t.Fatal(err)
	}
	if err := e.Rename(pe.sv.ID, "/tenaxfer-test/up dir", "/tenaxfer-test/moved"); err != nil {
		t.Fatal(err)
	}
	l, err := e.ListDir(pe.sv.ID, "/tenaxfer-test/moved")
	if err != nil || len(l) != 3 {
		t.Fatalf("list after rename: %+v %v", l, err)
	}
	out := filepath.Join(ev.ldir, "back")
	if _, err := e.EnqueueDownload(pe.sv.ID, []string{"/tenaxfer-test/moved/velký soubor+%.bin", "/tenaxfer-test/moved/malý.txt"}, out, false); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e, 120*time.Second)
	checkFile(t, filepath.Join(out, "velký soubor+%.bin"), data)
	checkFile(t, filepath.Join(out, "malý.txt"), sd)
	for _, v := range e.Snapshot() {
		if v.Verified != "md5" {
			t.Fatalf("download %s verified=%q", v.Name, v.Verified)
		}
	}
	if err := e.Delete(pe.sv.ID, []string{"/tenaxfer-test"}); err != nil {
		t.Fatal(err)
	}
}

// Versions before 0.8 saved port 22 for S3 / Azure with an empty port: it means "the default", never SSH's port.
func TestEmptyPortNotSSH(t *testing.T) {
	ev := newEnv(t)
	e, err := New(ev.state, ev.sec)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	pw := "x"
	for _, p := range []string{"s3", "azure", "dav"} {
		sv, err := e.SaveServer(Server{Proto: p, Host: "h.example", User: "u"}, &pw)
		if err != nil || sv.Port != 0 {
			t.Fatalf("%s: port %d %v", p, sv.Port, err)
		}
	}
	if sv, _ := e.SaveServer(Server{Host: "h.example", User: "u"}, &pw); sv.Port != 22 {
		t.Fatalf("SFTP: port %d", sv.Port)
	}
	if u, _ := azEndpoint(Server{Host: "acct", User: "acct", Port: 22}); u.Host != "acct.blob.core.windows.net" {
		t.Fatalf("azure with an old saved 22: %s", u.Host)
	}
}

func TestAzureSafeRenameAndNoSASInErrors(t *testing.T) {
	for _, c := range []struct {
		name string
		ok   bool
	}{{"d/a/b.txt", true}, {"d/../x", false}, {"d/a//b", false}, {"d/./b", false}, {"d/..", false}} {
		if _, ok := azRel(c.name, "d/"); ok != c.ok {
			t.Errorf("%q: ok=%v", c.name, ok)
		}
	}
	err := azNetErr("read", "/c/b", &url.Error{Op: "Get", URL: "https://a.blob.core.windows.net/c/b?sig=SECRET", Err: io.ErrUnexpectedEOF})
	if strings.Contains(err.Error(), "SECRET") || !strings.Contains(err.Error(), "unexpected EOF") {
		t.Fatalf("error text: %v", err)
	}
	ae := newAzEnv(t)
	ae.fk.put("data", "d/../escaped", []byte("x"))
	ae.fk.put("data", "d/ok", []byte("y"))
	e := ae.engine(settings(1, 1))
	defer e.Close()
	if err := e.Rename(ae.sv.ID, "/data/d", "/data/e"); err == nil {
		t.Fatal("a folder with a \"..\" blob renamed")
	}
	if ae.fk.get("data", "escaped") != nil {
		t.Fatal("a blob written outside the target folder")
	}
}
