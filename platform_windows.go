//go:build windows

package main

import (
	"os/exec"
	"runtime"
	"syscall"

	"golang.org/x/sys/windows"
)

var setThreadExecutionState = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetThreadExecutionState")

const (
	esContinuous     = 0x80000000
	esSystemRequired = 0x00000001
)

// keepAwake: počítač neusne, dokud běží přenos (obrazovka zhasnout může).
// SetThreadExecutionState platí pro vlákno → vlastní zamčené vlákno.
func keepAwake() func(bool) {
	ch := make(chan bool, 8)
	go func() {
		runtime.LockOSThread()
		cur := false
		for on := range ch {
			if on == cur {
				continue
			}
			cur = on
			if on {
				setThreadExecutionState.Call(esContinuous | esSystemRequired)
			} else {
				setThreadExecutionState.Call(esContinuous)
			}
		}
	}()
	last := false
	return func(on bool) {
		if on != last {
			last = on
			select {
			case ch <- on:
			default:
			}
		}
	}
}

func openFile(p string) {
	c := exec.Command("rundll32", "url.dll,FileProtocolHandler", p)
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	c.Start()
}
