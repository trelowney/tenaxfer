//go:build !windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"strings"

	"spojka/internal/engine"
)

// Jen aby šlo kompilovat/testovat mimo Windows; aplikace je pro Windows 11.

func keepAwake() func(bool) { return func(bool) {} }
func openFile(p string)     { exec.Command("xdg-open", p).Start() }
func showInFolder(p string) { openFile(p) }
func drives() []string      { return []string{"/"} }
func hiddenLocal(p string, fi os.FileInfo) bool {
	return strings.HasPrefix(fi.Name(), ".")
}
func toRecycleBin(paths []string) error {
	for _, p := range paths {
		if err := os.RemoveAll(p); err != nil {
			return err
		}
	}
	return nil
}
func powerCaps() PowerCaps          { return PowerCaps{Why: "jen Windows"} }
func powerAction(mode string) error { return errors.New("jen Windows") }
func notifyOS(dataDir, t, b string) {}

type platform struct{}

func newPlatform(a *App) *platform            { return &platform{} }
func (p *platform) hasTray() bool             { return false }
func (p *platform) tooltip([]engine.ItemView) {}
func (p *platform) close()                    {}
func (p *platform) applyTray()                {}
