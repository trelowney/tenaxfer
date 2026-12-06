package engine

import (
	"bytes"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// Tests for resuming files that already exist at the destination (the user's main requirement:
// downloading a folder again into the same local folder = fill in only missing / partial /
// mismatching files, download nothing needlessly and duplicate nothing).

func mutate(b []byte, off int) []byte {
	c := append([]byte(nil), b...)
	c[off] ^= 0xff
	return c
}

func writeFile(t *testing.T, p string, b []byte) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func listNames(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var n []string
	for _, e := range ents {
		n = append(n, e.Name())
	}
	sort.Strings(n)
	return n
}

func byName(e *Engine) map[string]ItemView {
	m := map[string]ItemView{}
	for _, v := range e.Snapshot() {
		m[v.Name] = v
	}
	return m
}

type existCase struct {
	name   string
	size   int
	local  func(remote []byte) []byte // nil = missing locally
	adopt  int64                      // how much should be adopted (0 = download whole again)
	expect int64                      // how much should come from the server
}

func runExistingFolder(t *testing.T, verify bool, hashCmds map[string]bool, cases []existCase, wantVerified string) {
	ev := newEnv(t)
	ev.srv.hashCmds = hashCmds
	remote := map[string][]byte{}
	os.MkdirAll(filepath.Join(ev.rdir, "Serial"), 0o755)
	for _, c := range cases {
		remote[c.name] = randFile(t, filepath.Join(ev.rdir, "Serial", c.name), c.size)
		if c.local != nil {
			writeFile(t, filepath.Join(ev.ldir, "Serial", c.name), c.local(remote[c.name]))
		}
	}
	st := settings(2, 3)
	st.Verify = verify
	e := ev.engine(st)
	defer e.Close()
	before := ev.px.fromSrv.Load()
	res, err := e.EnqueueDownload(ev.sv.ID, []string{ev.rp("Serial")}, ev.ldir, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != len(cases) {
		t.Fatalf("queued %d, want %d (%+v)", res.Added, len(cases), res)
	}
	waitDone(t, e, 90*time.Second)
	var want []string
	var expect int64
	items := byName(e)
	for _, c := range cases {
		want = append(want, c.name)
		expect += c.expect
		checkFile(t, filepath.Join(ev.ldir, "Serial", c.name), remote[c.name])
		v := items[c.name]
		if v.Adopted != c.adopt {
			t.Errorf("%s: adopted %d B, want %d B (note: %s)", c.name, v.Adopted, c.adopt, v.Note)
		}
		if wantVerified != "" && v.Verified != wantVerified {
			t.Errorf("%s: verified=%q, want %q", c.name, v.Verified, wantVerified)
		}
		t.Logf("%-14s adopted %8d  note: %s", c.name, v.Adopted, v.Note)
	}
	sort.Strings(want)
	if got := listNames(t, filepath.Join(ev.ldir, "Serial")); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("the destination folder has %v, want %v (no duplicates or .tenaxfer-part)", got, want)
	}
	got := ev.px.fromSrv.Load() - before
	if got < expect || got > expect+expect/20+(2<<20) {
		t.Fatalf("%d B came from the server, want ≈ %d B", got, expect)
	}
	t.Logf("from the server %d kB (expected %d kB)", got>>10, expect>>10)
}

func TestExistingFolderVerifyOn(t *testing.T) {
	const M = 1 << 20
	runExistingFolder(t, true, nil, []existCase{
		{"complete.mkv", 6 * M, func(r []byte) []byte { return r }, 6 * M, 0},
		{"partial.mkv", 6 * M, func(r []byte) []byte { return r[:2*M+123] }, 2*M + 123, 4*M - 123},
		{"missing.mkv", 6 * M, nil, 0, 6 * M},
		{"other-content.mkv", 6 * M, func(r []byte) []byte { return mutate(r, 3*M) }, 0, 6 * M},
		{"bigger.mkv", 4 * M, func(r []byte) []byte { return append(append([]byte(nil), r...), 1, 2, 3) }, 0, 4 * M},
		{"partial-other.mkv", 6 * M, func(r []byte) []byte { return mutate(r[:3*M], 3*M-10) }, 0, 6 * M},
		{"empty.mkv", 2 * M, func(r []byte) []byte { return nil }, 0, 2 * M},
	}, "ok")
}

// Without hash verification: whole files are compared by samples (start/middle/end).
func TestExistingFolderVerifyOff(t *testing.T) {
	const M = 1 << 20
	runExistingFolder(t, false, nil, []existCase{
		{"complete.mkv", 6 * M, func(r []byte) []byte { return r }, 6 * M, 0},
		{"partial.mkv", 6 * M, func(r []byte) []byte { return r[:5*M] }, 5 * M, 1 * M},
		{"end-other.mkv", 6 * M, func(r []byte) []byte { return mutate(r, 6*M-5) }, 0, 6 * M},
		{"missing.mkv", 1 * M, nil, 0, 1 * M},
	}, "")
}

// The server has no sha256sum, only md5sum → MD5 verification; nothing at all → data samples.
func TestExistingMD5AndNoHash(t *testing.T) {
	const M = 1 << 20
	cases := []existCase{
		{"complete.mkv", 3 * M, func(r []byte) []byte { return r }, 3 * M, 0},
		{"other.mkv", 3 * M, func(r []byte) []byte { return mutate(r, 0) }, 0, 3 * M},
	}
	t.Run("md5", func(t *testing.T) { runExistingFolder(t, true, map[string]bool{"md5sum": true}, cases, "md5") })
	t.Run("no-hash", func(t *testing.T) { runExistingFolder(t, true, map[string]bool{}, cases, "sample") })
}

// A partial file + connection outages while resuming + a program restart midway.
func TestExistingPartialSurvivesChaosAndRestart(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "film.mkv"), 40<<20)
	writeFile(t, filepath.Join(ev.ldir, "film.mkv"), data[:15<<20])
	e := ev.engine(settings(4, 1))
	ev.px.rate.Store(8 << 20)
	if _, err := e.EnqueueDownload(ev.sv.ID, []string{ev.rp("film.mkv")}, ev.ldir, false); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	go chaos(ev.px, stop)
	waitFor(t, 60*time.Second, "resuming in progress", func() bool { return item(e, 0).Done > 22<<20 })
	e.Close() // the program "crashes" midway
	e2, err := New(ev.state, ev.sec)
	if err != nil {
		t.Fatal(err)
	}
	defer e2.Close()
	// a guaranteed outage after the restart: the random chaos alone may miss a fast runner
	close(stop)
	waitFor(t, 60*time.Second, "running after restart", func() bool { return item(e2, 0).Status == StRunning })
	ev.px.hole.Store(true)
	time.Sleep(2500 * time.Millisecond)
	ev.px.hole.Store(false)
	waitDone(t, e2, 120*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "film.mkv"), data)
	v := item(e2, 0)
	if v.Adopted != 15<<20 || v.Verified != "ok" {
		t.Fatalf("adopted=%d verified=%q", v.Adopted, v.Verified)
	}
	if v.Outages == 0 || v.DownMs == 0 {
		t.Fatalf("outages were not counted: %d× / %d ms", v.Outages, v.DownMs)
	}
	t.Logf("outages %d×, %d ms total, server %d MB", v.Outages, v.DownMs, ev.px.fromSrv.Load()>>20)
}

// Removing from the queue in the middle of resuming must not delete the file the user had there.
func TestRemoveAdoptedKeepsFile(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "film.mkv"), 30<<20)
	writeFile(t, filepath.Join(ev.ldir, "film.mkv"), data[:10<<20])
	e := ev.engine(settings(3, 1))
	defer e.Close()
	ev.px.rate.Store(2 << 20)
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("film.mkv")}, ev.ldir, false)
	waitFor(t, 30*time.Second, "resuming", func() bool { return item(e, 0).Done > 11<<20 })
	e.Remove([]string{item(e, 0).ID})
	waitFor(t, 10*time.Second, "removed", func() bool { return len(e.Snapshot()) == 0 })
	// restoring the original name runs right after removal (on Windows with retries)
	waitFor(t, 10*time.Second, "file restored", func() bool {
		_, err := os.Stat(filepath.Join(ev.ldir, "film.mkv"))
		return err == nil
	})
	got, err := os.ReadFile(filepath.Join(ev.ldir, "film.mkv"))
	if err != nil {
		t.Fatalf("the file disappeared: %v", err)
	}
	if len(got) < 10<<20 || !bytes.Equal(got, data[:len(got)]) {
		t.Fatalf("the restored file does not match (%d B)", len(got))
	}
	if _, err := os.Stat(filepath.Join(ev.ldir, "film.mkv.tenaxfer-part")); err == nil {
		t.Fatal(".tenaxfer-part left behind")
	}
	t.Logf("restored %d MB (originally 10 MB)", len(got)>>20)
}

// Uploads: a partial / complete file is on the server → resume / upload nothing.
func TestExistingUpload(t *testing.T) {
	ev := newEnv(t)
	src := filepath.Join(t.TempDir(), "Backup")
	os.MkdirAll(src, 0o755)
	full := randFile(t, filepath.Join(src, "complete.bin"), 5<<20)
	part := randFile(t, filepath.Join(src, "partial.bin"), 8<<20)
	writeFile(t, filepath.Join(ev.rdir, "Backup", "complete.bin"), full)
	writeFile(t, filepath.Join(ev.rdir, "Backup", "partial.bin"), part[:3<<20])
	e := ev.engine(settings(2, 2))
	defer e.Close()
	before := ev.px.toSrv.Load()
	res, err := e.EnqueueUpload(ev.sv.ID, []string{src}, filepath.ToSlash(ev.rdir))
	if err != nil {
		t.Fatal(err)
	}
	if res.Existing != 2 {
		t.Fatalf("%d existing, want 2", res.Existing)
	}
	waitDone(t, e, 60*time.Second)
	checkFile(t, filepath.Join(ev.rdir, "Backup", "complete.bin"), full)
	checkFile(t, filepath.Join(ev.rdir, "Backup", "partial.bin"), part)
	sent := ev.px.toSrv.Load() - before
	if sent > 6<<20 || sent < 5<<20 {
		t.Fatalf("%d B went to the server, want ≈ 5 MB (only the rest of the partial one)", sent)
	}
	if got := listNames(t, filepath.Join(ev.rdir, "Backup")); strings.Join(got, ",") != "complete.bin,partial.bin" {
		t.Fatalf("on the server: %v", got)
	}
}

// Pre-download check: data limit → a question (nothing queued), with force it gets queued.
func TestPrecheckDataLimit(t *testing.T) {
	ev := newEnv(t)
	randFile(t, filepath.Join(ev.rdir, "big.bin"), 3<<20)
	st := settings(1, 1)
	st.DataLimitMB = 2
	e := ev.engine(st)
	defer e.Close()
	r, err := e.EnqueueDownloadChecked(ev.sv.ID, []string{ev.rp("big.bin")}, ev.ldir, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Confirm || r.Added != 0 || !strings.Contains(r.Warn, "limit") || len(e.Snapshot()) != 0 {
		t.Fatalf("expected a question because of the limit, got %+v", r)
	}
	r, _ = e.EnqueueDownloadChecked(ev.sv.ID, []string{ev.rp("big.bin")}, ev.ldir, false, true)
	if r.Added != 1 {
		t.Fatalf("with force it should have queued: %+v", r)
	}
	// an existing file does not count towards the needed data
	e.Remove([]string{item(e, 0).ID})
	waitFor(t, 5*time.Second, "removed", func() bool { return len(e.Snapshot()) == 0 })
	b, _ := os.ReadFile(filepath.Join(ev.rdir, "big.bin"))
	writeFile(t, filepath.Join(ev.ldir, "big.bin"), b[:2<<20])
	r, _ = e.EnqueueDownloadChecked(ev.sv.ID, []string{ev.rp("big.bin")}, ev.ldir, false, false)
	if r.Need != 1<<20 || r.Confirm {
		t.Fatalf("the need should be 1 MB without a question: %+v", r)
	}
}

// "Start now" ignores the files-at-once limit; "Transfer again" transfers a finished file again.
func TestStartNowAndRedo(t *testing.T) {
	ev := newEnv(t)
	var paths []string
	for _, n := range []string{"a", "b", "c"} {
		randFile(t, filepath.Join(ev.rdir, n), 6<<20)
		paths = append(paths, ev.rp(n))
	}
	e := ev.engine(settings(1, 1))
	defer e.Close()
	ev.px.rate.Store(2 << 20)
	e.EnqueueDownload(ev.sv.ID, paths, ev.ldir, false)
	waitFor(t, 10*time.Second, "a running", func() bool { return byName(e)["a"].Status == StRunning })
	e.StartNow([]string{byName(e)["c"].ID})
	waitFor(t, 10*time.Second, "c running immediately", func() bool {
		m := byName(e)
		return m["c"].Status == StRunning && m["a"].Status == StRunning && m["b"].Status == StQueued
	})
	ev.px.rate.Store(0)
	waitDone(t, e, 60*time.Second)
	before := ev.px.fromSrv.Load()
	e.Redo([]string{byName(e)["b"].ID})
	waitDone(t, e, 30*time.Second)
	if d := ev.px.fromSrv.Load() - before; d < 6<<20 {
		t.Fatalf("Transfer again downloaded nothing (%d B)", d)
	}
}

// An outage exactly while the server computes the hash must not silently downgrade verification to "samples":
// the connection is re-established and SHA-256 computed again.
func TestHashSurvivesDropDuringExec(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "h.bin"), 6<<20)
	ev.srv.killExec.Store(3)
	e := ev.engine(settings(2, 1))
	defer e.Close()
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("h.bin")}, ev.ldir, false)
	waitDone(t, e, 60*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "h.bin"), data)
	if v := item(e, 0).Verified; v != "ok" {
		t.Fatalf("after an outage during verification verified=%q, want ok (SHA-256)", v)
	}
}

// The file on this PC cannot be resumed (different content / bigger) → per settings overwrite / keep / next to it.
func TestMismatchModes(t *testing.T) {
	for _, mode := range []string{"overwrite", "keep", "rename"} {
		t.Run(mode, func(t *testing.T) {
			ev := newEnv(t)
			ra := randFile(t, filepath.Join(ev.rdir, "a.bin"), 4<<20)
			rb := randFile(t, filepath.Join(ev.rdir, "b.bin"), 2<<20)
			la := randFile(t, filepath.Join(ev.ldir, "a.bin"), 4<<20) // same size, different content → the hash decides
			lb := randFile(t, filepath.Join(ev.ldir, "b.bin"), 3<<20) // bigger than on the server
			st := settings(2, 2)
			st.Mismatch = mode
			e := ev.engine(st)
			defer e.Close()
			e.EnqueueDownload(ev.sv.ID, []string{ev.rp("a.bin"), ev.rp("b.bin")}, ev.ldir, false)
			waitFor(t, 60*time.Second, "end", func() bool {
				for _, v := range e.Snapshot() {
					if v.Status != StDone && v.Status != StError {
						return false
					}
				}
				return true
			})
			want := map[string]Status{"overwrite": StDone, "keep": StError, "rename": StDone}[mode]
			for _, v := range e.Snapshot() {
				if v.Status != want {
					t.Fatalf("%s: status %s (%s), want %s", v.Name, v.Status, v.Error, want)
				}
			}
			switch mode {
			case "overwrite":
				checkFile(t, filepath.Join(ev.ldir, "a.bin"), ra)
				checkFile(t, filepath.Join(ev.ldir, "b.bin"), rb)
			case "keep":
				checkFile(t, filepath.Join(ev.ldir, "a.bin"), la)
				checkFile(t, filepath.Join(ev.ldir, "b.bin"), lb)
			case "rename":
				checkFile(t, filepath.Join(ev.ldir, "a.bin"), la)
				checkFile(t, filepath.Join(ev.ldir, "b.bin"), lb)
				checkFile(t, filepath.Join(ev.ldir, "a (1).bin"), ra)
				checkFile(t, filepath.Join(ev.ldir, "b (1).bin"), rb)
			}
			if m, _ := filepath.Glob(filepath.Join(ev.ldir, "*.tenaxfer-part")); len(m) > 0 {
				t.Fatalf("partial files left behind: %v", m)
			}
		})
	}
}

// Files already at the destination (complete or partial) come before entirely new ones.
func TestExistingGoFirst(t *testing.T) {
	ev := newEnv(t)
	os.MkdirAll(filepath.Join(ev.rdir, "Serial"), 0o755)
	names := []string{"a-new.mkv", "b-new.mkv", "c-partial.mkv", "d-new.mkv", "e-complete.mkv"}
	data := map[string][]byte{}
	for _, n := range names {
		data[n] = randFile(t, filepath.Join(ev.rdir, "Serial", n), 3<<20)
	}
	writeFile(t, filepath.Join(ev.ldir, "Serial", "c-partial.mkv"), data["c-partial.mkv"][:1<<20])
	writeFile(t, filepath.Join(ev.ldir, "Serial", "e-complete.mkv"), data["e-complete.mkv"])
	var mu sync.Mutex
	var order []string
	testOnStart = func(r string) { mu.Lock(); order = append(order, path.Base(r)); mu.Unlock() }
	defer func() { testOnStart = nil }()
	e := ev.engine(settings(1, 1))
	defer e.Close()
	if _, err := e.EnqueueDownload(ev.sv.ID, []string{ev.rp("Serial")}, ev.ldir, false); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e, 60*time.Second)
	mu.Lock()
	defer mu.Unlock()
	if len(order) < 2 || !strings.HasPrefix(order[0], "c-") && !strings.HasPrefix(order[0], "e-") ||
		!strings.HasPrefix(order[1], "c-") && !strings.HasPrefix(order[1], "e-") {
		t.Fatalf("start order %v – the existing ones should have gone first", order)
	}
	for _, n := range names {
		checkFile(t, filepath.Join(ev.ldir, "Serial", n), data[n])
	}
}
