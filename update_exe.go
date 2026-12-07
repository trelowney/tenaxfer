//go:build !darwin

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"tenaxfer/internal/engine"
)

// Windows and Linux: the program is one file (Tenaxfer.exe / the AppImage) – the new one is downloaded next
// to it and takes its name; the running one keeps working from the renamed file until it quits.

// updTarget: the file to replace. Linux AppImage: the AppImage itself (the program runs from a temporary
// mount of it).
func updTarget() (string, error) {
	if p := os.Getenv("APPIMAGE"); p != "" {
		return p, nil
	}
	return currentExe()
}

func updDownloadPath(target string) string { return target + ".new" }

func updPlace(target, downloaded string) error { return swapExe(target, downloaded) }

func updStart(target string) error {
	cmd := exec.Command(target, "--after-update", strconv.Itoa(os.Getpid()))
	cmd.Dir = filepath.Dir(target)
	return cmd.Start()
}

// updRollback: the new version did not start → the old one back, nothing changes for the user.
func updRollback(target string) {
	os.Rename(target, target+".new")
	os.Rename(target+".old", target)
	os.Remove(target + ".new")
}

// updCleanup: in the new version, after the old one quit – remove the old file.
func updCleanup() {
	target, err := updTarget()
	if err != nil {
		return
	}
	for i := 0; i < 20; i++ {
		err := os.Remove(target + ".old")
		if err == nil || errors.Is(err, os.ErrNotExist) {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	os.Remove(target + ".new") // a download interrupted by a crash
}

// swapExe: the running exe can be renamed (not deleted) on Windows → exe.old; the new one takes its name.
// On failure the original is put back.
func swapExe(exe, newPath string) error {
	old := exe + ".old"
	os.Remove(old) // a leftover from an earlier update
	if err := os.Rename(exe, old); err != nil {
		return engine.Errf("The update could not replace the program file: %v", err)
	}
	if err := os.Rename(newPath, exe); err != nil {
		os.Rename(old, exe)
		return engine.Errf("The update could not replace the program file: %v", err)
	}
	return nil
}
