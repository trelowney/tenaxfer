//go:build !windows && !linux

package engine

import "os/exec"

func killWithParent(*exec.Cmd) {}
func afterStart(*exec.Cmd)     {}
