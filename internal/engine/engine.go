package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"
)

type runState struct {
	cancel    context.CancelFunc
	prog      progress
	active    atomic.Int32
	fair      atomic.Pointer[fairTok] // .nzb: the file's fair share of its news server's connections
	pauseReq  bool
	removeReq bool
	done      chan struct{}
	speed     float64
	lastBytes int64
	retryAt   int64 // unix nano of the last outage
	downSince int64 // unix nano when the current outage began (0 = data flowing)
	nextTry   time.Time
	segCancel context.CancelFunc
	schedReq  bool
	replanReq atomic.Bool
	hashWait  atomic.Bool // done, waiting for another file's verification to finish (1 per server)
	abortMsg  string      // .nzb given up (cannot be repaired) → error with this message
}

type Engine struct {
	p            paths
	mu           sync.Mutex
	settings     Settings
	servers      []Server
	items        []*Item
	byID         map[string]*Item
	running      map[string]*runState
	secrets      Secrets
	hk           *hostKeys
	pool         *pool
	fair         *fairShare // news servers: connections split evenly among the .nzb files downloading at once
	dirty        bool
	ctx          context.Context
	cancel       context.CancelFunc
	wg           sync.WaitGroup
	loopDone     chan struct{}
	saver        *queueSaver // writes queue.json outside the lock
	kickCh       chan struct{}
	hashIdx      map[string]int           // server → index of the hash command that works there
	hashSem      map[string]chan struct{} // server → semaphore: at most 1 hash at a time
	signInCancel context.CancelFunc       // a running rclone sign-in
	lastTick     time.Time
	noSave       bool // test: simulated crash

	nzbs nzbCache
	post map[string]bool // .nzb groups whose .par2 check / repair is running

	browseMu sync.Mutex
	browse   map[string]*Conn
	unknown  map[string]*UnknownHostError

	limDown, limUp *rate.Limiter
	usage          *usageStore
	limitHitPeriod string
	limitOverride  string
	schedPaused    bool
	schedWhy       string
	fb             fallbackState
	OnEvent        func(kind, msg string)
	OnLinkCheck    func(done, total int) // Add links…: links checked so far

	OnChange func([]ItemView)
	OnDone   func(Item)
}

func newID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// New loads state from dir (creating it). Unfinished transfers start right away, per settings.
func New(dir string, sec Secrets) (*Engine, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	e := &Engine{p: paths{dir}, byID: map[string]*Item{}, running: map[string]*runState{},
		secrets: sec, browse: map[string]*Conn{}, unknown: map[string]*UnknownHostError{}, loopDone: make(chan struct{}), kickCh: make(chan struct{}, 1), hashIdx: map[string]int{}, hashSem: map[string]chan struct{}{}}
	e.hk = &hostKeys{path: e.p.knownHosts()}
	e.settings = DefaultSettings()
	if err := readJSON(e.p.settings(), &e.settings); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("settings.json: %w", err)
		}
		e.settings.legacyDefaults(e.p)
		// save right away: otherwise a NEW install that never changes a setting would, on its next start,
		// look like an old Spojka install (data without settings.json) and switch to Czech / dark / tray
		e.settings.normalize()
		if err := writeJSON(e.p.settings(), e.settings); err != nil {
			return nil, fmt.Errorf("settings.json: %w", err)
		}
	} else {
		if !hasKey(e.p.settings(), "lang") {
			e.settings.Lang = "cs" // saved by a Czech-only version
		}
		if !hasKey(e.p.settings(), "theme") {
			e.settings.Theme = "dark" // saved by a dark-only version
		}
	}
	e.settings.normalize()
	SetLang(e.settings.Lang)
	if err := readJSON(e.p.servers(), &e.servers); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("servers.json: %w", err)
	}
	if err := readJSON(e.p.queue(), &e.items); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("queue.json: %w", err)
	}
	for _, it := range e.items {
		e.byID[it.ID] = it
		if it.Dir == Download && it.Status != StDone {
			adoptLegacyLocalPart(it) // also covers "remove from queue" restoring an adopted file
		}
		switch it.Status {
		case StRepairing: // closed during a .par2 check / repair → it runs again
			it.Status = StDone
		case StRunning, StRetrying, StVerifying, StQueued:
			if e.settings.AutoResume {
				it.Status = StQueued
			} else {
				it.Status = StPaused
			}
		}
	}
	e.usage = &usageStore{live: map[string]*ifCounter{}, Days: map[string]map[string][2]int64{}}
	if err := readJSON(e.p.usage(), e.usage); err != nil && !errors.Is(err, os.ErrNotExist) {
		e.usage.Days = map[string]map[string][2]int64{} // a broken counter must not block startup
	}
	if e.usage.Days == nil {
		e.usage.Days = map[string]map[string][2]int64{}
	}
	e.fair = newFairShare()
	e.pool = newPool(func(s Server) int { return s.connLimit(e.Settings().MaxConnsPerServer) })
	e.pool.totalLim = func() int { return e.Settings().MaxConnsTotal }
	e.limDown, e.limUp = rate.NewLimiter(rate.Inf, chunk), rate.NewLimiter(rate.Inf, chunk)
	setLimit(e.limDown, e.settings.LimitDownKB)
	setLimit(e.limUp, e.settings.LimitUpKB)
	e.ctx, e.cancel = context.WithCancel(context.Background())
	go e.loop()
	// .nzb releases downloaded but not checked / repaired yet (closed in the middle) → now
	e.mu.Lock()
	var posts []string
	seen := map[string]bool{}
	for _, it := range e.items {
		if it.NzbIdx && !seen[it.GroupID] {
			seen[it.GroupID] = true
			if e.postReadyLocked(it.GroupID) {
				e.markPostLocked(it.GroupID)
				posts = append(posts, it.GroupID)
			}
		}
	}
	e.mu.Unlock()
	for _, g := range posts {
		e.startPost(g)
	}
	return e, nil
}

// Close: stops transfers (state stays for the next start) and saves.
func (e *Engine) Close() {
	e.cancel()
	<-e.loopDone
	e.wg.Wait()
	e.browseMu.Lock()
	for _, c := range e.browse {
		c.Close()
	}
	e.browseMu.Unlock()
	e.pool.closeAll()
	e.mu.Lock()
	if !e.noSave {
		e.saveLocked()
	}
	sv := e.saver
	e.mu.Unlock()
	if sv != nil {
		sv.flush()
	}
	e.saveUsage()
	rcloneStopDir(e.p.dir)
}

func (e *Engine) saveUsage() {
	{
		e.usage.flush(time.Now())
		e.usage.mu.Lock()
		writeJSON(e.p.usage(), e.usage)
		e.usage.mu.Unlock()
	}
}

func (e *Engine) saveLocked() {
	if e.noSave {
		return
	}
	b, err := json.MarshalIndent(e.items, "", " ")
	if err != nil {
		return
	}
	e.dirty = false
	if e.saver == nil {
		e.saver = newQueueSaver(e.p.queue())
	}
	e.saver.put(b)
}

func (e *Engine) Settings() Settings {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.settings
}

func (e *Engine) SetSettings(s Settings) (Settings, error) {
	s.normalize()
	SetLang(s.Lang)
	e.mu.Lock()
	old := e.settings
	e.settings = s
	err := writeJSON(e.p.settings(), s)
	if old.Segments != s.Segments || old.MinSegmentMB != s.MinSegmentMB || old.LinkSegments != s.LinkSegments {
		// running files: re-split the rest into the new segment count right away
		for _, rs := range e.running {
			rs.replanReq.Store(true)
			if rs.segCancel != nil {
				rs.segCancel()
			}
		}
	}
	if s.NzbNoRepair && !old.NzbNoRepair {
		// no check / repair any more → recovery files in reserve are downloaded like the rest
		for _, it := range e.items {
			if it.Status == StSpare {
				it.Status = StQueued
				e.dirty = true
			}
		}
	}
	e.mu.Unlock()
	if s.NzbNoRepair != old.NzbNoRepair || s.LinkFiles != old.LinkFiles || s.MaxFiles != old.MaxFiles {
		e.kick()
	}
	if old.MaxConnsTotal != s.MaxConnsTotal {
		e.pool.wakeTotal() // a higher cap lets waiting connections go at once
	}
	if old.MaxConnsPerServer != s.MaxConnsPerServer || old.Interface != s.Interface || old.InterfaceDesc != s.InterfaceDesc {
		if old.Interface != s.Interface || old.InterfaceDesc != s.InterfaceDesc {
			e.browseMu.Lock()
			for id, c := range e.browse {
				c.Close()
				delete(e.browse, id)
			}
			e.browseMu.Unlock()
		}
		e.mu.Lock()
		ids := make([]string, 0, len(e.servers))
		for _, sv := range e.servers {
			ids = append(ids, sv.ID)
		}
		e.mu.Unlock()
		for _, id := range ids {
			e.pool.dropServer(id)
		}
	}
	e.applySchedule(time.Now())
	e.kick()
	return s, err
}

// --- servers ---

func (e *Engine) Servers() []Server {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]Server(nil), e.servers...)
}

func (e *Engine) server(id string) (Server, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, s := range e.servers {
		if s.ID == id {
			return s, true
		}
	}
	if IsLinkServer(id) {
		return linkServer(id), true
	}
	return Server{}, false
}

// SaveServer saves a server entry; secret=nil → password unchanged.
// normServer: the checks and defaults of a server's settings (shared by SaveServer and TestServer).
func normServer(s Server) (Server, error) {
	s.Host = strings.TrimSpace(s.Host)
	s.User = strings.TrimSpace(s.User)
	if s.Proto == "mega" && s.Host == "" {
		s.Host = "mega.nz" // one service – the address is only a label
	}
	if s.Proto == "rclone" { // a cloud through rclone: the service is the address, the sign-in is the secret
		if _, known := rcloneService(s.Backend); !known {
			return s, Err("pick the cloud service")
		}
		s.Host, s.User, s.Port, s.Auth, s.KeyPath = rcloneServiceName(s.Backend), "", 0, "password", ""
		if s.Name == "" {
			s.Name = s.Host
		}
		return s, nil
	}
	if s.Host == "" || (s.User == "" && !s.IsNews()) { // some news servers need no login
		return s, Err("fill in the server and user")
	}
	if s.Port == 0 && s.IsNews() {
		s.Port = nntpPort(s)
	}
	if s.Port == 0 && (s.Proto == "" || s.Proto == "sftp") {
		s.Port = 22
	}
	if s.Conns < 0 {
		s.Conns = 0
	}
	s.Conns = min(s.Conns, 100)
	if s.Auth != "key" {
		s.Auth = "password"
	}
	if s.Name == "" {
		s.Name = s.User + "@" + s.Host
		if s.User == "" {
			s.Name = s.Host
		}
	}
	return s, nil
}

func (e *Engine) SaveServer(s Server, secret *string) (Server, error) {
	s, err := normServer(s)
	if err != nil {
		return s, err
	}
	e.mu.Lock()
	if s.ID == "" {
		s.ID = newID()
		e.servers = append(e.servers, s)
	} else {
		found := false
		for i := range e.servers {
			if e.servers[i].ID == s.ID {
				e.servers[i] = s
				found = true
			}
		}
		if !found {
			e.servers = append(e.servers, s)
		}
	}
	err = writeJSON(e.p.servers(), e.servers)
	e.mu.Unlock()
	if err != nil {
		return s, err
	}
	if secret != nil {
		e.secrets.Delete(megaSessionID(s.ID)) // a new password: sign in with it (MEGA)
		if err := e.secrets.Set(s.ID, *secret); err != nil {
			return s, Errf("the password could not be saved: %w", err)
		}
	}
	e.dropBrowse(s.ID)
	e.pool.dropServer(s.ID)
	return s, nil
}

func (e *Engine) DeleteServer(id string) error {
	e.mu.Lock()
	for _, it := range e.items {
		if it.ServerID == id && it.Status != StDone {
			e.mu.Unlock()
			return Err("the server has unfinished transfers – cancel them first")
		}
	}
	out := e.servers[:0]
	for _, s := range e.servers {
		if s.ID != id {
			out = append(out, s)
		}
	}
	e.servers = out
	err := writeJSON(e.p.servers(), e.servers)
	e.mu.Unlock()
	e.secrets.Delete(id)
	e.secrets.Delete(megaSessionID(id))
	e.dropBrowse(id)
	e.pool.dropServer(id)
	return err
}

// --- queue: state ---

func (e *Engine) segment(id string, idx int) Segment {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.byID[id].Segments[idx]
}

func (e *Engine) setStatus(id string, st Status, msg string) {
	e.mu.Lock()
	if it := e.byID[id]; it != nil {
		it.Status = st
		it.Error = msg
		e.dirty = true
	}
	e.mu.Unlock()
	e.emit()
}

type ctxKey struct{}

// noteWait: the service asked to wait (not an outage – nothing is counted); the item shows why and until when.
func (e *Engine) noteWait(ctx context.Context, err error, d time.Duration) {
	id, _ := ctx.Value(ctxKey{}).(string)
	e.mu.Lock()
	if it := e.byID[id]; it != nil {
		it.Status = StRetrying
		it.Error = humanErr(err)
		if rs := e.running[id]; rs != nil {
			rs.retryAt = time.Now().UnixNano()
			rs.nextTry = time.Now().Add(d)
		}
		e.dirty = true
	}
	e.mu.Unlock()
	e.emit()
}

func (e *Engine) noteRetry(ctx context.Context, attempt int, err error) {
	id, _ := ctx.Value(ctxKey{}).(string)
	e.mu.Lock()
	if it := e.byID[id]; it != nil {
		// Only one connection (segment) failed to connect / dropped while the others keep downloading → not an
		// outage: do not count it, do not show "reconnecting"; the segment quietly retries (visible as "3/5 connections").
		if rs := e.running[id]; rs != nil && it.Status == StRunning && rs.active.Load() > 0 &&
			time.Since(time.Unix(0, rs.prog.last.Load())) < 3*time.Second {
			e.mu.Unlock()
			return
		}
		if it.Status != StRetrying {
			it.Outages++
		}
		if rs := e.running[id]; rs != nil && rs.downSince == 0 {
			rs.downSince = rs.prog.last.Load() // since the last byte that arrived
		}
		it.Status = StRetrying
		it.Attempts++
		it.Error = humanErr(err)
		if rs := e.running[id]; rs != nil {
			rs.retryAt = time.Now().UnixNano()
			rs.nextTry = time.Now().Add(backoff(attempt-1, maxDelay(e.settings)))
		}
		e.dirty = true
	}
	e.mu.Unlock()
	e.emit()
}

// endOutageLocked: the outage ended (data flowing again / item finished) → add its duration.
func (e *Engine) endOutageLocked(it *Item, rs *runState) {
	if rs.downSince > 0 {
		if d := (time.Now().UnixNano() - rs.downSince) / 1e6; d > 0 {
			it.DownMs += d
		}
		rs.downSince = 0
	}
}

func humanErr(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	low := strings.ToLower(s)
	switch {
	case strings.Contains(low, "no such host"):
		return T("server not found (DNS) – no internet connection?")
	case strings.Contains(low, "network is unreachable"), strings.Contains(low, "no route to host"),
		strings.Contains(low, "unreachable network"):
		return T("network unreachable – waiting for a connection")
	case strings.Contains(low, "connection refused"), strings.Contains(low, "actively refused"):
		return T("the server refused the connection")
	case strings.Contains(low, "i/o timeout"), strings.Contains(low, "timed out"):
		return T("timed out – the connection dropped")
	case strings.Contains(low, "connection interrupted"), strings.Contains(low, strings.ToLower(T("connection interrupted"))), strings.Contains(low, "connection lost"),
		strings.Contains(low, "use of closed network connection"), strings.Contains(low, "eof"),
		strings.Contains(low, "connection reset"), strings.Contains(low, "forcibly closed"):
		return T("connection interrupted – reconnecting")
	}
	return s
}

// --- enqueueing ---

type Entry struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	Mtime  int64  `json:"mtime"`
	IsDir  bool   `json:"isDir"`
	IsLink bool   `json:"isLink"`
	Mode   string `json:"mode"`
	Perm   uint32 `json:"perm"`
}

func splitExt(name string) (string, string) {
	ext := filepath.Ext(name)
	if ext == name {
		return name, ""
	}
	return strings.TrimSuffix(name, ext), ext
}

// uniqueName: "x.mkv" → "x (1).mkv" while exists() reports it taken.
func uniqueName(dir, name string, exists func(string) bool, join func(...string) string) string {
	base, ext := splitExt(name)
	cand := join(dir, name)
	for i := 1; exists(cand); i++ {
		cand = join(dir, fmt.Sprintf("%s (%d)%s", base, i, ext))
	}
	return cand
}

// claimedLocked: destinations already held by unfinished items (so two items never write the same file).
func (e *Engine) claimedLocked(dir Direction) map[string]*Item {
	m := map[string]*Item{}
	for _, it := range e.items {
		if it.Dir == dir && it.Status != StDone {
			if dir == Download {
				m[strings.ToLower(it.Local)] = it
			} else {
				m[it.ServerID+"\x00"+it.Remote] = it
			}
		}
	}
	return m
}

type EnqueueResult struct {
	Added    int    `json:"added"`
	Skipped  int    `json:"skipped"`
	Dupes    int    `json:"dupes"`
	Existing int    `json:"existing"` // destination already exists → verified / resumed
	Need     int64  `json:"need"`     // how much data is still to transfer
	Warn     string `json:"warn,omitempty"`
	Confirm  bool   `json:"confirm,omitempty"` // nothing queued, the UI should ask and call again with force
}

// EnqueueDownload: files and folders (recursively) from remotePaths into localDir.
func (e *Engine) EnqueueDownload(serverID string, remotePaths []string, localDir string, openWhenDone bool) (EnqueueResult, error) {
	return e.EnqueueDownloadChecked(serverID, remotePaths, localDir, openWhenDone, true)
}

// EnqueueDownloadChecked: force=false → if it does not fit on the disk or into the data limit,
// queues nothing and returns Confirm + Warn (the UI asks).
func (e *Engine) EnqueueDownloadChecked(serverID string, remotePaths []string, localDir string, openWhenDone, force bool) (EnqueueResult, error) {
	var res EnqueueResult
	type pair struct {
		remote, local, group, gid string
		size                      int64
	}
	var files []pair
	var dirs []string
	err := e.browseDo(serverID, 10*time.Minute, func(c *Conn) error {
		files, dirs = files[:0], dirs[:0]
		for _, rp := range remotePaths {
			fi, err := c.FS.Stat(rp)
			if err != nil {
				return fmt.Errorf("%s: %w", rp, err)
			}
			if !fi.IsDir() {
				lp, err := SafeJoin(localDir, fi.Name())
				if err != nil {
					return err
				}
				files = append(files, pair{rp, lp, "", "", fi.Size()})
				continue
			}
			root := path.Clean(rp)
			group := path.Base(root)
			gid := newID()
			w := c.FS.Walk(root)
			for w.Step() {
				if w.Err() != nil {
					continue
				}
				rel := strings.TrimPrefix(w.Path(), path.Dir(root))
				lp, err := SafeJoin(localDir, rel)
				if err != nil {
					continue // a name pointing outside the destination is skipped
				}
				if w.Stat().IsDir() {
					dirs = append(dirs, lp)
				} else if w.Stat().Mode().IsRegular() {
					files = append(files, pair{w.Path(), lp, group, gid, w.Stat().Size()})
				}
			}
		}
		return nil
	})
	if err != nil {
		return res, err
	}
	conflict := e.Settings().Conflict
	for _, f := range files {
		fi, err := os.Stat(f.local)
		switch {
		case err != nil || !fi.Mode().IsRegular():
			res.Need += f.size
		case conflict == "resume" && fi.Size() <= f.size:
			res.Need += f.size - fi.Size()
		case conflict == "skip":
		default:
			res.Need += f.size
		}
	}
	if !force {
		if w := e.precheck(Download, localDir, res.Need); w != "" {
			res.Warn, res.Confirm = w, true
			return res, nil
		}
	}
	for _, d := range dirs {
		os.MkdirAll(d, 0o755)
	}
	e.mu.Lock()
	claimed := e.claimedLocked(Download)
	for _, f := range files {
		local := f.local
		if old := claimed[strings.ToLower(local)]; old != nil {
			if old.ServerID == serverID && old.Remote == f.remote {
				res.Dupes++
				continue
			}
		}
		st, statErr := os.Stat(local)
		onDisk := statErr == nil && st.Mode().IsRegular()
		exists := statErr == nil || claimed[strings.ToLower(local)] != nil
		existing := false
		if exists {
			mode := conflict
			if mode == "resume" {
				if onDisk && claimed[strings.ToLower(local)] == nil {
					existing = true // resume / verify in prepare()
					mode = ""
				} else {
					mode = "rename" // another queue item holds the destination
				}
			}
			switch mode {
			case "skip":
				res.Skipped++
				continue
			case "rename":
				local = uniqueName(filepath.Dir(local), filepath.Base(local), func(p string) bool {
					_, err := os.Stat(p)
					return err == nil || claimed[strings.ToLower(p)] != nil
				}, filepath.Join)
			}
		}
		it := &Item{ID: newID(), ServerID: serverID, Dir: Download, Remote: f.remote, Local: local, Size: f.size,
			Group: f.group, GroupID: f.gid, Status: StQueued, Created: time.Now(), OpenWhenDone: openWhenDone, Existing: existing}
		if existing {
			res.Existing++
		}
		claimed[strings.ToLower(local)] = it
		e.items = append(e.items, it)
		e.byID[it.ID] = it
		res.Added++
	}
	e.saveLocked()
	e.mu.Unlock()
	e.kick()
	return res, nil
}

// EnqueueUpload: local files and folders into remoteDir.
func (e *Engine) EnqueueUpload(serverID string, localPaths []string, remoteDir string) (EnqueueResult, error) {
	return e.EnqueueUploadChecked(serverID, localPaths, remoteDir, true)
}

func (e *Engine) EnqueueUploadChecked(serverID string, localPaths []string, remoteDir string, force bool) (EnqueueResult, error) {
	var res EnqueueResult
	type pair struct{ local, remote, group, gid string }
	var files []pair
	var rdirs []string
	for _, lp := range localPaths {
		fi, err := os.Stat(lp)
		if err != nil {
			return res, err
		}
		if !fi.IsDir() {
			files = append(files, pair{lp, path.Join(remoteDir, fi.Name()), "", ""})
			continue
		}
		root := filepath.Clean(lp)
		group := filepath.Base(root)
		gid := newID()
		filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			rel, _ := filepath.Rel(filepath.Dir(root), p)
			rp := path.Join(remoteDir, filepath.ToSlash(rel))
			if d.IsDir() {
				rdirs = append(rdirs, rp)
			} else if d.Type().IsRegular() {
				files = append(files, pair{p, rp, group, gid})
			}
			return nil
		})
	}
	// existing names on the server (per folder)
	existing := map[string]int64{} // name on the server → size (-1 = folder/other)
	err := e.browseDo(serverID, 10*time.Minute, func(c *Conn) error {
		for _, d := range rdirs {
			if err := c.FS.MkdirAll(d); err != nil {
				return fmt.Errorf("%s: %w", d, err)
			}
		}
		seen := map[string]bool{}
		for _, f := range files {
			d := path.Dir(f.remote)
			if seen[d] {
				continue
			}
			seen[d] = true
			ents, err := c.FS.ReadDir(d)
			if err != nil {
				continue
			}
			for _, en := range ents {
				sz := int64(-1)
				if en.Mode().IsRegular() {
					sz = en.Size()
				}
				existing[path.Join(d, en.Name())] = sz
			}
		}
		return nil
	})
	if err != nil {
		return res, err
	}
	conflict := e.Settings().Conflict
	lsize := func(p string) int64 {
		if fi, err := os.Stat(p); err == nil {
			return fi.Size()
		}
		return 0
	}
	for _, f := range files {
		ls := lsize(f.local)
		rs, ok := existing[f.remote]
		switch {
		case !ok || rs < 0:
			res.Need += ls
		case conflict == "resume" && rs <= ls:
			res.Need += ls - rs
		case conflict == "skip":
		default:
			res.Need += ls
		}
	}
	if !force {
		if w := e.precheck(Upload, "", res.Need); w != "" {
			res.Warn, res.Confirm = w, true
			return res, nil
		}
	}
	e.mu.Lock()
	claimed := e.claimedLocked(Upload)
	key := func(p string) string { return serverID + "\x00" + p }
	for _, f := range files {
		remote := f.remote
		if old := claimed[key(remote)]; old != nil && old.Local == f.local {
			res.Dupes++
			continue
		}
		rs, onServer := existing[remote]
		isExisting := false
		if onServer || claimed[key(remote)] != nil {
			mode := conflict
			if mode == "resume" {
				if onServer && rs >= 0 && claimed[key(remote)] == nil {
					isExisting = true
					mode = ""
				} else {
					mode = "rename"
				}
			}
			switch mode {
			case "skip":
				res.Skipped++
				continue
			case "rename":
				remote = uniqueName(path.Dir(remote), path.Base(remote), func(p string) bool {
					_, ex := existing[p]
					return ex || claimed[key(p)] != nil
				}, path.Join)
			}
		}
		it := &Item{ID: newID(), ServerID: serverID, Dir: Upload, Remote: remote, Local: f.local, Size: lsize(f.local),
			Group: f.group, GroupID: f.gid, Status: StQueued, Created: time.Now(), Existing: isExisting}
		if isExisting {
			res.Existing++
		}
		claimed[key(remote)] = it
		e.items = append(e.items, it)
		e.byID[it.ID] = it
		res.Added++
	}
	e.saveLocked()
	e.mu.Unlock()
	e.kick()
	return res, nil
}

// --- control ---

// Pause = the Stop button: interrupts the transfer AND closes its connections; when nothing runs on the
// server anymore, idle pooled connections close too. Resume continues from the saved position.
func (e *Engine) Pause(ids []string) {
	var waits []chan struct{}
	servers := map[string]bool{}
	e.mu.Lock()
	for _, id := range ids {
		it := e.byID[id]
		if it == nil {
			continue
		}
		servers[it.ServerID] = true
		if rs := e.running[id]; rs != nil {
			rs.pauseReq = true
			rs.cancel()
			waits = append(waits, rs.done)
		} else if it.Status == StQueued || it.Status == StRetrying {
			it.Status = StPaused
		}
	}
	e.dirty = true
	e.mu.Unlock()
	for _, w := range waits {
		<-w
	}
	e.mu.Lock()
	busy := map[string]bool{}
	for id := range e.running {
		if it := e.byID[id]; it != nil {
			busy[it.ServerID] = true
		}
	}
	e.mu.Unlock()
	for sid := range servers {
		if !busy[sid] {
			e.pool.dropServer(sid)
		}
	}
	e.emit()
}

// StopAll = stop all transfers and disconnect completely (the browser too).
func (e *Engine) StopAll() {
	e.Pause(e.all(func(it *Item) bool { return it.Status != StDone && it.Status != StError && it.Status != StPaused }))
	e.browseMu.Lock()
	for id, c := range e.browse {
		c.Close()
		delete(e.browse, id)
	}
	e.browseMu.Unlock()
	e.pool.closeAll()
}

func (e *Engine) Resume(ids []string) {
	e.mu.Lock()
	for _, id := range ids {
		if it := e.byID[id]; it != nil && (it.Status == StPaused || it.Status == StError) && e.running[id] == nil {
			if it.Status == StError {
				it.Attempts = 0
				it.Restarts = 0
			}
			it.Status = StQueued
			it.Error = ""
		}
	}
	e.saveLocked()
	e.mu.Unlock()
	e.kick()
}

func (e *Engine) all(match func(*Item) bool) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var ids []string
	for _, it := range e.items {
		if match(it) {
			ids = append(ids, it.ID)
		}
	}
	return ids
}

func (e *Engine) ResumeAll() {
	e.Resume(e.all(func(it *Item) bool { return it.Status == StPaused }))
}

// Remove: cancels and deletes partial temp files (finished files are left alone).
func (e *Engine) Remove(ids []string) {
	var cleanup []*Item
	e.mu.Lock()
	for _, id := range ids {
		it := e.byID[id]
		if it == nil {
			continue
		}
		if rs := e.running[id]; rs != nil {
			rs.removeReq = true
			rs.cancel()
			continue // cleanup happens when runItem finishes
		}
		if it.Status != StDone {
			cleanup = append(cleanup, it)
		}
		e.dropLocked(id)
	}
	e.saveLocked()
	e.mu.Unlock()
	for _, it := range cleanup {
		e.cleanupTemp(it)
	}
	e.emit()
}

func (e *Engine) ClearDone() {
	e.mu.Lock()
	for _, it := range append([]*Item(nil), e.items...) {
		if it.Status == StDone {
			e.dropLocked(it.ID)
		}
	}
	e.saveLocked()
	e.mu.Unlock()
	e.emit()
}

func (e *Engine) dropLocked(id string) {
	var nzb string
	if it := e.byID[id]; it != nil {
		nzb = it.Nzb
	}
	defer e.gcNZBLocked(nzb)
	delete(e.byID, id)
	out := e.items[:0]
	for _, it := range e.items {
		if it.ID != id {
			out = append(out, it)
		}
	}
	for i := len(out); i < len(e.items); i++ {
		e.items[i] = nil
	}
	e.items = out
}

func (e *Engine) cleanupTemp(it *Item) {
	if e.restoreAdopted(it) {
		return
	}
	if it.Dir == Download {
		os.Remove(it.TempLocal())
		return
	}
	srv, ok := e.server(it.ServerID)
	if !ok {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if c, rel, err := e.pool.get(ctx, srv, e.secrets, e.hk, e.dialOpts(srv)); err == nil {
			err = callTimeout(c, 15*time.Second, func() error { return c.FS.Remove(it.TempRemote()) })
			rel(err == nil)
		}
	}()
}

// --- scheduler ---

func (e *Engine) kick() {
	select {
	case e.kickCh <- struct{}{}:
	default:
	}
}

func (e *Engine) loop() {
	defer close(e.loopDone)
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	lastSave := time.Now()
	lastUsage := time.Now()
	lastProbe := time.Now()
	usageDirty := false
	e.lastTick = time.Now()
	e.applySchedule(time.Now())
	for {
		e.schedule()
		select {
		case <-e.ctx.Done():
			return
		case <-e.kickCh:
			continue
		case <-t.C:
		}
		e.tick()
		now := time.Now()
		e.applySchedule(now)
		if e.usage.flush(now) {
			usageDirty = true
			e.checkDataLimit() // every tick with a transfer – on a fast link the limit must not overshoot by much
		}
		if usageDirty && now.Sub(lastUsage) > 10*time.Second {
			lastUsage = now
			usageDirty = false
			e.usage.mu.Lock()
			writeJSON(e.p.usage(), e.usage)
			e.usage.mu.Unlock()
		}
		if now.Sub(lastProbe) > 15*time.Second {
			lastProbe = now
			e.probeFallback()
		}
		e.mu.Lock()
		// idle (nothing running, nothing changed) → nothing is sent or written = zero load overnight
		busy := len(e.running) > 0 || e.dirty
		if e.dirty && time.Since(lastSave) > 2*time.Second {
			e.saveLocked()
			lastSave = time.Now()
		}
		e.mu.Unlock()
		if busy {
			e.emit()
		}
	}
}

func (e *Engine) tick() {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	dt := now.Sub(e.lastTick).Seconds()
	e.lastTick = now
	if dt <= 0 {
		return
	}
	for id, rs := range e.running {
		b := rs.prog.bytes.Load()
		inst := float64(b-rs.lastBytes) / dt
		rs.lastBytes = b
		rs.speed = rs.speed*0.6 + inst*0.4
		if rs.speed < 1 {
			rs.speed = 0
		}
		it := e.byID[id]
		// flowing again → back to "transferring"
		if it != nil && it.Status == StRetrying && rs.prog.last.Load() > rs.retryAt {
			it.Status = StRunning
			it.Error = ""
			e.endOutageLocked(it, rs)
			e.dirty = true
		}
	}
}

var testOnStart func(remote string) // tests: start order

// testAfterFinish: tests close the app exactly when a file has just been finished (renamed).
var testAfterFinish func(e *Engine)

func (e *Engine) schedule() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ctx.Err() != nil || e.schedPaused {
		return
	}
	// hash verification (the server reads the whole file – minutes for big ones) does not take a download slot
	n := 0
	for id := range e.running {
		if it := e.byID[id]; it == nil || it.Status != StVerifying {
			n++
		}
	}
	// Folders one after another: a file from a folder starts only when no earlier folder
	// (in queue order) has anything WAITING. When the previous folder is finishing its last
	// files, the next folder fills the free slots (otherwise they would sit idle).
	openGroup := ""
	if !e.settings.ParallelFolders {
		for _, it := range e.items {
			if it.GroupID != "" && it.Status == StQueued && e.running[it.ID] == nil {
				openGroup = it.GroupID
				break
			}
		}
	}
	// web links: their own files-at-once (Settings), and a host that allows one download at a time gets one
	linkCap := e.settings.MaxFiles
	if e.settings.LinkFiles > 0 {
		linkCap = e.settings.LinkFiles
	}
	links, perHost := 0, map[string]int{}
	for id := range e.running {
		if it := e.byID[id]; it != nil && IsLinkServer(it.ServerID) && it.Status != StVerifying {
			links++
			perHost[it.ServerID]++
		}
	}
	linkOK := func(it *Item) bool {
		if !IsLinkServer(it.ServerID) {
			return true
		}
		if hc := linkHostFiles(it.ServerID); hc > 0 && perHost[it.ServerID] >= hc {
			return false // even "Start now": the host would refuse a second download
		}
		return it.Now || links < linkCap
	}
	start := func(it *Item) {
		if IsLinkServer(it.ServerID) {
			links++
			perHost[it.ServerID]++
		}
		it.Now = false
		ctx, cancel := context.WithCancel(context.WithValue(e.ctx, ctxKey{}, it.ID))
		rs := &runState{cancel: cancel, done: make(chan struct{})}
		rs.prog.last.Store(time.Now().UnixNano())
		e.running[it.ID] = rs
		it.Status = StRunning
		it.Error = ""
		n++
		logf("%s: start (%s, %s, done %d/%d B)", it.Remote, it.Dir, it.Local, it.DoneBytes(), it.Size)
		if testOnStart != nil {
			testOnStart(it.Remote)
		}
		e.wg.Add(1)
		go e.runItem(ctx, it, rs)
	}
	// First files already at the destination (verify / finish / overwrite) and partial ones –
	// they take priority over entirely new ones, even outside folder order.
	for _, it := range e.items {
		if it.Status != StQueued || e.running[it.ID] != nil || it.Now || n >= e.settings.MaxFiles {
			continue
		}
		if (it.Existing || it.DoneBytes() > 0) && linkOK(it) {
			start(it)
		}
	}
	for _, it := range e.items {
		if it.Status != StQueued || e.running[it.ID] != nil {
			continue
		}
		if !it.Now { // "Start now" ignores the files-at-once limit and folder order
			if n >= e.settings.MaxFiles {
				continue
			}
			if openGroup != "" && it.GroupID != "" && it.GroupID != openGroup {
				continue
			}
		}
		if !linkOK(it) {
			continue
		}
		start(it)
	}
}

func (e *Engine) runItem(ctx context.Context, it *Item, rs *runState) {
	defer e.wg.Done()
	defer close(rs.done)
	var err error
	for {
		err = e.attempt(ctx, it, rs)
		if !errors.Is(err, errRestart) {
			break
		}
	}
	if err == nil && testAfterFinish != nil {
		testAfterFinish(e)
	}
	e.mu.Lock()
	e.endOutageLocked(it, rs)
	delete(e.running, it.ID)
	removed := rs.removeReq
	switch {
	case rs.removeReq:
		e.dropLocked(it.ID)
	case err == nil:
		// finished – even when Stop / closing the app came at the same moment: the partial file is already
		// renamed, so "queued" would download the whole file again on the next start
		it.Status = StDone
		it.Error = ""
		it.Finished = time.Now()
	case rs.abortMsg != "":
		it.Status = StError
		it.Error = rs.abortMsg
	case rs.pauseReq:
		it.Status = StPaused
	case rs.schedReq && e.ctx.Err() == nil: // schedule: waits in the queue for the window to end
		it.Status = StQueued
	case ctx.Err() != nil: // app closing: stays queued for the next start
		it.Status = StQueued
	default:
		it.Status = StError
		it.Error = humanErr(err)
	}
	done := it.Status == StDone && !removed
	switch {
	case removed:
		logf("%s: cancelled", it.Remote)
	case it.Status == StDone:
		logf("%s: DONE (%d B, reconnects %d×)", it.Remote, it.Size, it.Attempts)
	case it.Status == StError:
		logf("%s: ERROR: %s", it.Remote, it.Error)
	case it.Status == StPaused:
		logf("%s: stopped (Stop) at %d/%d B", it.Remote, it.DoneBytes(), it.Size)
	}
	snap := *it
	hopeless := ""
	if !removed && it.Nzb != "" && it.MissSize > 0 {
		hopeless = e.checkHopelessLocked(it.GroupID)
	}
	post := !removed && it.Nzb != "" && e.postReadyLocked(it.GroupID)
	if post {
		e.markPostLocked(it.GroupID)
	}
	e.saveLocked()
	e.mu.Unlock()
	if post {
		e.startPost(it.GroupID)
	}
	if hopeless != "" {
		e.event("nzb", hopeless)
	}
	if removed {
		e.cleanupTemp(&snap)
	}
	if done && e.OnDone != nil {
		e.OnDone(snap)
	}
	e.kick()
	e.emit()
}

// segsFor: number of segments for an item. Uploads to servers without random-offset writes
// (FTP, WebDAV, S3) use a single stream.
func (e *Engine) segsFor(it *Item, srv Server) int {
	if it.Dir == Upload && !protoCaps(srv.Proto).ParallelUpload {
		return 1
	}
	if srv.IsLinks() {
		n := e.settings.Segments
		if e.settings.LinkSegments > 0 {
			n = e.settings.LinkSegments
		}
		if it.Conns > 0 { // the host allows fewer
			n = min(n, it.Conns)
		}
		return max(n, 1)
	}
	return e.settings.Segments
}

func (e *Engine) attempt(ctx context.Context, it *Item, rs *runState) error {
	srv, ok := e.server(it.ServerID)
	if !ok {
		return fatal(Err("the server was deleted"))
	}
	if it.Nzb != "" {
		return e.attemptNZB(ctx, it, rs, srv)
	}
	// in the server's share already while preparing: preparing needs a connection too, and a file holding all
	// of them would otherwise not hand any over until it finished
	e.mu.Lock()
	tok, leave := e.fair.join(srv.ID, e.segsFor(it, srv))
	e.mu.Unlock()
	defer leave()
	rs.fair.Store(tok)
	if err := e.prepare(ctx, it, srv); err != nil {
		return err
	}
	segCtx, segCancel := context.WithCancel(ctx)
	defer segCancel()
	e.mu.Lock()
	it.Status = StRunning
	n := e.segsFor(it, srv)
	if unfinished(it.Segments) != n {
		it.Segments = replan(it.Segments, n, int64(e.settings.MinSegmentMB)<<20)
		e.dirty = true
	}
	segs := len(it.Segments)
	wantNow := func() int { return min(n, unfinished(it.Segments)) } // under e.mu
	w0 := wantNow()
	conns := func() int { return srv.connLimit(e.Settings().MaxConnsPerServer) }
	rs.segCancel = segCancel
	rs.replanReq.Store(false)
	e.mu.Unlock()
	e.fair.setWant(tok, w0)
	sem := make(chan struct{}, n) // more partial pieces than n (could not merge) → at most n at a time
	var wg sync.WaitGroup
	var firstErr error
	var errMu sync.Mutex
	for i := 0; i < segs; i++ {
		r := &segRun{e: e, it: it, srv: srv, idx: i, prog: &rs.prog, active: &rs.active,
			commit: func(idx int, done int64) {
				e.mu.Lock()
				it.Segments[idx].Done = done
				e.dirty = true
				e.mu.Unlock()
			},
			retry: func(attempt int, err error) { e.noteRetry(ctx, attempt, err) },
			limit: func(n int) {
				e.mu.Lock()
				if it.Conns == 0 || n < it.Conns {
					it.Conns = max(n, 1)
					e.dirty = true
				}
				e.mu.Unlock()
				rs.replanReq.Store(true)
				segCancel()
			},
			tok: tok, conns: conns,
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-segCtx.Done():
				return
			}
			err := r.run(segCtx)
			if err == nil { // a finished segment needs no connection – the others may use it
				e.mu.Lock()
				w := wantNow()
				e.mu.Unlock()
				e.fair.setWant(tok, w)
			}
			if err != nil && segCtx.Err() == nil {
				errMu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				errMu.Unlock()
				segCancel() // a fatal error in one segment = stop the whole item
			}
		}()
	}
	wg.Wait()
	leave() // the transfer is over – verification below needs no share
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if rs.replanReq.Load() && firstErr == nil {
		return errRestart // segment count changed while running → new plan from the saved position
	}
	if firstErr != nil {
		return firstErr
	}
	e.mu.Lock()
	e.saveLocked()
	e.mu.Unlock()
	return e.finish(ctx, it, srv)
}

// --- UI snapshot ---

func (e *Engine) Snapshot() []ItemView {
	e.mu.Lock()
	defer e.mu.Unlock()
	names := map[string]string{}
	srvByID := map[string]Server{}
	for _, s := range e.servers {
		names[s.ID] = s.Name
		srvByID[s.ID] = s
	}
	out := make([]ItemView, 0, len(e.items))
	for _, it := range e.items {
		if _, ok := srvByID[it.ServerID]; !ok && IsLinkServer(it.ServerID) {
			srvByID[it.ServerID] = linkServer(it.ServerID)
			names[it.ServerID] = srvByID[it.ServerID].Name
		}
		v := ItemView{Item: *it, Done: it.DoneBytes(), ServerNm: names[it.ServerID]}
		v.Segments = nil
		v.Arts = nil // shared with the running download; the UI needs only the totals
		if it.Dir == Download {
			v.Name = filepath.Base(it.Local)
		} else {
			v.Name = path.Base(it.Remote)
		}
		if rs := e.running[it.ID]; rs != nil {
			if rs.downSince > 0 { // outage in progress – show it live
				v.DownMs += (time.Now().UnixNano() - rs.downSince) / 1e6
			}
			v.Speed = rs.speed
			v.Active = int(rs.active.Load())
			if it.Status == StRetrying && !rs.nextTry.IsZero() {
				v.NextTry = rs.nextTry.UnixMilli()
			}
		}
		// how many connections the file may have: unfinished segments, at most per settings
		v.Total = min(unfinished(it.Segments), max(1, e.settings.Segments))
		if srv, ok := srvByID[it.ServerID]; ok && srv.IsLinks() {
			v.Total = min(unfinished(it.Segments), e.segsFor(it, srv))
		}
		if rs := e.running[it.ID]; rs != nil && it.Nzb == "" {
			if srv, ok := srvByID[it.ServerID]; ok {
				v.Total = min(v.Total, e.fair.share(rs.fair.Load(), srv.connLimit(e.settings.MaxConnsPerServer)))
			}
		}
		if it.Nzb != "" {
			v.Total = 0
			for _, s := range e.servers {
				if s.ID == it.ServerID {
					v.Total = s.newsConns()
					if rs := e.running[it.ID]; rs != nil {
						v.Total = e.fair.share(rs.fair.Load(), v.Total)
					}
				}
			}
		}
		if it.Status == StVerifying {
			v.Speed, v.Active, v.Total = 0, 0, 0 // transfer finished; verification has no speed or segments
			if rs := e.running[it.ID]; rs != nil {
				v.HashWait = rs.hashWait.Load()
			}
		}
		out = append(out, v)
	}
	return out
}

func (e *Engine) emit() {
	if e.OnChange != nil {
		e.OnChange(e.Snapshot())
	}
}

// hasKey: does the JSON object in file f contain key k?
func hasKey(f, k string) bool {
	var m map[string]json.RawMessage
	if readJSON(f, &m) != nil {
		return false
	}
	_, ok := m[k]
	return ok
}
