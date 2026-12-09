package engine

import (
	"context"
	"github.com/pkg/sftp"
	"sort"

	"errors"
	"golang.org/x/time/rate"
	"io"
	"os"
	"path"
	"path/filepath"
	"sync/atomic"
	"time"
)

const chunk = 1 << 20 // 1 MB: Done advances after every confirmed chunk → a crash loses at most one chunk per segment

// progress: shared byte counter for speed + stall watchdog
type progress struct {
	bytes atomic.Int64
	last  atomic.Int64 // unix nano of the last movement
}

func (p *progress) add(n int) {
	p.bytes.Add(int64(n))
	p.last.Store(time.Now().UnixNano())
}

// StallMinBytes: less traffic (both directions) within StallTimeout = data not flowing. Keepalive packets are
// tens of bytes, so a "live socket without data" stays under the limit and the connection is dropped.
var StallMinBytes int64 = 8 << 10

// watchStall closes the connection when less than StallMinBytes flowed within the last `timeout`
// (hotspot: packets stop arriving but TCP does not fail; or the server "hangs").
func watchStall(ctx context.Context, c *Conn, timeout time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		step := timeout / 8
		if step < 50*time.Millisecond {
			step = 50 * time.Millisecond
		}
		t := time.NewTicker(step)
		defer t.Stop()
		type sample struct {
			at      time.Time
			n       int64
			replies int64
		}
		hist := []sample{{time.Now(), c.Traffic(), c.replies.Load()}}
		for {
			select {
			case <-ctx.Done():
				return
			case <-c.done:
				return
			case now := <-t.C:
				cur := c.Traffic()
				rep := c.replies.Load()
				if c.waiting.Load() > 0 { // waiting for the speed limit → restart the window
					hist = []sample{{now, cur, rep}}
					continue
				}
				hist = append(hist, sample{now, cur, rep})
				// the oldest sample that is still >= timeout old
				i := 0
				for i+1 < len(hist) && now.Sub(hist[i+1].at) >= timeout {
					i++
				}
				hist = hist[i:]
				// little data AND no complete reply from the server within the window = the link is dead
				if now.Sub(hist[0].at) >= timeout && cur-hist[0].n < StallMinBytes && rep == hist[0].replies {
					logf("connection %s: no data (%d B in %v) – closing and resuming", c.label, cur-hist[0].n, timeout)
					c.Close()
					return
				}
			}
		}
	}()
	return cancel
}

// --- speed limit ---

// limChunk: smaller blocks with a limit (smoother speed), 1 MB without.
func limChunk(l *rate.Limiter) int64 {
	if l.Limit() == rate.Inf {
		return chunk
	}
	return int64(l.Burst())
}

func limWait(ctx context.Context, c *Conn, l *rate.Limiter, n int64) error {
	if l.Limit() == rate.Inf {
		return nil
	}
	c.waiting.Add(1)
	defer c.waiting.Add(-1)
	return l.WaitN(ctx, int(n))
}

func setLimit(l *rate.Limiter, kbps int) {
	if kbps <= 0 {
		l.SetLimit(rate.Inf)
		l.SetBurst(chunk)
		return
	}
	bps := kbps * 1024
	burst := bps / 4 // ~4 blocks per second
	burst = max(32<<10, min(burst, chunk))
	l.SetBurst(burst)
	l.SetLimit(rate.Limit(bps))
}

// replan: finished parts stay, the rest is split so that there are n unfinished segments
// (segment count changed while running / for a partial file – nothing is downloaded again).
func replan(segs []Segment, n int, minSeg int64) []Segment {
	var done, rem []Segment
	for _, s := range segs {
		if s.Done > 0 {
			done = append(done, Segment{Start: s.Start, End: s.Start + s.Done, Done: s.Done})
		}
		if s.Start+s.Done < s.End {
			rem = append(rem, Segment{Start: s.Start + s.Done, End: s.End})
		}
	}
	for len(rem) < n {
		bi := -1
		for i, s := range rem {
			if bi < 0 || s.End-s.Start > rem[bi].End-rem[bi].Start {
				bi = i
			}
		}
		if bi < 0 || rem[bi].End-rem[bi].Start < 2*minSeg {
			break
		}
		b := rem[bi]
		mid := b.Start + (b.End-b.Start)/2
		rem[bi].End = mid
		rem = append(rem, Segment{Start: mid, End: b.End})
	}
	// fewer segments: merge adjacent unfinished pieces (smallest pairs first)
	sort.Slice(rem, func(i, j int) bool { return rem[i].Start < rem[j].Start })
	for len(rem) > n {
		bi := -1
		for i := 0; i+1 < len(rem); i++ {
			if rem[i].End == rem[i+1].Start && (bi < 0 || rem[i+1].End-rem[i].Start < rem[bi+1].End-rem[bi].Start) {
				bi = i
			}
		}
		if bi < 0 {
			break // non-contiguous leftovers – at most n run at once (semaphore)
		}
		rem[bi].End = rem[bi+1].End
		rem = append(rem[:bi+1], rem[bi+2:]...)
	}
	// merge adjacent finished pieces (so the list does not grow)
	sort.Slice(done, func(i, j int) bool { return done[i].Start < done[j].Start })
	var merged []Segment
	for _, d := range done {
		if l := len(merged); l > 0 && merged[l-1].End == d.Start {
			merged[l-1].End = d.End
			merged[l-1].Done += d.Done
			continue
		}
		merged = append(merged, d)
	}
	sort.Slice(rem, func(i, j int) bool { return rem[i].Start < rem[j].Start })
	return append(merged, rem...)
}

func unfinished(segs []Segment) int {
	n := 0
	for _, s := range segs {
		if s.Done < s.End-s.Start {
			n++
		}
	}
	return n
}

// planSegments splits a file into n segments (small files = 1 segment).
func planSegments(size int64, n int, minSeg int64) []Segment {
	if size <= 0 {
		return []Segment{{Start: 0, End: 0}}
	}
	if minSeg < 1 {
		minSeg = 1
	}
	if max := size / minSeg; int64(n) > max {
		n = int(max)
	}
	if n < 1 {
		n = 1
	}
	per := size / int64(n)
	segs := make([]Segment, n)
	for i := range segs {
		segs[i].Start = int64(i) * per
		segs[i].End = segs[i].Start + per
	}
	segs[n-1].End = size
	return segs
}

// segmentRunner: a segment transfers in a loop with its own resuming until it is done,
// a fatal error occurs or it is paused (ctx).
type segRun struct {
	e    *Engine
	it   *Item
	srv  Server
	idx  int
	prog *progress
	// commit stores Done (under the engine lock)
	commit func(idx int, done int64)
	active *atomic.Int32
	retry  func(attempt int, err error) // reports reconnecting to the UI
	limit  func(n int)                  // web link: the service allows only n connections (re-plans the file)

	tok     *fairTok   // the file's place in the server's fair share (nil = no limit)
	conns   func() int // the server's connection count, for the share
	counted bool       // this once's connection is counted in tok.held
}

// errYield: the segment stopped at a saved position because its file is over its fair share (another file
// started) – not an outage; the segment continues from there when the file gets a connection again.
var errYield = errors.New("connection handed over to another file")

// over: a cheap check whether the file holds more connections than its share (yield decides for real).
func (r *segRun) over() bool {
	return r.tok != nil && r.tok.held.Load() > int32(r.e.fair.share(r.tok, r.conns()))
}

// yield: over the file's fair share → this connection goes to another file (the caller has saved its position).
func (r *segRun) yield() bool {
	if r.tok == nil || !r.e.fair.overShare(r.tok, r.conns()) {
		return false
	}
	r.counted = false
	return true
}

// backoff: 1,2,4,8,… s, capped by settings (default 10 s – hotspot: reconnect quickly once the signal is back).
func backoff(attempt int, maxDelay time.Duration) time.Duration {
	d := time.Second << min(attempt, 10)
	if d > maxDelay {
		d = maxDelay
	}
	return d
}

func maxDelay(s Settings) time.Duration { return time.Duration(s.RetryMaxDelaySec) * time.Second }

func (r *segRun) run(ctx context.Context) error {
	attempt := 0
	for {
		seg := r.e.segment(r.it.ID, r.idx)
		if seg.Done >= seg.End-seg.Start {
			return nil
		}
		if r.tok != nil {
			work := func() bool { s := r.e.segment(r.it.ID, r.idx); return s.Done < s.End-s.Start }
			if !r.e.fair.admit(ctx.Done(), r.tok, r.conns, work) {
				return ctx.Err() // nil: the segment is done
			}
		}
		err := r.once(ctx)
		if err == nil || errors.Is(err, errYield) {
			attempt = 0
			continue // done-check at the top
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if IsFatal(err) {
			return err
		}
		var cl errConnLimit
		if errors.As(err, &cl) && r.limit != nil { // web link: the service allows fewer connections → re-plan
			r.limit(cl.n)
			return ctx.Err()
		}
		var uh *UnknownHostError
		if errors.As(err, &uh) {
			return fatal(Errf("%v – connect to the server in the browser and confirm the fingerprint", err))
		}
		attempt++
		logf("%s [seg %d]: outage, attempt %d: %v", r.it.Remote, r.idx, attempt, err)
		if mr := r.e.Settings().MaxRetries; mr > 0 && attempt > mr {
			return fatal(Errf("gave up after %d attempts: %w", mr, err))
		}
		r.retry(attempt, err)
		select {
		case <-time.After(backoff(attempt-1, maxDelay(r.e.Settings()))):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (r *segRun) once(ctx context.Context) error {
	r.counted = r.tok != nil
	defer func() {
		if r.counted {
			r.e.fair.release(r.tok)
		}
	}()
	c, release, err := r.e.pool.get(ctx, r.srv, r.e.secrets, r.e.hk, r.e.dialOpts(r.srv))
	if err != nil {
		return err
	}
	ok := false
	defer func() { release(ok) }()
	// pause / cancel must also unblock hanging I/O
	stopCtx := context.AfterFunc(ctx, c.Close)
	defer stopCtx()

	stopWatch := watchStall(ctx, c, StallTimeout(r.e.Settings()))
	defer stopWatch()

	r.active.Add(1)
	defer r.active.Add(-1)

	if r.it.Dir == Download {
		err = r.download(ctx, c)
	} else {
		err = r.upload(ctx, c)
	}
	if err != nil && c.Dead() && ctx.Err() == nil {
		err = Errf("connection interrupted: %w", err)
	}
	ok = err == nil
	return err
}

func (r *segRun) download(ctx context.Context, c *Conn) error {
	seg := r.e.segment(r.it.ID, r.idx)
	rf, err := c.FS.Open(r.it.Remote)
	if err != nil {
		return err
	}
	defer rf.Close()
	lf, err := os.OpenFile(r.it.TempLocal(), os.O_RDWR, 0o644)
	if err != nil {
		return fatal(Errf("local file: %w", err))
	}
	defer lf.Close()

	buf := make([]byte, chunk)
	pos := seg.Start + seg.Done
	lastSync := time.Now()
	pending := int64(0)
	flush := func() error {
		if pending == 0 {
			return nil
		}
		if err := lf.Sync(); err != nil { // Done advances only once it is physically on disk
			return fatal(err)
		}
		r.commit(r.idx, pos-seg.Start)
		pending = 0
		lastSync = time.Now()
		return nil
	}
	lim := r.e.limDown
	for pos < seg.End {
		n := limChunk(lim)
		if rem := seg.End - pos; rem < n {
			n = rem
		}
		if err := limWait(ctx, c, lim, n); err != nil {
			flush()
			return err
		}
		got, rerr := rf.ReadAt(buf[:n], pos)
		if got > 0 {
			if _, werr := lf.WriteAt(buf[:got], pos); werr != nil {
				return fatal(Errf("writing to disk: %w", werr))
			}
			pos += int64(got)
			pending += int64(got)
			r.prog.add(got)
			over := pos < seg.End && r.over() // another file needs a connection → save the position now and hand it over
			if over || time.Since(lastSync) > 2*time.Second || pending >= 8*chunk {
				if err := flush(); err != nil {
					return err
				}
				if over && r.yield() { // everything so far is on disk → continues from pos later
					// the connection is discarded anyway: close it now, so closing the remote file does not
					// first wait for the server to end the transfer cleanly (FTP ABOR can take seconds)
					c.Close()
					return errYield
				}
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) && pos < seg.End {
				flush()
				// EOF is also returned by a connection the flow watchdog just closed – the file is checked again
				if fi, serr := rf.Stat(); serr != nil || fi.Size() >= seg.End {
					return Err("read interrupted (connection closed)")
				}
				return Errf("the file on the server is shorter than it was (%d < %d)", pos, seg.End)
			}
			if !errors.Is(rerr, io.EOF) {
				flush()
				return rerr
			}
		}
	}
	return flush()
}

func (r *segRun) upload(ctx context.Context, c *Conn) error {
	if caps := c.FS.Caps(); !caps.ParallelUpload {
		return r.uploadStream(ctx, c, caps)
	}
	seg := r.e.segment(r.it.ID, r.idx)
	lf, err := os.Open(r.it.Local)
	if err != nil {
		return fatal(Errf("local file: %w", err))
	}
	defer lf.Close()
	rf, err := c.FS.Create(r.it.TempRemote(), false)
	if err != nil {
		return err
	}
	defer rf.Close()

	buf := make([]byte, chunk)
	pos := seg.Start + seg.Done
	lim := r.e.limUp
	for pos < seg.End {
		n := limChunk(lim)
		if rem := seg.End - pos; rem < n {
			n = rem
		}
		if err := limWait(ctx, c, lim, n); err != nil {
			return err
		}
		got, rerr := lf.ReadAt(buf[:n], pos)
		if rerr != nil && !(errors.Is(rerr, io.EOF) && int64(got) == n) {
			if errors.Is(rerr, io.EOF) {
				return fatal(Err("the local file got shorter during upload"))
			}
			return fatal(rerr)
		}
		// WriteAt returns only after the server acknowledged all packets → Done is safe
		if _, werr := rf.WriteAt(buf[:got], pos); werr != nil {
			return werr
		}
		pos += int64(got)
		r.prog.add(got)
		r.commit(r.idx, pos-seg.Start)
		if pos < seg.End && r.yield() { // acknowledged by the server and saved → continues from pos later
			return errYield
		}
	}
	return nil
}

// uploadStream: single-stream upload (FTP, WebDAV, S3). Where resuming works (FTP) it starts
// from the real size of the partial file on the server; otherwise always from the start, and done
// only after the server confirmed it (Close).
func (r *segRun) uploadStream(ctx context.Context, c *Conn, caps Caps) error {
	seg := r.e.segment(r.it.ID, r.idx)
	if seg.Start != 0 {
		return fatal(Err("this server type cannot upload in parts – use “Transfer again”"))
	}
	done := int64(0)
	if caps.ResumeUpload && seg.Done > 0 {
		if fi, err := c.FS.Stat(r.it.TempRemote()); err == nil {
			done = min(fi.Size(), seg.End)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if done != seg.Done {
		r.commit(r.idx, done)
	}
	lf, err := os.Open(r.it.Local)
	if err != nil {
		return fatal(Errf("local file: %w", err))
	}
	defer lf.Close()
	var rf WFile
	if sc, ok := c.FS.(sizedCreator); ok && done == 0 {
		rf, err = sc.CreateSized(r.it.TempRemote(), seg.End)
	} else {
		rf, err = c.FS.Create(r.it.TempRemote(), done == 0)
	}
	if err != nil {
		return err
	}
	closed := false
	defer func() {
		if !closed {
			rf.Close()
		}
	}()
	buf := make([]byte, chunk)
	pos := done
	lim := r.e.limUp
	for pos < seg.End {
		n := limChunk(lim)
		if rem := seg.End - pos; rem < n {
			n = rem
		}
		if err := limWait(ctx, c, lim, n); err != nil {
			return err
		}
		got, rerr := lf.ReadAt(buf[:n], pos)
		if rerr != nil && !(errors.Is(rerr, io.EOF) && int64(got) == n) {
			if errors.Is(rerr, io.EOF) {
				return fatal(Err("the local file got shorter during upload"))
			}
			return fatal(rerr)
		}
		if _, werr := rf.WriteAt(buf[:got], pos); werr != nil {
			return werr
		}
		pos += int64(got)
		r.prog.add(got)
		// FTP: continuously (after an outage it restarts from the size on the server anyway), but never
		// "done" – only after the server confirmed it; otherwise an interrupted segment would not be repeated
		if caps.ResumeUpload {
			r.commit(r.idx, min(pos, seg.End-1))
		}
	}
	closed = true
	if err := rf.Close(); err != nil {
		return err
	}
	r.commit(r.idx, pos)
	return nil
}

// --- preparing and finishing an item (on one connection) ---

// StallTimeout from settings (tests override it via StallOverride).
var StallOverride time.Duration

func StallTimeout(s Settings) time.Duration {
	if StallOverride > 0 {
		return StallOverride
	}
	return time.Duration(s.StallTimeoutSec) * time.Second
}

func (e *Engine) withConn(ctx context.Context, srv Server, fn func(c *Conn) error) error {
	return e.withConnT(ctx, srv, 0, fn)
}

// withConnT: a short operation on a pooled connection with resuming. limit=0 → data-flow watchdog;
// limit>0 → long operation (hash on the server) without data flow – only keepalive + a hard limit.
func (e *Engine) withConnT(ctx context.Context, srv Server, limit time.Duration, fn func(c *Conn) error) error {
	return e.withConnX(ctx, srv, limit, false, fn)
}

// withConnX: extra = a connection outside the transfer cap (hash verification only, see pool.getX).
func (e *Engine) withConnX(ctx context.Context, srv Server, limit time.Duration, extra bool, fn func(c *Conn) error) error {
	attempt := 0
	for {
		c, release, err := e.pool.getX(ctx, srv, e.secrets, e.hk, e.dialOpts(srv), extra)
		if err == nil {
			stop := context.AfterFunc(ctx, c.Close)
			if limit > 0 {
				err = callTimeout(c, limit, func() error { return fn(c) })
			} else {
				// metadata (stat/mkdir/rename) – the reply must arrive within StallTimeout
				err = callTimeout(c, StallTimeout(e.Settings())+5*time.Second, func() error { return fn(c) })
			}
			stop()
			release(err == nil)
		}
		if err == nil || ctx.Err() != nil || IsFatal(err) {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		var uh *UnknownHostError
		if errors.As(err, &uh) {
			return fatal(Errf("%v – connect to the server in the browser and confirm the fingerprint", err))
		}
		attempt++
		if mr := e.Settings().MaxRetries; mr > 0 && attempt > mr {
			return fatal(err)
		}
		e.noteRetry(ctx, attempt, err)
		select {
		case <-time.After(backoff(attempt-1, maxDelay(e.Settings()))):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// callTimeout: operations without their own timeout (sftp) – after the limit the connection is closed, which unblocks them.
func callTimeout(c *Conn, d time.Duration, fn func() error) error {
	t := time.AfterFunc(d, c.Close)
	err := fn()
	if !t.Stop() && err != nil {
		err = Errf("the server did not answer within %v: %w", d, err)
	}
	return err
}

// prepare: gets size/mtime of the source, detects source changes between resumes, creates .part files.
func (e *Engine) prepare(ctx context.Context, it *Item, srv Server) error {
	if srv.IsLinks() {
		if err := e.prepareLink(ctx, it, srv); err != nil {
			return err
		}
	}
	if it.Dir == Download {
		var size, mtime int64
		err := e.withConn(ctx, srv, func(c *Conn) error {
			fi, err := c.FS.Stat(it.Remote)
			if err != nil {
				return err
			}
			if fi.IsDir() {
				return fatal(Err("that is a folder on the server, not a file"))
			}
			size, mtime = fi.Size(), fi.ModTime().Unix()
			return nil
		})
		if err != nil {
			return err
		}
		e.mu.Lock()
		adopt := it.Existing && it.Segments == nil
		e.mu.Unlock()
		if adopt {
			if err := e.adoptDownload(ctx, it, srv, size, mtime); err != nil {
				return err
			}
		}
		adoptLegacyLocalPart(it)
		_, perr := os.Stat(it.TempLocal())
		partMissing := errors.Is(perr, os.ErrNotExist)
		e.mu.Lock()
		changed := it.Segments != nil && (it.Size != size || it.Mtime != mtime)
		if it.Segments == nil || changed || (partMissing && it.DoneBytes() > 0) {
			if changed {
				it.Note = T("the file changed on the server – downloading again from the start")
				it.Restarts++
			} else if partMissing && it.DoneBytes() > 0 {
				it.Note = T("the partial file disappeared – downloading again")
			}
			it.Size, it.Mtime = size, mtime
			it.Segments = planSegments(size, e.settings.Segments, int64(e.settings.MinSegmentMB)<<20)
			it.Existing, it.Adopted = false, 0 // from zero: adopted content gets overwritten
			partMissing = true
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
		if fi, _ := f.Stat(); fi != nil && fi.Size() != size {
			if err := f.Truncate(size); err != nil {
				return fatal(Errf("out of disk space? %w", err))
			}
		}
		return nil
	}

	// upload
	fi, err := os.Stat(it.Local)
	if err != nil {
		return fatal(err)
	}
	size, mtime := fi.Size(), fi.ModTime().Unix()
	e.mu.Lock()
	adopt := it.Existing && it.Segments == nil
	e.mu.Unlock()
	if adopt {
		if err := e.adoptUpload(ctx, it, srv, size, mtime); err != nil {
			return err
		}
	}
	e.mu.Lock()
	changed := it.Segments != nil && (it.Size != size || it.Mtime != mtime)
	fresh := it.Segments == nil || changed
	if changed {
		it.Note = T("the local file changed – uploading again from the start")
		it.Restarts++
	}
	if fresh {
		it.Size, it.Mtime = size, mtime
		it.Segments = planSegments(size, e.segsFor(it, srv), int64(e.settings.MinSegmentMB)<<20)
		it.Existing, it.Adopted = false, 0
	}
	done := it.DoneBytes()
	e.mu.Unlock()
	return e.withConn(ctx, srv, func(c *Conn) error {
		if err := c.FS.MkdirAll(path.Dir(it.Remote)); err != nil {
			return err
		}
		_, err := c.FS.Stat(it.TempRemote())
		if err != nil && !fresh && done > 0 {
			// partial upload from the Spojka era (.spojka-part) → continue it under the new name
			if _, lerr := c.FS.Stat(it.Remote + legacyPartExt); lerr == nil && c.FS.PosixRename(it.Remote+legacyPartExt, it.TempRemote()) == nil {
				logf("%s: adopted legacy partial upload %s", it.Remote, legacyPartExt)
				_, err = c.FS.Stat(it.TempRemote())
			}
		}
		if fresh || (err != nil && done > 0) {
			if !fresh {
				e.mu.Lock()
				it.Note = T("the partial file on the server disappeared – uploading again")
				it.Segments = planSegments(size, e.segsFor(it, srv), int64(e.settings.MinSegmentMB)<<20)
				e.mu.Unlock()
			}
			f, err := c.FS.Create(it.TempRemote(), true)
			if err != nil {
				return err
			}
			return f.Close()
		}
		return nil
	})
}

// finish: hash (optional), rename .part → destination, mtime.
func (e *Engine) finish(ctx context.Context, it *Item, srv Server) error {
	verify := e.Settings().Verify
	if verify {
		e.setStatus(it.ID, StVerifying, "")
		e.kick() // the data is downloaded → free the slot for the next file right away
		res, err := e.verify(ctx, it, srv)
		if err != nil {
			return err
		}
		e.mu.Lock()
		it.Verified = res
		e.mu.Unlock()
	}
	e.mu.Lock()
	if it.Adopted > 0 && it.Adopted == it.Size {
		it.Note = T("already complete – nothing was transferred")
	} else if it.Adopted > 0 {
		it.Note = Tf("resumed an existing file (%s adopted)", humanBytes(it.Adopted))
	}
	e.mu.Unlock()
	if it.Dir == Download {
		// the destination name (overwrite / rename / skip) was decided when queueing
		if _, err := os.Stat(it.Local); err == nil {
			os.Remove(it.Local)
		}
		if err := os.Rename(it.TempLocal(), it.Local); err != nil {
			return fatal(err)
		}
		mt := time.Unix(it.Mtime, 0)
		os.Chtimes(it.Local, mt, mt)
		return nil
	}
	return e.withConn(ctx, srv, func(c *Conn) error {
		mt := time.Unix(it.Mtime, 0)
		// a previous attempt may have renamed it already and only the reply got lost (connection dropped)
		if renamedAlready(c, it) {
			logf("%s: already renamed on the server by the previous attempt", it.Remote)
			c.FS.Chtimes(it.Remote, mt, mt)
			return nil
		}
		err := c.FS.PosixRename(it.TempRemote(), it.Remote)
		if err != nil && renameUnsupported(err) {
			// server without the posix-rename extension: delete the destination, then a plain rename.
			// ONLY then – after a dropped connection the rename may have happened and the destination
			// is already the uploaded file.
			c.FS.Remove(it.Remote)
			err = c.FS.Rename(it.TempRemote(), it.Remote)
		}
		if err == nil && testRenameReplyLost != nil {
			err = testRenameReplyLost()
		}
		if err != nil {
			return err
		}
		c.FS.Chtimes(it.Remote, mt, mt)
		return nil
	})
}

// testRenameReplyLost: tests simulate a connection that drops right after the server renamed the file.
var testRenameReplyLost func() error

// renamedAlready: the partial file is gone and the destination has exactly the uploaded size.
func renamedAlready(c *Conn, it *Item) bool {
	if _, err := c.FS.Stat(it.TempRemote()); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	fi, err := c.FS.Stat(it.Remote)
	return err == nil && !fi.IsDir() && fi.Size() == it.Size
}

// renameUnsupported: the server cannot do posix-rename (as opposed to a dropped connection).
func renameUnsupported(err error) bool {
	var se *sftp.StatusError
	return errors.Is(err, ErrUnsupported) || errors.As(err, &se) && se.Code == 8 // SSH_FX_OP_UNSUPPORTED
}
