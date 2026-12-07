//go:build linux

package main

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"tenaxfer/internal/engine"
)

func openFile(p string) { exec.Command("xdg-open", p).Start() }

// showInFolder: the file manager with the file selected (freedesktop FileManager1), else just its folder.
func showInFolder(p string) {
	u := (&url.URL{Scheme: "file", Path: p}).String()
	err := exec.Command("gdbus", "call", "--session", "--dest", "org.freedesktop.FileManager1", "--object-path",
		"/org/freedesktop/FileManager1", "--method", "org.freedesktop.FileManager1.ShowItems", "['"+strings.ReplaceAll(u, "'", "%27")+"']", "").Run()
	if err != nil {
		openFile(filepath.Dir(p))
	}
}

func hiddenFlag(os.FileInfo) bool { return false }

func mountGlobs() []string {
	u := os.Getenv("USER")
	return []string{"/media/" + u + "/*", "/run/media/" + u + "/*", "/mnt/*"}
}

// awakeCmd: systemd's sleep lock for as long as Tenaxfer runs (tail exits with it; Pdeathsig if it crashes).
func awakeCmd() *exec.Cmd {
	if _, err := exec.LookPath("systemd-inhibit"); err != nil {
		return nil
	}
	c := exec.Command("systemd-inhibit", "--what=sleep:idle", "--who=Tenaxfer", "--why=Transfers are running", "--mode=block",
		"tail", "--pid="+strconv.Itoa(os.Getpid()), "-f", "/dev/null")
	c.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	return c
}

// ---- Trash (freedesktop.org Trash specification: what file managers use) ----

func devOf(p string) (uint64, bool) {
	var st syscall.Stat_t
	if syscall.Lstat(p, &st) != nil {
		return 0, false
	}
	return uint64(st.Dev), true
}

// trashDir: where p goes – the home Trash on the home's disk, else <top of p's disk>/.Trash-<uid>.
func trashDir(p string) (string, bool) {
	dev, ok := devOf(p)
	if !ok {
		return "", false
	}
	data := os.Getenv("XDG_DATA_HOME")
	if data == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return "", false
		}
		data = filepath.Join(h, ".local", "share")
	}
	home := filepath.Join(data, "Trash")
	// the home Trash's disk: its nearest existing folder
	for d := home; ; d = filepath.Dir(d) {
		if hd, ok := devOf(d); ok {
			if hd == dev {
				return home, true
			}
			break
		}
		if d == "/" {
			break
		}
	}
	top := filepath.Dir(p)
	for top != "/" {
		up := filepath.Dir(top)
		if d, ok := devOf(up); !ok || d != dev {
			break
		}
		top = up
	}
	if fs := fsType(top); fs == "nfs" || fs == "nfs4" || fs == "cifs" || fs == "smb3" || strings.HasPrefix(fs, "fuse.sshfs") {
		return "", false // a network disk: deleted on the server, as Windows does
	}
	t := filepath.Join(top, ".Trash-"+strconv.Itoa(os.Getuid()))
	if os.MkdirAll(filepath.Join(t, "files"), 0o700) != nil || os.MkdirAll(filepath.Join(t, "info"), 0o700) != nil {
		return "", false
	}
	return t, true
}

func fsType(mount string) string {
	b, _ := os.ReadFile("/proc/self/mounts")
	best, typ := "", ""
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) >= 3 && strings.HasPrefix(mount+"/", strings.TrimSuffix(f[1], "/")+"/") && len(f[1]) >= len(best) {
			best, typ = f[1], f[2]
		}
	}
	return typ
}

func trashable(p string) bool {
	_, ok := trashDir(p)
	return ok
}

func trash(p string) error {
	abs, err := filepath.Abs(p)
	if err != nil {
		return err
	}
	t, ok := trashDir(abs)
	if !ok {
		return errors.New("no Trash on this disk")
	}
	if err := os.MkdirAll(filepath.Join(t, "files"), 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(t, "info"), 0o700); err != nil {
		return err
	}
	base := filepath.Base(abs)
	for i := 1; ; i++ {
		name := base
		if i > 1 {
			ext := filepath.Ext(base)
			name = fmt.Sprintf("%s.%d%s", strings.TrimSuffix(base, ext), i, ext)
		}
		info := filepath.Join(t, "info", name+".trashinfo")
		f, err := os.OpenFile(info, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // reserves the name
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return err
		}
		pth := abs
		if !strings.HasSuffix(t, "/Trash") { // a disk's own Trash stores the path relative to the disk
			if r, err := filepath.Rel(filepath.Dir(t), abs); err == nil {
				pth = r
			}
		}
		fmt.Fprintf(f, "[Trash Info]\nPath=%s\nDeletionDate=%s\n", (&url.URL{Path: pth}).EscapedPath(), time.Now().Format("2006-01-02T15:04:05"))
		f.Close()
		if err := os.Rename(abs, filepath.Join(t, "files", name)); err != nil {
			os.Remove(info)
			return err
		}
		return nil
	}
}

// ---- power ----

func login1(method string) string {
	out, err := exec.Command("busctl", "call", "org.freedesktop.login1", "/org/freedesktop/login1", "org.freedesktop.login1.Manager", method).Output()
	if err != nil {
		return ""
	}
	return strings.Trim(strings.TrimPrefix(strings.TrimSpace(string(out)), "s "), `"`)
}

func powerCaps() PowerCaps {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return PowerCaps{Why: engine.T("this system cannot be put to sleep or shut down by an app")}
	}
	pc := PowerCaps{Sleep: login1("CanSuspend") != "no", Hibernate: login1("CanHibernate") == "yes"}
	if !pc.Hibernate {
		pc.Why = engine.T("Hibernation is not available on this system.")
	}
	return pc
}

func powerAction(mode string) error {
	arg := map[string]string{"shutdown": "poweroff", "sleep": "suspend", "hibernate": "hibernate"}[mode]
	if arg == "" {
		return nil
	}
	if out, err := exec.Command("systemctl", arg).CombinedOutput(); err != nil {
		return engine.Errf("%s failed: %s", arg, strings.TrimSpace(string(out)))
	}
	return nil
}

// ---- notifications ----

func notifyOS(dataDir, title, body string) {
	if _, err := exec.LookPath("notify-send"); err == nil {
		if err := exec.Command("notify-send", "-a", "Tenaxfer", title, body).Run(); err == nil {
			return
		}
	}
	q := func(s string) string { return "'" + strings.NewReplacer(`\`, `\\`, "'", `\'`).Replace(s) + "'" }
	if err := exec.Command("gdbus", "call", "--session", "--dest", "org.freedesktop.Notifications", "--object-path", "/org/freedesktop/Notifications",
		"--method", "org.freedesktop.Notifications.Notify", "Tenaxfer", "0", "", q(title), q(body), "[]", "{}", "-1").Run(); err != nil {
		engine.Log.Printf("notification failed: %v", err)
	}
}
