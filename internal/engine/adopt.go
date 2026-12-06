package engine

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Resuming a file that already exists at the destination (downloaded earlier, partially downloaded by another
// program, or half-downloaded before being removed from the queue):
//   - same size → adopt it whole and verify (hash; when the server cannot, data samples)
//   - smaller → compare the end (64 kB) with the server; match → resume from its end, otherwise again
//   - bigger / empty / different content → transfer again (the old file is replaced only when finished)

const sampleLen = 64 << 10

// sampleOffsets: where to compare. full = start, middle and end; otherwise only the end.
func sampleOffsets(n int64, full bool) []int64 {
	if n <= 0 {
		return nil
	}
	l := min(int64(sampleLen), n)
	if !full {
		return []int64{n - l}
	}
	offs := []int64{0}
	if n > 2*l {
		offs = append(offs, n/2-l/2)
	}
	if n > l {
		offs = append(offs, n-l)
	}
	return offs
}

func readAtFull(r io.ReaderAt, off, n int64) ([]byte, error) {
	b := make([]byte, n)
	m, err := r.ReadAt(b, off)
	if int64(m) == n {
		return b, nil
	}
	if err == nil {
		err = io.ErrUnexpectedEOF
	}
	return nil, err
}

// samplesMatch: compares ranges of the local and remote file within [0, n).
func (e *Engine) samplesMatch(ctx context.Context, srv Server, local, remote string, n int64, full bool) (bool, error) {
	return e.samplesMatchX(ctx, srv, local, remote, n, full, false)
}

// samplesMatchX: extra = its own connection outside the transfer cap (for post-transfer verification).
func (e *Engine) samplesMatchX(ctx context.Context, srv Server, local, remote string, n int64, full, extra bool) (bool, error) {
	lf, err := os.Open(local)
	if err != nil {
		return false, nil
	}
	defer lf.Close()
	offs := sampleOffsets(n, full)
	l := min(int64(sampleLen), n)
	var lb [][]byte
	for _, o := range offs {
		b, err := readAtFull(lf, o, l)
		if err != nil {
			return false, nil
		}
		lb = append(lb, b)
	}
	same := true
	err = e.withConnX(ctx, srv, 0, extra, func(c *Conn) error {
		rf, err := c.FS.Open(remote)
		if err != nil {
			return err
		}
		defer rf.Close()
		for i, o := range offs {
			b, err := readAtFull(rf, o, l)
			if err != nil {
				return err
			}
			if !bytes.Equal(b, lb[i]) {
				same = false
				return nil
			}
		}
		return nil
	})
	return same, err
}

func (e *Engine) noteLocked(it *Item, note string) {
	it.Note = note
	it.Existing = false
	e.dirty = true
}

// adoptDownload: the local destination exists → adopt it as the finished part.
func (e *Engine) adoptDownload(ctx context.Context, it *Item, srv Server, size, mtime int64) error {
	fi, err := os.Stat(it.Local)
	if err != nil || !fi.Mode().IsRegular() {
		e.mu.Lock()
		it.Existing = false
		e.mu.Unlock()
		return nil
	}
	ls := fi.Size()
	if ls == 0 {
		e.mu.Lock()
		it.Existing = false
		e.mu.Unlock()
		return nil
	}
	if ls > size {
		return e.mismatchDownload(it, T("the file on this PC is bigger than on the server"))
	}
	whole := ls == size
	verify := e.Settings().Verify
	// whole file + hash verification on → no samples needed, the hash decides
	if !(whole && verify) {
		ok, err := e.samplesMatch(ctx, srv, it.Local, it.Remote, ls, whole)
		if err != nil {
			return err // network → resume like a transfer
		}
		if !ok {
			return e.mismatchDownload(it, T("the file on this PC differs from the server"))
		}
	}
	if err := os.Rename(it.Local, it.TempLocal()); err != nil {
		return fatal(Errf("the existing file cannot be adopted: %w", err))
	}
	e.mu.Lock()
	it.Size, it.Mtime = size, mtime
	it.Segments = []Segment{{Start: 0, End: size, Done: ls}}
	it.Adopted = ls
	if whole {
		it.Note = T("already downloaded – verifying")
		if !verify {
			it.Verified = "sample"
		}
	} else {
		it.Note = Tf("resuming a partial file (%s of %s)", humanBytes(ls), humanBytes(size))
	}
	e.dirty = true
	e.mu.Unlock()
	logf("%s: adopted existing file %s (%d/%d B)", it.Remote, it.Local, ls, size)
	return nil
}

// adoptUpload: the file is already on the server → adopt it (rename to .tenaxfer-part) and resume/verify.
func (e *Engine) adoptUpload(ctx context.Context, it *Item, srv Server, size, mtime int64) error {
	var rs int64 = -1
	err := e.withConn(ctx, srv, func(c *Conn) error {
		fi, err := c.FS.Stat(it.Remote)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if fi.Mode().IsRegular() {
			rs = fi.Size()
		}
		return nil
	})
	if err != nil {
		return err
	}
	if rs <= 0 || rs > size {
		e.mu.Lock()
		if rs > size {
			e.noteLocked(it, T("the file on the server is bigger – uploading again"))
		} else {
			it.Existing = false
		}
		e.mu.Unlock()
		return nil
	}
	whole := rs == size
	verify := e.Settings().Verify
	if !(whole && verify) {
		ok, err := e.samplesMatch(ctx, srv, it.Local, it.Remote, rs, whole)
		if err != nil {
			return err
		}
		if !ok {
			e.mu.Lock()
			e.noteLocked(it, T("the file on the server differs – uploading again"))
			e.mu.Unlock()
			return nil
		}
	}
	err = e.withConn(ctx, srv, func(c *Conn) error {
		c.FS.Remove(it.TempRemote())
		if err := c.FS.PosixRename(it.Remote, it.TempRemote()); err != nil {
			return c.FS.Rename(it.Remote, it.TempRemote())
		}
		return nil
	})
	if err != nil {
		return err
	}
	e.mu.Lock()
	it.Size, it.Mtime = size, mtime
	it.Segments = []Segment{{Start: 0, End: size, Done: rs}}
	it.Adopted = rs
	if whole {
		it.Note = T("already on the server – verifying")
		if !verify {
			it.Verified = "sample"
		}
	} else {
		it.Note = Tf("resuming a partial file on the server (%s of %s)", humanBytes(rs), humanBytes(size))
	}
	e.dirty = true
	e.mu.Unlock()
	logf("%s: adopted existing file on the server (%d/%d B)", it.Remote, rs, size)
	return nil
}

// restoreAdopted: an item with an adopted file is removed from the queue → put the file back
// under its original name (the user must not lose it), otherwise delete the partial .tenaxfer-part.
func (e *Engine) restoreAdopted(it *Item) bool {
	if !it.Existing || it.Adopted <= 0 {
		return false
	}
	if it.Dir == Download {
		if _, err := os.Stat(it.Local); err == nil {
			return false // another file took the original name meanwhile → the .tenaxfer-part is just our partial one
		}
		// Windows (antivirus, indexing) keeps a freshly written file open for a while → retry
		var err error
		for i := 0; i < 50; i++ {
			if err = os.Rename(it.TempLocal(), it.Local); err == nil {
				// the .tenaxfer-part is preallocated to the full size → truncate to the contiguous downloaded start
				os.Truncate(it.Local, prefixDone(it.Segments))
				return true
			}
			if os.IsNotExist(err) {
				return true
			}
			time.Sleep(100 * time.Millisecond)
		}
		// never delete data the user had there – leave it as .tenaxfer-part
		logf("%s: the adopted file cannot be restored under its original name, leaving %s: %v", it.Remote, it.TempLocal(), err)
		return true
	}
	srv, ok := e.server(it.ServerID)
	if !ok {
		return false
	}
	keep := prefixDone(it.Segments)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		e.withConnT(ctx, srv, 15*time.Second, func(c *Conn) error {
			if _, err := c.FS.Stat(it.Remote); err == nil {
				return c.FS.Remove(it.TempRemote())
			}
			c.FS.Truncate(it.TempRemote(), keep)
			if err := c.FS.PosixRename(it.TempRemote(), it.Remote); err != nil {
				return c.FS.Rename(it.TempRemote(), it.Remote)
			}
			return nil
		})
	}()
	return true
}

// prefixDone: how many bytes from the start of the file are contiguously done.
func prefixDone(segs []Segment) int64 {
	s := append([]Segment(nil), segs...)
	sort.Slice(s, func(i, j int) bool { return s[i].Start < s[j].Start })
	var end int64
	for _, g := range s {
		if g.Start > end {
			break
		}
		end = max(end, g.Start+g.Done)
	}
	return end
}

// mismatchDownload: an existing file (still under its own name) cannot be resumed. Per settings
// overwrite it (download again, replace when finished), keep it (error), or download next to it.
func (e *Engine) mismatchDownload(it *Item, why string) error {
	mode := e.Settings().Mismatch
	e.mu.Lock()
	defer e.mu.Unlock()
	it.Existing = false
	e.dirty = true
	switch mode {
	case "keep":
		return fatal(Errf("%s – leaving it as it is (Settings → Transfers; or “Transfer again”)", why))
	case "rename":
		it.Local = e.freeLocalLocked(it)
		it.Note = Tf("%s – keeping the original, downloading as %s", why, filepath.Base(it.Local))
	default:
		it.Note = why + T(" – downloading again (replaces the original when finished)")
	}
	return nil
}

// freeLocalLocked: "name (1).ext" that does not exist and is not held by another item.
func (e *Engine) freeLocalLocked(it *Item) string {
	claimed := e.claimedLocked(Download)
	return uniqueName(filepath.Dir(it.Local), filepath.Base(it.Local), func(p string) bool {
		if o := claimed[p]; o != nil && o != it {
			return true
		}
		_, err := os.Stat(p)
		_, err2 := os.Stat(p + ".tenaxfer-part")
		return err == nil || err2 == nil
	}, filepath.Join)
}

// restoreOriginalLocked: put the adopted file (now .tenaxfer-part) back under its original name exactly
// as the user had it (the first Adopted bytes). true = success.
func (e *Engine) restoreOriginalLocked(it *Item) bool {
	if it.Dir != Download || it.Adopted <= 0 {
		return false
	}
	if _, err := os.Stat(it.Local); err == nil {
		return false
	}
	if os.Rename(it.TempLocal(), it.Local) != nil {
		return false
	}
	os.Truncate(it.Local, it.Adopted)
	return true
}
