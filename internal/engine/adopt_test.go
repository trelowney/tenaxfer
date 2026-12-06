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

// Testy navazování na soubory, které už v cíli existují (hlavní požadavek uživatele:
// znovu stáhnout složku do stejné lokální složky = doplnit jen chybějící / rozstažené /
// nesedící soubory, nic zbytečně nestahovat a nic neduplikovat).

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
	local  func(remote []byte) []byte // nil = lokálně chybí
	adopt  int64                      // kolik se má převzít (0 = stáhnout celé znovu)
	expect int64                      // kolik má přijít ze serveru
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
		t.Fatalf("zařazeno %d, čekal %d (%+v)", res.Added, len(cases), res)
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
			t.Errorf("%s: převzato %d B, čekal %d B (pozn.: %s)", c.name, v.Adopted, c.adopt, v.Note)
		}
		if wantVerified != "" && v.Verified != wantVerified {
			t.Errorf("%s: verified=%q, čekal %q", c.name, v.Verified, wantVerified)
		}
		t.Logf("%-14s převzato %8d  pozn.: %s", c.name, v.Adopted, v.Note)
	}
	sort.Strings(want)
	if got := listNames(t, filepath.Join(ev.ldir, "Serial")); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("v cílové složce je %v, čekal %v (žádné duplikáty ani .spojka-part)", got, want)
	}
	got := ev.px.fromSrv.Load() - before
	if got < expect || got > expect+expect/20+(2<<20) {
		t.Fatalf("ze serveru prošlo %d B, čekal ≈ %d B", got, expect)
	}
	t.Logf("ze serveru %d kB (čekáno %d kB)", got>>10, expect>>10)
}

func TestExistingFolderVerifyOn(t *testing.T) {
	const M = 1 << 20
	runExistingFolder(t, true, nil, []existCase{
		{"hotovy.mkv", 6 * M, func(r []byte) []byte { return r }, 6 * M, 0},
		{"rozstazeny.mkv", 6 * M, func(r []byte) []byte { return r[:2*M+123] }, 2*M + 123, 4*M - 123},
		{"chybi.mkv", 6 * M, nil, 0, 6 * M},
		{"jiny-obsah.mkv", 6 * M, func(r []byte) []byte { return mutate(r, 3*M) }, 0, 6 * M},
		{"vetsi.mkv", 4 * M, func(r []byte) []byte { return append(append([]byte(nil), r...), 1, 2, 3) }, 0, 4 * M},
		{"rozst-jiny.mkv", 6 * M, func(r []byte) []byte { return mutate(r[:3*M], 3*M-10) }, 0, 6 * M},
		{"prazdny.mkv", 2 * M, func(r []byte) []byte { return nil }, 0, 2 * M},
	}, "ok")
}

// Bez kontroly hashem: celé soubory se porovnají vzorky (začátek/střed/konec).
func TestExistingFolderVerifyOff(t *testing.T) {
	const M = 1 << 20
	runExistingFolder(t, false, nil, []existCase{
		{"hotovy.mkv", 6 * M, func(r []byte) []byte { return r }, 6 * M, 0},
		{"rozstazeny.mkv", 6 * M, func(r []byte) []byte { return r[:5*M] }, 5 * M, 1 * M},
		{"konec-jiny.mkv", 6 * M, func(r []byte) []byte { return mutate(r, 6*M-5) }, 0, 6 * M},
		{"chybi.mkv", 1 * M, nil, 0, 1 * M},
	}, "")
}

// Server neumí sha256sum, jen md5sum → kontrola MD5; neumí nic → vzorky dat.
func TestExistingMD5AndNoHash(t *testing.T) {
	const M = 1 << 20
	cases := []existCase{
		{"hotovy.mkv", 3 * M, func(r []byte) []byte { return r }, 3 * M, 0},
		{"jiny.mkv", 3 * M, func(r []byte) []byte { return mutate(r, 0) }, 0, 3 * M},
	}
	t.Run("md5", func(t *testing.T) { runExistingFolder(t, true, map[string]bool{"md5sum": true}, cases, "md5") })
	t.Run("bez-hashe", func(t *testing.T) { runExistingFolder(t, true, map[string]bool{}, cases, "sample") })
}

// Rozstažený soubor + výpadky spojení během navazování + restart programu uprostřed.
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
	waitFor(t, 60*time.Second, "rozjeté navazování", func() bool { return item(e, 0).Done > 22<<20 })
	e.Close() // „pád“ programu uprostřed
	e2, err := New(ev.state, ev.sec)
	if err != nil {
		t.Fatal(err)
	}
	defer e2.Close()
	waitDone(t, e2, 120*time.Second)
	close(stop)
	checkFile(t, filepath.Join(ev.ldir, "film.mkv"), data)
	v := item(e2, 0)
	if v.Adopted != 15<<20 || v.Verified != "ok" {
		t.Fatalf("adopted=%d verified=%q", v.Adopted, v.Verified)
	}
	if v.Outages == 0 || v.DownMs == 0 {
		t.Fatalf("výpadky se nezapočítaly: %d× / %d ms", v.Outages, v.DownMs)
	}
	t.Logf("výpadky %d×, celkem %d ms, server %d MB", v.Outages, v.DownMs, ev.px.fromSrv.Load()>>20)
}

// Vyřazení z fronty uprostřed navazování nesmí smazat soubor, který tam uživatel měl.
func TestRemoveAdoptedKeepsFile(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "film.mkv"), 30<<20)
	writeFile(t, filepath.Join(ev.ldir, "film.mkv"), data[:10<<20])
	e := ev.engine(settings(3, 1))
	defer e.Close()
	ev.px.rate.Store(2 << 20)
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("film.mkv")}, ev.ldir, false)
	waitFor(t, 30*time.Second, "navazuje", func() bool { return item(e, 0).Done > 11<<20 })
	e.Remove([]string{item(e, 0).ID})
	waitFor(t, 10*time.Second, "vyřazeno", func() bool { return len(e.Snapshot()) == 0 })
	// vrácení pod původní jméno běží hned po vyřazení (na Windows i s opakováním)
	waitFor(t, 10*time.Second, "soubor vrácen", func() bool {
		_, err := os.Stat(filepath.Join(ev.ldir, "film.mkv"))
		return err == nil
	})
	got, err := os.ReadFile(filepath.Join(ev.ldir, "film.mkv"))
	if err != nil {
		t.Fatalf("soubor zmizel: %v", err)
	}
	if len(got) < 10<<20 || !bytes.Equal(got, data[:len(got)]) {
		t.Fatalf("vrácený soubor nesedí (%d B)", len(got))
	}
	if _, err := os.Stat(filepath.Join(ev.ldir, "film.mkv.spojka-part")); err == nil {
		t.Fatal(".spojka-part zůstal")
	}
	t.Logf("vráceno %d MB (původně 10 MB)", len(got)>>20)
}

// Nahrávání: na serveru je rozpracovaný / hotový soubor → navázat / nic nenahrávat.
func TestExistingUpload(t *testing.T) {
	ev := newEnv(t)
	src := filepath.Join(t.TempDir(), "Zaloha")
	os.MkdirAll(src, 0o755)
	full := randFile(t, filepath.Join(src, "hotovy.bin"), 5<<20)
	part := randFile(t, filepath.Join(src, "rozpracovany.bin"), 8<<20)
	writeFile(t, filepath.Join(ev.rdir, "Zaloha", "hotovy.bin"), full)
	writeFile(t, filepath.Join(ev.rdir, "Zaloha", "rozpracovany.bin"), part[:3<<20])
	e := ev.engine(settings(2, 2))
	defer e.Close()
	before := ev.px.toSrv.Load()
	res, err := e.EnqueueUpload(ev.sv.ID, []string{src}, filepath.ToSlash(ev.rdir))
	if err != nil {
		t.Fatal(err)
	}
	if res.Existing != 2 {
		t.Fatalf("existujících %d, čekal 2", res.Existing)
	}
	waitDone(t, e, 60*time.Second)
	checkFile(t, filepath.Join(ev.rdir, "Zaloha", "hotovy.bin"), full)
	checkFile(t, filepath.Join(ev.rdir, "Zaloha", "rozpracovany.bin"), part)
	sent := ev.px.toSrv.Load() - before
	if sent > 6<<20 || sent < 5<<20 {
		t.Fatalf("na server odešlo %d B, čekal ≈ 5 MB (jen zbytek rozpracovaného)", sent)
	}
	if got := listNames(t, filepath.Join(ev.rdir, "Zaloha")); strings.Join(got, ",") != "hotovy.bin,rozpracovany.bin" {
		t.Fatalf("na serveru: %v", got)
	}
}

// Kontrola před stažením: datový limit → dotaz (nic se nezařadí), s force se zařadí.
func TestPrecheckDataLimit(t *testing.T) {
	ev := newEnv(t)
	randFile(t, filepath.Join(ev.rdir, "velky.bin"), 3<<20)
	st := settings(1, 1)
	st.DataLimitMB = 2
	e := ev.engine(st)
	defer e.Close()
	r, err := e.EnqueueDownloadChecked(ev.sv.ID, []string{ev.rp("velky.bin")}, ev.ldir, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Confirm || r.Added != 0 || !strings.Contains(r.Warn, "limit") || len(e.Snapshot()) != 0 {
		t.Fatalf("čekal dotaz kvůli limitu, dostal %+v", r)
	}
	r, _ = e.EnqueueDownloadChecked(ev.sv.ID, []string{ev.rp("velky.bin")}, ev.ldir, false, true)
	if r.Added != 1 {
		t.Fatalf("s force mělo zařadit: %+v", r)
	}
	// existující soubor se do potřebných dat nepočítá
	e.Remove([]string{item(e, 0).ID})
	waitFor(t, 5*time.Second, "vyřazeno", func() bool { return len(e.Snapshot()) == 0 })
	b, _ := os.ReadFile(filepath.Join(ev.rdir, "velky.bin"))
	writeFile(t, filepath.Join(ev.ldir, "velky.bin"), b[:2<<20])
	r, _ = e.EnqueueDownloadChecked(ev.sv.ID, []string{ev.rp("velky.bin")}, ev.ldir, false, false)
	if r.Need != 1<<20 || r.Confirm {
		t.Fatalf("potřeba má být 1 MB bez dotazu: %+v", r)
	}
}

// „Spustit hned“ jde mimo limit souborů naráz; „Přenést znovu“ přenese hotový soubor znovu.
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
	waitFor(t, 10*time.Second, "a běží", func() bool { return byName(e)["a"].Status == StRunning })
	e.StartNow([]string{byName(e)["c"].ID})
	waitFor(t, 10*time.Second, "c běží hned", func() bool {
		m := byName(e)
		return m["c"].Status == StRunning && m["a"].Status == StRunning && m["b"].Status == StQueued
	})
	ev.px.rate.Store(0)
	waitDone(t, e, 60*time.Second)
	before := ev.px.fromSrv.Load()
	e.Redo([]string{byName(e)["b"].ID})
	waitDone(t, e, 30*time.Second)
	if d := ev.px.fromSrv.Load() - before; d < 6<<20 {
		t.Fatalf("Přenést znovu nic nestáhlo (%d B)", d)
	}
}

// Výpadek přesně během výpočtu hashe na serveru nesmí kontrolu potichu shodit na „vzorky“:
// spojení se naváže a SHA-256 se spočítá znovu.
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
		t.Fatalf("po výpadku během kontroly verified=%q, čekal ok (SHA-256)", v)
	}
}

// Soubor v počítači nejde navázat (jiný obsah / větší) → podle nastavení přepsat / nechat / vedle.
func TestMismatchModes(t *testing.T) {
	for _, mode := range []string{"overwrite", "keep", "rename"} {
		t.Run(mode, func(t *testing.T) {
			ev := newEnv(t)
			ra := randFile(t, filepath.Join(ev.rdir, "a.bin"), 4<<20)
			rb := randFile(t, filepath.Join(ev.rdir, "b.bin"), 2<<20)
			la := randFile(t, filepath.Join(ev.ldir, "a.bin"), 4<<20) // stejná velikost, jiný obsah → rozhodne hash
			lb := randFile(t, filepath.Join(ev.ldir, "b.bin"), 3<<20) // větší než na serveru
			st := settings(2, 2)
			st.Mismatch = mode
			e := ev.engine(st)
			defer e.Close()
			e.EnqueueDownload(ev.sv.ID, []string{ev.rp("a.bin"), ev.rp("b.bin")}, ev.ldir, false)
			waitFor(t, 60*time.Second, "konec", func() bool {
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
					t.Fatalf("%s: stav %s (%s), čekal %s", v.Name, v.Status, v.Error, want)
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
			if m, _ := filepath.Glob(filepath.Join(ev.ldir, "*.spojka-part")); len(m) > 0 {
				t.Fatalf("zůstaly rozdělané soubory: %v", m)
			}
		})
	}
}

// Soubory, které už v cíli jsou (celé nebo rozstažené), jdou na řadu před úplně novými.
func TestExistingGoFirst(t *testing.T) {
	ev := newEnv(t)
	os.MkdirAll(filepath.Join(ev.rdir, "Serial"), 0o755)
	names := []string{"a-novy.mkv", "b-novy.mkv", "c-rozstazeny.mkv", "d-novy.mkv", "e-hotovy.mkv"}
	data := map[string][]byte{}
	for _, n := range names {
		data[n] = randFile(t, filepath.Join(ev.rdir, "Serial", n), 3<<20)
	}
	writeFile(t, filepath.Join(ev.ldir, "Serial", "c-rozstazeny.mkv"), data["c-rozstazeny.mkv"][:1<<20])
	writeFile(t, filepath.Join(ev.ldir, "Serial", "e-hotovy.mkv"), data["e-hotovy.mkv"])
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
		t.Fatalf("pořadí startu %v – existující měly jít první", order)
	}
	for _, n := range names {
		checkFile(t, filepath.Join(ev.ldir, "Serial", n), data[n])
	}
}
