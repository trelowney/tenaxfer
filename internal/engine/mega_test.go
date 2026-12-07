package engine

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Against the real MEGA (env MEGA_EMAIL / MEGA_PASS, else skipped); only inside /tenaxfer-test/<run>.
func TestMEGALive(t *testing.T) {
	email, pass := os.Getenv("MEGA_EMAIL"), os.Getenv("MEGA_PASS")
	if email == "" || pass == "" {
		t.Skip("no MEGA account in env")
	}
	ev := newEnv(t)
	pe := &protoEnv{env: ev, root: "/tenaxfer-test", secret: pass}
	pe.sv = Server{Name: "mega", Proto: "mega", User: email}
	e := pe.engine(settings(4, 1))
	defer e.Close()
	run := fmt.Sprintf("/tenaxfer-test/run-%d", time.Now().UnixNano())
	if err := e.Mkdir(pe.sv.ID, "/tenaxfer-test"); err != nil && !strings.Contains(err.Error(), "exist") {
		t.Fatal(err)
	}
	defer e.Delete(pe.sv.ID, []string{run})
	big := filepath.Join(ev.ldir, "velký soubor+%.bin")
	data := randFile(t, big, 9<<20+12345)
	small := filepath.Join(ev.ldir, "malý.txt")
	sd := randFile(t, small, 1000)
	empty := filepath.Join(ev.ldir, "prázdný")
	randFile(t, empty, 0)
	if _, err := e.EnqueueUpload(pe.sv.ID, []string{big, small, empty}, run+"/up dir"); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e, 300*time.Second)
	for _, v := range e.Snapshot() {
		if v.Status != StDone || (v.Size > 0 && v.Verified != "mac") {
			t.Fatalf("upload %s: %s verified=%q %s", v.Name, v.Status, v.Verified, v.Error)
		}
	}
	e.ClearDone()
	// uploading the same file again replaces it (MEGA would otherwise keep two of the same name)
	if _, err := e.EnqueueUpload(pe.sv.ID, []string{small}, run+"/up dir"); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e, 120*time.Second)
	e.ClearDone()
	if err := e.Mkdir(pe.sv.ID, run+"/up dir/empty"); err != nil {
		t.Fatal(err)
	}
	if err := e.Rename(pe.sv.ID, run+"/up dir", run+"/moved"); err != nil {
		t.Fatal(err)
	}
	l, err := e.ListDir(pe.sv.ID, run+"/moved")
	var names []string
	for _, x := range l {
		names = append(names, x.Name)
	}
	t.Logf("after rename: %q", names)
	if err != nil || len(l) != 4 {
		t.Fatalf("list after rename: %d entries %v", len(l), err)
	}
	out := filepath.Join(ev.ldir, "back")
	if _, err := e.EnqueueDownload(pe.sv.ID, []string{run + "/moved/velký soubor+%.bin", run + "/moved/malý.txt"}, out, false); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e, 300*time.Second)
	checkFile(t, filepath.Join(out, "velký soubor+%.bin"), data)
	checkFile(t, filepath.Join(out, "malý.txt"), sd)
	for _, v := range e.Snapshot() {
		if v.Verified != "mac" {
			t.Fatalf("download %s verified=%q %s", v.Name, v.Verified, v.Error)
		}
	}
	var last int64
	if err := e.DeleteCount(pe.sv.ID, []string{run}, func(n int64) { last = n }); err != nil {
		t.Fatal(err)
	}
	if last != 3 { // big, small (replaced, not doubled) and the empty file
		t.Fatalf("deleted files reported: %d, want 3", last)
	}
	if _, err := e.ListDir(pe.sv.ID, run); err == nil {
		t.Fatal("the run folder is still there")
	}
}

// Interrupted download: paused part-way with 4 segments, resumed – continues from where each segment stopped
// (random-access decryption), the whole file is then checked by MEGA's MAC.
func TestMEGALiveResume(t *testing.T) {
	email, pass := os.Getenv("MEGA_EMAIL"), os.Getenv("MEGA_PASS")
	if email == "" || pass == "" {
		t.Skip("no MEGA account in env")
	}
	ev := newEnv(t)
	pe := &protoEnv{env: ev, root: "/tenaxfer-test", secret: pass}
	pe.sv = Server{Name: "mega", Proto: "mega", User: email}
	st := settings(4, 1)
	e := pe.engine(st)
	defer e.Close()
	run := fmt.Sprintf("/tenaxfer-test/run-%d", time.Now().UnixNano())
	if err := e.Mkdir(pe.sv.ID, "/tenaxfer-test"); err != nil && !strings.Contains(err.Error(), "exist") {
		t.Fatal(err)
	}
	defer e.Delete(pe.sv.ID, []string{run})
	src := filepath.Join(ev.ldir, "film.mkv")
	data := randFile(t, src, 24<<20+777)
	if _, err := e.EnqueueUpload(pe.sv.ID, []string{src}, run); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e, 300*time.Second)
	e.ClearDone()
	s := e.Settings()
	s.LimitDownKB = 3 << 10 // 3 MB/s: time to interrupt it
	if _, err := e.SetSettings(s); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(ev.ldir, "back")
	if _, err := e.EnqueueDownload(pe.sv.ID, []string{run + "/film.mkv"}, out, false); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(60 * time.Second)
	for item(e, 0).Done < 8<<20 {
		if time.Now().After(deadline) {
			t.Fatalf("download did not start: %+v", item(e, 0))
		}
		time.Sleep(100 * time.Millisecond)
	}
	id := item(e, 0).ID
	e.Pause([]string{id})
	time.Sleep(2 * time.Second)
	at := item(e, 0).Done
	if at <= 0 || at >= int64(len(data)) {
		t.Fatalf("paused at %d", at)
	}
	s.LimitDownKB = 0
	e.SetSettings(s)
	e.Resume([]string{id})
	// after resuming, progress never drops back to zero
	for item(e, 0).Status != StDone {
		if v := item(e, 0); v.Done < at/2 {
			t.Fatalf("restarted from the beginning: %d after pausing at %d", v.Done, at)
		}
		if v := item(e, 0); v.Status == StError {
			t.Fatalf("failed: %s", v.Error)
		}
		time.Sleep(50 * time.Millisecond)
	}
	checkFile(t, filepath.Join(out, "film.mkv"), data)
	if v := item(e, 0); v.Verified != "mac" {
		t.Fatalf("verified=%q", v.Verified)
	}
	t.Logf("paused at %d MB of %d MB, resumed and verified by MAC", at>>20, len(data)>>20)
}

func TestMEGANamesAndErrors(t *testing.T) {
	for _, n := range []string{"", ".", "..", "a/b", `..\x`, "a\x00b"} {
		if !megaBadName(n) {
			t.Fatalf("%q accepted", n)
		}
	}
	for _, n := range []string{"film.mkv", "..hidden", "a b"} {
		if megaBadName(n) {
			t.Fatalf("%q refused", n)
		}
	}
	ue := &url.Error{Op: "Get", URL: "https://gfs.userstorage.mega.co.nz/dl/CAPABILITY/0-9", Err: errors.New("timeout")}
	if s := megaErr("read", "/x", ue).Error(); strings.Contains(s, "CAPABILITY") {
		t.Fatalf("data URL in the error: %q", s)
	}
	if s := megaLoginErr(&url.Error{Op: "Post", URL: "https://g.api.mega.co.nz/cs?sid=SID", Err: errors.New("x")}).Error(); strings.Contains(s, "SID") {
		t.Fatalf("session id in the error: %q", s)
	}
}
