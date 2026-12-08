package engine

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/text/encoding/htmlindex"
)

// --- .nzb file ---

type nzbDoc struct {
	Files []nzbFile `xml:"file"`
}

type nzbFile struct {
	Subject  string       `xml:"subject,attr"`
	Date     int64        `xml:"date,attr"`
	Segments []nzbSegment `xml:"segments>segment"`
}

type nzbSegment struct {
	Bytes  int64  `xml:"bytes,attr"`
	Number int    `xml:"number,attr"`
	ID     string `xml:",chardata"`
}

// maxNZB: real .nzb files have a few MB even for huge releases.
const maxNZB = 64 << 20

func parseNZB(r io.Reader) (*nzbDoc, error) {
	var d nzbDoc
	dec := xml.NewDecoder(io.LimitReader(r, maxNZB))
	dec.Strict = false
	// .nzb files usually declare iso-8859-1 (sometimes windows-1252 or utf-8)
	dec.CharsetReader = func(label string, in io.Reader) (io.Reader, error) {
		enc, err := htmlindex.Get(label)
		if err != nil {
			return nil, err
		}
		return enc.NewDecoder().Reader(in), nil
	}
	if err := dec.Decode(&d); err != nil {
		return nil, Errf("this is not a valid .nzb file: %v", err)
	}
	out := d.Files[:0]
	for _, f := range d.Files {
		// articles in order, each number once, IDs trimmed
		sort.SliceStable(f.Segments, func(i, j int) bool { return f.Segments[i].Number < f.Segments[j].Number })
		segs := f.Segments[:0]
		for i, s := range f.Segments {
			s.ID = strings.TrimSpace(s.ID)
			if s.ID == "" || (i > 0 && s.Number == f.Segments[i-1].Number) {
				continue
			}
			segs = append(segs, s)
		}
		f.Segments = segs
		if len(f.Segments) > 0 {
			out = append(out, f)
		}
	}
	d.Files = out
	if len(d.Files) == 0 {
		return nil, Err("the .nzb file lists no files")
	}
	return &d, nil
}

var (
	subjQuoted = regexp.MustCompile(`"([^"]+)"`)
	partCount  = regexp.MustCompile(`\(\d+/\d+\)\s*$`)
)

// nzbName: the file name from the subject – by convention in quotes ("name.part01.rar" yEnc (1/50)).
func nzbName(f nzbFile, idx int) string {
	n := ""
	if m := subjQuoted.FindStringSubmatch(f.Subject); m != nil {
		n = m[1]
	} else {
		n = f.Subject
		if i := strings.Index(strings.ToLower(n), " yenc"); i > 0 {
			n = n[:i]
		}
		n = strings.TrimSpace(partCount.ReplaceAllString(n, ""))
	}
	n = SafeName(strings.TrimSpace(n))
	if n == "" || n == "." || n == ".." {
		n = "file-" + itoa(idx+1)
	}
	return n
}

func itoa(i int) string { return strconv.Itoa(i) }

// nzbBytes: the encoded size from the .nzb – the decoded file is ~2 % smaller; the exact size comes from the first article.
func (f nzbFile) nzbBytes() int64 {
	var n int64
	for _, s := range f.Segments {
		n += s.Bytes
	}
	return n * 100 / 102
}

func (p paths) nzbDir() string { return filepath.Join(p.dir, "nzb") }

// nzbCache: the parsed .nzb of running items (one .nzb has many files; parse it once).
type nzbCache struct {
	mu sync.Mutex
	m  map[string]*nzbDoc
}

func (e *Engine) loadNZB(rel string) (*nzbDoc, error) {
	e.nzbs.mu.Lock()
	defer e.nzbs.mu.Unlock()
	if d := e.nzbs.m[rel]; d != nil {
		return d, nil
	}
	f, err := os.Open(filepath.Join(e.p.dir, rel))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fatal(Err("the .nzb file of this download is gone from Tenaxfer's data folder – add the .nzb again"))
		}
		return nil, fatal(err)
	}
	defer f.Close()
	d, err := parseNZB(f)
	if err != nil {
		return nil, fatal(err)
	}
	if e.nzbs.m == nil || len(e.nzbs.m) > 4 {
		e.nzbs.m = map[string]*nzbDoc{}
	}
	e.nzbs.m[rel] = d
	return d, nil
}

// newsServers: the chosen one first, then the other news servers (they get the articles the first one lacks).
func (e *Engine) newsServers(first string) []Server {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []Server
	// the order from Settings (main, backups) – servers not in it are never used
	for _, id := range e.settings.NzbServers {
		for _, s := range e.servers {
			if s.ID == id && s.IsNews() && !slices.ContainsFunc(out, func(o Server) bool { return o.ID == id }) {
				out = append(out, s)
			}
		}
	}
	if len(out) > 0 {
		return out
	}
	for _, s := range e.servers {
		if s.IsNews() && s.ID == first {
			out = append([]Server{s}, out...)
		} else if s.IsNews() {
			out = append(out, s)
		}
	}
	return out
}

// EnqueueNZB: every file of the .nzb into localDir/<name of the .nzb>/ as one group. serverID = the news
// server to use first ("" = the first news server). force=false → asks when it does not fit (like downloads).
func (e *Engine) EnqueueNZB(serverID, nzbPath, localDir string, force bool) (EnqueueResult, error) {
	var res EnqueueResult
	srvs := e.newsServers(serverID)
	if len(srvs) == 0 {
		return res, Err("add a news server first (Server → New server → type Usenet)")
	}
	if serverID == "" || srvs[0].ID != serverID {
		serverID = srvs[0].ID
	}
	raw, err := os.ReadFile(nzbPath)
	if err != nil {
		return res, err
	}
	if len(raw) > maxNZB {
		return res, Err("the .nzb file is too big")
	}
	doc, err := parseNZB(strings.NewReader(string(raw)))
	if err != nil {
		return res, err
	}
	name := strings.TrimSuffix(filepath.Base(nzbPath), filepath.Ext(nzbPath))
	folder, err := SafeJoin(localDir, SafeName(name))
	if err != nil {
		return res, err
	}
	for _, f := range doc.Files {
		res.Need += f.nzbBytes()
	}
	if !force {
		if w := e.precheck(Download, localDir, res.Need); w != "" {
			res.Warn, res.Confirm = w, true
			return res, nil
		}
	}
	gid := newID()
	rel := filepath.Join("nzb", gid+".nzb")
	if err := os.MkdirAll(e.p.nzbDir(), 0o700); err != nil {
		return res, err
	}
	if err := writeFileSync(filepath.Join(e.p.dir, rel), raw); err != nil {
		return res, err
	}
	if err := os.MkdirAll(folder, 0o755); err != nil {
		os.Remove(filepath.Join(e.p.dir, rel))
		return res, err
	}
	conflict := e.Settings().Conflict
	order := make([]int, len(doc.Files))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool {
		na, nb := nzbName(doc.Files[order[a]], order[a]), nzbName(doc.Files[order[b]], order[b])
		if oa, ob := nzbOrder(na), nzbOrder(nb); oa != ob {
			return oa < ob
		}
		return strings.ToLower(na) < strings.ToLower(nb)
	})
	// the check / repair needs an index: the plain .par2, or (without one) the smallest recovery volume
	repair := !e.Settings().NzbNoRepair
	idx := -1
	for _, i := range order {
		if nzbOrder(nzbName(doc.Files[i], i)) == 0 {
			idx = i
			break
		}
	}
	if idx < 0 {
		for _, i := range order {
			if nzbOrder(nzbName(doc.Files[i], i)) == 2 && (idx < 0 || doc.Files[i].nzbBytes() < doc.Files[idx].nzbBytes()) {
				idx = i
			}
		}
	}
	e.mu.Lock()
	claimed := e.claimedLocked(Download)
	seen := map[string]bool{}
	next := map[string]int{} // name → the last "(n)" used for it
	for _, i := range order {
		f := doc.Files[i]
		fn := nzbName(f, i)
		if low := strings.ToLower(fn); seen[low] {
			// the same name for different files in one .nzb → "name (1).ext", never over each other;
			// the counter continues where the last one stopped (no quadratic search with thousands of duplicates)
			base, ext := splitExt(fn)
			k := next[low]
			for {
				k++
				if c := fmt.Sprintf("%s (%d)%s", base, k, ext); !seen[strings.ToLower(c)] {
					fn = c
					break
				}
			}
			next[low] = k
		}
		seen[strings.ToLower(fn)] = true
		local := filepath.Join(folder, fn)
		remote := SafeName(name) + "/" + fn
		if old := claimed[strings.ToLower(local)]; old != nil && old.Nzb != "" && old.Remote == remote {
			res.Dupes++
			continue
		}
		_, statErr := os.Stat(local)
		if statErr == nil || claimed[strings.ToLower(local)] != nil {
			// no hash to compare with → an existing file is never resumed or trusted as complete
			switch conflict {
			case "skip":
				res.Skipped++
				continue
			case "overwrite":
				if claimed[strings.ToLower(local)] == nil {
					break
				}
				fallthrough
			default:
				local = uniqueName(folder, fn, func(p string) bool {
					_, err := os.Stat(p)
					return err == nil || claimed[strings.ToLower(p)] != nil
				}, filepath.Join)
			}
		}
		it := &Item{ID: newID(), ServerID: serverID, Dir: Download, Remote: remote, Local: local, Size: f.nzbBytes(),
			Mtime: f.Date, Group: name, GroupID: gid, Status: StQueued, Created: time.Now(), Nzb: rel, NzbFile: i}
		if repair && idx >= 0 {
			if i == idx {
				it.NzbIdx = true
			} else if nzbOrder(fn) == 2 {
				it.Status = StSpare // downloaded only if the check finds something to repair
			}
		}
		claimed[strings.ToLower(local)] = it
		e.items = append(e.items, it)
		e.byID[it.ID] = it
		res.Added++
	}
	if res.Added == 0 {
		os.Remove(filepath.Join(e.p.dir, rel))
	}
	e.saveLocked()
	e.mu.Unlock()
	e.kick()
	return res, nil
}

func writeFileSync(p string, b []byte) error {
	f, err := os.OpenFile(p, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// gcNZBLocked: the .nzb copy goes away with the last queue item that uses it.
func (e *Engine) gcNZBLocked(rel string) {
	if rel == "" {
		return
	}
	for _, it := range e.items {
		if it.Nzb == rel {
			return
		}
	}
	e.nzbs.mu.Lock()
	delete(e.nzbs.m, rel)
	e.nzbs.mu.Unlock()
	os.Remove(filepath.Join(e.p.dir, rel))
}

// --- bitmap of finished articles ---

func bitGet(b []byte, i int) bool { return i/8 < len(b) && b[i/8]&(1<<(i%8)) != 0 }
func bitSet(b []byte, i int)      { b[i/8] |= 1 << (i % 8) }

// --- download ---

// nzbRun: the state of one running .nzb file, shared by its connections.
type nzbRun struct {
	e    *Engine
	it   *Item
	rs   *runState
	segs []nzbSegment
	f    *os.File

	mu       sync.Mutex
	next     []int // articles waiting for this pass
	notHere  []int // not on (or damaged on) this pass's server → the next news server
	pending  []int // written, not yet synced to disk
	pendSz   int64
	lastSync time.Time
	sized    bool
	ioErr    error
	final    bool  // the last news server's pass: what is not here is missing for good
	missLive int64 // bytes missing for good so far in this pass (an estimate, for giving up early)
	missChk  int64 // missLive at the last check

	held  atomic.Int32 // connections this file holds (or waits for) on the current pass – at most its fair share
	tok   *fairTok     // the file's place in the current pass's server share
	leave func()       // takes the file out of the server's fair share (once; when its articles run out)
}

// lacks: article idx is not on this pass's server. On the last server it is missing for good → the estimate
// grows, and a release that can no longer be repaired is given up right away, not after the whole file.
func (r *nzbRun) lacks(idx int) {
	r.mu.Lock()
	r.notHere = append(r.notHere, idx)
	check := false
	if r.final {
		r.missLive += r.segs[idx].Bytes * 100 / 102
		if r.missLive-r.missChk >= 1<<20 || r.missChk == 0 {
			r.missChk, check = r.missLive, true
		}
	}
	miss := r.missLive
	r.mu.Unlock()
	if !check {
		return
	}
	e := r.e
	e.mu.Lock()
	if miss > r.it.MissSize {
		r.it.MissSize = miss
	}
	msg := e.checkHopelessLocked(r.it.GroupID)
	e.mu.Unlock()
	if msg != "" {
		e.event("nzb", msg)
	}
}

// attemptNZB: prepare the partial file, then a pass over each news server: the first one gets every missing
// article, the next ones only what the previous lacked. What no server has stays missing (zeros in the file –
// the release's .par2 files can repair it).
func (e *Engine) attemptNZB(ctx context.Context, it *Item, rs *runState, srv Server) error {
	doc, err := e.loadNZB(it.Nzb)
	if err != nil {
		return err
	}
	if it.NzbFile < 0 || it.NzbFile >= len(doc.Files) {
		return fatal(Err("the .nzb file does not match this download – add the .nzb again"))
	}
	segs := doc.Files[it.NzbFile].Segments
	nbits := (len(segs) + 7) / 8

	adoptLegacyLocalPart(it)
	_, perr := os.Stat(it.TempLocal())
	partMissing := errors.Is(perr, os.ErrNotExist)
	e.mu.Lock()
	if len(it.Arts) != nbits || (partMissing && it.ArtsDone > 0) {
		if partMissing && it.ArtsDone > 0 {
			it.Note = T("the partial file disappeared – downloading again")
		}
		it.Arts, it.ArtsDone, it.Missing = make([]byte, nbits), 0, 0
		partMissing = true
		e.dirty = true
	}
	var todo []int
	for i := range segs {
		if !bitGet(it.Arts, i) {
			todo = append(todo, i)
		}
	}
	e.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(it.Local), 0o755); err != nil {
		return fatal(err)
	}
	flags := os.O_RDWR | os.O_CREATE
	if partMissing {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(it.TempLocal(), flags, 0o644)
	if err != nil {
		return fatal(err)
	}
	defer f.Close()
	defer func() { // ended (given up, stopped, error) with nothing on disk → no empty partial file left behind
		e.mu.Lock()
		empty := it.ArtsDone == 0
		e.mu.Unlock()
		if empty {
			f.Close()
			os.Remove(it.TempLocal())
		}
	}()

	segCtx, segCancel := context.WithCancel(ctx)
	defer segCancel()
	e.mu.Lock()
	it.Status = StRunning
	rs.segCancel = segCancel
	rs.replanReq.Store(false)
	e.mu.Unlock()

	r := &nzbRun{e: e, it: it, rs: rs, segs: segs, f: f, lastSync: time.Now()}
	servers := e.newsServers(srv.ID)
	if len(servers) == 0 || servers[0].ID != srv.ID {
		servers = append([]Server{srv}, servers...)
	}
	for _, s := range servers {
		if len(todo) == 0 {
			break
		}
		r.next, r.notHere = todo, nil
		r.final, r.missLive, r.missChk = s.ID == servers[len(servers)-1].ID, 0, 0
		err := r.pass(segCtx, s)
		if serr := r.sync(); serr != nil && err == nil {
			err = serr
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if rs.replanReq.Load() && err == nil {
			return errRestart
		}
		if err != nil {
			return err
		}
		todo = r.notHere
		if len(todo) > 0 && s.ID != servers[len(servers)-1].ID {
			logf("%s: %d articles not on %s – trying the next news server", it.Remote, len(todo), s.Name)
		}
	}
	e.mu.Lock()
	it.Missing = len(todo)
	it.MissSize = 0
	for _, i := range todo {
		it.MissSize += segs[i].Bytes * 100 / 102
	}
	all := it.ArtsDone == 0 && len(todo) == len(segs)
	e.dirty = true
	e.mu.Unlock()
	if all {
		return fatal(Err("none of the file's articles is on the news servers (removed, or not on this provider)"))
	}
	// closed before the rename – Windows cannot rename an open file
	if err := f.Close(); err != nil {
		return fatal(Errf("writing to disk: %w", err))
	}
	return e.finishNZB(it)
}

// pass: up to the server's connection count of workers fetch articles from r.next on server s.
func (r *nzbRun) pass(ctx context.Context, s Server) error {
	n := min(s.newsConns(), len(r.next))
	var wg sync.WaitGroup
	var first error
	var emu sync.Mutex
	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	tok, leave := r.e.fair.join(s.ID)
	r.tok, r.leave = tok, leave
	r.rs.fair.Store(tok)
	defer leave()
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := r.worker(pctx, s); err != nil && pctx.Err() == nil {
				emu.Lock()
				if first == nil {
					first = err
				}
				emu.Unlock()
				cancel() // a fatal error = stop the whole item
			}
		}()
	}
	wg.Wait()
	return first
}

func (r *nzbRun) take() (int, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.next) == 0 {
		return 0, false
	}
	i := r.next[0]
	r.next = r.next[1:]
	return i, true
}

func (r *nzbRun) giveBack(i int) {
	r.mu.Lock()
	r.next = append([]int{i}, r.next...)
	r.mu.Unlock()
}

// worker: like segRun.run – one connection, resumes after outages with a growing delay until there is no work left.
func (r *nzbRun) worker(ctx context.Context, s Server) error {
	attempt := 0
	for {
		more, err := r.admit(ctx, s)
		if !more || err != nil {
			return err
		}
		err = r.once(ctx, s)
		if err == nil {
			attempt = 0
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if IsFatal(err) {
			return err
		}
		var uh *UnknownHostError
		if errors.As(err, &uh) {
			return fatal(Errf("%v – connect to the server in the browser and confirm the fingerprint", err))
		}
		attempt++
		logf("%s [%s]: outage, attempt %d: %v", r.it.Remote, s.Name, attempt, err)
		if mr := r.e.Settings().MaxRetries; mr > 0 && attempt > mr {
			return fatal(Errf("gave up after %d attempts: %w", mr, err))
		}
		r.e.noteRetry(ctx, attempt, err)
		select {
		case <-time.After(backoff(attempt-1, maxDelay(r.e.Settings()))):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// admit: wait until this file is under its fair share of the server's connections (see fairShare), then
// count one more. false = no articles left for this pass.
func (r *nzbRun) admit(ctx context.Context, s Server) (bool, error) {
	for {
		ch := r.e.fair.changed()
		r.mu.Lock()
		left := len(r.next)
		r.mu.Unlock()
		if left == 0 {
			return false, nil
		}
		share := int32(r.e.fair.share(r.tok, s.newsConns()))
		if h := r.held.Load(); h < share {
			if r.held.CompareAndSwap(h, h+1) {
				return true, nil
			}
			continue
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
}

// once: one connection fetches articles until there are none left, or until the file has more connections
// than its fair share (another file started meanwhile) – then the connection goes back to the pool for it.
func (r *nzbRun) once(ctx context.Context, s Server) error {
	e := r.e
	defer func() {
		r.held.Add(-1)
		e.fair.poke()
	}()
	c, release, err := e.pool.get(ctx, s, e.secrets, e.hk, e.dialOpts(s))
	if err != nil {
		return err
	}
	ok := false
	defer func() { release(ok) }()
	stopCtx := context.AfterFunc(ctx, c.Close)
	defer stopCtx()
	stopWatch := watchStall(ctx, c, StallTimeout(e.Settings()))
	defer stopWatch()
	r.rs.active.Add(1)
	defer r.rs.active.Add(-1)
	if c.nntp == nil {
		return fatal(Err("this is not a news server"))
	}
	for {
		if r.held.Load() > int32(e.fair.share(r.tok, s.newsConns())) {
			ok = true
			return nil
		}
		idx, more := r.take()
		if !more {
			r.leave() // the remaining articles are being fetched – the other files may take the free connections
			ok = true
			return nil
		}
		p, err := c.nntp.body(ctx, c, r.segs[idx].ID, e.limDown, &r.rs.prog)
		switch {
		case errors.Is(err, errNoArticle), errors.Is(err, errBadArticle):
			if errors.Is(err, errBadArticle) {
				logf("%s: article %d damaged on %s", r.it.Remote, idx+1, s.Name)
			}
			r.lacks(idx)
			if c.Dead() {
				return Err("connection interrupted")
			}
			continue
		case err != nil:
			r.giveBack(idx)
			if c.Dead() && ctx.Err() == nil && !IsFatal(err) {
				err = Errf("connection interrupted: %w", err)
			}
			return err
		}
		if err := r.write(idx, p); err != nil {
			r.giveBack(idx)
			return err
		}
	}
}

// write: the article goes to its place in the partial file; it counts as done only after the next sync.
func (r *nzbRun) write(idx int, p *yPart) error {
	r.mu.Lock()
	if !r.sized {
		r.sized = true
		r.mu.Unlock()
		// the exact size of the file comes with its first article (the .nzb only has an estimate)
		r.e.mu.Lock()
		if r.it.Size != p.size {
			r.it.Size = p.size
			r.e.dirty = true
		}
		r.e.mu.Unlock()
		if fi, err := r.f.Stat(); err == nil && fi.Size() != p.size {
			if err := r.f.Truncate(p.size); err != nil {
				return fatal(Errf("out of disk space? %w", err))
			}
		}
		r.mu.Lock()
	}
	r.mu.Unlock()
	r.e.mu.Lock()
	size := r.it.Size
	r.e.mu.Unlock()
	if p.size != size || p.begin+int64(len(p.data)) > size {
		// an article of another file (or a broken one) – never written over this file's data
		r.lacks(idx)
		return nil
	}
	if _, err := r.f.WriteAt(p.data, p.begin); err != nil {
		return fatal(Errf("writing to disk: %w", err))
	}
	r.mu.Lock()
	r.pending = append(r.pending, idx)
	r.pendSz += int64(len(p.data))
	due := time.Since(r.lastSync) > 2*time.Second || r.pendSz >= 8*chunk
	r.mu.Unlock()
	if due {
		return r.sync()
	}
	return nil
}

// sync: articles count as done only once they are physically on disk (a crash loses at most the unsynced ones).
func (r *nzbRun) sync() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.pending) == 0 {
		return r.ioErr
	}
	if err := r.f.Sync(); err != nil {
		r.ioErr = fatal(err)
		return r.ioErr
	}
	r.e.mu.Lock()
	for _, i := range r.pending {
		if !bitGet(r.it.Arts, i) {
			bitSet(r.it.Arts, i)
		}
	}
	r.it.ArtsDone += r.pendSz
	r.e.dirty = true
	r.e.mu.Unlock()
	r.pending, r.pendSz = r.pending[:0], 0
	r.lastSync = time.Now()
	return nil
}

// finishNZB: partial file → final name, the post date as its time. Articles were checked one by one (CRC32);
// there is no whole-file hash to compare with.
func (e *Engine) finishNZB(it *Item) error {
	e.mu.Lock()
	missing := it.Missing
	if missing > 0 {
		it.Note = Tf("%d articles were on none of the news servers – the file is incomplete; repair it with the release's .par2 files", missing)
		it.Verified = ""
	} else {
		it.Verified = "crc"
	}
	e.mu.Unlock()
	if _, err := os.Stat(it.Local); err == nil {
		os.Remove(it.Local)
	}
	// Windows (antivirus, indexing) keeps a freshly written file open for a while → retry
	var err error
	for i := 0; i < 50; i++ {
		if err = os.Rename(it.TempLocal(), it.Local); err == nil || os.IsNotExist(err) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		return fatal(err)
	}
	if it.Mtime > 0 {
		mt := time.Unix(it.Mtime, 0)
		os.Chtimes(it.Local, mt, mt)
	}
	return nil
}

// --- giving up what cannot be repaired ---

var par2Vol = regexp.MustCompile(`(?i)\.vol\d+\+\d+\.par2$`)

// nzbOrder: the small index .par2 first, then the data, the .par2 recovery volumes last – so a release that
// cannot be repaired is recognised before its recovery data is downloaded for nothing.
func nzbOrder(name string) int {
	low := strings.ToLower(name)
	switch {
	case par2Vol.MatchString(low):
		return 2
	case strings.HasSuffix(low, ".par2"):
		return 0
	}
	return 1
}

// checkHopelessLocked: more is missing on all news servers than the release's .par2 recovery volumes can
// replace → the rest of the .nzb is given up (unless the user wants it anyway). An estimate from sizes,
// like SABnzbd's: recovery volumes not downloaded yet are assumed complete. Returns the message, "" = fine.
func (e *Engine) checkHopelessLocked(gid string) string {
	if gid == "" || e.settings.NzbKeepHopeless {
		return ""
	}
	var miss, recov int64
	var name string
	for _, it := range e.items {
		if it.GroupID != gid || it.Nzb == "" {
			continue
		}
		name = it.Group
		switch nzbOrder(it.Remote) {
		case 2:
			recov += it.Size - it.MissSize
		case 1:
			miss += it.MissSize
		}
	}
	if miss == 0 || miss <= recov {
		return ""
	}
	msg := Tf("%s cannot be repaired: %s is missing on the news servers, the .par2 files can replace only %s – the rest was not downloaded", name, humanBytes(miss), humanBytes(max(recov, 0)))
	for _, it := range e.items {
		if it.GroupID == gid && it.NzbIdx {
			it.Par2 = "fail" // no check / repair either
		}
		if it.GroupID != gid || it.Status == StDone || it.Status == StError {
			continue
		}
		if rs := e.running[it.ID]; rs != nil {
			rs.abortMsg = msg
			rs.cancel()
			continue
		}
		it.Status, it.Error = StError, msg
	}
	e.dirty = true
	return msg
}
