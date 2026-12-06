package main

import (
	"path/filepath"
	"testing"
)

// Nad kořenem disku je „Tento počítač“ (""), odtud se jde do disků; výš už ne.
func TestLocalRootLevel(t *testing.T) {
	a := &App{}
	root := filepath.VolumeName(t.TempDir()) + string(filepath.Separator)
	if p := a.LocalParent(root); p != "" {
		t.Fatalf("rodič kořene %q má být \"\" (Tento počítač), je %q", root, p)
	}
	l, err := a.ListLocal("")
	if err != nil || len(l) == 0 {
		t.Fatalf("Tento počítač: %v, %d položek", err, len(l))
	}
	found := false
	for _, e := range l {
		if !e.IsDir {
			t.Fatalf("%s není složka", e.Name)
		}
		if e.Path == root {
			found = true
		}
	}
	if !found {
		t.Fatalf("disk %q chybí v %+v", root, l)
	}
}
