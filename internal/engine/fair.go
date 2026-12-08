package engine

import (
	"sync"
	"sync/atomic"
)

// fairShare splits a server's connections evenly among the files transferring from/to it at the same time.
// Without it the file that started first kept the connections (a worker holds its connection until its piece
// is done – for .nzb until the whole file is) and the others waited with 0.
//
// Each file says how many connections it can use at most (want: e.g. its unfinished segments); a file that
// wants less than an even share gets only what it wants and the rest goes to the others (nothing stays idle).
// Odd connections go to the files that started first: 16 among 3 = 6+5+5.
type fairShare struct {
	mu   sync.Mutex
	runs map[string][]*fairTok // server id → files that still have work on it, in order of joining
	ch   chan struct{}         // closed (and replaced) on every change → waiting workers recount
}

// fairTok: one file's place in its server's share.
type fairTok struct {
	id   string
	want int // at most this many connections are useful to the file (under fairShare.mu)

	// held: connections the file's workers hold or wait for – at most its share (see admit / overShare)
	held atomic.Int32
}

const wantAll = 1 << 30

func newFairShare() *fairShare {
	return &fairShare{runs: map[string][]*fairTok{}, ch: make(chan struct{})}
}

func (f *fairShare) notifyLocked() {
	close(f.ch)
	f.ch = make(chan struct{})
}

// join: one more file works on server id and can use up to want connections; leave (safe to call more
// than once) takes it out again.
func (f *fairShare) join(id string, want int) (tok *fairTok, leave func()) {
	tok = &fairTok{id: id, want: max(want, 0)}
	f.mu.Lock()
	f.runs[id] = append(f.runs[id], tok)
	f.notifyLocked()
	f.mu.Unlock()
	var once sync.Once
	return tok, func() {
		once.Do(func() {
			f.mu.Lock()
			l := f.runs[id]
			for i, t := range l {
				if t == tok {
					l = append(l[:i:i], l[i+1:]...)
					break
				}
			}
			if len(l) == 0 {
				delete(f.runs, id)
			} else {
				f.runs[id] = l
			}
			f.notifyLocked()
			f.mu.Unlock()
		})
	}
}

// setWant: the file can now use at most n connections (e.g. a segment finished).
func (f *fairShare) setWant(tok *fairTok, n int) {
	f.mu.Lock()
	if tok.want != n {
		tok.want = max(n, 0)
		f.notifyLocked()
	}
	f.mu.Unlock()
}

// split: the water-filling split of conns among l (same order as l).
func split(l []*fairTok, conns int) []int {
	out := make([]int, len(l))
	open := make([]int, 0, len(l)) // indexes not settled yet
	for i := range l {
		open = append(open, i)
	}
	left := conns
	for len(open) > 0 {
		even := left / len(open)
		var rest []int
		for _, i := range open {
			if l[i].want <= even { // wants no more than an even share → gets exactly what it wants
				out[i] = l[i].want
				left -= l[i].want
			} else {
				rest = append(rest, i)
			}
		}
		if len(rest) == len(open) { // everybody wants more → even split, the odd ones to the earliest
			for k, i := range open {
				out[i] = even
				if k < left%len(open) {
					out[i]++
				}
			}
			return out
		}
		open = rest
	}
	return out
}

// share: how many of the server's conns this file may use now. A file that has left, or nil = no limit.
func (f *fairShare) share(tok *fairTok, conns int) int {
	if tok == nil {
		return conns
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	l := f.runs[tok.id]
	for i, t := range l {
		if t == tok {
			return split(l, conns)[i]
		}
	}
	return conns
}

// changed: closed on the next change of the split (or of a file's own connections, see poke).
func (f *fairShare) changed() <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ch
}

// poke: a file gave a connection up – its own waiting workers may now take the place.
func (f *fairShare) poke() {
	f.mu.Lock()
	f.notifyLocked()
	f.mu.Unlock()
}

// admit: wait until the file is under its share, then count one more connection for it.
// work reports whether there is still something to do (false → returns false, nothing counted).
func (f *fairShare) admit(done <-chan struct{}, tok *fairTok, conns func() int, work func() bool) bool {
	for {
		ch := f.changed()
		if !work() {
			return false
		}
		if h := tok.held.Load(); h < int32(f.share(tok, conns())) {
			if tok.held.CompareAndSwap(h, h+1) {
				return true
			}
			continue
		}
		select {
		case <-ch:
		case <-done:
			return false
		}
	}
}

// overShare: the file holds more connections than its share → true for exactly as many callers as it is over
// (the caller's connection is already uncounted then: it must give it up and not call release).
func (f *fairShare) overShare(tok *fairTok, conns int) bool {
	share := int32(f.share(tok, conns))
	for {
		h := tok.held.Load()
		if h <= share {
			return false
		}
		if tok.held.CompareAndSwap(h, h-1) {
			f.poke()
			return true
		}
	}
}

// release: one of the file's connections is free again.
func (f *fairShare) release(tok *fairTok) {
	tok.held.Add(-1)
	f.poke()
}
