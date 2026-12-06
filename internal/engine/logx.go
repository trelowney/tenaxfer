package engine

import (
	"fmt"
	"os"
	"sync"
	"time"
)

// RotLog: a log with a fixed cap – two files (log + log.1) of max/2 each, the oldest is overwritten.
// So never more than max bytes on disk in total.
type RotLog struct {
	mu   sync.Mutex
	path string
	half int64
	f    *os.File
	size int64
}

func OpenRotLog(path string, max int64) (*RotLog, error) {
	l := &RotLog{path: path, half: max / 2}
	if err := l.open(); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *RotLog) open() error {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	fi, _ := f.Stat()
	l.f, l.size = f, 0
	if fi != nil {
		l.size = fi.Size()
	}
	return nil
}

func (l *RotLog) Printf(format string, args ...any) {
	if l == nil {
		return
	}
	line := time.Now().Format("2006-01-02 15:04:05.000 ") + fmt.Sprintf(format, args...) + "\n"
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return
	}
	if l.size+int64(len(line)) > l.half {
		l.f.Close()
		os.Remove(l.path + ".1")
		os.Rename(l.path, l.path+".1")
		if err := l.open(); err != nil {
			l.f = nil
			return
		}
	}
	n, _ := l.f.WriteString(line)
	l.size += int64(n)
}

func (l *RotLog) Close() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f != nil {
		l.f.Close()
		l.f = nil
	}
}

// Log = the global application log (nil = nothing, e.g. in tests).
var Log *RotLog

func logf(format string, args ...any) { Log.Printf(format, args...) }
