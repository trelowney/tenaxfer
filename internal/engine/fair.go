package engine

import "sync"

// fairShare splits a news server's connections evenly among the .nzb files downloading from it at the
// same time. Without it the file that started first kept all the connections until it finished (a worker
// holds its connection for article after article) and the others waited with 0.
type fairShare struct {
	mu   sync.Mutex
	runs map[string][]*fairTok // server id → files that still have articles to fetch from it, in order of joining
	ch   chan struct{}         // closed (and replaced) on every change → waiting workers recount
}

// fairTok: one file's place in its server's share.
type fairTok struct{ id string }

func newFairShare() *fairShare {
	return &fairShare{runs: map[string][]*fairTok{}, ch: make(chan struct{})}
}

func (f *fairShare) notifyLocked() {
	close(f.ch)
	f.ch = make(chan struct{})
}

// join: one more file is downloading from server id; leave (call it once or more) takes it out again.
func (f *fairShare) join(id string) (tok *fairTok, leave func()) {
	tok = &fairTok{id: id}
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

// share: how many of the server's conns this file may use now. Exact split – 16 among 3 files = 6+5+5, the
// odd connections go to the files that started first; more files than connections = the later ones wait.
// A file that has left (its last articles are in flight) or nil = no limit.
func (f *fairShare) share(tok *fairTok, conns int) int {
	if tok == nil {
		return conns
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	l := f.runs[tok.id]
	for i, t := range l {
		if t == tok {
			n := len(l)
			s := conns / n
			if i < conns%n {
				s++
			}
			return s
		}
	}
	return conns
}

// changed: closed on the next change of the counts (or of a file's own connections, see poke).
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
