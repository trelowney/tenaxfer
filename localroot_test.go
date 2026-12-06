package main

import (
	"path/filepath"
	"testing"
)

// Above a drive root is "This PC" (""), from there into the drives; no higher.
func TestLocalRootLevel(t *testing.T) {
	a := &App{}
	root := filepath.VolumeName(t.TempDir()) + string(filepath.Separator)
	if p := a.LocalParent(root); p != "" {
		t.Fatalf("parent of root %q must be \"\" (This PC), got %q", root, p)
	}
	l, err := a.ListLocal("")
	if err != nil || len(l) == 0 {
		t.Fatalf("This PC: %v, %d entries", err, len(l))
	}
	found := false
	for _, e := range l {
		if !e.IsDir {
			t.Fatalf("%s is not a folder", e.Name)
		}
		if e.Path == root {
			found = true
		}
	}
	if !found {
		t.Fatalf("drive %q missing in %+v", root, l)
	}
}
