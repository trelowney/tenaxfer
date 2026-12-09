package main

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	goruntime "runtime"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/runtime"

	"tenaxfer/internal/engine"
)

type App struct {
	ctx     context.Context
	eng     *engine.Engine
	dataDir string
	uiLogs  atomic.Int32 // LogUI lines this run
	// Wails runs startup in parallel with loading the window: a call from the window can arrive before the
	// engine exists (with a big queue, loading takes a while). Such a call used to panic, Wails swallowed it and
	// never answered – the window waited forever (no servers, no queue). Now calls wait for these.
	engReady chan struct{} // closed once a.eng is set
	ready    chan struct{} // closed at the end of startup
	winOnce  sync.Once
	nzbOnce  sync.Once
	winStop  chan struct{}
	awake    func(bool)
	plat     *platform
	secrets  *engine.FileSecrets

	emitMu   sync.Mutex
	lastEmit time.Time
	pending  []engine.ItemView
	timer    *time.Timer

	stMu       sync.Mutex
	afterDone  string // "" | "shutdown" | "sleep" | "hibernate" | "quit"
	wasActive  bool
	batchDone  int
	batchErr   int
	quitting   bool
	edits      *editWatcher
	lastErrors map[string]bool
	upd        updater
}

// dataDir (Windows): PORTABLE – state next to the exe (Tenaxfer-data). INSTALLED (the installer's marker next to the exe)
// or not writable (Program Files…) → %APPDATA%\Tenaxfer.
// Data of the same app under its old name (Spojka-data / %APPDATA%\Spojka) is taken over.
// uiTestHook: set only in a build for testing the window (uitest.go, -tags uitest).
var uiTestHook func(*App)

func dataDir() string {
	// macOS / Linux: always the user's settings folder (~/Library/Application Support/Tenaxfer, ~/.config/Tenaxfer)
	// – the app or AppImage is replaced by updates and is often read-only
	if exe, err := os.Executable(); err == nil && goruntime.GOOS == "windows" && !isInstalled(exe) {
		dir := filepath.Dir(exe)
		d := adoptLegacyDir(filepath.Join(dir, "Spojka-data"), filepath.Join(dir, "Tenaxfer-data"))
		if os.MkdirAll(d, 0o700) == nil {
			probe := filepath.Join(d, ".write-test")
			if f, err := os.Create(probe); err == nil {
				f.Close()
				os.Remove(probe)
				return d
			}
		}
	}
	d, err := os.UserConfigDir()
	if err != nil {
		d = "."
	}
	return adoptLegacyDir(filepath.Join(d, "Spojka"), filepath.Join(d, "Tenaxfer"))
}

// adoptLegacyDir: the app was called Spojka up to v0.4.1. If only the old data folder exists, it is
// renamed to the new one. If that fails (e.g. the old version is still running and holds files),
// the old folder keeps being used as is – the user's servers, queue and settings are never lost.
func adoptLegacyDir(old, cur string) string {
	if _, err := os.Stat(cur); err == nil {
		return cur
	}
	if fi, err := os.Stat(old); err != nil || !fi.IsDir() {
		return cur
	}
	// right after quitting the old version its WebView2 processes may still hold the folder for a moment
	var err error
	for i := 0; i < 20; i++ {
		if err = os.Rename(old, cur); err == nil {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if err != nil {
		return old // tried again on the next start
	}
	for _, n := range [][2]string{{"spojka.log", "tenaxfer.log"}, {"spojka.log.1", "tenaxfer.log.1"}, {"spojka-crash.log", "tenaxfer-crash.log"}} {
		os.Rename(filepath.Join(cur, n[0]), filepath.Join(cur, n[1]))
	}
	return cur
}

// secondInstance: Tenaxfer is already running and was started again – e.g. by double-clicking an .nzb file.
func (a *App) secondInstance(d options.SecondInstanceData) {
	a.showWindow()
	if p := nzbArgs(d.Args, d.WorkingDirectory); len(p) > 0 {
		runtime.EventsEmit(a.ctx, "nzb", p)
	}
}

// nzbArgs: existing .nzb files among the command-line arguments.
func nzbArgs(args []string, wd string) []string {
	var out []string
	for _, p := range args {
		if !strings.EqualFold(filepath.Ext(p), ".nzb") {
			continue
		}
		if !filepath.IsAbs(p) && wd != "" {
			p = filepath.Join(wd, p)
		}
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
			out = append(out, p)
		}
	}
	return out
}

// PendingNZB: the .nzb files this start was opened with (once – the UI asks after it has loaded).
func (a *App) PendingNZB() []string {
	var p []string
	a.nzbOnce.Do(func() {
		wd, _ := os.Getwd()
		p = nzbArgs(os.Args[1:], wd)
	})
	return p
}

func (a *App) showWindow() {
	runtime.WindowShow(a.ctx)
	runtime.WindowUnminimise(a.ctx)
}

func (a *App) DataDir() string { return a.dataDir }

// domReady: restore the window to its saved position/monitor (otherwise centre of the primary one), then show it.
func (a *App) domReady(ctx context.Context) {
	if uiTestHook != nil {
		go uiTestHook(a)
	}
	a.winOnce.Do(func() {
		restoreWindow(a.dataDir)
		runtime.WindowShow(ctx)
		a.winStop = make(chan struct{})
		go trackWindow(a.dataDir, a.winStop)
	})
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	a.lastErrors = map[string]bool{}
	os.MkdirAll(a.dataDir, 0o700)
	// log max 1 MB (2 × 512 kB, rotating) + Go runtime crashes into their own file
	if l, err := engine.OpenRotLog(filepath.Join(a.dataDir, "tenaxfer.log"), 1<<20); err == nil {
		engine.Log = l
	}
	crash := filepath.Join(a.dataDir, "tenaxfer-crash.log")
	if fi, err := os.Stat(crash); err == nil && fi.Size() > 1<<20 {
		os.Remove(crash)
	}
	if f, err := os.OpenFile(crash, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		debug.SetCrashOutput(f, debug.CrashOptions{})
	}
	engine.Log.Printf("=== Tenaxfer %s start, data %s", version, a.dataDir)

	sec, err := engine.NewFileSecrets(a.dataDir)
	if err != nil {
		runtime.MessageDialog(ctx, runtime.MessageDialogOptions{Type: runtime.ErrorDialog, Title: "Tenaxfer",
			Message: engine.T("The password file (secrets.json) cannot be read:") + "\n" + err.Error()})
		os.Exit(1)
	}
	a.secrets = sec
	if d, _ := time.ParseDuration(os.Getenv("TENAXFER_TEST_START_DELAY")); d > 0 { // CI: a slow start (big queue, sleeping disk)
		time.Sleep(d)
	}
	eng, err := engine.New(a.dataDir, sec)
	if err != nil {
		engine.Log.Printf("start failed: %v", err)
		runtime.MessageDialog(ctx, runtime.MessageDialogOptions{Type: runtime.ErrorDialog, Title: "Tenaxfer",
			Message: engine.T("The saved state could not be loaded:") + "\n" + err.Error()})
		os.Exit(1)
	}
	a.eng = eng
	close(a.engReady)
	a.awake = keepAwake()
	a.edits = newEditWatcher(a)
	eng.OnChange = a.onChange
	eng.OnDone = a.onItemDone
	var lastCheck atomic.Int64
	eng.OnLinkCheck = func(done, total int) { // at most 10× a second, the last one always
		if now := time.Now().UnixMilli(); done == total || now-lastCheck.Load() >= 100 {
			lastCheck.Store(now)
			runtime.EventsEmit(ctx, "linkcheck", map[string]int{"done": done, "total": total})
		}
	}
	eng.OnEvent = func(kind, msg string) {
		runtime.EventsEmit(ctx, "event", map[string]string{"kind": kind, "msg": msg})
		a.notify("Tenaxfer", msg)
	}
	a.plat = newPlatform(a)
	close(a.ready)
}

// e: the engine – waits until startup has created it (see engReady).
func (a *App) e() *engine.Engine {
	<-a.engReady
	return a.eng
}

// Ready: the window asks first and gets the answer only when startup has finished.
func (a *App) Ready() bool {
	<-a.ready
	return true
}

func (a *App) onItemDone(it engine.Item) {
	if it.Edit {
		a.edits.downloaded(it)
		return
	}
	if it.OpenWhenDone {
		openFile(it.Local)
	}
}

// onChange: at most ~5 UI updates per second + the PC must not sleep while transferring
// + action/notification when the whole queue has finished.
func (a *App) onChange(v []engine.ItemView) {
	active := false
	for _, it := range v {
		switch it.Status {
		case engine.StRunning, engine.StRetrying, engine.StVerifying, engine.StQueued:
			active = true
		}
	}
	a.awake(active)
	a.checkFinished(v, active)
	if a.plat != nil {
		a.plat.tooltip(v)
	}
	a.emitMu.Lock()
	defer a.emitMu.Unlock()
	a.pending = v
	if a.timer != nil {
		return
	}
	wait := time.Second - time.Since(a.lastEmit) // the window redraws at most once per second
	if wait < 0 {
		wait = 0
	}
	a.timer = time.AfterFunc(wait, func() {
		a.emitMu.Lock()
		p := a.pending
		a.timer = nil
		a.lastEmit = time.Now()
		a.emitMu.Unlock()
		runtime.EventsEmit(a.ctx, "queue", p)
	})
}

func (a *App) checkFinished(v []engine.ItemView, active bool) {
	a.stMu.Lock()
	// new errors → notification (once per item)
	var newErr []string
	for _, it := range v {
		if it.Status == engine.StError && !a.lastErrors[it.ID] {
			a.lastErrors[it.ID] = true
			newErr = append(newErr, it.Name+": "+it.Error)
		}
	}
	was := a.wasActive
	a.wasActive = active
	mode := a.afterDone
	a.stMu.Unlock()
	for _, m := range newErr {
		a.notify(engine.T("Transfer failed"), m)
	}
	if !was || active {
		return
	}
	// the queue has just finished
	done, errs := 0, 0
	for _, it := range v {
		if it.Status == engine.StDone && time.Since(it.Finished) < 24*time.Hour {
			done++
		}
		if it.Status == engine.StError {
			errs++
		}
	}
	msg := engine.Tf("All transfers finished (%d done", done)
	if errs > 0 {
		msg += engine.Tf(", %d failed", errs)
	}
	msg += ")"
	engine.Log.Printf("queue finished: %s", msg)
	a.notify("Tenaxfer", msg)
	if mode != "" {
		runtime.EventsEmit(a.ctx, "afterdone", mode)
		a.showWindow()
	}
}

func (a *App) notify(title, body string) {
	if a.eng != nil && !a.e().Settings().Notify {
		return
	}
	go notifyOS(a.dataDir, title, body)
}

func (a *App) beforeClose(ctx context.Context) bool {
	saveWindowNow(a.dataDir)
	a.stMu.Lock()
	quitting := a.quitting
	a.stMu.Unlock()
	if !quitting && a.e().Settings().CloseToTray && a.plat != nil && a.plat.hasTray() {
		runtime.WindowHide(ctx)
		return true // transfers keep running, the window is in the tray
	}
	busy := 0
	for _, it := range a.e().Snapshot() {
		if it.Status == engine.StRunning || it.Status == engine.StRetrying || it.Status == engine.StVerifying {
			busy++
		}
	}
	if busy == 0 || quitting {
		return false
	}
	res, _ := runtime.MessageDialog(ctx, runtime.MessageDialogOptions{
		Type: runtime.QuestionDialog, Title: "Tenaxfer",
		Message:       engine.T("Transfers are running. On the next start they continue where they stopped.\n\nQuit?"),
		Buttons:       []string{engine.T("Quit"), engine.T("Cancel")},
		DefaultButton: engine.T("Quit"), CancelButton: engine.T("Cancel"),
	})
	return res != engine.T("Quit") && res != "Yes" && res != "Ano" // "Ano" = Yes on Czech Windows
}

// Quit: really quit (from the tray / after the queue finished).
func (a *App) Quit() {
	a.stMu.Lock()
	a.quitting = true
	a.stMu.Unlock()
	runtime.Quit(a.ctx)
}

func (a *App) shutdown(ctx context.Context) {
	if a.winStop != nil {
		close(a.winStop)
	}
	if a.edits != nil {
		a.edits.stopAll()
	}
	if a.eng != nil {
		a.e().Close()
	}
	if a.awake != nil {
		a.awake(false)
	}
	if a.plat != nil {
		a.plat.close()
	}
	engine.Log.Printf("=== end")
	engine.Log.Close()
}

// ---------- servers ----------

func (a *App) Servers() []engine.Server { return a.e().Servers() }

// SaveServer: setSecret=false → password/passphrase unchanged.
func (a *App) SaveServer(s engine.Server, secret string, setSecret bool) (engine.Server, error) {
	if setSecret {
		return a.e().SaveServer(s, &secret)
	}
	return a.e().SaveServer(s, nil)
}

func (a *App) DeleteServer(id string) error { return a.e().DeleteServer(id) }

// RcloneServices: the cloud services offered through rclone.
func (a *App) RcloneServices() any { return engine.RcloneServices }

// RcloneSignIn: signs a saved cloud entry in – rclone opens the service's page in the browser and this waits
// until the user allows access (or cancels). vals: what the service asks for (a name and password, a key,
// Google Drive's own app).
func (a *App) RcloneSignIn(id string, vals map[string]string) error {
	if err := a.e().RcloneSignIn(id, vals); err != nil {
		if errors.Is(err, context.Canceled) {
			return errors.New("cancelled")
		}
		return errors.New(humanize(err))
	}
	return nil
}

// RcloneCancelSignIn: the user gave up waiting for the browser.
func (a *App) RcloneCancelSignIn() { a.e().RcloneCancelSignIn() }

// RcloneSignedIn: the cloud entry has a sign-in.
func (a *App) RcloneSignedIn(id string) bool { return a.e().RcloneSignedIn(id) }

// TestResult: a host key / certificate to trust, or MEGA asking for the two-factor code (codeError = the
// code given was wrong).
type TestResult struct {
	*engine.HostKeyPrompt
	MegaCode  bool   `json:"megaCode,omitempty"`
	CodeError string `json:"codeError,omitempty"`
}

// TestServer: try the settings from the server dialog before saving them (code: MEGA's two-factor code).
func (a *App) TestServer(s engine.Server, secret string, setSecret bool, code string) (*TestResult, error) {
	var sec *string
	if setSecret {
		sec = &secret
	}
	hk, err := a.e().TestServerCode(s, sec, code)
	if errors.Is(err, engine.ErrMegaCodeWrong) {
		return &TestResult{MegaCode: true, CodeError: humanize(err)}, nil
	}
	if errors.Is(err, engine.ErrMegaCode) {
		return &TestResult{MegaCode: true}, nil
	}
	if err != nil {
		return nil, errors.New(humanize(err))
	}
	if hk == nil {
		return nil, nil
	}
	return &TestResult{HostKeyPrompt: hk}, nil
}

// MegaSignIn: signs a saved MEGA server in with the two-factor code (asked for when connecting).
func (a *App) MegaSignIn(id, code string) error {
	if err := a.e().MegaSignIn(id, code); err != nil {
		return errors.New(humanize(err))
	}
	return nil
}

// TrustTestedHost: trust the key / certificate shown by TestServer.
func (a *App) TrustTestedHost(fingerprint string) error {
	return a.e().AcceptHost(engine.TestHostID, fingerprint)
}

type ConnectResult struct {
	Home     string                `json:"home"`
	HostKey  *engine.HostKeyPrompt `json:"hostKey,omitempty"`
	Caps     engine.Caps           `json:"caps"`
	MegaCode bool                  `json:"megaCode,omitempty"` // MEGA wants the two-factor code (then MegaSignIn)
}

func (a *App) Connect(id string) (ConnectResult, error) {
	home, err := a.e().Home(id)
	if err != nil {
		var uh *engine.UnknownHostError
		if errors.As(err, &uh) {
			return ConnectResult{HostKey: a.e().PendingHostKey(id)}, nil
		}
		if errors.Is(err, engine.ErrMegaCode) {
			return ConnectResult{MegaCode: true}, nil
		}
		return ConnectResult{}, errors.New(humanize(err))
	}
	return ConnectResult{Home: home, Caps: a.e().Caps(id)}, nil
}

func (a *App) AcceptHost(id, fingerprint string) error { return a.e().AcceptHost(id, fingerprint) }
func (a *App) Disconnect(id string)                    { a.e().Disconnect(id) }

func humanize(err error) string {
	s := err.Error()
	l := strings.ToLower(s)
	switch {
	case strings.Contains(l, "no such host"):
		return engine.T("Server not found – check the address or the internet connection.")
	case strings.Contains(l, "refused"):
		return engine.T("The server refused the connection – check the port.")
	case strings.Contains(l, "timeout"), strings.Contains(l, "timed out"):
		return engine.T("The server does not respond – check the address and the connection.")
	case strings.Contains(l, "permission denied"):
		return engine.T("Access denied (permissions).")
	case strings.Contains(l, "file does not exist"), strings.Contains(l, "no such file"), strings.Contains(l, "cannot find"):
		return engine.T("The file or folder does not exist.")
	}
	return s
}

func wrap(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(humanize(err))
}

func validName(n string) error {
	if n == "" || n == "." || n == ".." || strings.ContainsAny(n, `/\`) {
		return errors.New(engine.T("invalid name"))
	}
	return nil
}

// ---------- passwords (Tenaxfer-data/secrets.json) ----------

type SecretsState struct {
	Master bool `json:"master"`
	Locked bool `json:"locked"`
}

func (a *App) SecretsState() SecretsState {
	return SecretsState{Master: a.secrets.HasMaster(), Locked: a.secrets.Locked()}
}

func (a *App) Unlock(pw string) error {
	if err := a.secrets.Unlock(pw); err != nil {
		return err
	}
	engine.Log.Printf("passwords unlocked")
	return nil
}

func (a *App) SetMasterPassword(old, new string) error {
	if err := a.secrets.SetMaster(old, new); err != nil {
		return err
	}
	engine.Log.Printf("master password %s", map[bool]string{true: "set", false: "removed"}[new != ""])
	return nil
}

// ---------- server: browser ----------

func (a *App) ListDir(id, dir string) ([]engine.Entry, error) {
	l, err := a.e().ListDir(id, dir)
	return l, wrap(err)
}

// FreeSpace / LocalFree: free space (bytes); -1 = unknown.
func (a *App) FreeSpace(id, dir string) int64 {
	if n, ok := a.e().FreeSpace(id, dir); ok {
		return n
	}
	return -1
}

func (a *App) LocalFree(dir string) int64 {
	if dir == "" {
		return -1
	}
	type free struct {
		n  int64
		ok bool
	}
	r, _ := within(10*time.Second, "free space "+dir, func() (free, error) { n, ok := engine.LocalFree(dir); return free{n, ok}, nil })
	if r.ok {
		return r.n
	}
	return -1
}

func (a *App) Mkdir(id, dir, name string) error {
	if err := validName(name); err != nil {
		return err
	}
	return wrap(a.e().Mkdir(id, path.Join(dir, name)))
}

func (a *App) Rename(id, from, newName string) error {
	if err := validName(newName); err != nil {
		return err
	}
	return wrap(a.e().Rename(id, from, path.Join(path.Dir(from), newName)))
}

// Delete on a server; job != "" → "delprog" events {job, files} with the number of files deleted so far.
func (a *App) Delete(id string, paths []string, job string) error {
	var progress func(int64)
	if job != "" {
		progress = func(n int64) { runtime.EventsEmit(a.ctx, "delprog", map[string]any{"job": job, "files": n}) }
	}
	return wrap(a.e().DeleteCount(id, paths, progress))
}

func (a *App) Chmod(id string, paths []string, perm uint32) error {
	return wrap(a.e().Chmod(id, paths, perm))
}

// ---------- this PC: left panel ----------

type Place struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Kind string `json:"kind"` // "drive" | "folder"
}

func (a *App) LocalPlaces() []Place {
	out, err := within(8*time.Second, "drives and folders", func() ([]Place, error) { return localPlaces(), nil })
	if err != nil { // a known folder (e.g. on a share) does not answer → at least the drives
		out = nil
		for _, d := range drives() {
			out = append(out, Place{d, d, "drive"})
		}
	}
	return out
}

func localPlaces() []Place {
	var out []Place
	h, _ := os.UserHomeDir()
	for _, f := range []struct{ n, p string }{{engine.T("Desktop"), "Desktop"}, {engine.T("Downloads"), "Downloads"}, {engine.T("Documents"), "Documents"}, {engine.T("Home"), ""}} {
		p := filepath.Join(h, f.p)
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			out = append(out, Place{f.n, p, "folder"})
		}
	}
	for _, d := range drives() {
		out = append(out, Place{d, d, "drive"})
	}
	return out
}

func (a *App) LocalStart() string {
	s, _ := within(8*time.Second, "start folder", func() (string, error) { return a.localStart(), nil })
	return s
}

func (a *App) localStart() string {
	if d := a.e().Settings().DownloadDir; d != "" {
		if fi, err := os.Stat(d); err == nil && fi.IsDir() {
			return d
		}
	}
	h, _ := os.UserHomeDir()
	if d := filepath.Join(h, "Downloads"); dirExists(d) {
		return d
	}
	return h
}

func dirExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// ListLocal("") = "This PC": known folders and drives (the level above a drive root).
func (a *App) ListLocal(dir string) ([]engine.Entry, error) {
	if dir == "" {
		out := []engine.Entry{}
		for _, p := range a.LocalPlaces() {
			name := p.Name
			if p.Kind == "drive" {
				name = "Disk " + strings.TrimRight(p.Name, `\/`)
				if p.Path == "/" {
					name = "/"
				}
			}
			out = append(out, engine.Entry{Name: name, Path: p.Path, IsDir: true})
		}
		return out, nil
	}
	return within(30*time.Second, dir, func() ([]engine.Entry, error) { return listLocal(dir) })
}

func listLocal(dir string) ([]engine.Entry, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, wrap(err)
	}
	out := make([]engine.Entry, 0, len(ents))
	for _, d := range ents {
		fi, err := d.Info()
		if err != nil {
			continue
		}
		if engine.IsPartFile(d.Name()) || hiddenLocal(filepath.Join(dir, d.Name()), fi) {
			continue
		}
		e := engine.Entry{Name: d.Name(), Path: filepath.Join(dir, d.Name()), Size: fi.Size(), Mtime: fi.ModTime().Unix(),
			IsDir: fi.IsDir(), IsLink: fi.Mode()&os.ModeSymlink != 0}
		if e.IsLink {
			if t, err := os.Stat(e.Path); err == nil {
				e.IsDir = t.IsDir()
				e.Size = t.Size()
			}
		}
		if e.IsDir {
			e.Size = 0
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}

func (a *App) LocalParent(p string) string {
	d := filepath.Dir(filepath.Clean(p))
	if d == p {
		return ""
	}
	return d
}

func (a *App) LocalMkdir(dir, name string) error {
	if err := validName(name); err != nil {
		return err
	}
	return wrap(os.Mkdir(filepath.Join(dir, name), 0o755))
}

func (a *App) LocalRename(p, newName string) error {
	if err := validName(newName); err != nil {
		return err
	}
	to := filepath.Join(filepath.Dir(p), newName)
	if _, err := os.Lstat(to); err == nil {
		return engine.Errf("%s already exists", newName)
	}
	return wrap(os.Rename(p, to))
}

// LocalDelete: to the Recycle Bin (can be undone).
func (a *App) LocalDelete(paths []string) error { return wrap(toRecycleBin(paths)) }

// LocalDeleteForever: deletes permanently (the Recycle Bin is off for the drive – the user confirmed that),
// file by file so the window can show how many are gone ("delprog" events like Delete).
func (a *App) LocalDeleteForever(paths []string, job string) error {
	var n atomic.Int64
	stop := make(chan struct{})
	done := make(chan struct{})
	emit := func() { runtime.EventsEmit(a.ctx, "delprog", map[string]any{"job": job, "files": n.Load()}) }
	go func() {
		defer close(done)
		t := time.NewTicker(250 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				emit()
			case <-stop:
				return
			}
		}
	}()
	defer func() { close(stop); <-done; emit() }()
	for _, p := range paths {
		if err := deleteTree(p, func() { n.Add(1) }); err != nil {
			return wrap(err)
		}
	}
	return nil
}

// LocalTrash: true = deleting these goes to the Recycle Bin; false = Windows deletes them permanently
// (bin switched off, network or removable drive) and the UI asks about a permanent delete.
func (a *App) LocalTrash(paths []string) bool {
	ok, err := within(5*time.Second, "Recycle Bin", func() (bool, error) {
		for _, p := range paths {
			if !recycleBinOn(p) {
				return false, nil
			}
		}
		return len(paths) > 0, nil
	})
	return ok && err == nil
}

func (a *App) OpenLocal(p string)    { openFile(p) }
func (a *App) ShowInFolder(p string) { showInFolder(p) }

// ---------- transfers ----------

// Download: force=false → if it does not fit on the disk / into the data limit, returns Confirm and the UI asks.
// Files already at the destination are verified / resumed (Settings → File already exists).
func (a *App) Download(id string, paths []string, localDir string, force bool) (engine.EnqueueResult, error) {
	if localDir == "" {
		localDir = a.LocalStart()
	}
	r, err := a.e().EnqueueDownloadChecked(id, paths, localDir, false, force)
	return r, wrap(err)
}

// OpenRemote: downloads (with resuming too) into a temp folder and opens it with the default program.
func (a *App) OpenRemote(id, p string) (engine.EnqueueResult, error) {
	root := filepath.Join(os.TempDir(), "Tenaxfer", engine.SafeName(id))
	dir, err := engine.SafeJoin(root, path.Dir(p)+"/x")
	if err != nil {
		return engine.EnqueueResult{}, err
	}
	dir = filepath.Dir(dir)
	os.MkdirAll(dir, 0o755)
	if local, err := engine.SafeJoin(dir, path.Base(p)); err == nil {
		os.Remove(local) // always a fresh copy
	}
	r, err := a.e().EnqueueDownload(id, []string{p}, dir, true)
	return r, wrap(err)
}

// OpenNZB: the files of an .nzb into localDir/<name of the .nzb>/ from the news server id ("" = the first one).
func (a *App) OpenNZB(id, nzbPath, localDir string, force bool) (engine.EnqueueResult, error) {
	if localDir == "" {
		localDir = a.LocalStart()
	}
	r, err := a.e().EnqueueNZB(id, nzbPath, localDir, force)
	return r, wrap(err)
}

// CheckLinks: the links in pasted text and list files (.dlc, .txt …), each with whether it can be downloaded.
func (a *App) CheckLinks(text string, files []string) engine.LinkCheck {
	return a.e().CheckLinks(text, files)
}

// AddLinks: the checked links into localDir (subfolder sub, if given).
func (a *App) AddLinks(files []engine.LinkFile, localDir, sub string, force bool) (engine.EnqueueResult, error) {
	if localDir == "" {
		localDir = a.LocalStart()
	}
	r, err := a.e().EnqueueLinks(files, localDir, sub, force)
	return r, wrap(err)
}

// LinkHosts: the services Tenaxfer knows (works / one connection / cannot).
func (a *App) LinkHosts() []engine.LinkHostInfo { return engine.LinkHosts() }

func (a *App) PickLinkLists() []string {
	files, _ := runtime.OpenMultipleFilesDialog(a.ctx, runtime.OpenDialogOptions{Title: engine.T("Open a list of links"), DefaultDirectory: a.LocalStart(),
		Filters: []runtime.FileFilter{{DisplayName: engine.T("Lists of links") + " (*.dlc, *.txt)", Pattern: "*.dlc;*.txt;*.lst;*.list"}, {DisplayName: engine.T("All files"), Pattern: "*.*"}}})
	return files
}

func (a *App) PickNZB() []string {
	files, _ := runtime.OpenMultipleFilesDialog(a.ctx, runtime.OpenDialogOptions{Title: engine.T("Open .nzb"), DefaultDirectory: a.LocalStart(),
		Filters: []runtime.FileFilter{{DisplayName: "NZB (*.nzb)", Pattern: "*.nzb"}}})
	return files
}

func (a *App) PickFiles(title string) []string {
	files, _ := runtime.OpenMultipleFilesDialog(a.ctx, runtime.OpenDialogOptions{Title: title, DefaultDirectory: a.LocalStart()})
	return files
}

func (a *App) UploadPaths(id, remoteDir string, paths []string, force bool) (engine.EnqueueResult, error) {
	r, err := a.e().EnqueueUploadChecked(id, paths, remoteDir, force)
	return r, wrap(err)
}

func (a *App) StartNow(ids []string) { a.e().StartNow(ids) }
func (a *App) Redo(ids []string)     { a.e().Redo(ids) }

// SetBookmarks: favourite folders on the server (stored with the server in servers.json).
func (a *App) SetBookmarks(id string, list []string) error {
	for _, s := range a.e().Servers() {
		if s.ID == id {
			s.Bookmarks = list
			_, err := a.e().SaveServer(s, nil)
			return wrap(err)
		}
	}
	return engine.Err("unknown server")
}

func (a *App) Queue() []engine.ItemView        { return a.e().Snapshot() }
func (a *App) Stop(ids []string)               { go a.e().Pause(ids) }
func (a *App) Resume(ids []string)             { a.e().Resume(ids) }
func (a *App) StopAll()                        { go a.e().StopAll() }
func (a *App) ResumeAll()                      { a.e().ResumeAll() }
func (a *App) Remove(ids []string)             { go a.e().Remove(ids) }
func (a *App) ClearDone()                      { a.e().ClearDone() }
func (a *App) Move(ids []string, where string) { a.e().Move(ids, where) }
func (a *App) Usage() []engine.UsageView       { return a.e().Usage() }
func (a *App) ResetUsage(iface string)         { a.e().ResetUsage(iface) }
func (a *App) OverrideDataLimit()              { a.e().OverrideDataLimit(); a.e().ResumeAll() }
func (a *App) Interfaces() []engine.NetIface   { return engine.ListInterfaces() }
func (a *App) FallbackActive() bool            { return a.e().FallbackActive() }
func (a *App) GetSettings() engine.Settings    { return a.e().Settings() }
func (a *App) Version() string                 { return version }

// LogUI: errors and start-up progress of the window (JavaScript) into tenaxfer.log – otherwise a broken window
// leaves no trace. At most 200 lines per run, each shortened to 2000 characters.
func (a *App) LogUI(msg string) {
	if a.uiLogs.Add(1) > 200 {
		return
	}
	if len(msg) > 2000 {
		msg = msg[:2000] + "…"
	}
	engine.Log.Printf("UI: %s", msg)
}
func (a *App) CopyText(s string) { runtime.ClipboardSetText(a.ctx, s) }
func (a *App) OpenDataDir()      { openFile(a.dataDir) }
func (a *App) OpenLog()          { openFile(filepath.Join(a.dataDir, "tenaxfer.log")) }
func (a *App) SetSettings(s engine.Settings) (engine.Settings, error) {
	r, err := a.e().SetSettings(s)
	if err == nil && a.plat != nil {
		a.plat.applyTray()
	}
	return r, err
}

type StatusInfo struct {
	SchedPaused bool   `json:"schedPaused"`
	SchedWhy    string `json:"schedWhy"`
	Fallback    bool   `json:"fallback"`
	AfterDone   string `json:"afterDone"`
}

func (a *App) Status() StatusInfo {
	p, why := a.e().ScheduleState()
	a.stMu.Lock()
	ad := a.afterDone
	a.stMu.Unlock()
	return StatusInfo{SchedPaused: p, SchedWhy: why, Fallback: a.e().FallbackActive(), AfterDone: ad}
}

// ---------- synchronization ----------

func (a *App) PlanSync(id, remoteDir, localDir string, up bool) (engine.SyncPlan, error) {
	d := engine.Download
	if up {
		d = engine.Upload
	}
	p, err := a.e().PlanSync(id, remoteDir, localDir, d)
	return p, wrap(err)
}

func (a *App) RunSync(p engine.SyncPlan) engine.EnqueueResult { return a.e().RunSync(p) }

// ---------- when finished ----------

type PowerCaps struct {
	Sleep     bool   `json:"sleep"`
	Hibernate bool   `json:"hibernate"`
	Why       string `json:"why"`
}

func (a *App) PowerCaps() PowerCaps {
	pc, err := within(5*time.Second, "power options", func() (PowerCaps, error) { return powerCaps(), nil })
	if err != nil {
		return PowerCaps{Sleep: true}
	}
	return pc
}

func (a *App) SetAfterDone(mode string) {
	a.stMu.Lock()
	a.afterDone = mode
	a.stMu.Unlock()
	engine.Log.Printf("when finished: %q", mode)
}

// DoAfterDone: the UI calls this after the countdown (which can be cancelled).
func (a *App) DoAfterDone(mode string) error {
	a.SetAfterDone("")
	engine.Log.Printf("running when-finished action: %s", mode)
	switch mode {
	case "quit":
		a.Quit()
		return nil
	case "shutdown", "sleep", "hibernate":
		a.e().Close() // save state (resumes after wake / power-on)
		return powerAction(mode)
	}
	return nil
}

// ---------- edit in an editor ----------

func (a *App) EditRemote(id, p string) error { return a.edits.start(id, p) }
func (a *App) Edits() []EditView             { return a.edits.list() }
func (a *App) StopEdit(local string)         { a.edits.stop(local) }

// ---- pickers ----

func (a *App) PickKeyFile() string {
	home, _ := os.UserHomeDir()
	f, _ := runtime.OpenFileDialog(a.ctx, runtime.OpenDialogOptions{Title: engine.T("SSH key file"), DefaultDirectory: filepath.Join(home, ".ssh"), ShowHiddenFiles: true})
	return f
}

func (a *App) PickFolder(title string) string {
	d, _ := runtime.OpenDirectoryDialog(a.ctx, runtime.OpenDialogOptions{Title: title, DefaultDirectory: a.LocalStart()})
	return d
}
