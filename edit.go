package main

import (
	"os"
	"path"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"

	"spojka/internal/engine"
)

// Upravit v editoru (jako Cyberduck): stáhnout do dočasné složky, otevřít výchozím programem,
// hlídat uložení a každou uloženou verzi nahrát zpět (přes .spojka-part + přejmenování = atomicky).

type EditView struct {
	ServerID   string `json:"serverId"`
	Remote     string `json:"remote"`
	Local      string `json:"local"`
	Name       string `json:"name"`
	State      string `json:"state"` // "stahuji" | "hlídám" | "nahrávám"
	Uploads    int    `json:"uploads"`
	LastUpload int64  `json:"lastUpload"`
}

type editEntry struct {
	EditView
	mtime   time.Time
	size    int64
	pending bool
	stop    chan struct{}
}

type editWatcher struct {
	a  *App
	mu sync.Mutex
	m  map[string]*editEntry // podle lokální cesty
}

func newEditWatcher(a *App) *editWatcher { return &editWatcher{a: a, m: map[string]*editEntry{}} }

func editRoot() string { return filepath.Join(os.TempDir(), "Spojka-upravy") }

func (w *editWatcher) start(serverID, remote string) error {
	local, err := engine.SafeJoin(filepath.Join(editRoot(), engine.SafeName(serverID)), remote)
	if err != nil {
		return err
	}
	w.mu.Lock()
	if e := w.m[local]; e != nil && e.State == "hlídám" {
		w.mu.Unlock()
		openFile(local) // už se upravuje → jen znovu otevřít
		return nil
	}
	w.m[local] = &editEntry{EditView: EditView{ServerID: serverID, Remote: remote, Local: local, Name: path.Base(remote), State: "stahuji"},
		stop: make(chan struct{})}
	w.mu.Unlock()
	os.MkdirAll(filepath.Dir(local), 0o755)
	os.Remove(local)
	w.a.eng.EnqueueExact(serverID, engine.Download, []engine.Transfer{{Remote: remote, Local: local}}, "", true, false)
	w.changed()
	return nil
}

func (w *editWatcher) downloaded(it engine.Item) {
	w.mu.Lock()
	e := w.m[it.Local]
	if e == nil {
		w.mu.Unlock()
		return
	}
	if fi, err := os.Stat(it.Local); err == nil {
		e.mtime, e.size = fi.ModTime(), fi.Size()
	}
	first := e.State == "stahuji"
	e.State = "hlídám"
	w.mu.Unlock()
	if first {
		openFile(it.Local)
		go w.watch(e)
	}
	w.changed()
}

func (w *editWatcher) watch(e *editEntry) {
	engine.Log.Printf("úpravy: hlídám %s → %s", e.Local, e.Remote)
	t := time.NewTicker(time.Second)
	defer t.Stop()
	var seenM time.Time
	var seenS int64
	stableSince := time.Time{}
	for {
		select {
		case <-e.stop:
			return
		case <-t.C:
		}
		fi, err := os.Stat(e.Local)
		if err != nil {
			continue // editor soubor zrovna přepisuje
		}
		w.mu.Lock()
		changed := !fi.ModTime().Equal(e.mtime) || fi.Size() != e.size
		pending := e.pending
		w.mu.Unlock()
		if !changed && !pending {
			continue
		}
		// počkat, až editor dopíše (stejný čas i velikost aspoň 1,5 s)
		if !fi.ModTime().Equal(seenM) || fi.Size() != seenS {
			seenM, seenS, stableSince = fi.ModTime(), fi.Size(), time.Now()
			continue
		}
		if time.Since(stableSince) < 1500*time.Millisecond {
			continue
		}
		r := w.a.eng.EnqueueExact(e.ServerID, engine.Upload, []engine.Transfer{{Remote: e.Remote, Local: e.Local}}, "", false, false)
		w.mu.Lock()
		if r.Added == 0 { // předchozí verze se ještě nahrává → zkusit za chvíli
			e.pending = true
			w.mu.Unlock()
			continue
		}
		e.pending = false
		e.mtime, e.size = fi.ModTime(), fi.Size()
		e.Uploads++
		e.LastUpload = time.Now().Unix()
		w.mu.Unlock()
		engine.Log.Printf("úpravy: uloženo, nahrávám %s", e.Remote)
		w.a.notify("Nahrávám změny", e.Name)
		w.changed()
	}
}

func (w *editWatcher) list() []EditView {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]EditView, 0, len(w.m))
	for _, e := range w.m {
		out = append(out, e.EditView)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (w *editWatcher) stop(local string) {
	w.mu.Lock()
	if e := w.m[local]; e != nil {
		close(e.stop)
		delete(w.m, local)
	}
	w.mu.Unlock()
	w.changed()
}

func (w *editWatcher) stopAll() {
	w.mu.Lock()
	for k, e := range w.m {
		close(e.stop)
		delete(w.m, k)
	}
	w.mu.Unlock()
}

func (w *editWatcher) changed() {
	if w.a.ctx != nil {
		runtime.EventsEmit(w.a.ctx, "edits", w.list())
	}
}
