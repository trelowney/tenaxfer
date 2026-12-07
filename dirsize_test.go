package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"tenaxfer/internal/engine"
)

// Info on a folder on this PC: real files, nested folders, a link not followed.
func TestLocalDirSize(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "a", "b"), 0o755)
	os.WriteFile(filepath.Join(root, "x"), make([]byte, 100), 0o644)
	os.WriteFile(filepath.Join(root, "a", "y"), make([]byte, 2000), 0o644)
	os.WriteFile(filepath.Join(root, "a", "b", "z"), make([]byte, 30000), 0o644)
	_ = os.Symlink(filepath.Join(root, "a"), filepath.Join(root, "link")) // may fail on Windows without rights
	pr, err := engine.WalkSize(context.Background(), root, func(d, n string) string { return filepath.Join(d, n) }, readDirInfo, nil)
	if err != nil || !pr.Done || pr.Dirs != 2 {
		t.Fatalf("%+v %v", pr, err)
	}
	if pr.Bytes < 32100 || pr.Bytes > 32100+4096 || pr.Files < 3 || pr.Files > 4 {
		t.Fatalf("wrong totals (link followed?): %+v", pr)
	}
	if _, err := engine.WalkSize(context.Background(), filepath.Join(root, "missing"), func(d, n string) string { return filepath.Join(d, n) }, readDirInfo, nil); err == nil {
		t.Fatal("a missing folder must fail")
	}
}
