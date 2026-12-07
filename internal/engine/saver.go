package engine

import (
	"os"
	"sync"
)

// queueSaver writes queue.json outside the engine lock. Encoding a large queue takes milliseconds, but
// writing it with fsync can take seconds on a busy disk (or while antivirus scans the file) – holding the
// engine lock that long froze every call from the window (servers, queue, settings). The newest copy wins:
// a write in progress is never interrupted, older pending copies are dropped.
type queueSaver struct {
	path    string
	mu      sync.Mutex
	pending []byte
	busy    bool
	idle    *sync.Cond
}

func newQueueSaver(path string) *queueSaver {
	s := &queueSaver{path: path}
	s.idle = sync.NewCond(&s.mu)
	return s
}

func (s *queueSaver) put(b []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending = b
	if !s.busy {
		s.busy = true
		go s.run()
	}
}

func (s *queueSaver) run() {
	for {
		s.mu.Lock()
		b := s.pending
		s.pending = nil
		if b == nil {
			s.busy = false
			s.idle.Broadcast()
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
		if err := writeBytes(s.path, b); err != nil {
			Log.Printf("saving the queue failed: %v", err)
		}
	}
}

// flush: waits until everything handed over is on disk.
func (s *queueSaver) flush() {
	s.mu.Lock()
	for s.busy {
		s.idle.Wait()
	}
	s.mu.Unlock()
}

// writeBytes writes atomically (tmp + fsync + rename).
func writeBytes(path string, b []byte) error {
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}
