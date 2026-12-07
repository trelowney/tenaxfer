package engine

import (
	"strings"
	"testing"
)

// Test in the server dialog: nothing is saved, a wrong password / folder fails, an unknown key asks first,
// an edited server without a retyped password uses the saved one.
func TestServerTest(t *testing.T) {
	ev := newEnv(t)
	e, err := New(ev.state, ev.sec)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	sv := ev.sv
	pw, bad := "secret", "wrong"
	hk, err := e.TestServer(sv, &pw)
	if err != nil || hk == nil || hk.Fingerprint == "" {
		t.Fatalf("unknown server key must be shown first: %v %v", hk, err)
	}
	if err := e.AcceptHost(TestHostID, hk.Fingerprint); err != nil {
		t.Fatal(err)
	}
	if hk, err := e.TestServer(sv, &pw); err != nil || hk != nil {
		t.Fatalf("good settings: %v %v", hk, err)
	}
	if _, err := e.TestServer(sv, &bad); err == nil {
		t.Fatal("a wrong password passed the test")
	}
	nd := sv
	nd.RemoteDir = "/does/not/exist/here"
	if _, err := e.TestServer(nd, &pw); err == nil {
		t.Fatal("a missing default folder passed the test")
	}
	if _, err := e.TestServer(Server{Host: " "}, &pw); err == nil || !strings.Contains(err.Error(), "fill in") {
		t.Fatalf("empty host: %v", err)
	}
	if n := len(e.Servers()); n != 0 {
		t.Fatalf("a test saved %d servers", n)
	}
	// editing: saved password, no retyping
	saved, err := e.SaveServer(sv, &pw)
	if err != nil {
		t.Fatal(err)
	}
	if hk, err := e.TestServer(saved, nil); err != nil || hk != nil {
		t.Fatalf("saved password: %v %v", hk, err)
	}
	if _, err := e.TestServer(saved, &bad); err == nil {
		t.Fatal("a retyped wrong password passed")
	}
}
