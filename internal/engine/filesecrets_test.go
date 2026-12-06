package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileSecrets(t *testing.T) {
	dir := t.TempDir()
	s, _ := NewFileSecrets(dir)
	s.Set("a", "secret-password-1")
	b, _ := os.ReadFile(filepath.Join(dir, "secrets.json"))
	if strings.Contains(string(b), "secret-password-1") {
		t.Fatal("password readable in the file")
	}
	s2, _ := NewFileSecrets(dir)
	if v, _ := s2.Get("a"); v != "secret-password-1" {
		t.Fatalf("without a master password: %q", v)
	}
	// turn the master password on
	if err := s2.SetMaster("", "master123"); err != nil {
		t.Fatal(err)
	}
	s3, _ := NewFileSecrets(dir)
	if !s3.Locked() {
		t.Fatal("with a master password it must be locked after start")
	}
	if _, err := s3.Get("a"); err != ErrLocked {
		t.Fatalf("locked, yet Get: %v", err)
	}
	if s3.Unlock("spatne") != ErrBadMaster {
		t.Fatal("a wrong master password passed")
	}
	if err := s3.Unlock("master123"); err != nil {
		t.Fatal(err)
	}
	if v, _ := s3.Get("a"); v != "secret-password-1" {
		t.Fatalf("after unlocking: %q", v)
	}
	// remove the master password
	if err := s3.SetMaster("master123", ""); err != nil {
		t.Fatal(err)
	}
	s4, _ := NewFileSecrets(dir)
	if v, _ := s4.Get("a"); s4.Locked() || v != "secret-password-1" {
		t.Fatalf("after removal: locked=%v %q", s4.Locked(), v)
	}
}
