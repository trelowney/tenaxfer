package engine

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Hash na serveru se nikdy nesmí hromadit: víc dokončených souborů najednou → hashe jdou
// po jednom (dřív jich na serveru běželo 107 a VM stála).
func TestRemoteHashOneAtATime(t *testing.T) {
	ev := newEnv(t)
	var paths []string
	for i := 0; i < 4; i++ {
		n := fmt.Sprintf("h%d.bin", i)
		randFile(t, filepath.Join(ev.rdir, n), 64<<10)
		paths = append(paths, ev.rp(n))
	}
	ev.srv.hashDelay.Store(int64(700 * time.Millisecond))
	e := ev.engine(settings(1, 4))
	defer e.Close()
	e.EnqueueDownload(ev.sv.ID, paths, ev.ldir, false)
	waitDone(t, e, 30*time.Second)
	if m := ev.srv.execMax.Load(); m != 1 {
		t.Fatalf("souběžných hashů na serveru: %d, smí být 1", m)
	}
	for _, v := range e.Snapshot() {
		if v.Verified != "ok" {
			t.Fatalf("%s: ověření %q", v.Name, v.Verified)
		}
	}
}

func wrapperCmd(want string, args ...string) *exec.Cmd {
	return wrapperCmdT("600", want, args...)
}

func wrapperCmdT(limit, want string, args ...string) *exec.Cmd {
	return exec.Command("sh", append([]string{"-c", execWrapper, "spojka", limit, want}, args...)...)
}

func exited(c *exec.Cmd) chan error {
	ch := make(chan error, 1)
	go func() { ch <- c.Wait() }()
	return ch
}

// Skutečný wrapper v sh: konec stdin (= zavřené SSH spojení) musí příkaz na serveru ukončit.
func TestExecWrapperKillsOnStdinClose(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh")
	}
	c := wrapperCmd("sleep 307", "sleep", "307")
	in, _ := c.StdinPipe()
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	done := exited(c)
	time.Sleep(300 * time.Millisecond)
	select {
	case err := <-done:
		t.Fatalf("skončil předčasně: %v", err)
	default:
	}
	in.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		c.Process.Kill()
		t.Fatal("po zavření stdin příkaz dál běží")
	}
	if out, _ := exec.Command("sh", "-c", "ps -eo args= | grep -x 'sleep 307'").Output(); len(out) > 0 {
		t.Fatalf("osiřelý proces: %s", out)
	}
}

// Výsledek normálně dojde a wrapper skončí sám (nečeká na stdin).
func TestExecWrapperOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh")
	}
	c := wrapperCmd("echo ahoj", "echo", "ahoj")
	in, _ := c.StdinPipe()
	defer in.Close()
	out, err := c.Output()
	if err != nil || string(out) != "ahoj\n" {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

// Osiřelý stejný hash (třeba z v0.2.2) nový wrapper ukončí.
func TestExecWrapperKillsOrphan(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh")
	}
	if _, err := exec.LookPath("ps"); err != nil {
		t.Skip("bez ps")
	}
	orphan := exec.Command("sleep", "311")
	if err := orphan.Start(); err != nil {
		t.Fatal(err)
	}
	gone := exited(orphan)
	time.Sleep(200 * time.Millisecond)
	c := wrapperCmd("sleep 311", "true")
	in, _ := c.StdinPipe()
	defer in.Close()
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		orphan.Process.Kill()
		t.Fatal("osiřelý proces nebyl ukončen")
	}
}

// Tvrdý limit na serveru: i když stdin zůstane otevřený (spojení „visí“ bez FIN), příkaz po
// limitu skončí sám.
func TestExecWrapperHardLimit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh")
	}
	c := wrapperCmdT("2", "sleep 313", "sleep", "313")
	in, _ := c.StdinPipe()
	defer in.Close()
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	done := exited(c)
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("zabitý příkaz má vrátit chybu")
		}
	case <-time.After(8 * time.Second):
		c.Process.Kill()
		t.Fatal("tvrdý limit nezafungoval")
	}
}

// Příkaz na serveru dostane limit o chlup delší, než čeká klient.
func TestExecCommandCarriesLimit(t *testing.T) {
	cmd := execCommand(90*time.Second, []string{"sha256sum", "--", "/a b/c'd"})
	a := shUnquote(cmd[strings.Index(cmd, " spojka ")+len(" spojka "):])
	if len(a) != 5 || a[0] != "90" || a[1] != "sha256sum -- /a b/c'd" || a[4] != "/a b/c'd" {
		t.Fatalf("%q", a)
	}
}

// Kontrola nesmí čekat na volné spojení, které drží běžící přenosy: dřív kontrola dalšího
// souboru visela, dokud další soubor nedostahoval a neuvolnil spojení (na uvolněné místo
// vždycky dřív skočil čekající segment přenosu).
func TestVerifyNotStarvedByTransfers(t *testing.T) {
	ev := newEnv(t)
	randFile(t, filepath.Join(ev.rdir, "v.bin"), 64<<10)
	s := settings(3, 1)
	s.MaxConnsPerServer = 3
	e := ev.engine(s)
	defer e.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// všechna 3 spojení drží „přenos“ a další segment čeká na volné místo
	hold := make(chan struct{})
	defer close(hold)
	got := make(chan struct{}, 8)
	for i := 0; i < 4; i++ {
		go e.withConnT(ctx, ev.sv, time.Minute, func(c *Conn) error { got <- struct{}{}; <-hold; return nil })
	}
	for i := 0; i < 3; i++ {
		select {
		case <-got:
		case <-time.After(10 * time.Second):
			t.Fatal("přenosová spojení se nenavázala")
		}
	}
	it := &Item{ID: "x", ServerID: ev.sv.ID, Remote: ev.rp("v.bin"), Size: 64 << 10}
	done := make(chan error, 1)
	go func() { _, _, err := e.remoteHash(ctx, it, ev.sv, it.Remote); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("kontrola čeká na spojení, které drží přenosy – nikdy se nespustí")
	}
}

// Soubor, který čeká, až doběhne kontrola jiného, se v UI hlásí jako „čeká na kontrolu“.
func TestHashWaitShown(t *testing.T) {
	ev := newEnv(t)
	var paths []string
	for i := 0; i < 2; i++ {
		n := fmt.Sprintf("w%d.bin", i)
		randFile(t, filepath.Join(ev.rdir, n), 64<<10)
		paths = append(paths, ev.rp(n))
	}
	ev.srv.hashDelay.Store(int64(3 * time.Second))
	e := ev.engine(settings(1, 2))
	defer e.Close()
	e.EnqueueDownload(ev.sv.ID, paths, ev.ldir, false)
	waitFor(t, 15*time.Second, "jeden kontroluje, druhý čeká na kontrolu", func() bool {
		a, b := item(e, 0), item(e, 1)
		return a.Status == StVerifying && b.Status == StVerifying && a.HashWait != b.HashWait
	})
	for _, v := range e.Snapshot() {
		if v.Total != 0 || v.Speed != 0 {
			t.Fatalf("%s: při kontrole ukazuje spojení %d / rychlost %v", v.Name, v.Total, v.Speed)
		}
	}
	waitDone(t, e, 30*time.Second)
	for _, v := range e.Snapshot() {
		if v.HashWait || v.Verified != "ok" {
			t.Fatalf("%s: hashWait=%v ověření %q", v.Name, v.HashWait, v.Verified)
		}
	}
}
