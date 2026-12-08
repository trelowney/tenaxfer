package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The split itself: even, odd connections to the earliest files, a file that wants less leaves the rest to others.
func TestFairShareSplit(t *testing.T) {
	type tc struct {
		conns int
		wants []int
		want  []int
	}
	for _, c := range []tc{
		{15, []int{wantAll, wantAll, wantAll}, []int{5, 5, 5}},
		{16, []int{wantAll, wantAll, wantAll}, []int{6, 5, 5}},
		{31, []int{wantAll, wantAll, wantAll}, []int{11, 10, 10}},
		{2, []int{wantAll, wantAll, wantAll}, []int{1, 1, 0}},
		{4, []int{4, 1, 4}, []int{2, 1, 1}},
		{4, []int{4, 4, 4}, []int{2, 1, 1}},
		{12, []int{4, 4, 4}, []int{4, 4, 4}},
		{12, []int{1, 4}, []int{1, 4}},
		{10, []int{1, 2, wantAll, wantAll}, []int{1, 2, 4, 3}},
		{4, []int{0, 4}, []int{0, 4}},
		{8, []int{wantAll}, []int{8}},
	} {
		f := newFairShare()
		var toks []*fairTok
		for _, w := range c.wants {
			tk, _ := f.join("s", w)
			toks = append(toks, tk)
		}
		var got []int
		sum := 0
		for _, tk := range toks {
			n := f.share(tk, c.conns)
			got = append(got, n)
			sum += n
		}
		if !slices.Equal(got, c.want) || sum > c.conns {
			t.Fatalf("%d conns, wants %v: got %v, want %v", c.conns, c.wants, got, c.want)
		}
	}
	// leaving and wanting less hand the connections to the rest; another server is separate
	f := newFairShare()
	a, leaveA := f.join("s", wantAll)
	b, _ := f.join("s", wantAll)
	c, _ := f.join("s", wantAll)
	other, _ := f.join("x", wantAll)
	if got := []int{f.share(a, 16), f.share(b, 16), f.share(c, 16), f.share(other, 16)}; !slices.Equal(got, []int{6, 5, 5, 16}) {
		t.Fatalf("16 among 3: %v", got)
	}
	f.setWant(b, 1)
	if got := []int{f.share(a, 16), f.share(b, 16), f.share(c, 16)}; !slices.Equal(got, []int{8, 1, 7}) {
		t.Fatalf("one wants 1: %v", got)
	}
	leaveA()
	leaveA()
	if got := []int{f.share(a, 16), f.share(b, 16), f.share(c, 16)}; !slices.Equal(got, []int{16, 1, 15}) {
		t.Fatalf("after one left: %v", got)
	}
}

// admit / overShare / release: never more holders than the share, and over the share exactly the surplus gives up.
func TestFairShareHolders(t *testing.T) {
	f := newFairShare()
	a, _ := f.join("s", wantAll)
	done := make(chan struct{})
	defer close(done)
	conns := func() int { return 4 }
	work := func() bool { return true }
	for i := 0; i < 4; i++ {
		if !f.admit(done, a, conns, work) {
			t.Fatal("admit")
		}
	}
	got := make(chan bool, 1)
	go func() { got <- f.admit(done, a, conns, work) }()
	select {
	case <-got:
		t.Fatal("a 5th connection over a share of 4")
	case <-time.After(200 * time.Millisecond):
	}
	b, leaveB := f.join("s", wantAll) // share 2+2 now → exactly 2 of a's 4 holders give up
	var wg sync.WaitGroup
	var mu sync.Mutex
	gaveUp := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if f.overShare(a, 4) {
				mu.Lock()
				gaveUp++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if gaveUp != 2 || a.held.Load() != 2 {
		t.Fatalf("gave up %d, holds %d (want 2, 2)", gaveUp, a.held.Load())
	}
	if !f.admit(done, b, conns, work) || !f.admit(done, b, conns, work) {
		t.Fatal("b admit")
	}
	leaveB() // b gone → a's waiting admit goes through
	select {
	case ok := <-got:
		if !ok {
			t.Fatal("admit failed")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a did not get the free connection back")
	}
}

var debugFair = false

// fairWatch samples the queue: max connections at once (all files) and whether the wanted split was seen.
type fairWatch struct {
	errs    map[string]string // file → the error of an outage seen while it was reconnecting
	mu      sync.Mutex
	maxSum  int
	seen    bool
	last    string
	stop    chan struct{}
	stopped chan struct{}
}

func watchFair(e *Engine, want []int) *fairWatch {
	w := &fairWatch{stop: make(chan struct{}), stopped: make(chan struct{}), errs: map[string]string{}}
	allWatches.Lock()
	allWatches.l = append(allWatches.l, w)
	allWatches.Unlock()
	go func() {
		defer close(w.stopped)
		for {
			select {
			case <-w.stop:
				return
			case <-time.After(15 * time.Millisecond):
			}
			var act []int
			sum := 0
			snap := e.Snapshot()
			for _, v := range snap {
				if v.Status == StRunning || v.Status == StRetrying {
					act = append(act, v.Active)
				}
				sum += v.Active
			}
			slices.Sort(act)
			if debugFair {
				var b strings.Builder
				for _, v := range e.Snapshot() {
					fmt.Fprintf(&b, "%s:%s:%d/%d ", v.Name, v.Status, v.Active, v.Total)
				}
				fmt.Println(b.String())
			}
			w.mu.Lock()
			for _, v := range snap {
				if v.Status == StRetrying && v.Error != "" {
					w.errs[v.Name] = v.Error
				}
			}
			w.maxSum = max(w.maxSum, sum)
			w.last = fmt.Sprint(act)
			if slices.Equal(act, want) {
				w.seen = true
			}
			w.mu.Unlock()
		}
	}()
	return w
}

func (w *fairWatch) wait(t *testing.T, d time.Duration, what string) {
	t.Helper()
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		w.mu.Lock()
		seen, last := w.seen, w.last
		w.mu.Unlock()
		if seen {
			return
		}
		_ = last
		time.Sleep(20 * time.Millisecond)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	t.Fatalf("timeout: %s (connections per running file at the end: %s)", what, w.last)
}

func (w *fairWatch) done() int {
	close(w.stop)
	<-w.stopped
	return w.maxSum
}

// allWatches: every watch of the test binary, so a failure can show the outage errors they saw.
var allWatches struct {
	sync.Mutex
	l []*fairWatch
}

// No outage and no error was counted for a handed-over connection.
func noOutages(t *testing.T, e *Engine) {
	t.Helper()
	for _, v := range e.Snapshot() {
		if v.Attempts != 0 || v.Status != StDone {
			seen := ""
			allWatches.Lock()
			for _, w := range allWatches.l {
				w.mu.Lock()
				if m := w.errs[v.Name]; m != "" {
					seen = m
				}
				w.mu.Unlock()
			}
			allWatches.Unlock()
			t.Fatalf("%s: status %s, attempts %d, outage error %q – handing a connection over is not an outage", v.Name, v.Status, v.Attempts, seen)
		}
	}
}

// SFTP download: 3 files, 4 segments each, a server with 4 connections → 2+1+1 at once (not 4+0+0),
// never more than 4 together; every file bit for bit, no outage counted.
func TestFairDownloadSFTP(t *testing.T) {
	ev := newEnv(t)
	ev.sv.Conns = 4
	want := map[string][]byte{}
	var paths []string
	for i := 0; i < 3; i++ {
		n := fmt.Sprintf("f%d.bin", i)
		want[n] = randFile(t, filepath.Join(ev.rdir, n), 12<<20)
		paths = append(paths, ev.rp(n))
	}
	e := ev.engine(settings(4, 3))
	defer e.Close()
	ev.px.rate.Store(2 << 20)
	w := watchFair(e, []int{1, 1, 2})
	if _, err := e.EnqueueDownload(ev.sv.ID, paths, ev.ldir, false); err != nil {
		t.Fatal(err)
	}
	w.wait(t, 30*time.Second, "4 connections split 2+1+1 among 3 files")
	for _, v := range e.Snapshot() {
		if v.Total > 2 {
			t.Fatalf("%s shows %d connections (its share is at most 2)", v.Name, v.Total)
		}
	}
	waitDone(t, e, 120*time.Second)
	if m := w.done(); m > 4 {
		t.Fatalf("%d connections at once (server allows 4)", m)
	}
	for n, b := range want {
		checkFile(t, filepath.Join(ev.ldir, n), b)
	}
	noOutages(t, e)
}

// A file added while another one uses all connections: it gets half of them within moments (the first file
// hands two over at its next saved position) – and both files are bit for bit.
func TestFairLateJoinSFTP(t *testing.T) {
	ev := newEnv(t)
	ev.sv.Conns = 4
	a := randFile(t, filepath.Join(ev.rdir, "a.bin"), 48<<20)
	b := randFile(t, filepath.Join(ev.rdir, "b.bin"), 16<<20)
	e := ev.engine(settings(4, 3))
	defer e.Close()
	ev.px.rate.Store(2 << 20)
	w1 := watchFair(e, []int{4})
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("a.bin")}, ev.ldir, false)
	w1.wait(t, 20*time.Second, "the first file alone uses all 4")
	w1.done()
	w := watchFair(e, []int{2, 2})
	t0 := time.Now()
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("b.bin")}, ev.ldir, false)
	w.wait(t, 15*time.Second, "2+2 after the second file was added")
	t.Logf("split 2+2 after %v", time.Since(t0).Round(time.Millisecond))
	waitDone(t, e, 120*time.Second)
	if m := w.done(); m > 4 {
		t.Fatalf("%d connections at once (server allows 4)", m)
	}
	checkFile(t, filepath.Join(ev.ldir, "a.bin"), a)
	checkFile(t, filepath.Join(ev.ldir, "b.bin"), b)
	noOutages(t, e)
}

// A small file (1 segment) next to a big one: the big one gets the 3 connections the small one does not need.
func TestFairSmallFileLeavesRest(t *testing.T) {
	ev := newEnv(t)
	ev.sv.Conns = 4
	big := randFile(t, filepath.Join(ev.rdir, "big.bin"), 48<<20)
	small := randFile(t, filepath.Join(ev.rdir, "small.bin"), 6<<20)
	s := settings(4, 3)
	s.MinSegmentMB = 8 // 6 MB = one segment, 48 MB = four
	e := ev.engine(s)
	defer e.Close()
	ev.px.rate.Store(1 << 20)
	w := watchFair(e, []int{1, 3})
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("big.bin"), ev.rp("small.bin")}, ev.ldir, false)
	w.wait(t, 30*time.Second, "3+1 (the small file needs only 1)")
	waitDone(t, e, 150*time.Second)
	w.done()
	checkFile(t, filepath.Join(ev.ldir, "big.bin"), big)
	checkFile(t, filepath.Join(ev.ldir, "small.bin"), small)
	noOutages(t, e)
}

// Sharing + outages (killed connections, silence): everything still bit for bit.
func TestFairWithChaos(t *testing.T) {
	ev := newEnv(t)
	ev.sv.Conns = 3
	want := map[string][]byte{}
	var paths []string
	for i := 0; i < 3; i++ {
		n := fmt.Sprintf("c%d.bin", i)
		want[n] = randFile(t, filepath.Join(ev.rdir, n), 16<<20)
		paths = append(paths, ev.rp(n))
	}
	e := ev.engine(settings(4, 3))
	defer e.Close()
	ev.px.rate.Store(4 << 20)
	w := watchFair(e, []int{1, 1, 1})
	e.EnqueueDownload(ev.sv.ID, paths, ev.ldir, false)
	w.wait(t, 30*time.Second, "1+1+1")
	stop := make(chan struct{})
	go chaos(ev.px, stop)
	waitDone(t, e, 180*time.Second)
	close(stop)
	if m := w.done(); m > 3 {
		t.Fatalf("%d connections at once (server allows 3)", m)
	}
	for n, b := range want {
		checkFile(t, filepath.Join(ev.ldir, n), b)
	}
}

// SFTP upload (in parallel parts): 2 files, 2 connections → 1+1; both bit for bit on the server.
func TestFairUploadSFTP(t *testing.T) {
	ev := newEnv(t)
	ev.sv.Conns = 2
	a := randFile(t, filepath.Join(ev.ldir, "ua.bin"), 16<<20)
	b := randFile(t, filepath.Join(ev.ldir, "ub.bin"), 16<<20)
	e := ev.engine(settings(4, 2))
	defer e.Close()
	ev.px.rate.Store(2 << 20)
	w := watchFair(e, []int{1, 1})
	if _, err := e.EnqueueUpload(ev.sv.ID, []string{filepath.Join(ev.ldir, "ua.bin")}, ev.rp("up")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond) // the first one takes both connections, then has to hand one over
	if _, err := e.EnqueueUpload(ev.sv.ID, []string{filepath.Join(ev.ldir, "ub.bin")}, ev.rp("up")); err != nil {
		t.Fatal(err)
	}
	w.wait(t, 20*time.Second, "1+1")
	waitDone(t, e, 120*time.Second)
	if m := w.done(); m > 2 {
		t.Fatalf("%d connections at once (server allows 2)", m)
	}
	checkFile(t, filepath.Join(ev.rdir, "up", "ua.bin"), a)
	checkFile(t, filepath.Join(ev.rdir, "up", "ub.bin"), b)
	noOutages(t, e)
}

// FTP: downloads hand connections over mid-file (the data connection is dropped and resumed with REST);
// uploads are one stream that cannot resume – never interrupted, the second file waits for a connection.
func TestFTPFair(t *testing.T) {
	fe := newFTPEnv(t, "ftp", false)
	fe.sv.Conns = 2
	a := randFile(t, filepath.Join(fe.rdir, "fa.bin"), 16<<20)
	b := randFile(t, filepath.Join(fe.rdir, "fb.bin"), 16<<20)
	e := fe.engine(settings(4, 2))
	defer e.Close()
	fe.rate(2 << 20)
	w := watchFair(e, []int{2})
	e.EnqueueDownload(fe.sv.ID, []string{fe.rp("fa.bin")}, fe.ldir, false)
	w.wait(t, 20*time.Second, "the first file alone uses both")
	w.done()
	w = watchFair(e, []int{1, 1})
	e.EnqueueDownload(fe.sv.ID, []string{fe.rp("fb.bin")}, fe.ldir, false)
	w.wait(t, 20*time.Second, "1+1 after the second file was added")
	waitDone(t, e, 120*time.Second)
	if m := w.done(); m > 2 {
		t.Fatalf("%d connections at once (server allows 2)", m)
	}
	checkFile(t, filepath.Join(fe.ldir, "fa.bin"), a)
	checkFile(t, filepath.Join(fe.ldir, "fb.bin"), b)
	noOutages(t, e)
	e.ClearDone()

	// uploads: one stream each, 1 connection → strictly one after the other, nothing restarted
	fe.sv.Conns = 1
	sv, err := e.SaveServer(fe.sv, nil)
	if err != nil {
		t.Fatal(err)
	}
	ua := randFile(t, filepath.Join(fe.ldir, "ua.bin"), 6<<20)
	ub := randFile(t, filepath.Join(fe.ldir, "ub.bin"), 6<<20)
	sent := func() (n int64) {
		for _, p := range fe.data {
			n += p.toSrv.Load()
		}
		return n
	}
	before := sent()
	e.EnqueueUpload(sv.ID, []string{filepath.Join(fe.ldir, "ua.bin"), filepath.Join(fe.ldir, "ub.bin")}, fe.rp("up"))
	waitDone(t, e, 120*time.Second)
	checkFile(t, filepath.Join(fe.rdir, "up", "ua.bin"), ua)
	checkFile(t, filepath.Join(fe.rdir, "up", "ub.bin"), ub)
	noOutages(t, e)
	if up := sent() - before; up > 13<<20 { // 12 MB of files: more = an upload started over
		t.Fatalf("%d MB sent for 12 MB of files – a stream upload was restarted", up>>20)
	}
}

// fairTwo: one file uses both connections, a second one is added → 1+1 within moments; both bit for bit,
// nothing counted as an outage. Run for every server type whose downloads go in parts.
func fairTwo(t *testing.T, pe *protoEnv, put func(name string, data []byte), remote func(name string) string) {
	t.Helper()
	a, b := rnd(24<<20), rnd(24<<20)
	put("fa.bin", a)
	put("fb.bin", b)
	pe.sv.Conns = 2
	e := pe.engine(settings(4, 2))
	defer e.Close()
	pe.px.rate.Store(3 << 20)
	w := watchFair(e, []int{2})
	if _, err := e.EnqueueDownload(pe.sv.ID, []string{remote("fa.bin")}, pe.ldir, false); err != nil {
		t.Fatal(err)
	}
	w.wait(t, 30*time.Second, "the first file alone uses both")
	w.done()
	w = watchFair(e, []int{1, 1})
	t0 := time.Now()
	if _, err := e.EnqueueDownload(pe.sv.ID, []string{remote("fb.bin")}, pe.ldir, false); err != nil {
		t.Fatal(err)
	}
	w.wait(t, 20*time.Second, "1+1 after the second file was added")
	t.Logf("split 1+1 after %v", time.Since(t0).Round(time.Millisecond))
	waitDone(t, e, 120*time.Second)
	if m := w.done(); m > 2 {
		t.Fatalf("%d connections at once (server allows 2)", m)
	}
	checkFile(t, filepath.Join(pe.ldir, "fa.bin"), a)
	checkFile(t, filepath.Join(pe.ldir, "fb.bin"), b)
	noOutages(t, e)
}

func TestDAVFair(t *testing.T) {
	pe := newDAVEnv(t)
	fairTwo(t, pe, func(n string, d []byte) { os.WriteFile(filepath.Join(pe.rdir, n), d, 0o644) }, pe.rp)
}

func TestS3Fair(t *testing.T) {
	se := newS3Env(t)
	fairTwo(t, se.protoEnv, se.put, func(n string) string { return "/data/" + n })
}

func TestSMBFair(t *testing.T) {
	pe := newSMBEnv(t)
	fairTwo(t, pe, func(n string, d []byte) { os.WriteFile(filepath.Join(pe.rdir, n), d, 0o644) }, pe.rp)
}

func TestAzureFair(t *testing.T) {
	ae := newAzEnv(t)
	fairTwo(t, ae.protoEnv, func(n string, d []byte) { ae.fk.put("data", n, d) }, func(n string) string { return "/data/" + n })
}
