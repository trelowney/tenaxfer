//go:build !darwin

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSwapExe(t *testing.T) {
	d := t.TempDir()
	exe, nw := filepath.Join(d, "Tenaxfer.exe"), filepath.Join(d, "Tenaxfer.exe.new")
	os.WriteFile(exe, []byte("old"), 0o755)
	os.WriteFile(exe+".old", []byte("leftover"), 0o755)
	os.WriteFile(nw, []byte("new"), 0o755)
	if err := swapExe(exe, nw); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(exe); string(b) != "new" {
		t.Fatalf("exe = %q", b)
	}
	if b, _ := os.ReadFile(exe + ".old"); string(b) != "old" {
		t.Fatalf("exe.old = %q", b)
	}
	// the new file is missing → the original stays in place
	if err := swapExe(exe, filepath.Join(d, "missing")); err == nil {
		t.Fatal("swap without a new file succeeded")
	}
	if b, _ := os.ReadFile(exe); string(b) != "new" {
		t.Fatalf("after a failed swap exe = %q", b)
	}
}
