//go:build !windows

package main

import (
	"os"
	"syscall"
	"time"
)

func waitForExit(pid int, max time.Duration) {
	p, err := os.FindProcess(pid)
	if err != nil {
		return
	}
	for end := time.Now().Add(max); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if p.Signal(syscall.Signal(0)) != nil {
			return
		}
	}
}

func setInstalledVersion(string) {}
