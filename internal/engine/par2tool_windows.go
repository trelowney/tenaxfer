//go:build windows

package engine

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
)

// par2cmdline-turbo 1.5.0 (GPL-2.0-or-later, source in third_party/par2cmdline-turbo) inside Tenaxfer.exe:
// the in-app update replaces only the exe, so a separate par2.exe would go missing (portable) or stale.
//
//go:embed par2bin/par2cmdline-turbo-1.5.0-win-x64.zip
var par2Zip []byte

const par2ExeSHA256 = "36ce11d92c895a552485ba8cb1ad4b92ca62a00333f1aa6308daafbc371e69e9"

var par2Mu sync.Mutex

// par2Path: par2.exe unpacked into the data folder (once; checked by SHA-256 every time, a damaged or
// replaced file is written again).
func (e *Engine) par2Path() (string, error) {
	if p := os.Getenv("TENAXFER_PAR2"); p != "" {
		return p, nil
	}
	par2Mu.Lock()
	defer par2Mu.Unlock()
	dst := filepath.Join(e.p.dir, "tools", "par2-1.5.0.exe")
	if b, err := os.ReadFile(dst); err == nil && sha256hex(b) == par2ExeSHA256 {
		return dst, nil
	}
	zr, err := zip.NewReader(bytes.NewReader(par2Zip), int64(len(par2Zip)))
	if err != nil {
		return "", err
	}
	for _, f := range zr.File {
		if f.Name != "par2.exe" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return "", err
		}
		b, err := io.ReadAll(io.LimitReader(rc, 64<<20))
		rc.Close()
		if err != nil {
			return "", err
		}
		if sha256hex(b) != par2ExeSHA256 {
			return "", Err("the built-in par2.exe is damaged")
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return "", err
		}
		tmp := dst + ".tmp"
		if err := writeFileSync(tmp, b); err != nil {
			return "", err
		}
		os.Remove(dst)
		if err := os.Rename(tmp, dst); err != nil {
			return "", err
		}
		return dst, nil
	}
	return "", Err("par2.exe is missing in the build")
}

func sha256hex(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// hideProc: no console window flashing up (CREATE_NO_WINDOW).
func hideProc(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
}
