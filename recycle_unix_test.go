//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Deleting on this computer: files and folders go to the system's Trash (where Finder / the file manager shows
// them and can put them back), two with the same name both stay there.
func TestToTrash(t *testing.T) {
	dir := t.TempDir()
	var trashFiles string
	if runtime.GOOS == "linux" {
		data := t.TempDir() // the home Trash on the same disk as dir
		t.Setenv("XDG_DATA_HOME", data)
		trashFiles = filepath.Join(data, "Trash", "files")
	} else {
		h, _ := os.UserHomeDir()
		trashFiles = filepath.Join(h, ".Trash")
	}
	if !recycleBinOn(dir) {
		t.Fatal("a local disk has no Trash")
	}
	name := "tenaxfer-trash-test-" + filepath.Base(dir)
	mk := func(sub string) string {
		p := filepath.Join(dir, sub, name+".txt")
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte("data of "+sub), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	a, b := mk("a"), mk("b")
	folder := filepath.Join(dir, name+"-folder")
	os.MkdirAll(filepath.Join(folder, "inner"), 0o755)
	os.WriteFile(filepath.Join(folder, "inner", "x"), []byte("x"), 0o644)
	if err := toRecycleBin([]string{a, b, folder}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{a, b, folder} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatalf("%s is still there", p)
		}
	}
	l, _ := os.ReadDir(trashFiles)
	var got []string
	for _, e := range l {
		if strings.HasPrefix(e.Name(), name) {
			got = append(got, e.Name())
			t.Cleanup(func() { os.RemoveAll(filepath.Join(trashFiles, e.Name())) })
		}
	}
	if len(got) != 3 {
		t.Fatalf("in the Trash: %v", got)
	}
	if runtime.GOOS == "linux" {
		info, err := os.ReadFile(filepath.Join(filepath.Dir(trashFiles), "info", name+".txt.trashinfo"))
		if err != nil || !strings.Contains(string(info), "Path="+a) && !strings.Contains(string(info), "Path="+b) {
			t.Fatalf("trashinfo: %s %v", info, err)
		}
	}
	if _, err := os.Stat(filepath.Join(trashFiles, name+"-folder", "inner", "x")); err != nil {
		t.Fatalf("the folder in the Trash: %v", err)
	}
}
