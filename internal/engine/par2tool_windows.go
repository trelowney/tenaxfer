//go:build windows

package engine

import (
	"os/exec"
	"syscall"
)

// hideProc: no console window flashing up (CREATE_NO_WINDOW).
func hideProc(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
}
