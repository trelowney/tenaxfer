package main

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/wailsapp/wails/v2/pkg/runtime"

	"tenaxfer/internal/engine"
)

// Info on a folder: its total size, counted only while the Info window is open (CancelDirSize on close).
// Progress goes to the window as "dirsize" events {job, files, dirs, bytes, skipped}.
var dirJobs = struct {
	sync.Mutex
	m map[string]context.CancelFunc
}{m: map[string]context.CancelFunc{}}

// DirSize: id == "" = a folder on this PC, otherwise on server id.
func (a *App) DirSize(job, id, p string) (engine.DirSizeProgress, error) {
	ctx, cancel := context.WithCancel(a.ctx)
	dirJobs.Lock()
	dirJobs.m[job] = cancel
	dirJobs.Unlock()
	defer func() {
		cancel()
		dirJobs.Lock()
		delete(dirJobs.m, job)
		dirJobs.Unlock()
	}()
	report := func(pr engine.DirSizeProgress) {
		runtime.EventsEmit(a.ctx, "dirsize", map[string]any{"job": job, "files": pr.Files, "dirs": pr.Dirs, "bytes": pr.Bytes, "skipped": pr.Skipped})
	}
	var pr engine.DirSizeProgress
	var err error
	if id == "" {
		pr, err = engine.WalkSize(ctx, p, func(d, n string) string { return filepath.Join(d, n) }, readDirInfo, report)
	} else {
		pr, err = a.e().DirSize(ctx, id, p, report)
	}
	if err != nil && ctx.Err() == nil {
		return pr, wrap(err)
	}
	return pr, nil
}

func (a *App) CancelDirSize(job string) {
	dirJobs.Lock()
	if c := dirJobs.m[job]; c != nil {
		c()
	}
	dirJobs.Unlock()
}

func readDirInfo(d string) ([]fs.FileInfo, error) {
	l, err := os.ReadDir(d)
	out := make([]fs.FileInfo, 0, len(l))
	for _, e := range l {
		if fi, err := e.Info(); err == nil {
			out = append(out, fi)
		}
	}
	if len(out) > 0 || err == nil {
		return out, nil // a partly readable folder still counts what it can
	}
	return nil, err
}
