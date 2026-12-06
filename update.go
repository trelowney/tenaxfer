package main

// Self-update: the app looks for a newer release, and after the user confirms it downloads the new exe,
// verifies its SHA-256, swaps it for the running one and restarts. Works the same for the portable
// exe and the installed one (the installer puts it in a per-user folder, so no admin rights are needed).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"

	"tenaxfer/internal/engine"
)

// The manifest of the newest release (latest.json is a release asset). GitHub serves "latest" without the API rate limit.
const updateManifestURL = "https://github.com/trelowney/tenaxfer/releases/latest/download/latest.json"

// only binaries from this repository's releases are accepted
const updateAssetPrefix = "https://github.com/trelowney/tenaxfer/releases/download/"

// installedMarker: created by the installer next to the exe → installed (data in %APPDATA%), otherwise portable.
const installedMarker = "tenaxfer-installed.ini"

type updateAsset struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type updateManifest struct {
	Version string      `json:"version"`
	Notes   string      `json:"notes"`
	Exe     updateAsset `json:"exe"`
}

// UpdateInfo = what the UI gets from CheckUpdate.
type UpdateInfo struct {
	Current   string `json:"current"`
	Latest    string `json:"latest"`
	Available bool   `json:"available"`
	Notes     string `json:"notes"`
}

type updater struct {
	mu       sync.Mutex
	found    *updateManifest
	applying bool
}

// manifestURL: TENAXFER_UPDATE_URL replaces the address (tests serve their own releases locally).
func manifestURL() (string, bool) {
	if u := os.Getenv("TENAXFER_UPDATE_URL"); u != "" {
		return u, true
	}
	return updateManifestURL, false
}

// parseVersion "v1.2.3" → [1 2 3]; anything else (dev builds, test tags with a dash) → not a release.
func parseVersion(s string) ([3]int, bool) {
	var v [3]int
	p := strings.Split(strings.TrimPrefix(s, "v"), ".")
	if len(p) != 3 {
		return v, false
	}
	for i, x := range p {
		n, err := strconv.Atoi(x)
		if err != nil || n < 0 {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

// isNewer: latest is a proper release newer than current. A dev build never updates itself.
func isNewer(latest, current string) bool {
	l, ok1 := parseVersion(latest)
	c, ok2 := parseVersion(current)
	if !ok1 || !ok2 {
		return false
	}
	for i := range l {
		if l[i] != c[i] {
			return l[i] > c[i]
		}
	}
	return false
}

var updateClient = &http.Client{Timeout: 30 * time.Minute}

func fetchManifest(ctx context.Context) (*updateManifest, error) {
	u, custom := manifestURL()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Tenaxfer/"+version)
	resp, err := updateClient.Do(req)
	if err != nil {
		return nil, engine.Errf("Could not check for updates: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, engine.Errf("Could not check for updates: %v", resp.Status)
	}
	var m updateManifest
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&m); err != nil {
		return nil, engine.Errf("Could not check for updates: %v", err)
	}
	if err := validManifest(&m, custom); err != nil {
		return nil, err
	}
	return &m, nil
}

// validManifest: a release version, a full checksum, and (with the built-in address) a binary from this repository only.
func validManifest(m *updateManifest, anyURL bool) error {
	if _, ok := parseVersion(m.Version); !ok || len(m.Exe.SHA256) != 64 || m.Exe.Size <= 0 {
		return engine.Err("The update information is incomplete.")
	}
	if !anyURL && !strings.HasPrefix(m.Exe.URL, updateAssetPrefix) {
		return engine.Err("The update information is incomplete.")
	}
	return nil
}

// CheckUpdate: is there a newer version? (the UI asks once a day unless switched off, and on "Check now")
func (a *App) CheckUpdate() (UpdateInfo, error) {
	info := UpdateInfo{Current: version}
	m, err := fetchManifest(a.ctx)
	if err != nil {
		engine.Log.Printf("update check: %v", err)
		return info, err
	}
	info.Latest, info.Notes = m.Version, m.Notes
	info.Available = isNewer(m.Version, version)
	a.upd.mu.Lock()
	if info.Available {
		a.upd.found = m
	}
	a.upd.mu.Unlock()
	engine.Log.Printf("update check: newest %s, this is %s", m.Version, version)
	return info, nil
}

// ApplyUpdate: download, verify, swap the exe, start the new version and quit this one.
// The queue is saved on quit as usual, so transfers continue in the new version where they stopped.
func (a *App) ApplyUpdate() error {
	a.upd.mu.Lock()
	m := a.upd.found
	if m == nil || a.upd.applying {
		a.upd.mu.Unlock()
		return engine.Err("No update is ready – check for updates first.")
	}
	a.upd.applying = true
	a.upd.mu.Unlock()
	defer func() { a.upd.mu.Lock(); a.upd.applying = false; a.upd.mu.Unlock() }()

	exe, err := currentExe()
	if err != nil {
		return err
	}
	engine.Log.Printf("update: downloading %s", m.Version)
	newPath := exe + ".new"
	if err := download(a.ctx, m.Exe, newPath, func(done, total int64) {
		runtime.EventsEmit(a.ctx, "update", map[string]int64{"done": done, "total": total})
	}); err != nil {
		os.Remove(newPath)
		engine.Log.Printf("update: %v", err)
		return err
	}
	if err := swapExe(exe, newPath); err != nil {
		os.Remove(newPath)
		engine.Log.Printf("update: %v", err)
		return err
	}
	if isInstalled(exe) {
		setInstalledVersion(m.Version)
	}
	cmd := exec.Command(exe, "--after-update", strconv.Itoa(os.Getpid()))
	cmd.Dir = filepath.Dir(exe)
	if err := cmd.Start(); err != nil {
		// the new exe cannot start → put the old one back, nothing changes for the user
		os.Rename(exe, newPath)
		os.Rename(exe+".old", exe)
		os.Remove(newPath)
		engine.Log.Printf("update: the new version did not start: %v", err)
		return engine.Errf("The new version could not be started: %v", err)
	}
	engine.Log.Printf("update: %s → %s, restarting", version, m.Version)
	go func() {
		time.Sleep(300 * time.Millisecond) // let the UI get the answer
		a.Quit()
	}()
	return nil
}

func currentExe() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	return exe, nil
}

// download writes the asset to dst and checks its size and SHA-256; a damaged file is never used.
func download(ctx context.Context, as updateAsset, dst string, progress func(done, total int64)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, as.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Tenaxfer/"+version)
	resp, err := updateClient.Do(req)
	if err != nil {
		return engine.Errf("The update could not be downloaded: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return engine.Errf("The update could not be downloaded: %v", resp.Status)
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return engine.Errf("The update could not be saved: %v", err)
	}
	h := sha256.New()
	var done int64
	buf := make([]byte, 256<<10)
	last := time.Time{}
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if done+int64(n) > as.Size {
				f.Close()
				return engine.Err("The downloaded update is damaged (wrong size or checksum) – nothing was changed.")
			}
			if _, err := f.Write(buf[:n]); err != nil {
				f.Close()
				return engine.Errf("The update could not be saved: %v", err)
			}
			h.Write(buf[:n])
			done += int64(n)
			if time.Since(last) > 200*time.Millisecond {
				progress(done, as.Size)
				last = time.Now()
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			return engine.Errf("The update could not be downloaded: %v", rerr)
		}
	}
	progress(done, as.Size)
	if err := f.Sync(); err != nil {
		f.Close()
		return engine.Errf("The update could not be saved: %v", err)
	}
	if err := f.Close(); err != nil {
		return engine.Errf("The update could not be saved: %v", err)
	}
	if done != as.Size || !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), as.SHA256) {
		return engine.Err("The downloaded update is damaged (wrong size or checksum) – nothing was changed.")
	}
	return nil
}

// swapExe: the running exe can be renamed (not deleted) on Windows → exe.old; the new one takes its name.
// On failure the original is put back.
func swapExe(exe, newPath string) error {
	old := exe + ".old"
	os.Remove(old) // a leftover from an earlier update
	if err := os.Rename(exe, old); err != nil {
		return engine.Errf("The update could not replace the program file: %v", err)
	}
	if err := os.Rename(newPath, exe); err != nil {
		os.Rename(old, exe)
		return engine.Errf("The update could not replace the program file: %v", err)
	}
	return nil
}

// afterUpdate: started by the previous version with "--after-update <pid>" → wait until it has quit
// (it saves the queue and releases the single-instance lock), then remove its exe.
func afterUpdate(args []string) {
	exe, err := currentExe()
	if err != nil {
		return
	}
	if len(args) >= 3 && args[1] == "--after-update" {
		if pid, err := strconv.Atoi(args[2]); err == nil {
			waitForExit(pid, 2*time.Minute)
		}
	}
	for i := 0; i < 20; i++ {
		err := os.Remove(exe + ".old")
		if err == nil || errors.Is(err, os.ErrNotExist) {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	os.Remove(exe + ".new") // a download interrupted by a crash
}

func isInstalled(exe string) bool {
	_, err := os.Stat(filepath.Join(filepath.Dir(exe), installedMarker))
	return err == nil
}
