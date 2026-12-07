//go:build !windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"tenaxfer/internal/engine"
)

// hiddenLocal: dot files (and, on macOS, files Finder hides).
func hiddenLocal(p string, fi os.FileInfo) bool {
	return strings.HasPrefix(fi.Name(), ".") || hiddenFlag(fi)
}

// recycleBinOn: deleting p moves it to the Trash (otherwise the UI says it is deleted permanently).
func recycleBinOn(p string) bool { return trashable(p) }

// toRecycleBin: to the Trash where there is one, otherwise deleted permanently (the UI said so before).
func toRecycleBin(paths []string) error {
	for _, p := range paths {
		if trashable(p) {
			if err := trash(p); err != nil {
				return engine.Errf("moving to the Trash failed: %v", err)
			}
			continue
		}
		if err := os.RemoveAll(p); err != nil {
			return err
		}
	}
	return nil
}

// keepAwake: the computer does not sleep while a transfer runs (the screen may turn off) – a helper process
// holds the system's sleep lock and ends with Tenaxfer.
func keepAwake() func(bool) {
	var mu sync.Mutex
	var cmd *exec.Cmd
	return func(on bool) {
		mu.Lock()
		defer mu.Unlock()
		if on && cmd == nil {
			c := awakeCmd()
			if c == nil {
				return
			}
			if err := c.Start(); err != nil {
				engine.Log.Printf("keep awake: %v", err)
				return
			}
			cmd = c
			go c.Wait()
		} else if !on && cmd != nil {
			cmd.Process.Kill()
			cmd = nil
		}
	}
}

// drives: the root and the mounted disks (macOS /Volumes; Linux /media, /run/media, /mnt).
func drives() []string {
	out := []string{"/"}
	var more []string
	for _, pat := range mountGlobs() {
		m, _ := filepath.Glob(pat)
		for _, d := range m {
			if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
				continue
			}
			if r, err := filepath.EvalSymlinks(d); err == nil && r == "/" {
				continue // macOS: "Macintosh HD" → /
			}
			more = append(more, d)
		}
	}
	sort.Strings(more)
	return append(out, more...)
}

type platform struct{}

func newPlatform(a *App) *platform            { return &platform{} }
func (p *platform) hasTray() bool             { return false }
func (p *platform) tooltip([]engine.ItemView) {}
func (p *platform) close()                    {}
func (p *platform) applyTray()                {}
