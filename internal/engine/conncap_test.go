package engine

import (
	"context"
	"testing"
	"time"
)

// Connections: a server's own number (any type, not only news) and the cap on all servers together,
// which can be raised while connections wait.
func TestConnectionCaps(t *testing.T) {
	ev := newEnv(t)
	s := settings(1, 1)
	s.MaxConnsPerServer = 12
	s.MaxConnsTotal = 3
	e := ev.engine(s)
	defer e.Close()
	pw := "secret"
	second := ev.sv
	second.ID, second.Name = "", "second"
	sv2, err := e.SaveServer(second, &pw) // same "server", another entry – the host key is already trusted
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hold := make(chan struct{})
	got := make(chan string, 16)
	grab := func(ctx context.Context, sv Server, n int, hold chan struct{}) { // channels passed in: no shared variable
		for i := 0; i < n; i++ {
			go e.withConnT(ctx, sv, time.Minute, func(*Conn) error { got <- sv.ID; <-hold; return nil })
		}
	}
	count := func(want int, what string) {
		t.Helper()
		for i := 0; i < want; i++ {
			select {
			case <-got:
			case <-time.After(10 * time.Second):
				t.Fatalf("%s: only %d of %d connections", what, i, want)
			}
		}
		select {
		case <-got:
			t.Fatalf("%s: more than %d connections", what, want)
		case <-time.After(700 * time.Millisecond):
		}
	}
	grab(ctx, ev.sv, 3, hold)
	grab(ctx, sv2, 3, hold)
	count(3, "total cap 3 over two servers")
	s.MaxConnsTotal = 5
	if _, err := e.SetSettings(s); err != nil {
		t.Fatal(err)
	}
	count(2, "cap raised to 5 while waiting")
	s.MaxConnsTotal = 0 // no cap: the 6th goes too
	e.SetSettings(s)
	count(1, "no total cap")
	close(hold)
	cancel()
	time.Sleep(300 * time.Millisecond)

	// a server's own number: SFTP server with 2 connections, no total cap
	own := ev.sv
	own.Conns = 2
	own, err = e.SaveServer(own, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	hold2 := make(chan struct{})
	defer close(hold2)
	grab(ctx2, own, 4, hold2)
	count(2, "server's own limit 2")
	if (Server{Conns: 0}).connLimit(12) != 12 || (Server{Proto: "nntps"}).connLimit(12) != defaultNewsConns || (Server{Conns: 500}).connLimit(12) != 100 {
		t.Fatal("connLimit defaults")
	}
}
