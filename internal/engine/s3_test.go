package engine

import (
	"bytes"
	"crypto/rand"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"
)

type s3Env struct {
	*protoEnv
	be *s3mem.Backend
}

func newS3Env(t *testing.T) *s3Env {
	ev := newEnv(t)
	be := s3mem.New(s3mem.WithTimeSource(gofakes3.DefaultTimeSource()))
	if err := be.CreateBucket("data"); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(gofakes3.New(be).Server())
	srv.Config.ErrorLog = log.New(io.Discard, "", 0) // gofakes3 reports "superfluous WriteHeader"
	srv.Start()
	t.Cleanup(srv.Close)
	ev.px = startProxy(t, strings.TrimPrefix(srv.URL, "http://"))
	ev.sv = Server{Name: "s3", Proto: "s3", Host: "http://127.0.0.1", Port: ev.px.port(), User: "AKID", Region: "us-east-1"}
	return &s3Env{protoEnv: &protoEnv{env: ev, root: "/data"}, be: be}
}

func (se *s3Env) put(key string, b []byte) {
	if _, err := se.be.PutObject("data", key, map[string]string{"Last-Modified": time.Now().UTC().Format(http.TimeFormat)}, bytes.NewReader(b), int64(len(b)), nil); err != nil {
		se.t.Fatal(err)
	}
}

func (se *s3Env) get(key string) []byte {
	o, err := se.be.GetObject("data", key, nil)
	if err != nil {
		se.t.Fatalf("%s: %v", key, err)
	}
	defer o.Contents.Close()
	b := new(bytes.Buffer)
	b.ReadFrom(o.Contents)
	return b.Bytes()
}

func rnd(n int) []byte { b := make([]byte, n); rand.Read(b); return b }

func TestS3Browse(t *testing.T) {
	se := newS3Env(t)
	e := se.engine(settings(1, 1))
	defer e.Close()
	se.put("a/x.txt", []byte("data"))
	se.put("a/b/c.bin", []byte("123"))
	l, err := e.ListDir(se.sv.ID, "/")
	if err != nil || len(l) != 1 || l[0].Name != "data" || !l[0].IsDir {
		t.Fatalf("buckets: %+v %v", l, err)
	}
	l, err = e.ListDir(se.sv.ID, "/data/a")
	if err != nil {
		t.Fatal(err)
	}
	if len(l) != 2 || !l[0].IsDir || l[0].Name != "b" || l[1].Name != "x.txt" || l[1].Size != 4 {
		t.Fatalf("list: %+v", l)
	}
	if err := e.Mkdir(se.sv.ID, "/data/a/new"); err != nil {
		t.Fatal(err)
	}
	if err := e.Rename(se.sv.ID, "/data/a/x.txt", "/data/a/y.txt"); err != nil {
		t.Fatal(err)
	}
	if err := e.Rename(se.sv.ID, "/data/a/b", "/data/a/bb"); err != nil {
		t.Fatal(err)
	}
	if string(se.get("a/bb/c.bin")) != "123" || string(se.get("a/y.txt")) != "data" {
		t.Fatal("content after renaming")
	}
	if err := e.Delete(se.sv.ID, []string{"/data/a/bb", "/data/a/y.txt"}); err != nil {
		t.Fatal(err)
	}
	l, _ = e.ListDir(se.sv.ID, "/data/a")
	if len(l) != 1 || l[0].Name != "new" {
		t.Fatalf("after changes: %+v", l)
	}
	if _, err := e.ListDir(se.sv.ID, "/data/missing"); err == nil {
		t.Fatal("a non-existent folder without an error")
	}
}

func TestS3DownloadChaos(t *testing.T) {
	se := newS3Env(t)
	data := rnd(48 << 20)
	se.put("film.mkv", data)
	e := se.engine(settings(4, 1))
	defer e.Close()
	se.px.rate.Store(12 << 20)
	if _, err := e.EnqueueDownload(se.sv.ID, []string{"/data/film.mkv"}, se.ldir, false); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	go chaos(se.px, stop)
	waitDone(t, e, 120*time.Second)
	close(stop)
	checkFile(t, filepath.Join(se.ldir, "film.mkv"), data)
	v := item(e, 0)
	if v.Attempts == 0 {
		t.Fatal("chaos did nothing")
	}
	if v.Verified != "md5" {
		t.Fatalf("verified=%q (ETag = MD5)", v.Verified)
	}
	t.Logf("reconnects %d, from the server %d MB (file 48 MB)", v.Attempts, se.px.fromSrv.Load()>>20)
}

func TestS3UploadRestartsAfterKill(t *testing.T) {
	se := newS3Env(t)
	src := filepath.Join(se.ldir, "backup.bin")
	data := randFile(t, src, 40<<20)
	e := se.engine(settings(4, 1))
	defer e.Close()
	se.px.rate.Store(12 << 20)
	if _, err := e.EnqueueUpload(se.sv.ID, []string{src}, "/data/up"); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	go onlyKills(se.px, 900*time.Millisecond, 2, stop)
	waitDone(t, e, 120*time.Second)
	close(stop)
	if !bytes.Equal(se.get("up/backup.bin"), data) {
		t.Fatal("content on the server does not match")
	}
	if item(e, 0).Attempts == 0 {
		t.Fatal("the outage did nothing")
	}
	if _, err := se.be.HeadObject("data", "up/backup.bin.tenaxfer-part"); err == nil {
		t.Fatal(".tenaxfer-part left behind")
	}
}
