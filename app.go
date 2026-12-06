package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/runtime"

	"spojka/internal/engine"
)

type App struct {
	ctx     context.Context
	eng     *engine.Engine
	dataDir string
	winOnce sync.Once
	winStop chan struct{}
	awake   func(bool)
	plat    *platform
	secrets *engine.FileSecrets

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
}

// dataDir: PORTABLE – stav vedle exe (Spojka-data). Když tam nejde zapisovat (Program Files…), %APPDATA%\Spojka.
func dataDir() string {
	if exe, err := os.Executable(); err == nil {
		d := filepath.Join(filepath.Dir(exe), "Spojka-data")
		if os.MkdirAll(d, 0o700) == nil {
			probe := filepath.Join(d, ".zapis-test")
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
	return filepath.Join(d, "Spojka")
}

func (a *App) secondInstance(_ options.SecondInstanceData) { a.showWindow() }

func (a *App) showWindow() {
	runtime.WindowShow(a.ctx)
	runtime.WindowUnminimise(a.ctx)
}

func (a *App) DataDir() string { return a.dataDir }

// domReady: okno vrátit na uloženou pozici/monitor (jinak střed hlavního) a teprve pak ukázat.
func (a *App) domReady(ctx context.Context) {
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
	// log max 1 MB (2 × 512 kB, přepisuje se) + pád Go runtime do vlastního souboru
	if l, err := engine.OpenRotLog(filepath.Join(a.dataDir, "spojka.log"), 1<<20); err == nil {
		engine.Log = l
	}
	crash := filepath.Join(a.dataDir, "spojka-crash.log")
	if fi, err := os.Stat(crash); err == nil && fi.Size() > 1<<20 {
		os.Remove(crash)
	}
	if f, err := os.OpenFile(crash, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		debug.SetCrashOutput(f, debug.CrashOptions{})
	}
	engine.Log.Printf("=== Spojka %s start, data %s", version, a.dataDir)

	sec, err := engine.NewFileSecrets(a.dataDir)
	if err != nil {
		runtime.MessageDialog(ctx, runtime.MessageDialogOptions{Type: runtime.ErrorDialog, Title: "Spojka",
			Message: "Soubor s hesly (secrets.json) nejde načíst:\n" + err.Error()})
		os.Exit(1)
	}
	a.secrets = sec
	eng, err := engine.New(a.dataDir, sec)
	if err != nil {
		engine.Log.Printf("start selhal: %v", err)
		runtime.MessageDialog(ctx, runtime.MessageDialogOptions{Type: runtime.ErrorDialog, Title: "Spojka",
			Message: "Nepodařilo se načíst uložený stav:\n" + err.Error()})
		os.Exit(1)
	}
	a.eng = eng
	a.awake = keepAwake()
	a.edits = newEditWatcher(a)
	eng.OnChange = a.onChange
	eng.OnDone = a.onItemDone
	eng.OnEvent = func(kind, msg string) {
		runtime.EventsEmit(ctx, "event", map[string]string{"kind": kind, "msg": msg})
		a.notify("Spojka", msg)
	}
	a.plat = newPlatform(a)
	runtime.OnFileDrop(ctx, func(x, y int, paths []string) {
		runtime.EventsEmit(ctx, "drop", map[string]any{"x": x, "y": y, "paths": paths})
	})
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

// onChange: max ~5 aktualizací za sekundu do UI + PC nesmí usnout, dokud se přenáší
// + akce/notifikace po dokončení celé fronty.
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
	wait := time.Second - time.Since(a.lastEmit) // okno se překresluje max. 1× za sekundu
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
	// nové chyby → notifikace (jednou na položku)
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
		a.notify("Přenos selhal", m)
	}
	if !was || active {
		return
	}
	// fronta právě doběhla
	done, errs := 0, 0
	for _, it := range v {
		if it.Status == engine.StDone && time.Since(it.Finished) < 24*time.Hour {
			done++
		}
		if it.Status == engine.StError {
			errs++
		}
	}
	msg := fmt.Sprintf("Všechny přenosy dokončeny (%d hotovo", done)
	if errs > 0 {
		msg += fmt.Sprintf(", %d s chybou", errs)
	}
	msg += ")"
	engine.Log.Printf("fronta doběhla: %s", msg)
	a.notify("Spojka", msg)
	if mode != "" {
		runtime.EventsEmit(a.ctx, "afterdone", mode)
		a.showWindow()
	}
}

func (a *App) notify(title, body string) {
	if a.eng != nil && !a.eng.Settings().Notify {
		return
	}
	go notifyOS(a.dataDir, title, body)
}

func (a *App) beforeClose(ctx context.Context) bool {
	saveWindowNow(a.dataDir)
	a.stMu.Lock()
	quitting := a.quitting
	a.stMu.Unlock()
	if !quitting && a.eng.Settings().CloseToTray && a.plat != nil && a.plat.hasTray() {
		runtime.WindowHide(ctx)
		return true // přenosy běží dál, okno je v liště
	}
	busy := 0
	for _, it := range a.eng.Snapshot() {
		if it.Status == engine.StRunning || it.Status == engine.StRetrying || it.Status == engine.StVerifying {
			busy++
		}
	}
	if busy == 0 || quitting {
		return false
	}
	res, _ := runtime.MessageDialog(ctx, runtime.MessageDialogOptions{
		Type: runtime.QuestionDialog, Title: "Spojka",
		Message:       "Běží přenosy. Po dalším spuštění budou pokračovat tam, kde skončily.\n\nUkončit?",
		Buttons:       []string{"Ukončit", "Zrušit"},
		DefaultButton: "Ukončit", CancelButton: "Zrušit",
	})
	return res != "Ukončit" && res != "Yes" && res != "Ano"
}

// Quit: opravdu ukončit (z lišty / po dokončení).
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
		a.eng.Close()
	}
	if a.awake != nil {
		a.awake(false)
	}
	if a.plat != nil {
		a.plat.close()
	}
	engine.Log.Printf("=== konec")
	engine.Log.Close()
}

// ---------- servery ----------

func (a *App) Servers() []engine.Server { return a.eng.Servers() }

// SaveServer: setSecret=false → heslo/passphrase beze změny.
func (a *App) SaveServer(s engine.Server, secret string, setSecret bool) (engine.Server, error) {
	if setSecret {
		return a.eng.SaveServer(s, &secret)
	}
	return a.eng.SaveServer(s, nil)
}

func (a *App) DeleteServer(id string) error { return a.eng.DeleteServer(id) }

type ConnectResult struct {
	Home    string                `json:"home"`
	HostKey *engine.HostKeyPrompt `json:"hostKey,omitempty"`
	Caps    engine.Caps           `json:"caps"`
}

func (a *App) Connect(id string) (ConnectResult, error) {
	home, err := a.eng.Home(id)
	if err != nil {
		var uh *engine.UnknownHostError
		if errors.As(err, &uh) {
			return ConnectResult{HostKey: a.eng.PendingHostKey(id)}, nil
		}
		return ConnectResult{}, errors.New(humanize(err))
	}
	return ConnectResult{Home: home, Caps: a.eng.Caps(id)}, nil
}

func (a *App) AcceptHost(id, fingerprint string) error { return a.eng.AcceptHost(id, fingerprint) }
func (a *App) Disconnect(id string)                    { a.eng.Disconnect(id) }

func humanize(err error) string {
	s := err.Error()
	l := strings.ToLower(s)
	switch {
	case strings.Contains(l, "no such host"):
		return "Server nenalezen – zkontroluj adresu nebo připojení k internetu."
	case strings.Contains(l, "refused"):
		return "Server odmítl spojení – zkontroluj port."
	case strings.Contains(l, "timeout"), strings.Contains(l, "timed out"):
		return "Server neodpovídá – zkontroluj adresu a připojení."
	case strings.Contains(l, "permission denied"):
		return "Přístup odepřen (práva)."
	case strings.Contains(l, "file does not exist"), strings.Contains(l, "no such file"), strings.Contains(l, "cannot find"):
		return "Soubor nebo složka neexistuje."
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
		return errors.New("neplatné jméno")
	}
	return nil
}

// ---------- hesla (Spojka-data/secrets.json) ----------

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
	engine.Log.Printf("hesla odemčena")
	return nil
}

func (a *App) SetMasterPassword(old, new string) error {
	if err := a.secrets.SetMaster(old, new); err != nil {
		return err
	}
	engine.Log.Printf("hlavní heslo %s", map[bool]string{true: "nastaveno", false: "zrušeno"}[new != ""])
	return nil
}

// ---------- server: prohlížeč ----------

func (a *App) ListDir(id, dir string) ([]engine.Entry, error) {
	l, err := a.eng.ListDir(id, dir)
	return l, wrap(err)
}

// FreeSpace / LocalFree: volné místo (bajty); -1 = nelze zjistit.
func (a *App) FreeSpace(id, dir string) int64 {
	if n, ok := a.eng.FreeSpace(id, dir); ok {
		return n
	}
	return -1
}

func (a *App) LocalFree(dir string) int64 {
	if dir == "" {
		return -1
	}
	if n, ok := engine.LocalFree(dir); ok {
		return n
	}
	return -1
}

func (a *App) Mkdir(id, dir, name string) error {
	if err := validName(name); err != nil {
		return err
	}
	return wrap(a.eng.Mkdir(id, path.Join(dir, name)))
}

func (a *App) Rename(id, from, newName string) error {
	if err := validName(newName); err != nil {
		return err
	}
	return wrap(a.eng.Rename(id, from, path.Join(path.Dir(from), newName)))
}

func (a *App) Delete(id string, paths []string) error { return wrap(a.eng.Delete(id, paths)) }

func (a *App) Chmod(id string, paths []string, perm uint32) error {
	return wrap(a.eng.Chmod(id, paths, perm))
}

// ---------- počítač: levý panel ----------

type Place struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Kind string `json:"kind"` // "drive" | "folder"
}

func (a *App) LocalPlaces() []Place {
	var out []Place
	h, _ := os.UserHomeDir()
	for _, f := range []struct{ n, p string }{{"Plocha", "Desktop"}, {"Stažené soubory", "Downloads"}, {"Dokumenty", "Documents"}, {"Domů", ""}} {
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
	if d := a.eng.Settings().DownloadDir; d != "" {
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

// ListLocal("") = „Tento počítač“: známé složky a disky (úroveň nad kořenem disku).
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
		if strings.HasSuffix(d.Name(), ".spojka-part") || hiddenLocal(filepath.Join(dir, d.Name()), fi) {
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
		return fmt.Errorf("%s už existuje", newName)
	}
	return wrap(os.Rename(p, to))
}

// LocalDelete: do Koše (jde vrátit).
func (a *App) LocalDelete(paths []string) error { return wrap(toRecycleBin(paths)) }

func (a *App) OpenLocal(p string)    { openFile(p) }
func (a *App) ShowInFolder(p string) { showInFolder(p) }

// ---------- přenosy ----------

// Download: force=false → když se to nevejde na disk / do datového limitu, vrátí Confirm a UI se zeptá.
// Soubory, které v cíli už jsou, se ověří / navážou (Nastavení → Soubor už existuje).
func (a *App) Download(id string, paths []string, localDir string, force bool) (engine.EnqueueResult, error) {
	if localDir == "" {
		localDir = a.LocalStart()
	}
	r, err := a.eng.EnqueueDownloadChecked(id, paths, localDir, false, force)
	return r, wrap(err)
}

// OpenRemote: stáhne (taky s navazováním) do dočasné složky a otevře výchozím programem.
func (a *App) OpenRemote(id, p string) (engine.EnqueueResult, error) {
	root := filepath.Join(os.TempDir(), "Spojka", engine.SafeName(id))
	dir, err := engine.SafeJoin(root, path.Dir(p)+"/x")
	if err != nil {
		return engine.EnqueueResult{}, err
	}
	dir = filepath.Dir(dir)
	os.MkdirAll(dir, 0o755)
	if local, err := engine.SafeJoin(dir, path.Base(p)); err == nil {
		os.Remove(local) // vždy čerstvá kopie
	}
	r, err := a.eng.EnqueueDownload(id, []string{p}, dir, true)
	return r, wrap(err)
}

func (a *App) PickFiles(title string) []string {
	files, _ := runtime.OpenMultipleFilesDialog(a.ctx, runtime.OpenDialogOptions{Title: title, DefaultDirectory: a.LocalStart()})
	return files
}

func (a *App) UploadPaths(id, remoteDir string, paths []string, force bool) (engine.EnqueueResult, error) {
	r, err := a.eng.EnqueueUploadChecked(id, paths, remoteDir, force)
	return r, wrap(err)
}

func (a *App) StartNow(ids []string) { a.eng.StartNow(ids) }
func (a *App) Redo(ids []string)     { a.eng.Redo(ids) }

// SetBookmarks: oblíbené složky na serveru (ukládají se k serveru do servers.json).
func (a *App) SetBookmarks(id string, list []string) error {
	for _, s := range a.eng.Servers() {
		if s.ID == id {
			s.Bookmarks = list
			_, err := a.eng.SaveServer(s, nil)
			return wrap(err)
		}
	}
	return errors.New("server nenalezen")
}

func (a *App) Queue() []engine.ItemView        { return a.eng.Snapshot() }
func (a *App) Stop(ids []string)               { go a.eng.Pause(ids) }
func (a *App) Resume(ids []string)             { a.eng.Resume(ids) }
func (a *App) StopAll()                        { go a.eng.StopAll() }
func (a *App) ResumeAll()                      { a.eng.ResumeAll() }
func (a *App) Remove(ids []string)             { go a.eng.Remove(ids) }
func (a *App) ClearDone()                      { a.eng.ClearDone() }
func (a *App) Move(ids []string, where string) { a.eng.Move(ids, where) }
func (a *App) Usage() []engine.UsageView       { return a.eng.Usage() }
func (a *App) ResetUsage(iface string)         { a.eng.ResetUsage(iface) }
func (a *App) OverrideDataLimit()              { a.eng.OverrideDataLimit(); a.eng.ResumeAll() }
func (a *App) Interfaces() []engine.NetIface   { return engine.ListInterfaces() }
func (a *App) FallbackActive() bool            { return a.eng.FallbackActive() }
func (a *App) GetSettings() engine.Settings    { return a.eng.Settings() }
func (a *App) Version() string                 { return version }
func (a *App) CopyText(s string)               { runtime.ClipboardSetText(a.ctx, s) }
func (a *App) OpenDataDir()                    { openFile(a.dataDir) }
func (a *App) OpenLog()                        { openFile(filepath.Join(a.dataDir, "spojka.log")) }
func (a *App) SetSettings(s engine.Settings) (engine.Settings, error) {
	r, err := a.eng.SetSettings(s)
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
	p, why := a.eng.ScheduleState()
	a.stMu.Lock()
	ad := a.afterDone
	a.stMu.Unlock()
	return StatusInfo{SchedPaused: p, SchedWhy: why, Fallback: a.eng.FallbackActive(), AfterDone: ad}
}

// ---------- synchronizace ----------

func (a *App) PlanSync(id, remoteDir, localDir string, up bool) (engine.SyncPlan, error) {
	d := engine.Download
	if up {
		d = engine.Upload
	}
	p, err := a.eng.PlanSync(id, remoteDir, localDir, d)
	return p, wrap(err)
}

func (a *App) RunSync(p engine.SyncPlan) engine.EnqueueResult { return a.eng.RunSync(p) }

// ---------- po dokončení ----------

type PowerCaps struct {
	Sleep     bool   `json:"sleep"`
	Hibernate bool   `json:"hibernate"`
	Why       string `json:"why"`
}

func (a *App) PowerCaps() PowerCaps { return powerCaps() }

func (a *App) SetAfterDone(mode string) {
	a.stMu.Lock()
	a.afterDone = mode
	a.stMu.Unlock()
	engine.Log.Printf("po dokončení: %q", mode)
}

// DoAfterDone: UI po odpočtu (s možností zrušit) zavolá provedení.
func (a *App) DoAfterDone(mode string) error {
	a.SetAfterDone("")
	engine.Log.Printf("provádím po dokončení: %s", mode)
	switch mode {
	case "quit":
		a.Quit()
		return nil
	case "shutdown", "sleep", "hibernate":
		a.eng.Close() // uložit stav (po probuzení/zapnutí naváže)
		return powerAction(mode)
	}
	return nil
}

// ---------- upravit v editoru ----------

func (a *App) EditRemote(id, p string) error { return a.edits.start(id, p) }
func (a *App) Edits() []EditView             { return a.edits.list() }
func (a *App) StopEdit(local string)         { a.edits.stop(local) }

// ---- výběrové dialogy ----

func (a *App) PickKeyFile() string {
	home, _ := os.UserHomeDir()
	f, _ := runtime.OpenFileDialog(a.ctx, runtime.OpenDialogOptions{Title: "Soubor se SSH klíčem", DefaultDirectory: filepath.Join(home, ".ssh"), ShowHiddenFiles: true})
	return f
}

func (a *App) PickFolder(title string) string {
	d, _ := runtime.OpenDirectoryDialog(a.ctx, runtime.OpenDialogOptions{Title: title, DefaultDirectory: a.LocalStart()})
	return d
}
