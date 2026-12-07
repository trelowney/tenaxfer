package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestScheduleMatch(t *testing.T) {
	at := func(s string) time.Time { tm, _ := time.ParseInLocation("2006-01-02 15:04", s, time.Local); return tm }
	night := SchedRule{Days: []int{5}, From: "23:00", To: "06:00", Mode: "limit"} // Friday evening → Saturday morning
	cases := []struct {
		r    SchedRule
		t    string
		want bool
	}{
		{night, "2026-12-04 23:30", true},  // Friday
		{night, "2026-12-05 05:59", true},  // Saturday morning = continuation of the Friday window
		{night, "2026-12-05 06:00", false}, // end
		{night, "2026-12-05 23:30", false}, // Saturday evening (not in Days)
		{SchedRule{From: "08:00", To: "17:00"}, "2026-12-07 12:00", true},
		{SchedRule{From: "08:00", To: "17:00"}, "2026-12-07 17:00", false},
		{SchedRule{From: "xx", To: "17:00"}, "2026-12-07 12:00", false},
	}
	for _, c := range cases {
		if got := c.r.Match(at(c.t)); got != c.want {
			t.Errorf("%+v @ %s: %v, want %v", c.r, c.t, got, c.want)
		}
	}
	s := DefaultSettings()
	s.LimitDownKB = 100
	s.ScheduleOn = true
	s.Schedule = []SchedRule{{From: "00:00", To: "24:00", Mode: "limit", DownKB: 5000}}
	if d, _, p, _ := effective(s, time.Now()); d != 5000 || p {
		t.Fatalf("effective: %d %v", d, p)
	}
	s.ScheduleOn = false
	if d, _, _, _ := effective(s, time.Now()); d != 100 {
		t.Fatalf("schedule off, yet limit %d", d)
	}
}

// Schedule "pause": a running transfer goes back to the queue and continues by itself after the window.
func TestSchedulePauseAndResume(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "s.bin"), 16<<20)
	s := settings(2, 1)
	e := ev.engine(s)
	defer e.Close()
	ev.px.rate.Store(3 << 20)
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("s.bin")}, ev.ldir, false)
	waitFor(t, 20*time.Second, "start", func() bool { return item(e, 0).Done > 2<<20 })
	s.ScheduleOn = true
	s.Schedule = []SchedRule{{From: "00:00", To: "24:00", Mode: "pause"}}
	e.SetSettings(s)
	waitFor(t, 5*time.Second, "paused by schedule", func() bool { return item(e, 0).Status == StQueued })
	d := item(e, 0).Done
	time.Sleep(1500 * time.Millisecond)
	if item(e, 0).Status != StQueued || item(e, 0).Done != d {
		t.Fatal("the schedule did not pause")
	}
	s.ScheduleOn = false
	e.SetSettings(s)
	waitDone(t, e, 60*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "s.bin"), data)
}

// Data limit: when exceeded, Stop all + an event; the counter counts real bytes on the socket.
func TestDataLimitStops(t *testing.T) {
	ev := newEnv(t)
	randFile(t, filepath.Join(ev.rdir, "d.bin"), 24<<20)
	s := settings(2, 1)
	s.DataLimitMB = 5
	s.DataLimitPeriod = "day"
	s.DataLimitAction = "stop"
	e := ev.engine(s)
	defer e.Close()
	got := make(chan string, 4)
	e.OnEvent = func(k, m string) {
		if k == "datalimit" {
			got <- m
		}
	}
	ev.px.rate.Store(4 << 20)
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("d.bin")}, ev.ldir, false)
	select {
	case m := <-got:
		t.Log(m)
	case <-time.After(30 * time.Second):
		t.Fatal("the data limit did not react")
	}
	waitFor(t, 5*time.Second, "stopped", func() bool { return item(e, 0).Status == StPaused })
	u := e.Usage()
	if len(u) == 0 || u[0].Today < 5<<20 {
		t.Fatalf("counter: %+v", u)
	}
	// allow and continue → does not stop again
	e.OverrideDataLimit()
	e.ResumeAll()
	waitDone(t, e, 60*time.Second)
}

// Fallback interface: the main one does not exist → after FallbackAfterSec it uses the fallback.
func TestFallbackInterface(t *testing.T) {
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
	data := randFile(t, filepath.Join(ev.rdir, "f.bin"), 2<<20)
	s := settings(1, 1)
	e := ev.engine(s)
	defer e.Close()
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("f.bin")}, ev.ldir, false)
	e.Pause(e.all(func(*Item) bool { return true }))
	s.Interface = "no-hotspot"
	s.FallbackIface = lo
	s.FallbackAfterSec = 10 // minimum; the test shortens it via failSince
	e.SetSettings(s)
	e.fb.mu.Lock()
	e.fb.failSince = time.Now().Add(-time.Minute)
	e.fb.mu.Unlock()
	e.ResumeAll()
	waitDone(t, e, 30*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "f.bin"), data)
	if !e.FallbackActive() {
		t.Fatal("the fallback did not engage")
	}
}

// Synchronization: transfers only new / changed files, deletes nothing; the second time nothing.
func TestSyncPlan(t *testing.T) {
	ev := newEnv(t)
	os.MkdirAll(filepath.Join(ev.rdir, "s", "pod"), 0o755)
	a := randFile(t, filepath.Join(ev.rdir, "s", "a.bin"), 100<<10)
	b := randFile(t, filepath.Join(ev.rdir, "s", "pod", "b.bin"), 200<<10)
	dst := filepath.Join(ev.ldir, "mirror")
	os.MkdirAll(dst, 0o755)
	os.WriteFile(filepath.Join(dst, "local-only.txt"), []byte("x"), 0o644)
	e := ev.engine(settings(2, 2))
	defer e.Close()
	p, err := e.PlanSync(ev.sv.ID, ev.rp("s"), dst, Download)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Files) != 2 {
		t.Fatalf("plan: %+v", p.Files)
	}
	e.RunSync(p)
	waitDone(t, e, 30*time.Second)
	checkFile(t, filepath.Join(dst, "a.bin"), a)
	checkFile(t, filepath.Join(dst, "pod", "b.bin"), b)
	if _, err := os.Stat(filepath.Join(dst, "local-only.txt")); err != nil {
		t.Fatal("synchronization deleted a local file")
	}
	p2, _ := e.PlanSync(ev.sv.ID, ev.rp("s"), dst, Download)
	if len(p2.Files) != 0 || p2.Same != 2 {
		t.Fatalf("the second time everything must be the same: %+v same=%d", p2.Files, p2.Same)
	}
	// a change on the server → only that file
	a2 := randFile(t, filepath.Join(ev.rdir, "s", "a.bin"), 150<<10)
	p3, _ := e.PlanSync(ev.sv.ID, ev.rp("s"), dst, Download)
	if len(p3.Files) != 1 || p3.Files[0].Why != "different size" {
		t.Fatalf("change: %+v", p3.Files)
	}
	e.RunSync(p3)
	waitDone(t, e, 30*time.Second)
	checkFile(t, filepath.Join(dst, "a.bin"), a2)
	// upwards: a new local file
	os.WriteFile(filepath.Join(dst, "new.txt"), []byte("data"), 0o644)
	up, _ := e.PlanSync(ev.sv.ID, ev.rp("s"), dst, Upload)
	names := []string{}
	for _, f := range up.Files {
		names = append(names, filepath.Base(f.Local))
	}
	if strings.Join(names, ",") != "local-only.txt,new.txt" {
		t.Fatalf("upload: %v", names)
	}
}

func TestMoveQueue(t *testing.T) {
	ev := newEnv(t)
	var paths []string
	for i := 0; i < 4; i++ {
		randFile(t, filepath.Join(ev.rdir, fmt.Sprintf("q%d", i)), 1024)
		paths = append(paths, ev.rp(fmt.Sprintf("q%d", i)))
	}
	e := ev.engine(settings(1, 1))
	defer e.Close()
	e.Pause(e.all(func(*Item) bool { return true }))
	s := e.Settings()
	s.ScheduleOn, s.Schedule = true, []SchedRule{{From: "00:00", To: "24:00", Mode: "pause"}}
	e.SetSettings(s)
	e.EnqueueDownload(ev.sv.ID, paths, ev.ldir, false)
	order := func() string {
		var n []string
		for _, v := range e.Snapshot() {
			n = append(n, v.Name)
		}
		return strings.Join(n, ",")
	}
	id := func(i int) string { return e.Snapshot()[i].ID }
	e.Move([]string{id(3)}, "top")
	e.Move([]string{id(3)}, "up")
	e.Move([]string{id(0)}, "bottom")
	if got := order(); got != "q0,q2,q1,q3" {
		t.Fatalf("order: %s", got)
	}
	// dragged with the mouse: onto a row (before / after it), several at once, onto itself = nothing
	e.Move([]string{id(3)}, "before:"+id(0)) // q3 to the top
	if got := order(); got != "q3,q0,q2,q1" {
		t.Fatalf("before: %s", got)
	}
	e.Move([]string{id(0), id(1)}, "after:"+id(3)) // q3,q0 below q1
	if got := order(); got != "q2,q1,q3,q0" {
		t.Fatalf("after, two rows: %s", got)
	}
	e.Move([]string{id(1)}, "before:"+id(1))
	e.Move([]string{id(1)}, "after:nonexistent")
	e.Move([]string{id(1)}, "bogus")
	if got := order(); got != "q2,q1,q3,q0" {
		t.Fatalf("a drop onto itself / unknown row changed the order: %s", got)
	}
}

func TestRotLogCap(t *testing.T) {
	p := filepath.Join(t.TempDir(), "app.log")
	l, err := OpenRotLog(p, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40000; i++ {
		l.Printf("line %d %s", i, strings.Repeat("x", 60))
	}
	l.Close()
	var total int64
	for _, f := range []string{p, p + ".1"} {
		fi, err := os.Stat(f)
		if err != nil {
			t.Fatal(err)
		}
		total += fi.Size()
	}
	if total > 1<<20 {
		t.Fatalf("the log has %d B > 1 MB", total)
	}
	b, _ := os.ReadFile(p)
	if !strings.Contains(string(b), "line 39999") {
		t.Fatal("the newest line is missing")
	}
}

// Two folders in the queue: the second does not start until the first is done.
func TestFoldersOneByOne(t *testing.T) {
	ev := newEnv(t)
	var paths []string
	for _, d := range []string{"A", "B"} {
		os.MkdirAll(filepath.Join(ev.rdir, d), 0o755)
		for i := 0; i < 4; i++ {
			randFile(t, filepath.Join(ev.rdir, d, fmt.Sprintf("f%d", i)), 3<<20)
		}
		paths = append(paths, ev.rp(d))
	}
	st := settings(1, 3) // 1 segment, 3 files at once
	st.LimitDownKB = 8 << 10
	e := ev.engine(st)
	defer e.Close()
	if _, err := e.EnqueueDownload(ev.sv.ID, paths, ev.ldir, false); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(60 * time.Second)
	sawB := false
	var lowSince time.Time
	for time.Now().Before(deadline) {
		aOpen, bRun, all, bWait, nAct := false, false, true, false, 0
		for _, v := range e.Snapshot() {
			if v.Status != StDone {
				all = false
			}
			active := v.Status == StRunning || v.Status == StRetrying || v.Status == StVerifying
			if v.Group == "A" && v.Status == StQueued {
				aOpen = true
			}
			if active {
				nAct++
			}
			if v.Group == "B" && v.Status == StQueued {
				bWait = true
			}
			if v.Group == "B" && active {
				bRun = true
			}
		}
		if aOpen && bRun {
			t.Fatal("folder B runs although A still has waiting files")
		}
		if !aOpen && bWait && nAct > 0 && nAct < 3 {
			if lowSince.IsZero() { // a free slot and B waits → it must be filled (tolerance < 1 scheduler tick)
				lowSince = time.Now()
			}
			if time.Since(lowSince) > 700*time.Millisecond {
				t.Fatalf("only %d of 3 files run although folder B waits", nAct)
			}
		} else {
			lowSince = time.Time{}
		}
		sawB = sawB || bRun
		if all {
			if !sawB {
				t.Fatal("B never ran?")
			}
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("did not finish")
}

// A long hash verification on the server must not block a slot: while one file is verified,
// the full number of others downloads.
func TestVerifyDoesNotHoldSlot(t *testing.T) {
	ev := newEnv(t)
	var paths []string
	for i := 0; i < 4; i++ {
		n := fmt.Sprintf("v%d.bin", i)
		randFile(t, filepath.Join(ev.rdir, n), (1+3*i)<<20) // v0 small → finishes first and gets verified
		paths = append(paths, ev.rp(n))
	}
	ev.srv.hashDelay.Store(int64(4 * time.Second))
	st := settings(1, 2)
	st.LimitDownKB = 2 << 10
	e := ev.engine(st)
	defer e.Close()
	e.EnqueueDownload(ev.sv.ID, paths, ev.ldir, false)
	ok := false
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) && !ok {
		ver, run := 0, 0
		for _, v := range e.Snapshot() {
			switch v.Status {
			case StVerifying:
				ver++
			case StRunning, StRetrying:
				run++
			}
		}
		if ver >= 1 && run >= 2 {
			ok = true
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !ok {
		t.Fatal("the full number of files did not download during verification")
	}
}

func TestFreeSpace(t *testing.T) {
	ev := newEnv(t)
	e := ev.engine(settings(1, 1))
	defer e.Close()
	if n, ok := LocalFree(ev.ldir); !ok || n <= 0 {
		t.Fatalf("local free space: %d %v", n, ok)
	}
	n, ok := e.FreeSpace(ev.sv.ID, ev.rp(""))
	if !ok {
		if runtime.GOOS == "windows" { // the sftp server on Windows has no statvfs
			t.Skip("statvfs not supported")
		}
		t.Fatal("free space on the server cannot be determined")
	}
	if want, _ := LocalFree(ev.rdir); n <= 0 || n > want*2 || n < want/2 {
		t.Fatalf("free on the server %d, want ~%d", n, want)
	}
}

// "Close to tray": off on a fresh install; an existing install keeps what it ran with.
func TestCloseToTrayDefault(t *testing.T) {
	fresh := t.TempDir()
	e, err := New(fresh, NewMemSecrets())
	if err != nil {
		t.Fatal(err)
	}
	if e.Settings().CloseToTray || e.Settings().Lang != "en" || e.Settings().Theme != "" {
		t.Fatalf("fresh install: %+v", e.Settings())
	}
	// the fresh install gets servers and a queue but the user never changes a setting →
	// the next start must still be a fresh install, not an old Czech / dark / tray one
	os.WriteFile(filepath.Join(fresh, "servers.json"), []byte("[]"), 0o600)
	e.Close()
	e, err = New(fresh, NewMemSecrets())
	if err != nil {
		t.Fatal(err)
	}
	if e.Settings().CloseToTray || e.Settings().Lang != "en" || e.Settings().Theme != "" {
		t.Fatalf("fresh install, second start: %+v", e.Settings())
	}
	e.Close()

	old := t.TempDir() // older version: servers saved, settings never changed
	os.WriteFile(filepath.Join(old, "servers.json"), []byte("[]"), 0o600)
	e, err = New(old, NewMemSecrets())
	if err != nil {
		t.Fatal(err)
	}
	if !e.Settings().CloseToTray || e.Settings().Lang != "cs" || e.Settings().Theme != "dark" {
		t.Fatal("existing install without settings.json: close to tray on, Czech, dark")
	}
	e.Close()

	saved := t.TempDir() // explicitly saved value always wins
	os.WriteFile(filepath.Join(saved, "servers.json"), []byte("[]"), 0o600)
	os.WriteFile(filepath.Join(saved, "settings.json"), []byte(`{"closeToTray":false}`), 0o600)
	e, err = New(saved, NewMemSecrets())
	if err != nil {
		t.Fatal(err)
	}
	if e.Settings().CloseToTray || e.Settings().Lang != "cs" || e.Settings().Theme != "dark" {
		t.Fatal("a saved false must not be overwritten; settings.json without lang/theme = Czech, dark version")
	}
	e.Close()
	os.WriteFile(filepath.Join(saved, "settings.json"), []byte(`{"lang":"en","theme":""}`), 0o600)
	e, _ = New(saved, NewMemSecrets())
	if e.Settings().Lang != "en" || e.Settings().Theme != "" {
		t.Fatal("a saved English / follow-Windows must not be overwritten")
	}
	e.Close()
}
