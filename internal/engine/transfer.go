package engine

import (
	"context"
	"sort"

	"errors"
	"fmt"
	"golang.org/x/time/rate"
	"io"
	"os"
	"path"
	"path/filepath"
	"sync/atomic"
	"time"
)

const chunk = 1 << 20 // 1 MB: po každém potvrzeném chunku se posune Done → při pádu přijdeme max o chunk na segment

// progress: sdílené počítadlo bajtů pro rychlost + stall watchdog
type progress struct {
	bytes atomic.Int64
	last  atomic.Int64 // unix nano posledního pohybu
}

func (p *progress) add(n int) {
	p.bytes.Add(int64(n))
	p.last.Store(time.Now().UnixNano())
}

// StallMinBytes: méně provozu (oba směry) za StallTimeout = data netečou. Keepalive pakety jsou
// řádově desítky bajtů, takže "živý socket bez dat" pod limitem zůstane a spojení se zahodí.
var StallMinBytes int64 = 8 << 10

// watchStall zavře spojení, když za posledních `timeout` proteklo < StallMinBytes
// (hotspot: pakety přestanou chodit, TCP ale nespadne; nebo server "visí").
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
			at time.Time
			n  int64
		}
		hist := []sample{{time.Now(), c.Traffic()}}
		for {
			select {
			case <-ctx.Done():
				return
			case <-c.done:
				return
			case now := <-t.C:
				cur := c.Traffic()
				if c.waiting.Load() > 0 { // čeká na limit rychlosti → okno od začátku
					hist = []sample{{now, cur}}
					continue
				}
				hist = append(hist, sample{now, cur})
				// nejstarší vzorek, který je ještě >= timeout starý
				i := 0
				for i+1 < len(hist) && now.Sub(hist[i+1].at) >= timeout {
					i++
				}
				hist = hist[i:]
				if now.Sub(hist[0].at) >= timeout && cur-hist[0].n < StallMinBytes {
					logf("spojení %s: data netečou (%d B za %v) – zavírám a navazuji", c.label, cur-hist[0].n, timeout)
					c.Close()
					return
				}
			}
		}
	}()
	return cancel
}

// --- omezení rychlosti ---

// limChunk: s limitem menší bloky (plynulejší rychlost), bez limitu 1 MB.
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
	burst := bps / 4 // ~4 bloky za sekundu
	burst = max(32<<10, min(burst, chunk))
	l.SetBurst(burst)
	l.SetLimit(rate.Limit(bps))
}

// replan: hotové části zůstanou, zbytek se rozdělí tak, aby rozpracovaných segmentů bylo n
// (změna počtu segmentů za běhu / u rozdělaného souboru – nic se nestahuje znovu).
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
	// méně segmentů: navazující nedokončené kusy slít (nejmenší dvojice první)
	sort.Slice(rem, func(i, j int) bool { return rem[i].Start < rem[j].Start })
	for len(rem) > n {
		bi := -1
		for i := 0; i+1 < len(rem); i++ {
			if rem[i].End == rem[i+1].Start && (bi < 0 || rem[i+1].End-rem[i].Start < rem[bi+1].End-rem[bi].Start) {
				bi = i
			}
		}
		if bi < 0 {
			break // nesouvislé zbytky – poběží max n naráz (semafor)
		}
		rem[bi].End = rem[bi+1].End
		rem = append(rem[:bi+1], rem[bi+2:]...)
	}
	// hotové sousední kusy slít (ať seznam neroste)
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

// planSegments rozdělí soubor na n segmentů (malé soubory = 1 segment).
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

// segmentRunner: segment se přenáší ve smyčce s vlastním navazováním, dokud není hotový,
// nepřijde fatální chyba nebo pauza (ctx).
type segRun struct {
	e    *Engine
	it   *Item
	srv  Server
	idx  int
	prog *progress
	// commit uloží Done (pod zámkem enginu)
	commit func(idx int, done int64)
	active *atomic.Int32
	retry  func(attempt int, err error) // hlášení navazování do UI
}

// backoff: 1,2,4,8,… s, strop z nastavení (výchozí 10 s – hotspot: po návratu signálu navázat rychle).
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
		err := r.once(ctx)
		if err == nil {
			attempt = 0
			continue // kontrola hotovo nahoře
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if IsFatal(err) {
			return err
		}
		var uh *UnknownHostError
		if errors.As(err, &uh) {
			return fatal(fmt.Errorf("%v – připoj se k serveru v prohlížeči a potvrď otisk", err))
		}
		attempt++
		logf("%s [seg %d]: výpadek, pokus %d: %v", r.it.Remote, r.idx, attempt, err)
		if mr := r.e.Settings().MaxRetries; mr > 0 && attempt > mr {
			return fatal(fmt.Errorf("vzdáno po %d pokusech: %w", mr, err))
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
	c, release, err := r.e.pool.get(ctx, r.srv, r.e.secrets, r.e.hk, r.e.dialOpts(r.srv))
	if err != nil {
		return err
	}
	ok := false
	defer func() { release(ok) }()
	// pauza / zrušení musí odblokovat i visící I/O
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
		err = fmt.Errorf("spojení přerušeno: %w", err)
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
		return fatal(fmt.Errorf("lokální soubor: %w", err))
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
		if err := lf.Sync(); err != nil { // Done se posune až když je to fyzicky na disku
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
				return fatal(fmt.Errorf("zápis na disk: %w", werr))
			}
			pos += int64(got)
			pending += int64(got)
			r.prog.add(got)
			if time.Since(lastSync) > 2*time.Second || pending >= 8*chunk {
				if err := flush(); err != nil {
					return err
				}
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) && pos < seg.End {
				flush()
				// EOF vrací i spojení, které právě zavřel hlídač toku – soubor se ověří znovu
				if fi, serr := rf.Stat(); serr != nil || fi.Size() >= seg.End {
					return fmt.Errorf("čtení přerušeno (spojení zavřeno)")
				}
				return fmt.Errorf("soubor na serveru je kratší, než byl (%d < %d)", pos, seg.End)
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
		return fatal(fmt.Errorf("lokální soubor: %w", err))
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
				return fatal(errors.New("lokální soubor se během nahrávání zkrátil"))
			}
			return fatal(rerr)
		}
		// WriteAt se vrátí až po potvrzení všech paketů serverem → Done je bezpečné
		if _, werr := rf.WriteAt(buf[:got], pos); werr != nil {
			return werr
		}
		pos += int64(got)
		r.prog.add(got)
		r.commit(r.idx, pos-seg.Start)
	}
	return nil
}

// uploadStream: nahrávání jedním proudem (FTP, WebDAV, S3). Kde jde navázat (FTP), začíná
// od skutečné velikosti rozpracovaného souboru na serveru; jinak vždy od začátku a hotovo je
// až po potvrzení serverem (Close).
func (r *segRun) uploadStream(ctx context.Context, c *Conn, caps Caps) error {
	seg := r.e.segment(r.it.ID, r.idx)
	if seg.Start != 0 {
		return fatal(errors.New("nahrávání po částech tenhle typ serveru neumí – dej „Přenést znovu“"))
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
		return fatal(fmt.Errorf("lokální soubor: %w", err))
	}
	defer lf.Close()
	rf, err := c.FS.Create(r.it.TempRemote(), done == 0)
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
				return fatal(errors.New("lokální soubor se během nahrávání zkrátil"))
			}
			return fatal(rerr)
		}
		if _, werr := rf.WriteAt(buf[:got], pos); werr != nil {
			return werr
		}
		pos += int64(got)
		r.prog.add(got)
		// FTP: průběžně (po výpadku se stejně začne od velikosti na serveru), ale nikdy ne
		// „hotovo“ – to až po potvrzení serverem; jinak by se přerušený segment už nezopakoval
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

// --- příprava a dokončení položky (na jednom spojení) ---

// StallTimeout z nastavení (testy ho přepisují přes StallOverride).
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

// withConnT: krátká operace na spojení z poolu s navazováním. limit=0 → hlídač toku dat;
// limit>0 → dlouhá operace (hash na serveru), kde data netečou – hlídá jen keepalive + tvrdý limit.
func (e *Engine) withConnT(ctx context.Context, srv Server, limit time.Duration, fn func(c *Conn) error) error {
	return e.withConnX(ctx, srv, limit, false, fn)
}

// withConnX: extra = spojení mimo strop přenosů (jen kontrola hashe, viz pool.getX).
func (e *Engine) withConnX(ctx context.Context, srv Server, limit time.Duration, extra bool, fn func(c *Conn) error) error {
	attempt := 0
	for {
		c, release, err := e.pool.getX(ctx, srv, e.secrets, e.hk, e.dialOpts(srv), extra)
		if err == nil {
			stop := context.AfterFunc(ctx, c.Close)
			if limit > 0 {
				err = callTimeout(c, limit, func() error { return fn(c) })
			} else {
				// metadata (stat/mkdir/rename) – odpověď musí přijít do StallTimeout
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
			return fatal(fmt.Errorf("%v – připoj se k serveru v prohlížeči a potvrď otisk", err))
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

// callTimeout: operace bez vlastního timeoutu (sftp) – po limitu se spojení zavře, tím se odblokuje.
func callTimeout(c *Conn, d time.Duration, fn func() error) error {
	t := time.AfterFunc(d, c.Close)
	err := fn()
	if !t.Stop() && err != nil {
		err = fmt.Errorf("server neodpověděl do %v: %w", d, err)
	}
	return err
}

// prepare: zjistí velikost/mtime zdroje, pozná změnu zdroje mezi navázáními, založí .part soubory.
func (e *Engine) prepare(ctx context.Context, it *Item, srv Server) error {
	if it.Dir == Download {
		var size, mtime int64
		err := e.withConn(ctx, srv, func(c *Conn) error {
			fi, err := c.FS.Stat(it.Remote)
			if err != nil {
				return err
			}
			if fi.IsDir() {
				return fatal(errors.New("na serveru je to složka, ne soubor"))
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
		_, perr := os.Stat(it.TempLocal())
		partMissing := errors.Is(perr, os.ErrNotExist)
		e.mu.Lock()
		changed := it.Segments != nil && (it.Size != size || it.Mtime != mtime)
		if it.Segments == nil || changed || (partMissing && it.DoneBytes() > 0) {
			if changed {
				it.Note = "soubor se na serveru změnil – stahuji znovu od začátku"
				it.Restarts++
			} else if partMissing && it.DoneBytes() > 0 {
				it.Note = "rozstažený soubor zmizel – stahuji znovu"
			}
			it.Size, it.Mtime = size, mtime
			it.Segments = planSegments(size, e.settings.Segments, int64(e.settings.MinSegmentMB)<<20)
			it.Existing, it.Adopted = false, 0 // od nuly: převzatý obsah se přepíše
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
				return fatal(fmt.Errorf("nedostatek místa? %w", err))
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
		it.Note = "lokální soubor se změnil – nahrávám znovu od začátku"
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
		if fresh || (err != nil && done > 0) {
			if !fresh {
				e.mu.Lock()
				it.Note = "rozpracovaný soubor na serveru zmizel – nahrávám znovu"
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

// finish: hash (volitelně), přejmenování .part → cíl, mtime.
func (e *Engine) finish(ctx context.Context, it *Item, srv Server) error {
	verify := e.Settings().Verify
	if verify {
		e.setStatus(it.ID, StVerifying, "")
		e.kick() // data jsou stažená → místo pro další soubor hned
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
		it.Note = "už byl hotový – nic se nepřenášelo"
	} else if it.Adopted > 0 {
		it.Note = fmt.Sprintf("navázáno na existující soubor (převzato %s)", humanBytes(it.Adopted))
	}
	e.mu.Unlock()
	if it.Dir == Download {
		// cílové jméno (přepsat / přejmenovat / přeskočit) se rozhodlo při zařazení do fronty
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
		if err := c.FS.PosixRename(it.TempRemote(), it.Remote); err != nil {
			// server bez posix-rename rozšíření
			c.FS.Remove(it.Remote)
			if err2 := c.FS.Rename(it.TempRemote(), it.Remote); err2 != nil {
				return err2
			}
		}
		mt := time.Unix(it.Mtime, 0)
		c.FS.Chtimes(it.Remote, mt, mt)
		return nil
	})
}
