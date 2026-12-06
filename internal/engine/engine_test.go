package engine

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Testy NAVAZOVÁNÍ – to je hlavní účel aplikace. Síť rozbíjí proxy: zabíjí spojení,
// dělá "hotspot ticho" (data netečou, TCP nespadne), zpomaluje; aplikace "padá" a restartuje se.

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
	rdir  string // "vzdálená" složka (server běží lokálně)
	ldir  string
	sec   *MemSecrets
	sv    Server
}

func newEnv(t *testing.T) *env {
	base := t.TempDir()
	ev := &env{t: t, state: filepath.Join(base, "state"), rdir: filepath.Join(base, "remote"), ldir: filepath.Join(base, "local"), sec: NewMemSecrets()}
	os.MkdirAll(ev.rdir, 0o755)
	os.MkdirAll(ev.ldir, 0o755)
	ev.srv = startServer(t, "u", "heslo")
	ev.px = startProxy(t, ev.srv.addr)
	ev.sv = Server{Name: "test", Host: "127.0.0.1", Port: ev.px.port(), User: "u", Auth: "password"}
	return ev
}

// rp = cesta na "serveru" ve tvaru, kterému sftp server rozumí (Windows runner: C:/...)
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
	pw := "heslo"
	if ev.sv.ID == "" {
		sv, err := e.SaveServer(ev.sv, &pw)
		if err != nil {
			ev.t.Fatal(err)
		}
		ev.sv = sv
		// první připojení: neznámý otisk → potvrdit (jako v UI)
		if _, err := e.Home(sv.ID); err == nil {
			ev.t.Fatal("čekal jsem dotaz na otisk serveru")
		}
		hp := e.PendingHostKey(sv.ID)
		if hp == nil || e.AcceptHost(sv.ID, hp.Fingerprint) != nil {
			ev.t.Fatal("otisk nejde potvrdit")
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
	waitFor(t, d, "přenos dokončen", func() bool {
		for _, v := range e.Snapshot() {
			if v.Status == StError {
				t.Fatalf("chyba: %s", v.Error)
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
		t.Fatalf("%s: obsah nesedí (%d vs %d B)", p, len(got), len(want))
	}
}

// 1) Segmentové stahování; spojení se opakovaně zabíjejí i "tichnou" – musí dojet bit po bitu.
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
		t.Fatal("chaos nic nezpůsobil – test neověřil navazování")
	}
	if v.Verified != "ok" && v.Verified != "skipped" {
		t.Fatalf("verified=%q", v.Verified)
	}
	if _, err := os.Stat(filepath.Join(ev.ldir, "film.mkv.spojka-part")); err == nil {
		t.Fatal(".spojka-part zůstal")
	}
	t.Logf("navázání: %d, segmentů: %d, ze serveru prošlo %d MB (soubor 48 MB)", v.Attempts, v.Total, ev.px.fromSrv.Load()>>20)
}

// chaos: střídá natvrdo zabitá spojení a "hotspot ticho" (2–3 s bez paketů, TCP otevřené).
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

// 2) Totéž pro nahrávání.
func TestUploadSurvivesKillsAndSilence(t *testing.T) {
	ev := newEnv(t)
	src := filepath.Join(ev.ldir, "zaloha.bin")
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
	checkFile(t, filepath.Join(ev.rdir, "up", "zaloha.bin"), data)
	if item(e, 0).Attempts == 0 {
		t.Fatal("chaos nic nezpůsobil")
	}
	if _, err := os.Stat(filepath.Join(ev.rdir, "up", "zaloha.bin.spojka-part")); err == nil {
		t.Fatal("na serveru zůstal .spojka-part")
	}
}

// 3) Jen ticho (nejhorší případ hotspotu): bez zásahu musí poznat, že data netečou, a navázat.
func TestSilenceDetectedAndResumed(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "a.bin"), 24<<20)
	e := ev.engine(settings(2, 1))
	defer e.Close()
	ev.px.rate.Store(4 << 20)
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("a.bin")}, ev.ldir, false)
	waitFor(t, 20*time.Second, "rozjetí", func() bool { return item(e, 0).Done > 4<<20 })
	before := item(e, 0).Done
	ev.px.hole.Store(true)
	start := time.Now()
	waitFor(t, 10*time.Second, "detekce ticha", func() bool { return item(e, 0).Status == StRetrying })
	t.Logf("ticho poznáno za %v", time.Since(start).Round(100*time.Millisecond))
	time.Sleep(3 * time.Second) // výpadek trvá dál, nové pokusy taky visí
	ev.px.hole.Store(false)
	waitDone(t, e, 60*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "a.bin"), data)
	if item(e, 0).Done < before {
		t.Fatal("pokrok se vrátil")
	}
}

// 4) Pomalá linka (bufferbloat): žádné falešné "data netečou".
func TestSlowLinkNoFalseStall(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "pomalu.bin"), 3<<20/2)
	e := ev.engine(settings(1, 1))
	defer e.Close()
	ev.px.rate.Store(200 << 10) // 200 KB/s; 1 MB blok trvá 5 s >> stall 1,5 s
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("pomalu.bin")}, ev.ldir, false)
	waitDone(t, e, 60*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "pomalu.bin"), data)
	if a := item(e, 0).Attempts; a != 0 {
		t.Fatalf("falešné výpadky na pomalé lince: %d", a)
	}
}

// 5) Zavření aplikace uprostřed → nové spuštění pokračuje (nestahuje znovu od nuly).
func TestRestartContinues(t *testing.T) {
	for _, crash := range []bool{false, true} {
		t.Run(fmt.Sprintf("pad=%v", crash), func(t *testing.T) {
			ev := newEnv(t)
			data := randFile(t, filepath.Join(ev.rdir, "b.bin"), 32<<20)
			e := ev.engine(settings(4, 1))
			ev.px.rate.Store(6 << 20)
			e.EnqueueDownload(ev.sv.ID, []string{ev.rp("b.bin")}, ev.ldir, false)
			waitFor(t, 30*time.Second, "polovina", func() bool { return item(e, 0).Done > 16<<20 })
			if crash {
				time.Sleep(2500 * time.Millisecond) // aby existovalo aspoň jedno průběžné uložení
				e.mu.Lock()
				e.noSave = true // pád: žádné závěrečné uložení, jen to, co se stihlo průběžně
				e.mu.Unlock()
			}
			e.Close()
			ev.px.fromSrv.Store(0)

			e2 := ev.engine(settings(4, 1))
			defer e2.Close()
			if d := item(e2, 0).Done; d < 8<<20 {
				t.Fatalf("po restartu se ztratil pokrok: %d", d)
			}
			waitDone(t, e2, 60*time.Second)
			checkFile(t, filepath.Join(ev.ldir, "b.bin"), data)
			if got := ev.px.fromSrv.Load(); got > 24<<20 {
				t.Fatalf("po restartu staženo %d MB – nepokračovalo se", got>>20)
			}
		})
	}
}

// 6) Stop = přenos stojí A spojení jsou zavřená; Navázat = pokračuje.
func TestStopClosesConnectionsAndResumes(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "c.bin"), 32<<20)
	e := ev.engine(settings(4, 1))
	defer e.Close()
	ev.px.rate.Store(6 << 20)
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("c.bin")}, ev.ldir, false)
	waitFor(t, 30*time.Second, "rozjetí", func() bool { return item(e, 0).Done > 8<<20 })
	id := item(e, 0).ID
	e.StopAll()
	if st := item(e, 0).Status; st != StPaused {
		t.Fatalf("status po Stop: %s", st)
	}
	waitFor(t, 3*time.Second, "zavřená spojení", func() bool { return ev.px.open() == 0 })
	d1 := item(e, 0).Done
	time.Sleep(time.Second)
	if item(e, 0).Done != d1 {
		t.Fatal("po Stop se dál přenáší")
	}
	ev.px.fromSrv.Store(0)
	e.Resume([]string{id})
	waitDone(t, e, 60*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "c.bin"), data)
	if got := ev.px.fromSrv.Load(); got > 28<<20 {
		t.Fatalf("po navázání staženo %d MB – nepokračovalo se", got>>20)
	}
}

// 7) Víc souborů naráz: limit se dodrží, vše dojede.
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
	waitFor(t, 60*time.Second, "vše hotovo", func() bool {
		run, done := 0, 0
		for _, v := range e.Snapshot() {
			if v.Status == StRunning || v.Status == StRetrying { // ověřování místo nezabírá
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
		t.Fatalf("běželo %d souborů naráz (limit 2)", maxRun)
	}
	for n, b := range want {
		checkFile(t, filepath.Join(ev.ldir, n), b)
	}
}

// 8) Soubor se na serveru mezi navázáními změnil → nesmí vzniknout slepenec, stáhne se znovu.
func TestSourceChangedRestarts(t *testing.T) {
	ev := newEnv(t)
	rp := filepath.Join(ev.rdir, "d.bin")
	randFile(t, rp, 16<<20)
	e := ev.engine(settings(2, 1))
	defer e.Close()
	ev.px.rate.Store(4 << 20)
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("d.bin")}, ev.ldir, false)
	waitFor(t, 30*time.Second, "rozjetí", func() bool { return item(e, 0).Done > 4<<20 })
	e.Pause([]string{item(e, 0).ID})
	data2 := randFile(t, rp, 16<<20)
	os.Chtimes(rp, time.Now().Add(time.Hour), time.Now().Add(time.Hour))
	ev.px.rate.Store(0)
	e.Resume([]string{item(e, 0).ID})
	waitDone(t, e, 60*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "d.bin"), data2)
}

// 9) Poškozená data na disku → kontrolní součet to chytí a přenese znovu.
func TestCorruptionCaughtByHash(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "e.bin"), 8<<20)
	e := ev.engine(settings(2, 1))
	defer e.Close()
	ev.px.rate.Store(2 << 20)
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("e.bin")}, ev.ldir, false)
	waitFor(t, 30*time.Second, "rozjetí", func() bool { return item(e, 0).Done > 2<<20 })
	id := item(e, 0).ID
	e.Pause([]string{id})
	f, _ := os.OpenFile(filepath.Join(ev.ldir, "e.bin.spojka-part"), os.O_RDWR, 0)
	f.WriteAt(bytes.Repeat([]byte{0xAA}, 4096), 1000)
	f.Close()
	ev.px.rate.Store(0)
	e.Resume([]string{id})
	waitDone(t, e, 60*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "e.bin"), data)
	v := item(e, 0)
	if v.Verified != "ok" || v.Restarts != 1 {
		t.Fatalf("poškození nebylo odhaleno (verified=%q restarts=%d)", v.Verified, v.Restarts)
	}
}

// 10) Server úplně nedostupný (proxy vypnutá) → čeká a navazuje, nevzdá to; po návratu dojede.
func TestServerDownThenBack(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "g.bin"), 24<<20)
	e := ev.engine(settings(2, 1))
	defer e.Close()
	ev.px.rate.Store(1 << 20)
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("g.bin")}, ev.ldir, false)
	waitFor(t, 30*time.Second, "rozjetí", func() bool { return item(e, 0).Done > 1<<20 })
	ev.px.hole.Store(true)
	ev.px.killAll()
	time.Sleep(6 * time.Second) // nová spojení visí v handshaku → timeout → znovu
	if st := item(e, 0).Status; st != StRetrying {
		t.Fatalf("při výpadku status %s (čekám retrying)", st)
	}
	ev.px.hole.Store(false)
	waitDone(t, e, 60*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "g.bin"), data)
}

// 11) Zvolené síťové rozhraní: přes existující jede; neexistující = výpadek (zkouší dál), ne trvalá chyba.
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
		t.Skip("loopback rozhraní nenalezeno")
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
	s.Interface = "neexistuje0"
	e.SetSettings(s)
	e.Resume([]string{item(e, 1).ID})
	waitFor(t, 10*time.Second, "retrying kvůli rozhraní", func() bool {
		v := item(e, 1)
		return v.Status == StRetrying && strings.Contains(v.Error, "nenalezeno")
	})
	// adaptér přejmenovaný (jiné jméno), ale popis sedí → najde se podle popisu
	s.Interface = "Ethernet 99"
	s.InterfaceDesc = "loopback-test-desc"
	testDescs = map[string]string{lo: "loopback-test-desc"}
	defer func() { testDescs = nil }()
	e.SetSettings(s)
	waitDone(t, e, 30*time.Second)
}

// 12) Limit rychlosti: dodrží se (±), změna za běhu se projeví; přitom žádné falešné "data netečou".
func TestSpeedLimit(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "l.bin"), 6<<20)
	s := settings(4, 1)
	s.LimitDownKB = 1024 // 1 MB/s celkem za 4 segmenty
	e := ev.engine(s)
	defer e.Close()
	start := time.Now()
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("l.bin")}, ev.ldir, false)
	waitFor(t, 30*time.Second, "3 MB", func() bool { return item(e, 0).Done >= 3<<20 })
	el := time.Since(start).Seconds()
	if el < 2.2 {
		t.Fatalf("limit nedodržen: 3 MB za %.1f s (čekám ~3 s)", el)
	}
	s.LimitDownKB = 0
	e.SetSettings(s)
	waitDone(t, e, 30*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "l.bin"), data)
	if a := item(e, 0).Attempts; a != 0 {
		t.Fatalf("falešné výpadky při limitu: %d", a)
	}
}

// 13) Pomalý limit, kdy segment čeká dlouho na omezovač → hlídač to nesmí brát jako výpadek.
func TestTightLimitNoFalseStall(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "m.bin"), 512<<10)
	s := settings(8, 1)
	s.MinSegmentMB = 1
	s.LimitDownKB = 64 // 64 KB/s / burst 32 KB; 1,5 s stall okno
	e := ev.engine(s)
	defer e.Close()
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("m.bin")}, ev.ldir, false)
	waitDone(t, e, 60*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "m.bin"), data)
	if a := item(e, 0).Attempts; a != 0 {
		t.Fatalf("falešné výpadky: %d", a)
	}
}

// 14) Změna počtu segmentů za běhu: přerozdělí se zbytek, výsledek sedí, nestahuje se znovu.
func TestChangeSegmentsLive(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "n.bin"), 32<<20)
	s := settings(2, 1)
	e := ev.engine(s)
	defer e.Close()
	ev.px.rate.Store(4 << 20)
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("n.bin")}, ev.ldir, false)
	waitFor(t, 30*time.Second, "rozjetí", func() bool { return item(e, 0).Done > 6<<20 })
	s.Segments = 6
	e.SetSettings(s)
	waitFor(t, 10*time.Second, "6 spojení", func() bool { return item(e, 0).Active == 6 })
	s.Segments = 3
	e.SetSettings(s)
	waitDone(t, e, 60*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "n.bin"), data)
	if got := ev.px.fromSrv.Load(); got > 40<<20 {
		t.Fatalf("staženo %d MB z 32 – přerozdělení stahovalo znovu", got>>20)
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
		t.Fatalf("replan na 1: %+v", r2)
	}
	gap := []Segment{{0, 100, 50}, {100, 200, 50}}
	if r3 := replan(gap, 1, 10); unfinished(r3) != 2 { // nesouvislé zbytky slít nejde → běží po jednom
		t.Fatalf("replan nesouvislé: %+v", r3)
	}
}

// 6b) Opakované Stop/Navázat rychle za sebou + Stop → zavření programu → nové spuštění:
// zůstane zastavené (nerozjede se samo), po Navázat dojede a nic se nestahuje dvakrát.
func TestStopResumeCyclesAndRestart(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "d.bin"), 64<<20)
	e := ev.engine(settings(4, 1))
	ev.px.rate.Store(1 << 20)
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("d.bin")}, ev.ldir, false)
	waitFor(t, 30*time.Second, "rozjetí", func() bool { return item(e, 0).Done > 4<<20 })
	id := item(e, 0).ID
	for i := 0; i < 8; i++ {
		e.StopAll()
		time.Sleep(time.Duration(50+i*40) * time.Millisecond)
		e.Resume([]string{id})
		time.Sleep(time.Duration(100+i*60) * time.Millisecond)
	}
	waitFor(t, 30*time.Second, "pokrok po cyklech", func() bool { return item(e, 0).Done > 8<<20 })
	e.StopAll()
	waitFor(t, 3*time.Second, "zavřená spojení", func() bool { return ev.px.open() == 0 })
	d1 := item(e, 0).Done
	if d1 >= int64(len(data)) {
		t.Fatal("test je moc rychlý – soubor dojel před Stopem")
	}
	e.Close()

	e2 := ev.engine(settings(4, 1))
	defer e2.Close()
	if st := item(e2, 0).Status; st != StPaused {
		t.Fatalf("po restartu má být zastavené, je %s", st)
	}
	time.Sleep(1500 * time.Millisecond)
	if d := item(e2, 0).Done; d != d1 || ev.px.open() != 0 {
		t.Fatalf("zastavená položka se po restartu sama rozjela (%d → %d, spojení %d)", d1, d, ev.px.open())
	}
	before := ev.px.fromSrv.Load()
	e2.Resume([]string{id})
	waitDone(t, e2, 60*time.Second)
	checkFile(t, filepath.Join(ev.ldir, "d.bin"), data)
	if got := ev.px.fromSrv.Load() - before; got > int64(len(data))-d1+(8<<20) {
		t.Fatalf("po navázání staženo %d MB, chybělo jen %d MB", got>>20, (int64(len(data))-d1)>>20)
	}
	t.Logf("po restartu dostaženo %d MB (chybělo %d MB), celkem ze serveru %d MB", (ev.px.fromSrv.Load()-before)>>20, (int64(len(data))-d1)>>20, ev.px.fromSrv.Load()>>20)
}

// Skutečný hotspot: JEDNA linka ~200 kB/s sdílená všemi spojeními (výchozí 3 soubory × 4 segmenty
// = 12 spojení), produkční časy (data netečou 30 s, keepalive 5 s / 15 s). Nesmí to navazovat dokola.
func TestSharedSlowLinkNoReconnects(t *testing.T) {
	if testing.Short() {
		t.Skip("dlouhý test")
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
	t.Logf("9 MB přes sdílenou linku 200 kB/s za %v, ze serveru %d MB, navazování %d×", time.Since(start).Round(time.Second), ev.px.fromSrv.Load()>>20, att)
	if att != 0 {
		t.Fatalf("na pomalé, ale živé lince se navazovalo %d× (falešné výpadky)", att)
	}
}

func TestAppLimitSlowNoReconnects(t *testing.T) {
	if testing.Short() {
		t.Skip("dlouhý test")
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
	t.Logf("9 MB s limitem v aplikaci 200 kB/s za %v, ze serveru %d MB, navazování %d×", time.Since(start).Round(time.Second), ev.px.fromSrv.Load()>>20, att)
	if att != 0 {
		t.Fatalf("na pomalé, ale živé lince se navazovalo %d× (falešné výpadky)", att)
	}
}

// Část segmentů se nepřipojí (server/linka víc spojení nepustí), ostatní stahují:
// to NENÍ výpadek – žádné „výpadky N×“, stav zůstává „přenáší se“, soubor dojede celý.
func TestPartialSegmentsNotOutage(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "p.bin"), 16<<20)
	ev.px.maxConns.Store(3)
	ev.px.rate.Store(2 << 20)
	e := ev.engine(settings(5, 1))
	defer e.Close()
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("p.bin")}, ev.ldir, false)
	sawRetry := false
	waitFor(t, 60*time.Second, "hotovo", func() bool {
		v := item(e, 0)
		if v.Status == StRetrying {
			sawRetry = true
		}
		return v.Status == StDone || v.Status == StError
	})
	checkFile(t, filepath.Join(ev.ldir, "p.bin"), data)
	v := item(e, 0)
	if v.Outages != 0 || sawRetry {
		t.Fatalf("data tekla, ale hlásilo se výpadků %d× (navazuji: %v)", v.Outages, sawRetry)
	}
}
