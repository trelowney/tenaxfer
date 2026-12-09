//go:build uitest

package main

// A build for testing the real window (go build -tags uitest): TENAXFER_UITEST=<script.js> runs the script in
// the window after start. The script clicks through the UI and reports with UITestReport; UITestShot takes a
// screenshot of the screen, UITestFile checks files on disk. A local SFTP server (user "u", password "p",
// TENAXFER_UITEST_SFTP=<folder>) is started for it. Never part of a release.

import (
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"time"

	"github.com/pkg/sftp"
	"github.com/wailsapp/wails/v2/pkg/runtime"
	"golang.org/x/crypto/ssh"
)

func init() { uiTestHook = runUITest }

func runUITest(a *App) {
	script := os.Getenv("TENAXFER_UITEST")
	if script == "" {
		return
	}
	js, err := os.ReadFile(script)
	if err != nil {
		a.UITestReport("FAIL script: " + err.Error())
		return
	}
	port, hport := 0, 0
	if dir := os.Getenv("TENAXFER_UITEST_SFTP"); dir != "" {
		if port, err = uiTestSFTP(dir); err != nil {
			a.UITestReport("FAIL sftp server: " + err.Error())
		}
		// the same folder over plain HTTP (with Range) for Add links…
		if ln, err := net.Listen("tcp", "127.0.0.1:0"); err == nil {
			hport = ln.Addr().(*net.TCPAddr).Port
			go http.Serve(ln, http.FileServer(http.Dir(dir)))
		}
	}
	time.Sleep(1500 * time.Millisecond)       // the window has loaded its state
	vars := os.Getenv("TENAXFER_UITEST_VARS") // a JSON object for the script (folders, file sizes)
	if vars == "" {
		vars = "{}"
	}
	runtime.WindowExecJS(a.ctx, fmt.Sprintf("window.__ut=Object.assign({port:%d,http:%d,os:%q,home:%q,remote:%q},%s);\n", port, hport, goruntime.GOOS, os.Getenv("HOME"), os.Getenv("TENAXFER_UITEST_SFTP"), vars)+string(js))
	go func() { // a hung script must not keep the test running forever
		time.Sleep(10 * time.Minute)
		a.UITestReport("FAIL the script did not finish in 10 minutes")
		a.UITestReport("DONE")
	}()
}

func uiTestOut() string {
	if d := os.Getenv("TENAXFER_UITEST_OUT"); d != "" {
		return d
	}
	return "."
}

// UITestReport: one line of the result (PASS/FAIL …); "DONE" ends the app.
func (a *App) UITestReport(line string) {
	fmt.Println("UITEST " + line)
	f, err := os.OpenFile(filepath.Join(uiTestOut(), "uitest.txt"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err == nil {
		fmt.Fprintln(f, line)
		f.Close()
	}
	if line == "DONE" {
		go func() { time.Sleep(300 * time.Millisecond); a.Quit() }()
	}
}

// UITestShot: a screenshot of the whole screen → <out>/<name>.png.
func (a *App) UITestShot(name string) string {
	p := filepath.Join(uiTestOut(), name+".png")
	var c *exec.Cmd
	if goruntime.GOOS == "darwin" {
		c = exec.Command("screencapture", "-x", p)
	} else {
		c = exec.Command("import", "-window", "root", p)
	}
	if out, err := c.CombinedOutput(); err != nil {
		return err.Error() + " " + string(out)
	}
	return ""
}

// UITestFile: the file's size (-1 = missing).
func (a *App) UITestFile(p string) int64 {
	fi, err := os.Stat(p)
	if err != nil {
		return -1
	}
	return fi.Size()
}

// UITestFind: is a file with this name anywhere under dir (e.g. in the Trash)?
func (a *App) UITestFind(dir, name string) bool {
	found := false
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Name() == name {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

func uiTestSFTP(dir string) (int, error) {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return 0, err
	}
	cfg := &ssh.ServerConfig{PasswordCallback: func(c ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
		if c.User() == "u" && string(p) == "p" {
			return nil, nil
		}
		return nil, io.EOF
	}}
	cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				sc, chans, reqs, err := ssh.NewServerConn(nc, cfg)
				if err != nil {
					nc.Close()
					return
				}
				defer sc.Close()
				go ssh.DiscardRequests(reqs)
				for nch := range chans {
					if nch.ChannelType() != "session" {
						nch.Reject(ssh.UnknownChannelType, "")
						continue
					}
					ch, creqs, err := nch.Accept()
					if err != nil {
						continue
					}
					go func() {
						for r := range creqs {
							if r.Type == "subsystem" && strings.HasSuffix(string(r.Payload), "sftp") {
								r.Reply(true, nil)
								srv, _ := sftp.NewServer(ch, sftp.WithServerWorkingDirectory(dir))
								srv.Serve()
								srv.Close()
								ch.Close()
								return
							}
							if r.WantReply {
								r.Reply(false, nil)
							}
						}
					}()
				}
			}()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, nil
}
