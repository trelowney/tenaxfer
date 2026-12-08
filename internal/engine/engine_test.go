package engine

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// RESUMING tests – the main purpose of the app. A proxy breaks the network: kills connections,
// makes "hotspot silence" (no data, TCP stays up), slows down; the app "crashes" and restarts.

func init() {
	KeepaliveEvery = 200 * time.Millisecond
	KeepaliveTimeout = 800 * time.Millisecond
	DialTimeout = 1500 * time.Millisecond
	StallOverride = 1500 * time.Millisecond
}

type env struct {
	t     *testing.T
	srv   *testServer
	px    *proxy
	state string
	rdir  string // "remote" folder (the server runs locally)
	ldir  string
	sec   *MemSecrets
	sv    Server
}

func newEnv(t *testing.T) *env {
	base := t.TempDir()
	ev := &env{t: t, state: filepath.Join(base, "state"), rdir: filepath.Join(base, "remote"), ldir: filepath.Join(base, "local"), sec: NewMemSecrets()}
	os.MkdirAll(ev.rdir, 0o755)
	os.MkdirAll(ev.ldir, 0o755)
	ev.srv = startServer(t, "u", "secret")
	ev.px = startProxy(t, ev.srv.addr)
	ev.sv = Server{Name: "test", Host: "127.0.0.1", Port: ev.px.port(), User: "u", Auth: "password"}
	return ev
}

// rp = path on the "server" in a form the sftp server understands (Windows runner: C:/...)
func (ev *env) rp(name string) string { return filepath.ToSlash(filepath.Join(ev.rdir, name)) }

func (ev *env) engine(s Settings) *Engine {
	ev.t.Helper()
	e, err := New(ev.state, ev.sec)
	if err != nil {
		ev.t.Fatal(err)
	}
	if _, err := e.SetSettings(s); err != nil {
		ev.t.Fatal(err)
	}
	pw := "secret"
	if ev.sv.ID == "" {
		sv, err := e.SaveServer(ev.sv, &pw)
		if err != nil {
			ev.t.Fatal(err)
		}
		ev.sv = sv
		// first connect: unknown fingerprint → confirm (as in the UI)
		if _, err := e.Home(sv.ID); err == nil {
			ev.t.Fatal("expected a server fingerprint prompt")
		}
		hp := e.PendingHostKey(sv.ID)
		if hp == nil || e.AcceptHost(sv.ID, hp.Fingerprint) != nil {
			ev.t.Fatal("cannot confirm the fingerprint")
		}
	}
	return e
}

func settings(segs, files int) Settings {
	s := DefaultSettings()
	s.Segments = segs
	s.MaxFiles = files
	s.MinSegmentMB = 1
	s.Verify = true
	return s
}

func randFile(t *testing.T, p string, size int) []byte {
	b := make([]byte, size)
	rand.Read(b)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return b
}

func sum(b []byte) [32]byte { return sha256.Sum256(b) }

func waitFor(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timeout: %s", what)
}

func item(e *Engine, i int) ItemView { return e.Snapshot()[i] }

func waitDone(t *testing.T, e *Engine, d time.Duration) {
	t.Helper()
	waitFor(t, d, "transfer finished", func() bool {
		for _, v := range e.Snapshot() {
			if v.Status == StError {
				t.Fatalf("error: %s", v.Error)
			}
			if v.Status != StDone {
				return false
			}
		}
		return true
	})
}

func checkFile(t *testing.T, p string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s: content mismatch (%d vs %d B)", p, len(got), len(want))
	}
}

// 1) Segmented download; connections are repeatedly killed and "go silent" – it must finish bit for bit.
func TestDownloadSurvivesKillsAndSilence(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "film.mkv"), 48<<20)
	e := ev.engine(settings(4, 1))
	defer e.Close()
	ev.px.rate.Store(12 << 20)
	if _, err := e.EnqueueDownload(ev.sv.ID, []string{ev.rp("film.mkv")}, ev.ldir, false); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	go chaos(ev.px, stop)
	waitDone(t, e, 90*time.Second)
	close(stop)
	checkFile(t, filepath.Join(ev.ldir, "film.mkv"), data)
	v := item(e, 0)
	if v.Attempts == 0 {
		t.Fatal("chaos did nothing – the test did not exercise resuming")
	}
	if v.Verified != "ok" && v.Verified != "skipped" {
		t.Fatalf("verified=%q", v.Verified)
	}
	if _, err := os.Stat(filepath.Join(ev.ldir, "film.mkv.tenaxfer-part")); err == nil {
		t.Fatal(".tenaxfer-part left behind")
	}
	t.Logf("reconnects: %d, segments: %d, from the server %d MB (file 48 MB)", v.Attempts, v.Total, ev.px.fromSrv.Load()>>20)
}

// chaos: alternates hard-killed connections and "hotspot silence" (2–3 s without packets, TCP open).
func chaos(px *proxy, stop chan struct{}) {
	for i := 0; ; i++ {
		select {
		case <-stop:
			px.hole.Store(false)
			return
		case <-time.After(700 * time.Millisecond):
		}
		if i%2 == 0 {
			px.killAll()
		} else {
			px.hole.Store(true)
			select {
			case <-stop:
			case <-time.After(2500 * time.Millisecond):
			}
			px.hole.Store(false)
		}
	}
}

// 2) The same for uploads.
func TestUploadSurvivesKillsAndSilence(t *testing.T) {
	ev := newEnv(t)
	src := filepath.Join(ev.ldir, "backup.bin")
	data := randFile(t, src, 40<<20)
	e := ev.engine(settings(4, 1))
	defer e.Close()
	ev.px.rate.Store(12 << 20)
	if _, err := e.EnqueueUpload(ev.sv.ID, []string{src}, ev.rp("up")); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	go chaos(ev.px, stop)
	waitDone(t, e, 90*time.Second)
	close(stop)
	checkFile(t, filepath.Join(ev.rdir, "up", "backup.bin"), data)
	if item(e, 0).Attempts == 0 {
		t.Fatal("chaos did nothing")
	}
	if _, err := os.Stat(filepath.Join(ev.rdir, "up", "backup.bin.tenaxfer-part")); err == nil {
		t.Fatal(".tenaxfer-part left on the server")
	}
}

// 3) Silence only (the worst hotspot case): without help it must detect that no data flows, and resume.
func TestSilenceDetectedAndResumed(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "a.bin"), 24<<20)
	e := ev.engine(settings(2, 1))
	defer e.Close()
	ev.px.rate.Store(4 << 20)
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("a.bin")}, ev.ldir, false)
	waitFor(t, 20*time.Second, "start", func() bool { return item(e, 0).Done > 4<<20 })
	before := item(e, 0).Done
	ev.px.hole.Store(true)
	start := time.Now()
	waitFor(t, 10*time.Second, "silence detected", func() bool { return item(e, 0).Status == StRetrying })
	t.Logf("silence detected after %v", time.Since(start).Round(100*time.Millisecond))
	time.Sleep(3 * time.Second) // the outage continues, new attempts hang too
	ev.px.hole.Store(false)
	waitDone(t, e, 60*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "a.bin"), data)
	if item(e, 0).Done < before {
		t.Fatal("progress went backwards")
	}
}

// 4) Slow link (bufferbloat): no false "no data".
func TestSlowLinkNoFalseStall(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "slow.bin"), 3<<20/2)
	e := ev.engine(settings(1, 1))
	defer e.Close()
	ev.px.rate.Store(200 << 10) // 200 KB/s; a 1 MB block takes 5 s >> stall 1.5 s
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("slow.bin")}, ev.ldir, false)
	waitDone(t, e, 60*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "slow.bin"), data)
	if a := item(e, 0).Attempts; a != 0 {
		t.Fatalf("false outages on a slow link: %d", a)
	}
}

// 5) Closing the app midway → the next start continues (does not download from zero again).
func TestRestartContinues(t *testing.T) {
	for _, crash := range []bool{false, true} {
		t.Run(fmt.Sprintf("pad=%v", crash), func(t *testing.T) {
			ev := newEnv(t)
			data := randFile(t, filepath.Join(ev.rdir, "b.bin"), 32<<20)
			e := ev.engine(settings(4, 1))
			ev.px.rate.Store(6 << 20)
			e.EnqueueDownload(ev.sv.ID, []string{ev.rp("b.bin")}, ev.ldir, false)
			waitFor(t, 30*time.Second, "half", func() bool { return item(e, 0).Done > 16<<20 })
			if crash {
				time.Sleep(2500 * time.Millisecond) // so at least one periodic save exists
				e.mu.Lock()
				e.noSave = true // crash: no final save, only what was saved periodically
				e.mu.Unlock()
			}
			e.Close()
			ev.px.fromSrv.Store(0)

			e2 := ev.engine(settings(4, 1))
			defer e2.Close()
			if d := item(e2, 0).Done; d < 8<<20 {
				t.Fatalf("progress lost after restart: %d", d)
			}
			waitDone(t, e2, 60*time.Second)
			checkFile(t, filepath.Join(ev.ldir, "b.bin"), data)
			if got := ev.px.fromSrv.Load(); got > 24<<20 {
				t.Fatalf("after restart downloaded %d MB – it did not continue", got>>20)
			}
		})
	}
}

// 6) Stop = the transfer stops AND connections are closed; Resume = it continues.
func TestStopClosesConnectionsAndResumes(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "c.bin"), 32<<20)
	e := ev.engine(settings(4, 1))
	defer e.Close()
	ev.px.rate.Store(6 << 20)
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("c.bin")}, ev.ldir, false)
	waitFor(t, 30*time.Second, "start", func() bool { return item(e, 0).Done > 8<<20 })
	id := item(e, 0).ID
	e.StopAll()
	if st := item(e, 0).Status; st != StPaused {
		t.Fatalf("status after Stop: %s", st)
	}
	waitFor(t, 3*time.Second, "closed connections", func() bool { return ev.px.open() == 0 })
	d1 := item(e, 0).Done
	time.Sleep(time.Second)
	if item(e, 0).Done != d1 {
		t.Fatal("still transferring after Stop")
	}
	ev.px.fromSrv.Store(0)
	e.Resume([]string{id})
	waitDone(t, e, 60*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "c.bin"), data)
	if got := ev.px.fromSrv.Load(); got > 28<<20 {
		t.Fatalf("after resume downloaded %d MB – it did not continue", got>>20)
	}
}

// 7) Several files at once: the limit holds, everything finishes.
func TestParallelLimit(t *testing.T) {
	ev := newEnv(t)
	want := map[string][]byte{}
	var paths []string
	for i := 0; i < 6; i++ {
		n := fmt.Sprintf("f%d.bin", i)
		want[n] = randFile(t, filepath.Join(ev.rdir, n), 3<<20)
		paths = append(paths, ev.rp(n))
	}
	e := ev.engine(settings(2, 2))
	defer e.Close()
	ev.px.rate.Store(8 << 20)
	e.EnqueueDownload(ev.sv.ID, paths, ev.ldir, false)
	maxRun := 0
	waitFor(t, 60*time.Second, "all done", func() bool {
		run, done := 0, 0
		for _, v := range e.Snapshot() {
			if v.Status == StRunning || v.Status == StRetrying { // verification does not take a slot
				run++
			}
			if v.Status == StDone {
				done++
			}
		}
		maxRun = max(maxRun, run)
		return done == 6
	})
	if maxRun > 2 {
		t.Fatalf("%d files ran at once (limit 2)", maxRun)
	}
	for n, b := range want {
		checkFile(t, filepath.Join(ev.ldir, n), b)
	}
}

// 8) The file changed on the server between resumes → no spliced file, it downloads again.
func TestSourceChangedRestarts(t *testing.T) {
	ev := newEnv(t)
	rp := filepath.Join(ev.rdir, "d.bin")
	randFile(t, rp, 16<<20)
	e := ev.engine(settings(2, 1))
	defer e.Close()
	ev.px.rate.Store(4 << 20)
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("d.bin")}, ev.ldir, false)
	waitFor(t, 30*time.Second, "start", func() bool { return item(e, 0).Done > 4<<20 })
	e.Pause([]string{item(e, 0).ID})
	data2 := randFile(t, rp, 16<<20)
	os.Chtimes(rp, time.Now().Add(time.Hour), time.Now().Add(time.Hour))
	ev.px.rate.Store(0)
	e.Resume([]string{item(e, 0).ID})
	waitDone(t, e, 60*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "d.bin"), data2)
}

// 9) Corrupted data on disk → the checksum catches it and transfers again.
func TestCorruptionCaughtByHash(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "e.bin"), 8<<20)
	e := ev.engine(settings(2, 1))
	defer e.Close()
	ev.px.rate.Store(2 << 20)
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("e.bin")}, ev.ldir, false)
	waitFor(t, 30*time.Second, "start", func() bool { return item(e, 0).Done > 2<<20 })
	id := item(e, 0).ID
	e.Pause([]string{id})
	// Windows: the paused transfer may hold the file for a moment – the damage must really be written
	waitFor(t, 15*time.Second, "damage written", func() bool {
		f, err := os.OpenFile(filepath.Join(ev.ldir, "e.bin.tenaxfer-part"), os.O_RDWR, 0)
		if err != nil {
			return false
		}
		_, err = f.WriteAt(bytes.Repeat([]byte{0xAA}, 4096), 1000)
		return f.Close() == nil && err == nil
	})
	ev.px.rate.Store(0)
	e.Resume([]string{id})
	waitDone(t, e, 60*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "e.bin"), data)
	v := item(e, 0)
	if v.Verified != "ok" || v.Restarts != 1 {
		t.Fatalf("corruption not detected (verified=%q restarts=%d)", v.Verified, v.Restarts)
	}
}

// 10) Server completely unreachable (proxy off) → waits and retries, never gives up; finishes once back.
func TestServerDownThenBack(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "g.bin"), 24<<20)
	e := ev.engine(settings(2, 1))
	defer e.Close()
	ev.px.rate.Store(1 << 20)
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("g.bin")}, ev.ldir, false)
	waitFor(t, 30*time.Second, "start", func() bool { return item(e, 0).Done > 1<<20 })
	ev.px.hole.Store(true)
	ev.px.killAll()
	time.Sleep(6 * time.Second) // new connections hang in the handshake → timeout → again
	if st := item(e, 0).Status; st != StRetrying {
		t.Fatalf("status during the outage %s (want retrying)", st)
	}
	ev.px.hole.Store(false)
	waitDone(t, e, 60*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "g.bin"), data)
}

// 11) Chosen network interface: works through an existing one; a non-existent one = outage (keeps trying), not a permanent error.
func TestInterfaceSelection(t *testing.T) {
	lo := ""
	for _, n := range ListInterfaces() {
		for _, a := range n.Addrs {
			if a == "127.0.0.1" {
				lo = n.Name
			}
		}
	}
	if lo == "" {
		t.Skip("loopback interface not found")
	}
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "i.bin"), 4<<20)
	s := settings(2, 1)
	s.Interface = lo
	e := ev.engine(s)
	defer e.Close()
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("i.bin")}, ev.ldir, false)
	waitDone(t, e, 30*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "i.bin"), data)

	randFile(t, filepath.Join(ev.rdir, "j.bin"), 1<<20)
	e.ResumeAll()
	e.Pause(e.all(func(*Item) bool { return true }))
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("j.bin")}, ev.ldir, false)
	e.Pause([]string{item(e, 1).ID})
	s.Interface = "missing0"
	e.SetSettings(s)
	e.Resume([]string{item(e, 1).ID})
	waitFor(t, 10*time.Second, "retrying because of the interface", func() bool {
		v := item(e, 1)
		return v.Status == StRetrying && strings.Contains(v.Error, "not found")
	})
	// adapter renamed (different name) but the description matches → found by description
	s.Interface = "Ethernet 99"
	s.InterfaceDesc = "loopback-test-desc"
	testDescs = map[string]string{lo: "loopback-test-desc"}
	defer func() { testDescs = nil }()
	e.SetSettings(s)
	waitDone(t, e, 30*time.Second)
}

// 12) Speed limit: held (±), a change while running takes effect; no false "no data".
func TestSpeedLimit(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "l.bin"), 6<<20)
	s := settings(4, 1)
	s.LimitDownKB = 1024 // 1 MB/s total over 4 segments
	e := ev.engine(s)
	defer e.Close()
	start := time.Now()
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("l.bin")}, ev.ldir, false)
	waitFor(t, 30*time.Second, "3 MB", func() bool { return item(e, 0).Done >= 3<<20 })
	el := time.Since(start).Seconds()
	if el < 2.2 {
		t.Fatalf("limit not held: 3 MB in %.1f s (want ~3 s)", el)
	}
	s.LimitDownKB = 0
	e.SetSettings(s)
	waitDone(t, e, 30*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "l.bin"), data)
	if a := item(e, 0).Attempts; a != 0 {
		t.Fatalf("false outages with a limit: %d", a)
	}
}

// 13) A slow limit where a segment waits long for the limiter → the watchdog must not treat it as an outage.
func TestTightLimitNoFalseStall(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "m.bin"), 512<<10)
	s := settings(8, 1)
	s.MinSegmentMB = 1
	s.LimitDownKB = 64 // 64 KB/s / burst 32 KB; 1.5 s stall window
	e := ev.engine(s)
	defer e.Close()
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("m.bin")}, ev.ldir, false)
	waitDone(t, e, 60*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "m.bin"), data)
	if a := item(e, 0).Attempts; a != 0 {
		t.Fatalf("false outages: %d", a)
	}
}

// 14) Changing the segment count while running: the rest is re-split, the result matches, nothing downloads again.
func TestChangeSegmentsLive(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "n.bin"), 32<<20)
	s := settings(2, 1)
	e := ev.engine(s)
	defer e.Close()
	ev.px.rate.Store(4 << 20)
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("n.bin")}, ev.ldir, false)
	waitFor(t, 30*time.Second, "start", func() bool { return item(e, 0).Done > 6<<20 })
	s.Segments = 6
	e.SetSettings(s)
	waitFor(t, 10*time.Second, "6 connections", func() bool { return item(e, 0).Active == 6 })
	s.Segments = 3
	e.SetSettings(s)
	waitDone(t, e, 60*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "n.bin"), data)
	if got := ev.px.fromSrv.Load(); got > 40<<20 {
		t.Fatalf("downloaded %d MB of 32 – re-splitting downloaded again", got>>20)
	}
}

func TestReplan(t *testing.T) {
	segs := []Segment{{0, 100, 100}, {100, 200, 30}, {200, 300, 0}}
	r := replan(segs, 4, 10)
	var done, total int64
	for _, s := range r {
		done += s.Done
		total += s.End - s.Start
	}
	if done != 130 || total != 300 || unfinished(r) != 4 {
		t.Fatalf("replan: %+v", r)
	}
	if r2 := replan(r, 1, 10); unfinished(r2) != 1 {
		t.Fatalf("replan to 1: %+v", r2)
	}
	gap := []Segment{{0, 100, 50}, {100, 200, 50}}
	if r3 := replan(gap, 1, 10); unfinished(r3) != 2 { // non-contiguous leftovers cannot merge → run one by one
		t.Fatalf("replan non-contiguous: %+v", r3)
	}
}

// 6b) Repeated quick Stop/Resume + Stop → closing the program → a new start:
// it stays stopped (does not start by itself), after Resume it finishes and nothing downloads twice.
func TestStopResumeCyclesAndRestart(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "d.bin"), 64<<20)
	e := ev.engine(settings(4, 1))
	ev.px.rate.Store(1 << 20)
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("d.bin")}, ev.ldir, false)
	waitFor(t, 30*time.Second, "start", func() bool { return item(e, 0).Done > 4<<20 })
	id := item(e, 0).ID
	for i := 0; i < 8; i++ {
		e.StopAll()
		time.Sleep(time.Duration(50+i*40) * time.Millisecond)
		e.Resume([]string{id})
		time.Sleep(time.Duration(100+i*60) * time.Millisecond)
	}
	waitFor(t, 30*time.Second, "progress after cycles", func() bool { return item(e, 0).Done > 8<<20 })
	e.StopAll()
	waitFor(t, 3*time.Second, "closed connections", func() bool { return ev.px.open() == 0 })
	d1 := item(e, 0).Done
	if d1 >= int64(len(data)) {
		t.Fatal("the test is too fast – the file finished before Stop")
	}
	e.Close()

	e2 := ev.engine(settings(4, 1))
	defer e2.Close()
	if st := item(e2, 0).Status; st != StPaused {
		t.Fatalf("after restart it must be stopped, it is %s", st)
	}
	time.Sleep(1500 * time.Millisecond)
	if d := item(e2, 0).Done; d != d1 || ev.px.open() != 0 {
		t.Fatalf("a stopped item started by itself after restart (%d → %d, connections %d)", d1, d, ev.px.open())
	}
	before := ev.px.fromSrv.Load()
	e2.Resume([]string{id})
	waitDone(t, e2, 60*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "d.bin"), data)
	if got := ev.px.fromSrv.Load() - before; got > int64(len(data))-d1+(8<<20) {
		t.Fatalf("after resume downloaded %d MB, only %d MB were missing", got>>20, (int64(len(data))-d1)>>20)
	}
	t.Logf("after restart downloaded %d MB (missing %d MB), from the server %d MB in total", (ev.px.fromSrv.Load()-before)>>20, (int64(len(data))-d1)>>20, ev.px.fromSrv.Load()>>20)
}

// A real hotspot: ONE ~200 kB/s link shared by all connections (default 3 files × 4 segments
// = 12 connections), production timings (no data 30 s, keepalive 5 s / 15 s). It must not reconnect over and over.
func TestSharedSlowLinkNoReconnects(t *testing.T) {
	if testing.Short() {
		t.Skip("long test")
	}
	defer func(s, k time.Duration) { StallOverride, KeepaliveTimeout = s, k }(StallOverride, KeepaliveTimeout)
	StallOverride, KeepaliveTimeout = 0, 0
	ev := newEnv(t)
	want := map[string][]byte{}
	var paths []string
	for i := 0; i < 3; i++ {
		n := fmt.Sprintf("s%d.bin", i)
		want[n] = randFile(t, filepath.Join(ev.rdir, n), 3<<20)
		paths = append(paths, ev.rp(n))
	}
	s := DefaultSettings()
	s.Verify = true
	e := ev.engine(s)
	defer e.Close()
	ev.px.link.Store(200 << 10)
	start := time.Now()
	e.EnqueueDownload(ev.sv.ID, paths, ev.ldir, false)
	waitDone(t, e, 180*time.Second)
	for n, d := range want {
		checkFile(t, filepath.Join(ev.ldir, n), d)
	}
	att := 0
	for _, it := range e.Snapshot() {
		att += it.Attempts
	}
	t.Logf("9 MB over a shared 200 kB/s link in %v, from the server %d MB, reconnects %d×", time.Since(start).Round(time.Second), ev.px.fromSrv.Load()>>20, att)
	if att != 0 {
		t.Fatalf("on a slow but live link it reconnected %d× (false outages)", att)
	}
}

func TestAppLimitSlowNoReconnects(t *testing.T) {
	if testing.Short() {
		t.Skip("long test")
	}
	defer func(s, k time.Duration) { StallOverride, KeepaliveTimeout = s, k }(StallOverride, KeepaliveTimeout)
	StallOverride, KeepaliveTimeout = 0, 0
	ev := newEnv(t)
	want := map[string][]byte{}
	var paths []string
	for i := 0; i < 3; i++ {
		n := fmt.Sprintf("s%d.bin", i)
		want[n] = randFile(t, filepath.Join(ev.rdir, n), 3<<20)
		paths = append(paths, ev.rp(n))
	}
	s := DefaultSettings()
	s.Verify = true
	s.LimitDownKB = 200
	e := ev.engine(s)
	defer e.Close()

	start := time.Now()
	e.EnqueueDownload(ev.sv.ID, paths, ev.ldir, false)
	waitDone(t, e, 180*time.Second)
	for n, d := range want {
		checkFile(t, filepath.Join(ev.ldir, n), d)
	}
	att := 0
	for _, it := range e.Snapshot() {
		att += it.Attempts
	}
	t.Logf("9 MB with an in-app limit of 200 kB/s in %v, from the server %d MB, reconnects %d×", time.Since(start).Round(time.Second), ev.px.fromSrv.Load()>>20, att)
	if att != 0 {
		t.Fatalf("on a slow but live link it reconnected %d× (false outages)", att)
	}
}

// Some segments fail to connect (the server/link allows no more connections) while others download:
// that is NOT an outage – no "outages N×", the status stays "transferring", the file finishes completely.
func TestPartialSegmentsNotOutage(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "p.bin"), 16<<20)
	ev.px.maxConns.Store(3)
	ev.px.rate.Store(2 << 20)
	e := ev.engine(settings(5, 1))
	defer e.Close()
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("p.bin")}, ev.ldir, false)
	sawRetry := false
	waitFor(t, 60*time.Second, "done", func() bool {
		v := item(e, 0)
		if v.Status == StRetrying {
			sawRetry = true
		}
		return v.Status == StDone || v.Status == StError
	})
	checkFile(t, filepath.Join(ev.ldir, "p.bin"), data)
	v := item(e, 0)
	if v.Outages != 0 || sawRetry {
		t.Fatalf("data flowed, but %d outages were reported (reconnecting: %v)", v.Outages, sawRetry)
	}
}

// The connection drops right after the server renamed the uploaded file (the reply is lost):
// the retry must recognise it is done – never delete the uploaded file and fail with "does not exist".
func TestUploadRenameReplyLost(t *testing.T) {
	ev := newEnv(t)
	src := filepath.Join(ev.ldir, "r.bin")
	data := randFile(t, src, 3<<20)
	var lost atomic.Int32
	testRenameReplyLost = func() error {
		if lost.Add(1) == 1 {
			ev.px.killAll()
			return io.ErrUnexpectedEOF
		}
		return nil
	}
	defer func() { testRenameReplyLost = nil }()
	e := ev.engine(settings(1, 1))
	defer e.Close()
	if _, err := e.EnqueueUpload(ev.sv.ID, []string{src}, ev.rp("up")); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e, 60*time.Second)
	if lost.Load() == 0 {
		t.Fatal("the lost reply was not simulated")
	}
	checkFile(t, filepath.Join(ev.rdir, "up", "r.bin"), data)
}

// Closing the app exactly when a file has just been finished (renamed to its name): it stays done and is not
// downloaded again on the next start.
func TestCloseRightAfterFinish(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "f.bin"), 2<<20)
	e := ev.engine(settings(2, 1))
	testAfterFinish = func(e *Engine) { e.cancel() } // what Close does first
	defer func() { testAfterFinish = nil }()
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("f.bin")}, ev.ldir, false)
	waitFor(t, 30*time.Second, "finished", func() bool {
		_, err := os.Stat(filepath.Join(ev.ldir, "f.bin"))
		e.mu.Lock()
		defer e.mu.Unlock()
		return err == nil && len(e.running) == 0
	})
	e.Close()
	testAfterFinish = nil
	ev.px.fromSrv.Store(0)
	e2 := ev.engine(settings(2, 1))
	defer e2.Close()
	if st := item(e2, 0).Status; st != StDone {
		t.Fatalf("status after restart: %s", st)
	}
	time.Sleep(500 * time.Millisecond)
	if n := ev.px.fromSrv.Load(); n > 0 {
		t.Fatalf("downloaded again after restart: %d B", n)
	}
	checkFile(t, filepath.Join(ev.ldir, "f.bin"), data)
}
