package main

import (
	"testing"
	"time"

	"tenaxfer/internal/engine"
)

// A call from the window before startup has created the engine must wait for it – not panic. (Wails swallowed
// the panic and never answered, so the window waited forever: no servers, an empty queue.)
func TestCallsWaitForStartup(t *testing.T) {
	a := &App{engReady: make(chan struct{}), ready: make(chan struct{})}
	got := make(chan []engine.Server, 1)
	ready := make(chan bool, 1)
	go func() { got <- a.Servers() }()
	go func() { ready <- a.Ready() }()
	time.Sleep(200 * time.Millisecond)
	select {
	case <-got:
		t.Fatal("Servers answered before the engine existed")
	case <-ready:
		t.Fatal("Ready answered before startup finished")
	default:
	}
	sec, err := engine.NewFileSecrets(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	eng, err := engine.New(dir, sec)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	a.eng = eng
	close(a.engReady)
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("Servers did not answer once the engine existed")
	}
	select {
	case <-ready:
		t.Fatal("Ready answered before startup finished")
	case <-time.After(100 * time.Millisecond):
	}
	close(a.ready)
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("Ready did not answer after startup")
	}
}
