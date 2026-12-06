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
	night := SchedRule{Days: []int{5}, From: "23:00", To: "06:00", Mode: "limit"} // pátek večer → sobota ráno
	cases := []struct {
		r    SchedRule
		t    string
		want bool
	}{
		{night, "2026-12-04 23:30", true},  // pátek
		{night, "2026-12-05 05:59", true},  // sobota ráno = pokračování pátečního okna
		{night, "2026-12-05 06:00", false}, // konec
		{night, "2026-12-05 23:30", false}, // sobota večer (není v Days)
		{SchedRule{From: "08:00", To: "17:00"}, "2026-12-07 12:00", true},
		{SchedRule{From: "08:00", To: "17:00"}, "2026-12-07 17:00", false},
		{SchedRule{From: "xx", To: "17:00"}, "2026-12-07 12:00", false},
	}
	for _, c := range cases {
		if got := c.r.Match(at(c.t)); got != c.want {
			t.Errorf("%+v @ %s: %v, čekám %v", c.r, c.t, got, c.want)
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
		t.Fatalf("plán vypnutý, ale limit %d", d)
	}
}

// Plán "pozastavit": rozjetý přenos se vrátí do fronty a po konci okna sám pokračuje.
func TestSchedulePauseAndResume(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "s.bin"), 16<<20)
	s := settings(2, 1)
	e := ev.engine(s)
	defer e.Close()
	ev.px.rate.Store(3 << 20)
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("s.bin")}, ev.ldir, false)
	waitFor(t, 20*time.Second, "rozjetí", func() bool { return item(e, 0).Done > 2<<20 })
	s.ScheduleOn = true
	s.Schedule = []SchedRule{{From: "00:00", To: "24:00", Mode: "pause"}}
	e.SetSettings(s)
	waitFor(t, 5*time.Second, "pozastaveno plánem", func() bool { return item(e, 0).Status == StQueued })
	d := item(e, 0).Done
	time.Sleep(1500 * time.Millisecond)
	if item(e, 0).Status != StQueued || item(e, 0).Done != d {
		t.Fatal("plán nepozastavil")
	}
	s.ScheduleOn = false
	e.SetSettings(s)
	waitDone(t, e, 60*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "s.bin"), data)
}

// Limit dat: po překročení Stop vše + událost; počítadlo počítá skutečné bajty na socketu.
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
		t.Fatal("limit dat nezareagoval")
	}
	waitFor(t, 5*time.Second, "zastaveno", func() bool { return item(e, 0).Status == StPaused })
	u := e.Usage()
	if len(u) == 0 || u[0].Today < 5<<20 {
		t.Fatalf("počítadlo: %+v", u)
	}
	// povolit a pokračovat → už znovu nezastaví
	e.OverrideDataLimit()
	e.ResumeAll()
	waitDone(t, e, 60*time.Second)
}

// Záložní rozhraní: hlavní neexistuje → po FallbackAfterSec jede přes záložní.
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
		t.Skip("loopback rozhraní nenalezeno")
	}
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "f.bin"), 2<<20)
	s := settings(1, 1)
	e := ev.engine(s)
	defer e.Close()
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("f.bin")}, ev.ldir, false)
	e.Pause(e.all(func(*Item) bool { return true }))
	s.Interface = "hotspot-neni"
	s.FallbackIface = lo
	s.FallbackAfterSec = 10 // minimum; test zkrátí přes failSince
	e.SetSettings(s)
	e.fb.mu.Lock()
	e.fb.failSince = time.Now().Add(-time.Minute)
	e.fb.mu.Unlock()
	e.ResumeAll()
	waitDone(t, e, 30*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "f.bin"), data)
	if !e.FallbackActive() {
		t.Fatal("záloha se nezapnula")
	}
}

// Synchronizace: přenese jen nové / změněné, nic nemaže; podruhé už nic.
func TestSyncPlan(t *testing.T) {
	ev := newEnv(t)
	os.MkdirAll(filepath.Join(ev.rdir, "s", "pod"), 0o755)
	a := randFile(t, filepath.Join(ev.rdir, "s", "a.bin"), 100<<10)
	b := randFile(t, filepath.Join(ev.rdir, "s", "pod", "b.bin"), 200<<10)
	dst := filepath.Join(ev.ldir, "zrcadlo")
	os.MkdirAll(dst, 0o755)
	os.WriteFile(filepath.Join(dst, "jen-lokalne.txt"), []byte("x"), 0o644)
	e := ev.engine(settings(2, 2))
	defer e.Close()
	p, err := e.PlanSync(ev.sv.ID, ev.rp("s"), dst, Download)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Files) != 2 {
		t.Fatalf("plán: %+v", p.Files)
	}
	e.RunSync(p)
	waitDone(t, e, 30*time.Second)
	checkFile(t, filepath.Join(dst, "a.bin"), a)
	checkFile(t, filepath.Join(dst, "pod", "b.bin"), b)
	if _, err := os.Stat(filepath.Join(dst, "jen-lokalne.txt")); err != nil {
		t.Fatal("synchronizace smazala lokální soubor")
	}
	p2, _ := e.PlanSync(ev.sv.ID, ev.rp("s"), dst, Download)
	if len(p2.Files) != 0 || p2.Same != 2 {
		t.Fatalf("podruhé má být vše stejné: %+v same=%d", p2.Files, p2.Same)
	}
	// změna na serveru → jen ten soubor
	a2 := randFile(t, filepath.Join(ev.rdir, "s", "a.bin"), 150<<10)
	p3, _ := e.PlanSync(ev.sv.ID, ev.rp("s"), dst, Download)
	if len(p3.Files) != 1 || p3.Files[0].Why != "jiná velikost" {
		t.Fatalf("změna: %+v", p3.Files)
	}
	e.RunSync(p3)
	waitDone(t, e, 30*time.Second)
	checkFile(t, filepath.Join(dst, "a.bin"), a2)
	// nahoru: nový lokální soubor
	os.WriteFile(filepath.Join(dst, "novy.txt"), []byte("ahoj"), 0o644)
	up, _ := e.PlanSync(ev.sv.ID, ev.rp("s"), dst, Upload)
	names := []string{}
	for _, f := range up.Files {
		names = append(names, filepath.Base(f.Local))
	}
	if strings.Join(names, ",") != "jen-lokalne.txt,novy.txt" {
		t.Fatalf("nahoru: %v", names)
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
		t.Fatalf("pořadí: %s", got)
	}
}

func TestRotLogCap(t *testing.T) {
	p := filepath.Join(t.TempDir(), "spojka.log")
	l, err := OpenRotLog(p, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40000; i++ {
		l.Printf("řádek %d %s", i, strings.Repeat("x", 60))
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
		t.Fatalf("log má %d B > 1 MB", total)
	}
	b, _ := os.ReadFile(p)
	if !strings.Contains(string(b), "řádek 39999") {
		t.Fatal("chybí nejnovější řádek")
	}
}

// Dvě složky ve frontě: druhá se nezačne stahovat, dokud není první hotová.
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
	st := settings(1, 3) // 1 segment, 3 soubory naráz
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
			t.Fatal("složka B běží, i když v A ještě čekají soubory")
		}
		if !aOpen && bWait && nAct > 0 && nAct < 3 {
			if lowSince.IsZero() { // místo volné, B čeká → musí se doplnit (tolerance < 1 tik plánovače)
				lowSince = time.Now()
			}
			if time.Since(lowSince) > 700*time.Millisecond {
				t.Fatalf("běží jen %d souborů ze 3, i když složka B čeká", nAct)
			}
		} else {
			lowSince = time.Time{}
		}
		sawB = sawB || bRun
		if all {
			if !sawB {
				t.Fatal("B nikdy neběžela?")
			}
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("nedoběhlo")
}

// Dlouhé ověřování hashe na serveru nesmí blokovat místo: zatímco se jeden soubor ověřuje,
// stahuje se plný počet dalších.
func TestVerifyDoesNotHoldSlot(t *testing.T) {
	ev := newEnv(t)
	var paths []string
	for i := 0; i < 4; i++ {
		n := fmt.Sprintf("v%d.bin", i)
		randFile(t, filepath.Join(ev.rdir, n), (1+3*i)<<20) // v0 malý → dojede první a ověřuje se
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
		t.Fatal("během ověřování se nestahoval plný počet souborů")
	}
}

func TestFreeSpace(t *testing.T) {
	ev := newEnv(t)
	e := ev.engine(settings(1, 1))
	defer e.Close()
	if n, ok := LocalFree(ev.ldir); !ok || n <= 0 {
		t.Fatalf("lokální volné místo: %d %v", n, ok)
	}
	n, ok := e.FreeSpace(ev.sv.ID, ev.rp(""))
	if !ok {
		if runtime.GOOS == "windows" { // sftp server na Windows statvfs neumí
			t.Skip("statvfs nepodporováno")
		}
		t.Fatal("volné místo na serveru nejde zjistit")
	}
	if want, _ := LocalFree(ev.rdir); n <= 0 || n > want*2 || n < want/2 {
		t.Fatalf("volno na serveru %d, čekal jsem ~%d", n, want)
	}
}

// "Close to tray": off on a fresh install; an existing install keeps what it ran with.
func TestCloseToTrayDefault(t *testing.T) {
	fresh := t.TempDir()
	e, err := New(fresh, NewMemSecrets())
	if err != nil {
		t.Fatal(err)
	}
	if e.Settings().CloseToTray {
		t.Fatal("nová instalace: zavírání do lišty má být vypnuté")
	}
	e.Close()

	old := t.TempDir() // older version: servers saved, settings never changed
	os.WriteFile(filepath.Join(old, "servers.json"), []byte("[]"), 0o600)
	e, err = New(old, NewMemSecrets())
	if err != nil {
		t.Fatal(err)
	}
	if !e.Settings().CloseToTray {
		t.Fatal("stávající instalace bez settings.json: má zůstat zapnuté")
	}
	e.Close()

	saved := t.TempDir() // explicitly saved value always wins
	os.WriteFile(filepath.Join(saved, "servers.json"), []byte("[]"), 0o600)
	os.WriteFile(filepath.Join(saved, "settings.json"), []byte(`{"closeToTray":false}`), 0o600)
	e, err = New(saved, NewMemSecrets())
	if err != nil {
		t.Fatal(err)
	}
	if e.Settings().CloseToTray {
		t.Fatal("uložené false se nesmí přepsat")
	}
	e.Close()
}
