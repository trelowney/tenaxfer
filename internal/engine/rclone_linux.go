//go:build linux

package engine

import (
	"os/exec"
	"syscall"
)

// killWithParent: the helper program ends when Tenaxfer ends (even after a crash).
func killWithParent(c *exec.Cmd) {
	if c.SysProcAttr == nil {
		c.SysProcAttr = &syscall.SysProcAttr{}
	}
	c.SysProcAttr.Pdeathsig = syscall.SIGKILL
}

func afterStart(*exec.Cmd) {}
