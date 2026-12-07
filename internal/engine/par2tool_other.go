//go:build !windows && !(linux && amd64) && !darwin

package engine

import (
	"os"
	"os/exec"
)

// par2Path: outside Windows (tests, development) the par2 of the system or TENAXFER_PAR2.
func (e *Engine) par2Path() (string, error) {
	if p := os.Getenv("TENAXFER_PAR2"); p != "" {
		return p, nil
	}
	return exec.LookPath("par2")
}
