package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The data folder of the app under its old name (Spojka-data) is taken over, never lost.
func TestAdoptLegacyDir(t *testing.T) {
	base := t.TempDir()
	old, cur := filepath.Join(base, "Spojka-data"), filepath.Join(base, "Tenaxfer-data")
	os.MkdirAll(filepath.Join(old, "webview"), 0o700)
	os.WriteFile(filepath.Join(old, "servers.json"), []byte(`[{"id":"x"}]`), 0o600)
	os.WriteFile(filepath.Join(old, "spojka.log"), []byte("log"), 0o600)

	if d := adoptLegacyDir(old, cur); d != cur {
		t.Fatalf("got %s, want %s", d, cur)
	}
	if b, err := os.ReadFile(filepath.Join(cur, "servers.json")); err != nil || string(b) != `[{"id":"x"}]` {
		t.Fatalf("servers not taken over: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(cur, "webview")); err != nil {
		t.Fatal("webview state (UI settings) not taken over")
	}
	if _, err := os.Stat(filepath.Join(cur, "tenaxfer.log")); err != nil {
		t.Fatal("log not renamed")
	}
	if _, err := os.Stat(old); err == nil {
		t.Fatal("old folder still exists")
	}

	// the new folder exists → it wins and the old one is left alone
	os.MkdirAll(old, 0o700)
	if d := adoptLegacyDir(old, cur); d != cur {
		t.Fatalf("existing new folder: got %s", d)
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatal("an old folder must never be deleted")
	}

	// fresh install: neither exists → the new name
	fresh := t.TempDir()
	if d := adoptLegacyDir(filepath.Join(fresh, "Spojka-data"), filepath.Join(fresh, "Tenaxfer-data")); d != filepath.Join(fresh, "Tenaxfer-data") {
		t.Fatalf("fresh: %s", d)
	}
}
