package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"tenaxfer/internal/engine"
)

// deleteTree: deletes p and everything in it, calling n once per deleted file. A symlink or junction is
// deleted itself – never followed (that could delete data elsewhere). A read-only file is made writable
// first (Windows refuses to delete it otherwise; Explorer does the same).
func deleteTree(p string, n func()) error {
	p = filepath.Clean(p)
	if p == filepath.Dir(p) || p == "." || p == "" {
		return engine.Err("this cannot be deleted")
	}
	fi, err := os.Lstat(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if fi.IsDir() && fi.Mode()&(fs.ModeSymlink|fs.ModeIrregular) == 0 {
		l, err := os.ReadDir(p)
		if err != nil {
			return err
		}
		for _, e := range l {
			if err := deleteTree(filepath.Join(p, e.Name()), n); err != nil {
				return err
			}
		}
		return removeWritable(p)
	}
	if err := removeWritable(p); err != nil {
		return err
	}
	if !fi.IsDir() {
		n()
	}
	return nil
}

func removeWritable(p string) error {
	err := os.Remove(p)
	if err != nil && errors.Is(err, fs.ErrPermission) {
		if fi, lerr := os.Lstat(p); lerr == nil && fi.Mode()&fs.ModeSymlink == 0 && fi.Mode().Perm()&0o200 == 0 {
			if os.Chmod(p, fi.Mode().Perm()|0o200) == nil {
				err = os.Remove(p)
			}
		}
	}
	return err
}
