package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Against a real news server: TENAXFER_NNTP=host:port (TLS), TENAXFER_NNTP_USER/_PASS, TENAXFER_NNTP_NZB = an .nzb with
// one file, TENAXFER_NNTP_SHA256 = its known checksum, TENAXFER_NNTP_DIR = where to download (big!).
// Closes the app at ~30 %, stops and resumes at ~60 %: the file must match and finished articles must not be
// downloaded twice.
func TestNZBRealServer(t *testing.T) {
	addr := os.Getenv("TENAXFER_NNTP")
	if addr == "" {
		t.Skip("TENAXFER_NNTP not set")
	}
	host, ps, _ := cutLast(addr, ":")
	port, _ := strconv.Atoi(ps)
	dir := os.Getenv("TENAXFER_NNTP_DIR")
	state, dl := filepath.Join(dir, "state"), filepath.Join(dir, "dl")
	os.RemoveAll(state)
	os.RemoveAll(dl)
	os.MkdirAll(dl, 0o755)
	defer os.RemoveAll(dl)
	defer os.RemoveAll(state)
	sec := NewMemSecrets()
	StallOverride = 0 // the real 30 s from the settings, not the short one of the other tests
	defer func() { StallOverride = 1500 * time.Millisecond }()
	if Log == nil {
		Log, _ = OpenRotLog(filepath.Join(dir, "live.log"), 4<<20)
	}
	conns, _ := strconv.Atoi(os.Getenv("TENAXFER_NNTP_CONNS"))
	if conns <= 0 {
		conns = 5
	}
	open := func() *Engine {
		e, err := New(state, sec)
		if err != nil {
			t.Fatal(err)
		}
		s := DefaultSettings()
		s.NzbKeepHopeless = false
		if _, err := e.SetSettings(s); err != nil {
			t.Fatal(err)
		}
		return e
	}
	e := open()
	pw := os.Getenv("TENAXFER_NNTP_PASS")
	sv, err := e.SaveServer(Server{Name: "live", Proto: "nntps", Host: host, Port: port, User: os.Getenv("TENAXFER_NNTP_USER"), Conns: conns}, &pw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Home(sv.ID); err != nil {
		t.Fatalf("connect: %v", err)
	}
	start := time.Now()
	r, err := e.EnqueueNZB(sv.ID, os.Getenv("TENAXFER_NNTP_NZB"), dl, true)
	if err != nil || r.Added != 1 {
		t.Fatalf("enqueue: %+v %v", r, err)
	}
	size := func(e *Engine) (int64, int64) { v := item(e, 0); return v.Done, v.Size }
	waitFor(t, 30*time.Minute, "30 %", func() bool { d, s := size(e); return d > s*3/10 })
	d, s := size(e)
	t.Logf("30 %%: %d / %d B after %v – closing the app", d, s, time.Since(start).Round(time.Second))
	e.Close()

	e = open()
	defer func() { e.Close() }()
	if d2, _ := size(e); d2 < d*9/10 {
		t.Fatalf("progress lost after restart: %d < %d", d2, d)
	}
	waitFor(t, 30*time.Minute, "60 %", func() bool { d, s := size(e); return d > s*6/10 })
	t.Log("60 %: Stop")
	e.StopAll()
	time.Sleep(3 * time.Second)
	t.Log("Resume")
	e.ResumeAll()
	waitSettled(t, e, 60*time.Minute)
	v := item(e, 0)
	t.Logf("finished: %s, %d B, %d outages, missing %d, %v, %.1f MB/s avg", v.Status, v.Size, v.Outages, v.Missing, time.Since(start).Round(time.Second),
		float64(v.Size)/time.Since(start).Seconds()/1e6)
	if v.Status != StDone || v.Missing != 0 || v.Verified != "crc" {
		t.Fatalf("status %s, missing %d, verified %q, error %q", v.Status, v.Missing, v.Verified, v.Error)
	}
	f, err := os.Open(v.Local)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h := sha256.New()
	io.Copy(h, f)
	if got := hex.EncodeToString(h.Sum(nil)); got != os.Getenv("TENAXFER_NNTP_SHA256") {
		t.Fatalf("SHA-256 %s does not match", got)
	}
	t.Log("SHA-256 matches the official checksum")
	var rx int64
	for _, u := range e.Usage() {
		rx += u.Today
	}
	t.Logf("received over the network: %d B (%.1f %% of the file – yEnc + TLS overhead, articles in flight at the interruptions)", rx, float64(rx)*100/float64(v.Size))
}

func cutLast(s, sep string) (string, string, bool) {
	for i := len(s) - len(sep); i >= 0; i-- {
		if s[i:i+len(sep)] == sep {
			return s[:i], s[i+len(sep):], true
		}
	}
	return s, "", false
}

// A whole real release (TENAXFER_NNTP_REL = its .nzb) with the .par2 check / repair: everything must end
// correct, the recovery volumes downloaded only if a repair needed them, no .par2 left behind.
func TestNZBRealRelease(t *testing.T) {
	addr, nzb := os.Getenv("TENAXFER_NNTP"), os.Getenv("TENAXFER_NNTP_REL")
	if addr == "" || nzb == "" {
		t.Skip("TENAXFER_NNTP / TENAXFER_NNTP_REL not set")
	}
	host, ps, _ := cutLast(addr, ":")
	port, _ := strconv.Atoi(ps)
	dir := os.Getenv("TENAXFER_NNTP_DIR")
	state, dl := filepath.Join(dir, "state"), filepath.Join(dir, "dl")
	os.RemoveAll(state)
	os.RemoveAll(dl)
	os.MkdirAll(dl, 0o755)
	defer os.RemoveAll(dl)
	defer os.RemoveAll(state)
	StallOverride = 0
	defer func() { StallOverride = 1500 * time.Millisecond }()
	if Log == nil {
		Log, _ = OpenRotLog(filepath.Join(dir, "live.log"), 4<<20)
	}
	conns, _ := strconv.Atoi(os.Getenv("TENAXFER_NNTP_CONNS"))
	e, err := New(state, NewMemSecrets())
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	pw := os.Getenv("TENAXFER_NNTP_PASS")
	sv, err := e.SaveServer(Server{Name: "live", Proto: "nntps", Host: host, Port: port, User: os.Getenv("TENAXFER_NNTP_USER"), Conns: max(conns, 1)}, &pw)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	r, err := e.EnqueueNZB(sv.ID, nzb, dl, true)
	if err != nil {
		t.Fatalf("enqueue: %+v %v", r, err)
	}
	spares := 0
	for _, v := range e.Snapshot() {
		if v.Status == StSpare {
			spares++
		}
	}
	t.Logf("%d files queued, %d recovery files in reserve", r.Added, spares)
	waitSettled(t, e, 90*time.Minute)
	var rx int64
	for _, u := range e.Usage() {
		rx += u.Today
	}
	for _, v := range e.Snapshot() {
		t.Logf("%-55s %-6s %-5s %10d B  %s", filepath.Base(v.Local), v.Status, v.Verified, v.Size, v.Note+v.Error)
		if v.Status != StDone {
			t.Errorf("%s: %s", v.Remote, v.Status)
		}
		if v.NzbIdx && v.Par2 != "ok" {
			t.Errorf("par2: %q", v.Par2)
		}
	}
	ents, _ := os.ReadDir(filepath.Join(dl, filepath.Base(strings.TrimSuffix(nzb, ".nzb"))))
	for _, de := range ents {
		info, _ := de.Info()
		t.Logf("on disk: %s %d B", de.Name(), info.Size())
		if strings.HasSuffix(strings.ToLower(de.Name()), ".par2") {
			t.Errorf(".par2 left behind: %s", de.Name())
		}
	}
	t.Logf("%v, received %d B over the network", time.Since(start).Round(time.Second), rx)
}
