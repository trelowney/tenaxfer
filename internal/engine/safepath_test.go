package engine

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestSafeJoin(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cil")
	for _, rel := range []string{`..\..\Startup\x.exe`, `../../etc/x`, `C:\Windows\x.dll`, `a/../../b`, `složka/..\..\x`, `CON`, `nul.txt`, `x:y*?.mkv`, "tečka. ", `\\server\share\x`} {
		p, err := SafeJoin(dir, rel)
		if err != nil {
			continue
		}
		r, _ := filepath.Rel(dir, p)
		if r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) || filepath.IsAbs(r) {
			t.Fatalf("%q → %q je mimo cíl", rel, p)
		}
		base := filepath.Base(p)
		if strings.ContainsAny(base, `\/:*?"<>|`) || strings.EqualFold(base, "CON") || strings.HasSuffix(base, ".") || strings.HasSuffix(base, " ") {
			t.Fatalf("%q → neplatné jméno %q", rel, base)
		}
	}
	if p, _ := SafeJoin(dir, "Filmy/Dune (2024).mkv"); p != filepath.Join(dir, "Filmy", "Dune (2024).mkv") {
		t.Fatalf("běžné jméno změněno: %q", p)
	}
}
