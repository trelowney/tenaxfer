package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDeleteTreeCountsAndNeverFollowsLinks(t *testing.T) {
	base := t.TempDir()
	outside := filepath.Join(base, "outside")
	os.MkdirAll(outside, 0o755)
	keep := filepath.Join(outside, "keep.txt")
	os.WriteFile(keep, []byte("x"), 0o644)
	tree := filepath.Join(base, "tree")
	for _, f := range []string{"1", "a/2", "a/3", "a/b/4"} {
		p := filepath.Join(tree, filepath.FromSlash(f))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("data"), 0o644)
	}
	os.Chmod(filepath.Join(tree, "a", "3"), 0o444) // read-only
	os.MkdirAll(filepath.Join(tree, "empty"), 0o755)
	linked := false
	if err := os.Symlink(outside, filepath.Join(tree, "a", "link")); err == nil {
		linked = true
	}
	if err := makeJunction(outside, filepath.Join(tree, "junction")); err == nil {
		linked = true
	}
	n := 0
	if err := deleteTree(tree, func() { n++ }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(tree); !os.IsNotExist(err) {
		t.Fatalf("tree still there: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("a link was followed – the file outside is gone: %v", err)
	}
	if n < 4 || n > 6 { // 4 files (+ the links themselves where they are files)
		t.Fatalf("counted %d", n)
	}
	t.Logf("deleted, counted %d, links tested: %v", n, linked)
	if err := deleteTree(filepath.Join(base, "missing"), func() {}); err != nil {
		t.Fatalf("a missing path: %v", err)
	}
	if err := deleteTree(filepath.VolumeName(base)+string(filepath.Separator), func() {}); err == nil {
		t.Fatal("the root of a drive was accepted")
	}
}
