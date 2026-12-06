package engine

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// Against a real OpenSSH (TENAXFER_OPENSSH=host:port, user/password TENAXFER_OPENSSH_USER/_PASS).
func TestExecRealOpenSSH(t *testing.T) {
	addr := os.Getenv("TENAXFER_OPENSSH")
	if addr == "" {
		t.Skip("TENAXFER_OPENSSH not set")
	}
	kb, err := os.ReadFile(os.Getenv("TENAXFER_OPENSSH_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey(kb)
	if err != nil {
		t.Fatal(err)
	}
	cl, err := ssh.Dial("tcp", addr, &ssh.ClientConfig{User: os.Getenv("TENAXFER_OPENSSH_USER"),
		Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	c := &Conn{ssh: cl, done: make(chan struct{})}
	for i := 0; i < 3; i++ {
		st := time.Now()
		ch := make(chan struct{})
		var out string
		var xerr error
		go func() {
			out, xerr = c.Exec(time.Hour, "sha256sum", "--", os.Getenv("TENAXFER_OPENSSH_FILE"))
			close(ch)
		}()
		select {
		case <-ch:
		case <-time.After(60 * time.Second):
			t.Fatalf("Exec %d did not return even after 60 s", i)
		}
		t.Logf("exec %d: %v err=%v out=%q", i, time.Since(st), xerr, strings.TrimSpace(out))
		if xerr != nil || len(strings.Fields(out)) < 1 {
			t.Fatal("wrong result")
		}
	}
}

// The whole engine (download + upload + SHA-256 verification) against a real OpenSSH and its sftp-server.
// TENAXFER_OPENSSH_DIR = a writable folder on that server.
func TestEngineRealOpenSSH(t *testing.T) {
	addr, dir := os.Getenv("TENAXFER_OPENSSH"), os.Getenv("TENAXFER_OPENSSH_DIR")
	if addr == "" || dir == "" {
		t.Skip("TENAXFER_OPENSSH / TENAXFER_OPENSSH_DIR not set")
	}
	host, port, _ := strings.Cut(addr, ":")
	ev := newEnv(t)
	e, err := New(ev.state, ev.sec)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if _, err := e.SetSettings(settings(4, 1)); err != nil {
		t.Fatal(err)
	}
	p, _ := strconv.Atoi(port)
	empty := ""
	sv, err := e.SaveServer(Server{Name: "real", Host: host, Port: p, User: os.Getenv("TENAXFER_OPENSSH_USER"), Auth: "key", KeyPath: os.Getenv("TENAXFER_OPENSSH_KEY")}, &empty)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Home(sv.ID); err == nil {
		t.Fatal("expected a fingerprint prompt")
	}
	hp := e.PendingHostKey(sv.ID)
	if hp == nil || e.AcceptHost(sv.ID, hp.Fingerprint) != nil {
		t.Fatal("fingerprint")
	}
	src := filepath.Join(ev.ldir, "real.bin")
	data := randFile(t, src, 20<<20)
	rdir := dir + "/tenaxfer-real-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if _, err := e.EnqueueUpload(sv.ID, []string{src}, rdir); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e, 60*time.Second)
	if v := item(e, 0); v.Verified != "ok" {
		t.Fatalf("upload: verified=%q", v.Verified)
	}
	e.ClearDone()
	out := filepath.Join(ev.ldir, "back")
	if _, err := e.EnqueueDownload(sv.ID, []string{rdir + "/real.bin"}, out, false); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e, 60*time.Second)
	checkFile(t, filepath.Join(out, "real.bin"), data)
	if v := item(e, 0); v.Verified != "ok" {
		t.Fatalf("download: verified=%q", v.Verified)
	}
	if err := e.Delete(sv.ID, []string{rdir}); err != nil {
		t.Fatal(err)
	}
}
