package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// par2 for the tests: the real par2cmdline-turbo (on Windows the one built into Tenaxfer). CI sets
// TENAXFER_REQUIRE_PAR2 so a missing tool fails instead of skipping.
func testPar2(t *testing.T) string {
	t.Helper()
	e, err := New(t.TempDir(), NewMemSecrets())
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	p, err := e.par2Path()
	if err != nil {
		if os.Getenv("TENAXFER_REQUIRE_PAR2") != "" {
			t.Fatalf("par2: %v", err)
		}
		t.Skipf("par2 not available: %v", err)
	}
	return p
}

// release: data files + their .par2 set (index + volumes), as posted. names = the names the data is
// posted under (obfuscation); the .par2 knows the real ones.
func release(t *testing.T, exe string, data []nzbTestFile, recoveryPct, vols int, names []string) []nzbTestFile {
	t.Helper()
	dir := t.TempDir()
	args := []string{"c", "-q", "-q", "-s65536", "-r" + itoa(recoveryPct), "-n" + itoa(vols), filepath.Join(dir, "Test.Release.par2")}
	for _, f := range data {
		os.WriteFile(filepath.Join(dir, f.name), f.data, 0o644)
		args = append(args, filepath.Join(dir, f.name))
	}
	c := exec.Command(exe, args...)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("par2 create: %v %s", err, out)
	}
	var out []nzbTestFile
	ents, _ := os.ReadDir(dir)
	for _, de := range ents {
		if strings.HasSuffix(de.Name(), ".par2") {
			b, _ := os.ReadFile(filepath.Join(dir, de.Name()))
			out = append(out, nzbTestFile{de.Name(), b})
		}
	}
	for i, f := range data {
		n := f.name
		if names != nil {
			n = names[i]
		}
		out = append(out, nzbTestFile{n, f.data})
	}
	return out
}

func indexOf(files []nzbTestFile, name string) int {
	for i, f := range files {
		if f.name == name {
			return i
		}
	}
	return -1
}

func par2Left(t *testing.T, ev *newsEnv) []string {
	ents, _ := os.ReadDir(filepath.Dir(ev.out("x")))
	var l []string
	for _, de := range ents {
		if n := de.Name(); strings.HasSuffix(strings.ToLower(n), ".par2") || strings.HasSuffix(n, ".1") || strings.HasSuffix(n, partExt) {
			l = append(l, n)
		}
	}
	return l
}

func idxItem(t *testing.T, e *Engine) ItemView {
	for _, v := range e.Snapshot() {
		if v.NzbIdx {
			return v
		}
	}
	t.Fatal("no index item")
	return ItemView{}
}

// Everything is fine: the recovery volumes are never downloaded, the .par2 files are deleted.
func TestPar2AllCorrect(t *testing.T) {
	exe := testPar2(t)
	ev := newNewsEnv(t, 1)
	a, b := rnd(900<<10), rnd(400<<10)
	files := release(t, exe, []nzbTestFile{{"a.bin", a}, {"b.bin", b}}, 20, 3, nil)
	nzb := post(t, ev.in, files, 100<<10, ev.news, nil, nil)
	e := ev.engine(settings(2, 2))
	defer e.Close()
	if _, err := e.EnqueueNZB("", nzb, ev.ldir, true); err != nil {
		t.Fatal(err)
	}
	waitSettled(t, e, 60*time.Second)
	checkFile(t, ev.out("a.bin"), a)
	checkFile(t, ev.out("b.bin"), b)
	ix := idxItem(t, e)
	if ix.Par2 != "ok" || ix.Verified != "par2" || !strings.Contains(ix.Note, "not needed") {
		for _, v := range e.Snapshot() { // what happened to each file (a rare CI failure)
			t.Logf("%s: %s attempts %d restarts %d err %q note %q", v.Remote, v.Status, v.Attempts, v.Restarts, v.Error, v.Note)
		}
		t.Fatalf("index: par2 %q verified %q note %q", ix.Par2, ix.Verified, ix.Note)
	}
	for _, v := range e.Snapshot() {
		if strings.Contains(v.Remote, ".vol") {
			t.Fatalf("recovery volume still in the queue: %s %s", v.Remote, v.Status)
		}
	}
	// only the index + data articles: 1 + 9 + 4
	if n := ev.news[0].served.Load(); n > 14 {
		t.Fatalf("%d articles downloaded – recovery volumes were fetched for nothing", n)
	}
	if l := par2Left(t, ev); len(l) > 0 {
		t.Fatalf("left behind: %v", l)
	}
}

// Articles missing on every server: just enough recovery volumes are downloaded, the file is repaired
// under its own name, nothing extra stays on disk.
func TestPar2RepairsMissing(t *testing.T) {
	exe := testPar2(t)
	ev := newNewsEnv(t, 2)
	a, b := rnd(1500<<10), rnd(600<<10)
	files := release(t, exe, []nzbTestFile{{"a.bin", a}, {"b.bin", b}}, 30, 4, nil)
	ia := indexOf(files, "a.bin")
	nzb := post(t, ev.in, files, 128<<10, ev.news, func(_, f, p int) bool { return f == ia && p == 3 }, // missing everywhere
		func(s, f, p int) bool { return s == 0 && f == ia && p == 5 }) // damaged on the 1st, fine on the 2nd
	e := ev.engine(settings(2, 2))
	defer e.Close()
	e.EnqueueNZB("", nzb, ev.ldir, true)
	waitSettled(t, e, 60*time.Second)
	checkFile(t, ev.out("a.bin"), a)
	checkFile(t, ev.out("b.bin"), b)
	for _, v := range e.Snapshot() {
		if v.Remote == "Test Release/a.bin" && (v.Status != StDone || v.Missing != 0 || v.Verified != "par2" || !strings.Contains(v.Note, "repaired")) {
			t.Fatalf("a.bin: %s missing %d verified %q note %q", v.Status, v.Missing, v.Verified, v.Note)
		}
	}
	ix := idxItem(t, e)
	if ix.Par2 != "ok" || !strings.Contains(ix.Note, "1 damaged") {
		t.Fatalf("index: %q %q", ix.Par2, ix.Note)
	}
	if l := par2Left(t, ev); len(l) > 0 {
		t.Fatalf("left behind: %v", l)
	}
}

// A whole file missing (an error on its own) is recreated from the recovery data.
func TestPar2WholeFileMissing(t *testing.T) {
	exe := testPar2(t)
	ev := newNewsEnv(t, 1)
	a, b := rnd(1200<<10), rnd(150<<10)
	files := release(t, exe, []nzbTestFile{{"a.bin", a}, {"b.bin", b}}, 25, 3, nil)
	ib := indexOf(files, "b.bin")
	nzb := post(t, ev.in, files, 64<<10, ev.news, func(_, f, _ int) bool { return f == ib }, nil)
	e := ev.engine(settings(2, 2))
	defer e.Close()
	e.EnqueueNZB("", nzb, ev.ldir, true)
	waitSettled(t, e, 60*time.Second)
	checkFile(t, ev.out("b.bin"), b)
	for _, v := range e.Snapshot() {
		if v.Status != StDone {
			t.Fatalf("%s: %s %s", v.Remote, v.Status, v.Error)
		}
	}
}

// Obfuscated release: posted under random names, the files end up under their real names (from the .par2).
func TestPar2Obfuscated(t *testing.T) {
	exe := testPar2(t)
	ev := newNewsEnv(t, 1)
	a, b := rnd(500<<10), rnd(300<<10)
	files := release(t, exe, []nzbTestFile{{"Movie.part1.rar", a}, {"Movie.part2.rar", b}}, 30, 2, []string{"q8x7f3k2", "zz91kd0a"})
	nzb := post(t, ev.in, files, 100<<10, ev.news, nil, nil)
	e := ev.engine(settings(2, 2))
	defer e.Close()
	e.EnqueueNZB("", nzb, ev.ldir, true)
	waitSettled(t, e, 60*time.Second)
	checkFile(t, ev.out("Movie.part1.rar"), a)
	checkFile(t, ev.out("Movie.part2.rar"), b)
	for _, n := range []string{"q8x7f3k2", "zz91kd0a"} {
		if _, err := os.Stat(ev.out(n)); err == nil {
			t.Fatalf("%s still there", n)
		}
	}
	found := 0
	for _, v := range e.Snapshot() {
		if strings.HasSuffix(v.Local, ".rar") && strings.Contains(v.Note, "real name") {
			found++
		}
	}
	if found != 2 {
		t.Fatalf("%d items point at the real names", found)
	}
}

// More missing than all recovery volumes together → given up without downloading them.
func TestPar2CannotRepair(t *testing.T) {
	exe := testPar2(t)
	ev := newNewsEnv(t, 1)
	a := rnd(1500 << 10)
	files := release(t, exe, []nzbTestFile{{"a.bin", a}}, 10, 2, nil)
	ia := indexOf(files, "a.bin")
	nzb := post(t, ev.in, files, 64<<10, ev.news, func(_, f, p int) bool { return f == ia && p >= 3 && p <= 8 }, nil)
	s := settings(2, 2)
	s.NzbKeepHopeless = true // not the size estimate – par2's own answer
	e := ev.engine(s)
	defer e.Close()
	e.EnqueueNZB("", nzb, ev.ldir, true)
	waitSettled(t, e, 60*time.Second)
	ix := idxItem(t, e)
	if ix.Par2 != "fail" || !strings.Contains(ix.Note, "cannot be repaired") {
		t.Fatalf("index: %q %q", ix.Par2, ix.Note)
	}
	before := ev.news[0].served.Load()
	for _, v := range e.Snapshot() {
		if strings.Contains(v.Remote, ".vol") && v.Status != StError {
			t.Fatalf("%s: %s", v.Remote, v.Status)
		}
	}
	if n := ev.news[0].served.Load(); n != before {
		t.Fatal("recovery volumes downloaded")
	}
}

// Closing the app during the check / repair: on the next start it runs again and finishes.
func TestPar2RestartDuringRepair(t *testing.T) {
	exe := testPar2(t)
	ev := newNewsEnv(t, 1)
	a := rnd(1200 << 10)
	files := release(t, exe, []nzbTestFile{{"a.bin", a}}, 30, 3, nil)
	ia := indexOf(files, "a.bin")
	nzb := post(t, ev.in, files, 64<<10, ev.news, func(_, f, p int) bool { return f == ia && p == 4 }, nil)
	stopped := make(chan struct{})
	n := 0
	testOnPost = func(e *Engine) {
		if n++; n == 2 { // the 2nd run = the repair after the recovery volume came
			e.cancel()
			close(stopped)
		}
	}
	defer func() { testOnPost = nil }()
	e := ev.engine(settings(2, 2))
	e.EnqueueNZB("", nzb, ev.ldir, true)
	select {
	case <-stopped:
	case <-time.After(60 * time.Second):
		t.Fatal("the repair did not start")
	}
	e.Close()
	testOnPost = nil
	e = ev.engine(settings(2, 2))
	defer e.Close()
	waitFor(t, 60*time.Second, "repaired after restart", func() bool { return idxItem(t, e).Par2 == "ok" })
	checkFile(t, ev.out("a.bin"), a)
}

// The setting off: everything is downloaded as posted, nothing is checked or deleted.
func TestPar2Off(t *testing.T) {
	exe := testPar2(t)
	ev := newNewsEnv(t, 1)
	a := rnd(300 << 10)
	files := release(t, exe, []nzbTestFile{{"a.bin", a}}, 40, 2, nil)
	nzb := post(t, ev.in, files, 64<<10, ev.news, nil, nil)
	s := settings(2, 2)
	s.NzbNoRepair = true
	e := ev.engine(s)
	defer e.Close()
	e.EnqueueNZB("", nzb, ev.ldir, true)
	waitSettled(t, e, 60*time.Second)
	if l := par2Left(t, ev); len(l) != 3 {
		t.Fatalf("expected the 3 .par2 files as downloaded: %v", l)
	}
	for _, v := range e.Snapshot() {
		if v.Status != StDone || v.Par2 != "" {
			t.Fatalf("%s: %s %q", v.Remote, v.Status, v.Par2)
		}
	}
}

// The order from Settings: 3rd server first, then the 1st; the 2nd is never used for .nzb.
func TestNZBServerOrder(t *testing.T) {
	ev := newNewsEnv(t, 3)
	a := rnd(400 << 10)
	nzb := post(t, ev.in, []nzbTestFile{{"a.bin", a}}, 100<<10, ev.news, func(s, _, p int) bool { return s == 2 && p == 2 }, nil)
	s := settings(2, 2)
	e := ev.engine(s)
	s.NzbServers = []string{ev.ids[2], ev.ids[0]}
	if _, err := e.SetSettings(s); err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if _, err := e.EnqueueNZB(ev.ids[1], nzb, ev.ldir, true); err != nil { // the one chosen at the top does not matter
		t.Fatal(err)
	}
	waitSettled(t, e, 30*time.Second)
	checkFile(t, ev.out("a.bin"), a)
	s3, s1, s2 := ev.news[2].served.Load(), ev.news[0].served.Load(), ev.news[1].served.Load()
	if s3 != 3 || s1 != 1 || s2 != 0 || ev.px[1].accepted.Load() != 0 {
		t.Fatalf("articles: 3rd %d, 1st %d, 2nd %d (connections to the 2nd: %d)", s3, s1, s2, ev.px[1].accepted.Load())
	}
}

// The index .par2 is missing on the servers: a recovery volume takes its place, the check / repair still runs.
func TestPar2IndexMissing(t *testing.T) {
	exe := testPar2(t)
	ev := newNewsEnv(t, 1)
	a := rnd(1000 << 10)
	files := release(t, exe, []nzbTestFile{{"a.bin", a}}, 30, 3, nil)
	ii, ia := indexOf(files, "Test.Release.par2"), indexOf(files, "a.bin")
	nzb := post(t, ev.in, files, 64<<10, ev.news, func(_, f, p int) bool { return f == ii || (f == ia && p == 2) }, nil)
	e := ev.engine(settings(2, 2))
	defer e.Close()
	e.EnqueueNZB("", nzb, ev.ldir, true)
	waitFor(t, 60*time.Second, "repaired", func() bool {
		for _, v := range e.Snapshot() {
			if v.NzbIdx && v.Par2 != "" {
				return true
			}
		}
		return false
	})
	waitSettled(t, e, 30*time.Second)
	checkFile(t, ev.out("a.bin"), a)
	if ix := idxItem(t, e); ix.Par2 != "ok" || !strings.Contains(ix.Remote, ".vol") {
		t.Fatalf("index %s: %q %q", ix.Remote, ix.Par2, ix.Note)
	}
	if l := par2Left(t, ev); len(l) > 0 {
		t.Fatalf("left behind: %v", l)
	}
}

// A release missing far more than it can repair is given up DURING the download, not after the whole file.
func TestNZBGivesUpEarly(t *testing.T) {
	ev := newNewsEnv(t, 1)
	a := rnd(8 << 20)
	files := []nzbTestFile{{"r.par2", rnd(2 << 10)}, {"r.bin", a}, {"r.vol00+01.par2", rnd(200 << 10)}}
	nzb := post(t, ev.in, files, 64<<10, ev.news, func(_, f, p int) bool { return f == 1 && p%2 == 0 }, nil) // every 2nd missing
	s := settings(1, 1)
	s.NzbNoRepair = true
	e := ev.engine(s)
	defer e.Close()
	e.EnqueueNZB("", nzb, ev.ldir, true)
	waitSettled(t, e, 30*time.Second)
	for _, v := range e.Snapshot() {
		if v.Remote == "Test Release/r.bin" && (v.Status != StError || !strings.Contains(v.Error, "cannot be repaired")) {
			t.Fatalf("r.bin: %s %q", v.Status, v.Error)
		}
	}
	if n := ev.news[0].served.Load(); n > 1+40 { // 128 articles in r.bin, 64 of them there
		t.Fatalf("%d articles downloaded before giving up", n)
	}
	if _, err := os.Stat(ev.out("r.bin") + partExt); err == nil {
		// the partial data stays (Remove cleans it); only an EMPTY part file is never left
	}
}

// A file none of whose articles exist leaves no empty partial file behind.
func TestNZBAllMissingNoLeftover(t *testing.T) {
	ev := newNewsEnv(t, 1)
	nzb := post(t, ev.in, []nzbTestFile{{"gone.bin", rnd(100 << 10)}}, 64<<10, ev.news, func(_, _, _ int) bool { return true }, nil)
	e := ev.engine(settings(1, 1))
	defer e.Close()
	e.EnqueueNZB("", nzb, ev.ldir, true)
	waitSettled(t, e, 30*time.Second)
	if _, err := os.Stat(ev.out("gone.bin") + partExt); err == nil {
		t.Fatal("empty partial file left behind")
	}
}

// Files that are not part of the release (already in the folder) are never touched by the repair.
func TestPar2LeavesOtherFilesAlone(t *testing.T) {
	exe := testPar2(t)
	ev := newNewsEnv(t, 1)
	a := rnd(600 << 10)
	files := release(t, exe, []nzbTestFile{{"a.bin", a}}, 30, 2, nil)
	ia := indexOf(files, "a.bin")
	// someone else's par2 set and a copy of a.bin under another name, in the same folder beforehand
	other := release(t, exe, []nzbTestFile{{"mine.txt", rnd(100 << 10)}}, 20, 1, nil)
	os.MkdirAll(filepath.Dir(ev.out("x")), 0o755)
	for _, f := range other {
		os.WriteFile(ev.out("own-"+f.name), f.data, 0o644)
	}
	os.WriteFile(ev.out("copy-of-a"), a, 0o644)
	nzb := post(t, ev.in, files, 64<<10, ev.news, func(_, f, p int) bool { return f == ia && p == 3 }, nil)
	e := ev.engine(settings(2, 2))
	defer e.Close()
	e.EnqueueNZB("", nzb, ev.ldir, true)
	waitFor(t, 60*time.Second, "repaired", func() bool { return idxItem(t, e).Par2 == "ok" })
	checkFile(t, ev.out("a.bin"), a)
	checkFile(t, ev.out("copy-of-a"), a)
	for _, f := range other {
		checkFile(t, ev.out("own-"+f.name), f.data)
	}
}

// Between the last finished file and the .par2 check there is no moment in which the release looks done:
// "Clear finished" right then must not take the index away (found by CI on Windows).
func TestPar2NoGapBeforeCheck(t *testing.T) {
	exe := testPar2(t)
	ev := newNewsEnv(t, 1)
	a := rnd(600 << 10)
	files := release(t, exe, []nzbTestFile{{"a.bin", a}}, 30, 2, nil)
	nzb := post(t, ev.in, files, 64<<10, ev.news, nil, nil)
	started, goOn := make(chan struct{}), make(chan struct{})
	var first sync.Once // the check can run again later (after "Clear finished") – only the first one is held
	testOnPost = func(*Engine) { first.Do(func() { close(started); <-goOn }) }
	var once sync.Once
	release := func() { once.Do(func() { close(goOn) }) }
	defer func() { testOnPost = nil }()
	e := ev.engine(settings(2, 2))
	defer e.Close()
	defer release() // runs before Close: also on a failure the check must never stay blocked (Close waits for it)
	e.EnqueueNZB("", nzb, ev.ldir, true)
	select {
	case <-started:
	case <-time.After(30 * time.Second):
		t.Fatal("no check")
	}
	if ix := idxItem(t, e); ix.Status != StRepairing {
		t.Fatalf("index during the gap: %s", ix.Status)
	}
	e.ClearDone()
	release()
	waitFor(t, 30*time.Second, "checked", func() bool { return idxItem(t, e).Par2 == "ok" })
	checkFile(t, ev.out("a.bin"), a)
}
