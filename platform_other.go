//go:build !windows

package main

import "os/exec"

func keepAwake() func(bool) { return func(bool) {} }

func openFile(p string) { exec.Command("xdg-open", p).Start() }
