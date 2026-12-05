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
	s.Set("a", "tajne-heslo-1")
	b, _ := os.ReadFile(filepath.Join(dir, "secrets.json"))
	if strings.Contains(string(b), "tajne-heslo-1") {
		t.Fatal("heslo v souboru čitelně")
	}
	s2, _ := NewFileSecrets(dir)
	if v, _ := s2.Get("a"); v != "tajne-heslo-1" {
		t.Fatalf("bez hlavního hesla: %q", v)
	}
	// zapnout hlavní heslo
	if err := s2.SetMaster("", "master123"); err != nil {
		t.Fatal(err)
	}
	s3, _ := NewFileSecrets(dir)
	if !s3.Locked() {
		t.Fatal("s hlavním heslem má být po startu zamčeno")
	}
	if _, err := s3.Get("a"); err != ErrLocked {
		t.Fatalf("zamčeno, ale Get: %v", err)
	}
	if s3.Unlock("spatne") != ErrBadMaster {
		t.Fatal("špatné hlavní heslo prošlo")
	}
	if err := s3.Unlock("master123"); err != nil {
		t.Fatal(err)
	}
	if v, _ := s3.Get("a"); v != "tajne-heslo-1" {
		t.Fatalf("po odemčení: %q", v)
	}
	// zrušit hlavní heslo
	if err := s3.SetMaster("master123", ""); err != nil {
		t.Fatal(err)
	}
	s4, _ := NewFileSecrets(dir)
	if v, _ := s4.Get("a"); s4.Locked() || v != "tajne-heslo-1" {
		t.Fatalf("po zrušení: locked=%v %q", s4.Locked(), v)
	}
}
