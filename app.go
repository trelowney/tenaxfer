package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path"
	"path/filepath"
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
	awake   func(bool)

	emitMu   sync.Mutex
	lastEmit time.Time
	pending  []engine.ItemView
	timer    *time.Timer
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

func (a *App) secondInstance(_ options.SecondInstanceData) {
	runtime.WindowUnminimise(a.ctx)
	runtime.WindowShow(a.ctx)
}

func (a *App) DataDir() string { return a.dataDir }

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	eng, err := engine.New(a.dataDir, engine.PlatformSecrets())
	if err != nil {
		runtime.MessageDialog(ctx, runtime.MessageDialogOptions{Type: runtime.ErrorDialog, Title: "Spojka",
			Message: "Nepodařilo se načíst uložený stav:\n" + err.Error()})
		os.Exit(1)
	}
	a.eng = eng
	a.awake = keepAwake()
	eng.OnChange = a.onChange
	eng.OnDone = func(it engine.Item) {
		if it.OpenWhenDone {
			openFile(it.Local)
		}
	}
	runtime.OnFileDrop(ctx, func(x, y int, paths []string) {
		runtime.EventsEmit(ctx, "drop", paths)
	})
}

// onChange: max ~5 aktualizací za sekundu do UI + držení PC vzhůru, dokud se přenáší.
func (a *App) onChange(v []engine.ItemView) {
	active := false
	for _, it := range v {
		switch it.Status {
		case engine.StRunning, engine.StRetrying, engine.StVerifying, engine.StQueued:
			active = true
		}
	}
	a.awake(active)
	a.emitMu.Lock()
	defer a.emitMu.Unlock()
	a.pending = v
	if a.timer != nil {
		return
	}
	wait := 200*time.Millisecond - time.Since(a.lastEmit)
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

func (a *App) beforeClose(ctx context.Context) bool {
	busy := 0
	for _, it := range a.eng.Snapshot() {
		if it.Status == engine.StRunning || it.Status == engine.StRetrying || it.Status == engine.StVerifying {
			busy++
		}
	}
	if busy == 0 {
		return false
	}
	res, _ := runtime.MessageDialog(ctx, runtime.MessageDialogOptions{
		Type: runtime.QuestionDialog, Title: "Spojka",
		Message:       "Běží přenosy. Po dalším spuštění budou pokračovat tam, kde skončily.\n\nZavřít?",
		Buttons:       []string{"Zavřít", "Zrušit"},
		DefaultButton: "Zavřít", CancelButton: "Zrušit",
	})
	return res != "Zavřít" && res != "Yes" && res != "Ano"
}

func (a *App) shutdown(ctx context.Context) {
	if a.eng != nil {
		a.eng.Close()
	}
	if a.awake != nil {
		a.awake(false)
	}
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
	return ConnectResult{Home: home}, nil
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
		return "Přístup odepřen (práva na serveru)."
	case strings.Contains(l, "file does not exist"), strings.Contains(l, "no such file"):
		return "Soubor nebo složka neexistuje."
	}
	return s
}

// ---------- prohlížeč ----------

func (a *App) ListDir(id, dir string) ([]engine.Entry, error) {
	l, err := a.eng.ListDir(id, dir)
	if err != nil {
		return nil, errors.New(humanize(err))
	}
	return l, nil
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

func validName(n string) error {
	if n == "" || n == "." || n == ".." || strings.Contains(n, "/") {
		return errors.New("neplatné jméno")
	}
	return nil
}

func wrap(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(humanize(err))
}

// ---------- přenosy ----------

func (a *App) downloadDir(id string) string {
	for _, s := range a.eng.Servers() {
		if s.ID == id && s.LocalDir != "" {
			return s.LocalDir
		}
	}
	if d := a.eng.Settings().DownloadDir; d != "" {
		return d
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, "Downloads")
}

func (a *App) Download(id string, paths []string) (engine.EnqueueResult, error) {
	r, err := a.eng.EnqueueDownload(id, paths, a.downloadDir(id), false)
	return r, wrap(err)
}

func (a *App) DownloadTo(id string, paths []string) (engine.EnqueueResult, error) {
	dir, err := runtime.OpenDirectoryDialog(a.ctx, runtime.OpenDialogOptions{Title: "Stáhnout do…", DefaultDirectory: a.downloadDir(id)})
	if err != nil || dir == "" {
		return engine.EnqueueResult{}, err
	}
	r, err := a.eng.EnqueueDownload(id, paths, dir, false)
	return r, wrap(err)
}

// OpenRemote: stáhne (taky s navazováním) do dočasné složky a otevře výchozím programem.
func (a *App) OpenRemote(id, p string) (engine.EnqueueResult, error) {
	dir := filepath.Join(os.TempDir(), "Spojka", id, strings.TrimPrefix(path.Dir(p), "/"))
	os.MkdirAll(dir, 0o755)
	local := filepath.Join(dir, path.Base(p))
	os.Remove(local) // vždy čerstvá kopie
	r, err := a.eng.EnqueueDownload(id, []string{p}, dir, true)
	return r, wrap(err)
}

func (a *App) UploadFiles(id, remoteDir string) (engine.EnqueueResult, error) {
	files, err := runtime.OpenMultipleFilesDialog(a.ctx, runtime.OpenDialogOptions{Title: "Nahrát soubory"})
	if err != nil || len(files) == 0 {
		return engine.EnqueueResult{}, err
	}
	r, err := a.eng.EnqueueUpload(id, files, remoteDir)
	return r, wrap(err)
}

func (a *App) UploadFolder(id, remoteDir string) (engine.EnqueueResult, error) {
	dir, err := runtime.OpenDirectoryDialog(a.ctx, runtime.OpenDialogOptions{Title: "Nahrát složku"})
	if err != nil || dir == "" {
		return engine.EnqueueResult{}, err
	}
	r, err := a.eng.EnqueueUpload(id, []string{dir}, remoteDir)
	return r, wrap(err)
}

func (a *App) UploadPaths(id, remoteDir string, paths []string) (engine.EnqueueResult, error) {
	r, err := a.eng.EnqueueUpload(id, paths, remoteDir)
	return r, wrap(err)
}

func (a *App) Queue() []engine.ItemView { return a.eng.Snapshot() }
func (a *App) Stop(ids []string)        { go a.eng.Pause(ids) }
func (a *App) Resume(ids []string)      { a.eng.Resume(ids) }
func (a *App) StopAll()                 { go a.eng.StopAll() }
func (a *App) ResumeAll()               { a.eng.ResumeAll() }
func (a *App) Remove(ids []string)      { go a.eng.Remove(ids) }
func (a *App) ClearDone()               { a.eng.ClearDone() }

func (a *App) GetSettings() engine.Settings { return a.eng.Settings() }
func (a *App) SetSettings(s engine.Settings) (engine.Settings, error) {
	return a.eng.SetSettings(s)
}

func (a *App) Interfaces() []engine.NetIface { return engine.ListInterfaces() }

func (a *App) DefaultDownloadDir() string { return a.downloadDir("") }

func (a *App) PickFolder(title string) string {
	d, _ := runtime.OpenDirectoryDialog(a.ctx, runtime.OpenDialogOptions{Title: title})
	return d
}

func (a *App) PickKeyFile() string {
	h, _ := os.UserHomeDir()
	f, _ := runtime.OpenFileDialog(a.ctx, runtime.OpenDialogOptions{Title: "Privátní SSH klíč", DefaultDirectory: filepath.Join(h, ".ssh")})
	return f
}

func (a *App) ShowInFolder(p string) {
	if _, err := os.Stat(p); err != nil {
		p = filepath.Dir(p)
		exec.Command("explorer", p).Start()
		return
	}
	exec.Command("explorer", "/select,", p).Start()
}

func (a *App) OpenLocal(p string) { openFile(p) }

func (a *App) CopyText(s string) { runtime.ClipboardSetText(a.ctx, s) }

func (a *App) Version() string { return version }
