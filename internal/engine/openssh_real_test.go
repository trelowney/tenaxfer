package engine

import (
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// Proti skutečnému OpenSSH (SPOJKA_OPENSSH=host:port, uživatel/heslo SPOJKA_OPENSSH_USER/_PASS).
func TestExecRealOpenSSH(t *testing.T) {
	addr := os.Getenv("SPOJKA_OPENSSH")
	if addr == "" {
		t.Skip("bez SPOJKA_OPENSSH")
	}
	kb, err := os.ReadFile(os.Getenv("SPOJKA_OPENSSH_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey(kb)
	if err != nil {
		t.Fatal(err)
	}
	cl, err := ssh.Dial("tcp", addr, &ssh.ClientConfig{User: os.Getenv("SPOJKA_OPENSSH_USER"),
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
		go func() { out, xerr = c.Exec(time.Hour, "sha256sum", "--", os.Getenv("SPOJKA_OPENSSH_FILE")); close(ch) }()
		select {
		case <-ch:
		case <-time.After(60 * time.Second):
			t.Fatalf("Exec %d se nevrátil ani po 60 s", i)
		}
		t.Logf("exec %d: %v err=%v out=%q", i, time.Since(st), xerr, strings.TrimSpace(out))
		if xerr != nil || len(strings.Fields(out)) < 1 {
			t.Fatal("špatný výsledek")
		}
	}
}
