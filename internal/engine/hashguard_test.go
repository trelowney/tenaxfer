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

// Hashes on the server must never pile up: several files finishing at once → hashes run
// one at a time (once 107 ran on the server and the VM stalled).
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
		t.Fatalf("concurrent hashes on the server: %d, may be 1", m)
	}
	for _, v := range e.Snapshot() {
		if v.Verified != "ok" {
			t.Fatalf("%s: verification %q", v.Name, v.Verified)
		}
	}
}

func wrapperCmd(want string, args ...string) *exec.Cmd {
	return wrapperCmdT("600", want, args...)
}

func wrapperCmdT(limit, want string, args ...string) *exec.Cmd {
	return exec.Command("sh", append([]string{"-c", execWrapper, "tenaxfer", limit, want}, args...)...)
}

func exited(c *exec.Cmd) chan error {
	ch := make(chan error, 1)
	go func() { ch <- c.Wait() }()
	return ch
}

// The real wrapper in sh: end of stdin (= closed SSH connection) must end the command on the server.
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
		t.Fatalf("ended prematurely: %v", err)
	default:
	}
	in.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		c.Process.Kill()
		t.Fatal("the command keeps running after stdin closed")
	}
	if out, _ := exec.Command("sh", "-c", "ps -eo args= | grep -x 'sleep 307'").Output(); len(out) > 0 {
		t.Fatalf("orphaned process: %s", out)
	}
}

// The result normally arrives and the wrapper ends by itself (does not wait for stdin).
func TestExecWrapperOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh")
	}
	c := wrapperCmd("echo data", "echo", "data")
	in, _ := c.StdinPipe()
	defer in.Close()
	out, err := c.Output()
	if err != nil || string(out) != "data\n" {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

// An orphaned identical hash (e.g. from v0.2.2) is ended by the new wrapper.
func TestExecWrapperKillsOrphan(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh")
	}
	if _, err := exec.LookPath("ps"); err != nil {
		t.Skip("no ps")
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
		t.Fatal("the orphaned process was not ended")
	}
}

// Hard limit on the server: even when stdin stays open (the connection "hangs" without FIN), the command
// ends by itself after the limit.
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
			t.Fatal("a killed command must return an error")
		}
	case <-time.After(8 * time.Second):
		c.Process.Kill()
		t.Fatal("the hard limit did not work")
	}
}

// The command on the server gets a limit slightly longer than the client waits.
func TestExecCommandCarriesLimit(t *testing.T) {
	cmd := execCommand(90*time.Second, []string{"sha256sum", "--", "/a b/c'd"})
	a := shUnquote(cmd[strings.Index(cmd, " tenaxfer ")+len(" tenaxfer "):])
	if len(a) != 5 || a[0] != "90" || a[1] != "sha256sum -- /a b/c'd" || a[4] != "/a b/c'd" {
		t.Fatalf("%q", a)
	}
}

// Verification must not wait for a free connection held by running transfers: previously verifying the next
// file hung until another file finished and freed a connection (a waiting transfer segment always grabbed
// the freed slot first).
func TestVerifyNotStarvedByTransfers(t *testing.T) {
	ev := newEnv(t)
	randFile(t, filepath.Join(ev.rdir, "v.bin"), 64<<10)
	s := settings(3, 1)
	s.MaxConnsPerServer = 3
	e := ev.engine(s)
	defer e.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// all 3 connections are held by a "transfer" and another segment waits for a free slot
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
			t.Fatal("the transfer connections were not established")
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
		t.Fatal("verification waits for a connection held by transfers – it never starts")
	}
}

// A file waiting for another file's verification to finish shows as "waiting for verification" in the UI.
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
	waitFor(t, 15*time.Second, "one verifying, the other waiting for verification", func() bool {
		a, b := item(e, 0), item(e, 1)
		return a.Status == StVerifying && b.Status == StVerifying && a.HashWait != b.HashWait
	})
	for _, v := range e.Snapshot() {
		if v.Total != 0 || v.Speed != 0 {
			t.Fatalf("%s: while verifying it shows connections %d / speed %v", v.Name, v.Total, v.Speed)
		}
	}
	waitDone(t, e, 30*time.Second)
	for _, v := range e.Snapshot() {
		if v.HashWait || v.Verified != "ok" {
			t.Fatalf("%s: hashWait=%v verification %q", v.Name, v.HashWait, v.Verified)
		}
	}
}
