//go:build darwin

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"tenaxfer/internal/engine"
)

// macOS: the program is the Tenaxfer.app folder. The update (a zip of the new Tenaxfer.app) is unpacked next
// to it, the old app is moved aside and the new one takes its place; the old one is removed after it quits.

// updTarget: the .app the running program belongs to.
func updTarget() (string, error) {
	exe, err := currentExe()
	if err != nil {
		return "", err
	}
	app := filepath.Dir(filepath.Dir(filepath.Dir(exe))) // Tenaxfer.app/Contents/MacOS/Tenaxfer
	if !strings.HasSuffix(app, ".app") {
		return "", engine.Err("This copy of Tenaxfer is not an app – download the new version from the website.")
	}
	if strings.Contains(app, "/AppTranslocation/") {
		// macOS runs a downloaded app from a hidden read-only copy until it is moved
		return "", engine.Err("Move Tenaxfer to the Applications folder first (drag it there in Finder), start it from there and update again.")
	}
	if syscall.Access(filepath.Dir(app), 2) != nil { // W_OK
		return "", engine.Errf("Tenaxfer cannot write to %s – move the app to a folder you can change (e.g. Applications) and update again.", filepath.Dir(app))
	}
	return app, nil
}

func updWork(app string) string { return filepath.Join(filepath.Dir(app), ".Tenaxfer-update") }
func updOld(app string) string  { return filepath.Join(filepath.Dir(app), ".Tenaxfer-old.app") }

func updDownloadPath(app string) string {
	w := updWork(app)
	os.RemoveAll(w)
	os.MkdirAll(w, 0o755)
	return filepath.Join(w, "Tenaxfer.zip")
}

func updPlace(app, zip string) error {
	w := updWork(app)
	out := filepath.Join(w, "x")
	if b, err := exec.Command("ditto", "-x", "-k", zip, out).CombinedOutput(); err != nil {
		return engine.Errf("The update could not be unpacked: %s", strings.TrimSpace(string(b)))
	}
	nw := filepath.Join(out, "Tenaxfer.app")
	if fi, err := os.Stat(filepath.Join(nw, "Contents", "MacOS", "Tenaxfer")); err != nil || fi.Mode()&0o111 == 0 {
		return engine.Err("The downloaded update is damaged (wrong size or checksum) – nothing was changed.")
	}
	exec.Command("xattr", "-dr", "com.apple.quarantine", nw).Run() // as the user's own app – no "downloaded from the Internet" question
	old := updOld(app)
	os.RemoveAll(old)
	if err := os.Rename(app, old); err != nil {
		return engine.Errf("The update could not replace the program file: %v", err)
	}
	if err := os.Rename(nw, app); err != nil {
		os.Rename(old, app)
		return engine.Errf("The update could not replace the program file: %v", err)
	}
	return nil
}

func updStart(app string) error {
	return exec.Command("open", "-n", app, "--args", "--after-update", strconv.Itoa(os.Getpid())).Run()
}

func updRollback(app string) {
	failed := filepath.Join(updWork(app), "failed.app")
	if os.Rename(app, failed) == nil {
		os.Rename(updOld(app), app)
	}
	os.RemoveAll(updWork(app))
}

func updCleanup() {
	app, err := updTarget()
	if err != nil {
		return
	}
	for i := 0; i < 20; i++ {
		if os.RemoveAll(updOld(app)) == nil {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	os.RemoveAll(updWork(app))
}
