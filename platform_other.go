//go:build !windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"strings"

	"tenaxfer/internal/engine"
)

// Only so it compiles/tests outside Windows; the app is for Windows 11.

func keepAwake() func(bool) { return func(bool) {} }
func openFile(p string)     { exec.Command("xdg-open", p).Start() }
func showInFolder(p string) { openFile(p) }
func drives() []string      { return []string{"/"} }
func hiddenLocal(p string, fi os.FileInfo) bool {
	return strings.HasPrefix(fi.Name(), ".")
}
func recycleBinOn(string) bool { return false } // deleted permanently

func toRecycleBin(paths []string) error {
	for _, p := range paths {
		if err := os.RemoveAll(p); err != nil {
			return err
		}
	}
	return nil
}
func powerCaps() PowerCaps          { return PowerCaps{Why: "Windows only"} }
func powerAction(mode string) error { return errors.New("Windows only") }
func notifyOS(dataDir, t, b string) {}

type platform struct{}

func newPlatform(a *App) *platform            { return &platform{} }
func (p *platform) hasTray() bool             { return false }
func (p *platform) tooltip([]engine.ItemView) {}
func (p *platform) close()                    {}
func (p *platform) applyTray()                {}
