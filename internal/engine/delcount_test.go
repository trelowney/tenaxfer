package engine

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// Deleting a folder on the server reports how many files are gone (the UI shows it while a big folder is
// deleted) – on every protocol that deletes file by file.
func TestDeleteCountsFiles(t *testing.T) {
	type pr struct {
		name string
		mk   func(t *testing.T) (*protoEnv, *Engine)
	}
	for _, c := range []pr{
		{"sftp", func(t *testing.T) (*protoEnv, *Engine) {
			ev := newEnv(t)
			return &protoEnv{env: ev, root: ev.rdir}, ev.engine(settings(4, 1))
		}},
		{"ftp", func(t *testing.T) (*protoEnv, *Engine) {
			fe := newFTPEnv(t, "ftp", false)
			return fe.protoEnv, fe.engine(settings(4, 1))
		}},
		{"s3", func(t *testing.T) (*protoEnv, *Engine) {
			se := newS3Env(t)
			return se.protoEnv, se.engine(settings(4, 1))
		}},
		{"azure", func(t *testing.T) (*protoEnv, *Engine) {
			ae := newAzEnv(t)
			return ae.protoEnv, ae.engine(settings(4, 1))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			pe, e := c.mk(t)
			defer e.Close()
			checkDeleteCount(t, pe, e)
		})
	}
}

// SMB separately: CI runs it in the shard that has Samba (TestSMB*).
func TestSMBDeleteCountsFiles(t *testing.T) {
	pe := newSMBEnv(t)
	e := pe.engine(settings(4, 1))
	defer e.Close()
	checkDeleteCount(t, pe, e)
}

func checkDeleteCount(t *testing.T, pe *protoEnv, e *Engine) {
	t.Helper()
	tree := filepath.Join(pe.ldir, "tree")
	for _, f := range []string{"1.bin", "a/2.bin", "a/3.bin", "a/b/4.bin", "a/b/5.bin", "c/6.bin", "c/d/e/7.bin"} {
		p := filepath.Join(tree, filepath.FromSlash(f))
		os.MkdirAll(filepath.Dir(p), 0o755)
		randFile(t, p, 3000)
	}
	if _, err := e.EnqueueUpload(pe.sv.ID, []string{tree}, pe.root); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e, 60*time.Second)
	var mu sync.Mutex
	var seen []int64
	err := e.DeleteCount(pe.sv.ID, []string{pe.rp("tree")}, func(n int64) { mu.Lock(); seen = append(seen, n); mu.Unlock() })
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) == 0 || seen[len(seen)-1] != 7 {
		t.Fatalf("reported %v, want 7 at the end", seen)
	}
	for i := 1; i < len(seen); i++ {
		if seen[i] < seen[i-1] {
			t.Fatalf("count went down: %v", seen)
		}
	}
	l, err := e.ListDir(pe.sv.ID, pe.root)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range l {
		if x.Name == "tree" {
			t.Fatal("the folder is still there")
		}
	}
	// a single file counts as one
	one := filepath.Join(pe.ldir, "one.bin")
	randFile(t, one, 10)
	e.ClearDone()
	e.EnqueueUpload(pe.sv.ID, []string{one}, pe.root)
	waitDone(t, e, 30*time.Second)
	seen = nil
	if err := e.DeleteCount(pe.sv.ID, []string{pe.rp("one.bin")}, func(n int64) { mu.Lock(); seen = append(seen, n); mu.Unlock() }); err != nil || seen[len(seen)-1] != 1 {
		t.Fatalf("single file: %v %v", seen, err)
	}
}

// Deleting a symlink to a folder on an SMB share deletes the link only – never the folder it points to.
func TestSMBDeleteDoesNotFollowSymlink(t *testing.T) {
	pe := newSMBEnv(t)
	e := pe.engine(settings(4, 1))
	defer e.Close()
	keep := filepath.Join(pe.rdir, "keep")
	os.MkdirAll(keep, 0o777)
	randFile(t, filepath.Join(keep, "precious.bin"), 100)
	os.MkdirAll(filepath.Join(pe.rdir, "tree"), 0o777)
	randFile(t, filepath.Join(pe.rdir, "tree", "a.bin"), 100)
	if err := os.Symlink("../keep", filepath.Join(pe.rdir, "tree", "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("keep", filepath.Join(pe.rdir, "toplink")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{keep, filepath.Join(pe.rdir, "tree")} { // the Samba user (not root) must be able to delete
		os.Chmod(p, 0o777)
	}
	os.Chmod(filepath.Join(pe.rdir, "tree", "a.bin"), 0o666)
	for _, p := range []string{"toplink", "tree"} {
		if err := e.DeleteCount(pe.sv.ID, []string{pe.rp(p)}, nil); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if _, err := os.Stat(filepath.Join(keep, "precious.bin")); err != nil {
			t.Fatalf("deleting %s deleted the link's target: %v", p, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(pe.rdir, "tree")); !os.IsNotExist(err) {
		t.Fatalf("tree not deleted: %v", err)
	}
}
