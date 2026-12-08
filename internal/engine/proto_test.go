package engine

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/webdav"
)

// Protocols other than SFTP: the same tests (outages, silence, resuming, verification) against
// real servers in the test, behind the same faulty proxy.

type protoEnv struct {
	*env
	root   string // path on the server where ev.rdir lives
	secret string // the password / key; "" = "secret"
}

func (pe *protoEnv) rp(name string) string { return strings.TrimRight(pe.root, "/") + "/" + name }

func newDAVEnv(t *testing.T) *protoEnv {
	ev := newEnv(t)
	h := &webdav.Handler{FileSystem: webdav.Dir(ev.rdir), LockSystem: webdav.NewMemLS()}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "u" || p != "secret" {
			w.Header().Set("WWW-Authenticate", `Basic realm="t"`)
			http.Error(w, "auth", 401)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	ev.px = startProxy(t, strings.TrimPrefix(srv.URL, "http://"))
	ev.sv = Server{Name: "dav", Proto: "dav", Host: "127.0.0.1", Port: ev.px.port(), User: "u"}
	return &protoEnv{env: ev, root: "/"}
}

func (pe *protoEnv) engine(s Settings) *Engine {
	pe.t.Helper()
	e, err := New(pe.state, pe.sec)
	if err != nil {
		pe.t.Fatal(err)
	}
	if _, err := e.SetSettings(s); err != nil {
		pe.t.Fatal(err)
	}
	pw := "secret"
	if pe.secret != "" {
		pw = pe.secret
	}
	sv, err := e.SaveServer(pe.sv, &pw)
	if err != nil {
		pe.t.Fatal(err)
	}
	pe.sv = sv
	return e
}

// onlyKills: kills connections (no silence), n× with a gap.
func onlyKills(px *proxy, every time.Duration, n int, stop chan struct{}) {
	for i := 0; i < n; i++ {
		select {
		case <-stop:
			return
		case <-time.After(every):
		}
		px.killAll()
	}
}

// killsUntilRetry: drops the connections every interval until the named transfer has really retried (a kill
// that falls between two requests hits nothing) – at most n times.
func killsUntilRetry(e *Engine, px *proxy, name string, every time.Duration, n int, stop chan struct{}) {
	for i := 0; i < n; i++ {
		select {
		case <-stop:
			return
		case <-time.After(every):
		}
		for _, v := range e.Snapshot() {
			if v.Name == name && v.Attempts > 0 {
				return
			}
		}
		px.killAll()
	}
}

func TestDAVLoginAndBrowse(t *testing.T) {
	pe := newDAVEnv(t)
	e := pe.engine(settings(1, 1))
	defer e.Close()
	os.MkdirAll(filepath.Join(pe.rdir, "a", "b"), 0o755)
	os.WriteFile(filepath.Join(pe.rdir, "a", "x.txt"), []byte("data"), 0o644)
	l, err := e.ListDir(pe.sv.ID, "/a")
	if err != nil {
		t.Fatal(err)
	}
	if len(l) != 2 || !l[0].IsDir || l[0].Name != "b" || l[1].Name != "x.txt" || l[1].Size != 4 {
		t.Fatalf("list: %+v", l)
	}
	if err := e.Mkdir(pe.sv.ID, "/a/nova"); err != nil {
		t.Fatal(err)
	}
	if err := e.Rename(pe.sv.ID, "/a/x.txt", "/a/y.txt"); err != nil {
		t.Fatal(err)
	}
	if err := e.Rename(pe.sv.ID, "/a/y.txt", "/a/b"); err == nil {
		t.Fatal("renaming onto an existing name should have failed")
	}
	if err := e.Delete(pe.sv.ID, []string{"/a/b", "/a/y.txt"}); err != nil {
		t.Fatal(err)
	}
	l, _ = e.ListDir(pe.sv.ID, "/a")
	if len(l) != 1 || l[0].Name != "nova" {
		t.Fatalf("after changes: %+v", l)
	}
	if _, err := e.ListDir(pe.sv.ID, "/missing"); err == nil {
		t.Fatal("a non-existent folder without an error")
	}
	// wrong password = fatal error (no endless retrying)
	pw := "wrong"
	bad := pe.sv
	bad.ID = ""
	bad, _ = e.SaveServer(bad, &pw)
	if _, err := e.ListDir(bad.ID, "/"); err == nil || !IsFatal(err) {
		t.Fatalf("wrong password: %v", err)
	}
}

func TestDAVDownloadSurvivesKillsAndSilence(t *testing.T) {
	pe := newDAVEnv(t)
	data := randFile(t, filepath.Join(pe.rdir, "film.mkv"), 48<<20)
	e := pe.engine(settings(4, 1))
	defer e.Close()
	pe.px.rate.Store(12 << 20)
	if _, err := e.EnqueueDownload(pe.sv.ID, []string{pe.rp("film.mkv")}, pe.ldir, false); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	go chaos(pe.px, stop)
	waitDone(t, e, 90*time.Second)
	close(stop)
	checkFile(t, filepath.Join(pe.ldir, "film.mkv"), data)
	v := item(e, 0)
	if v.Attempts == 0 {
		t.Fatal("chaos did nothing – the test did not exercise resuming")
	}
	if v.Verified != "sample" {
		t.Fatalf("verified=%q (WebDAV cannot hash → samples)", v.Verified)
	}
	t.Logf("reconnects: %d, segments: %d, from the server %d MB (file 48 MB)", v.Attempts, v.Total, pe.px.fromSrv.Load()>>20)
}

func TestDAVUploadRestartsAfterKill(t *testing.T) {
	pe := newDAVEnv(t)
	src := filepath.Join(pe.ldir, "backup.bin")
	data := randFile(t, src, 24<<20)
	e := pe.engine(settings(4, 1))
	defer e.Close()
	pe.px.rate.Store(12 << 20)
	if _, err := e.EnqueueUpload(pe.sv.ID, []string{src}, pe.rp("up")); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	go onlyKills(pe.px, 800*time.Millisecond, 2, stop)
	waitDone(t, e, 90*time.Second)
	close(stop)
	checkFile(t, filepath.Join(pe.rdir, "up", "backup.bin"), data)
	v := item(e, 0)
	if v.Attempts == 0 {
		t.Fatal("the outage did nothing")
	}
	if v.Total > 1 {
		t.Fatalf("WebDAV uploads in one stream, segments %d", v.Total)
	}
	if _, err := os.Stat(filepath.Join(pe.rdir, "up", "backup.bin.tenaxfer-part")); err == nil {
		t.Fatal(".tenaxfer-part left on the server")
	}
}

func TestDAVFolderDownload(t *testing.T) {
	pe := newDAVEnv(t)
	os.MkdirAll(filepath.Join(pe.rdir, "serial", "S01"), 0o755)
	a := randFile(t, filepath.Join(pe.rdir, "serial", "S01", "e1.mkv"), 3<<20)
	b := randFile(t, filepath.Join(pe.rdir, "serial", "info.nfo"), 1000)
	e := pe.engine(settings(2, 2))
	defer e.Close()
	if _, err := e.EnqueueDownload(pe.sv.ID, []string{pe.rp("serial")}, pe.ldir, false); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e, 30*time.Second)
	checkFile(t, filepath.Join(pe.ldir, "serial", "S01", "e1.mkv"), a)
	checkFile(t, filepath.Join(pe.ldir, "serial", "info.nfo"), b)
}
