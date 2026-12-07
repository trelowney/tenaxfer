package engine

import (
	"context"
	"errors"
	"io/fs"
	"path"
	"time"
)

// Size of a folder with everything in it (Info on a folder). Gentle on the server: its own single connection,
// one folder listing at a time, nothing else. Stops as soon as ctx is cancelled (the Info window was closed).
type DirSizeProgress struct {
	Files   int64 `json:"files"`
	Dirs    int64 `json:"dirs"`
	Bytes   int64 `json:"bytes"`
	Skipped int   `json:"skipped"` // subfolders that could not be read (no permission…)
	Done    bool  `json:"done"`
}

var errWalkConn = errors.New("connection lost")

// WalkSize: the walk itself (server or this PC). Links are counted, never followed.
func WalkSize(ctx context.Context, root string, join func(dir, name string) string, readDir func(string) ([]fs.FileInfo, error), report func(DirSizeProgress)) (DirSizeProgress, error) {
	var pr DirSizeProgress
	last := time.Now()
	stack := []string{root}
	for len(stack) > 0 {
		if err := ctx.Err(); err != nil {
			return pr, err
		}
		dir := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		list, err := readDir(dir)
		if err != nil {
			if ctx.Err() != nil {
				return pr, ctx.Err()
			}
			if dir == root || errors.Is(err, errWalkConn) {
				return pr, err
			}
			pr.Skipped++
			continue
		}
		for _, fi := range list {
			if fi.IsDir() && fi.Mode()&fs.ModeSymlink == 0 {
				pr.Dirs++
				stack = append(stack, join(dir, fi.Name()))
			} else {
				pr.Files++
				pr.Bytes += fi.Size()
			}
		}
		if report != nil && time.Since(last) > 250*time.Millisecond {
			last = time.Now()
			report(pr)
		}
	}
	pr.Done = true
	return pr, nil
}

func (e *Engine) DirSize(ctx context.Context, id, p string, report func(DirSizeProgress)) (DirSizeProgress, error) {
	srv, ok := e.server(id)
	if !ok {
		return DirSizeProgress{}, Err("unknown server")
	}
	tm := e.dialOpts(srv)
	tm.result = nil
	dctx, cancel := context.WithTimeout(ctx, tm.dial+5*time.Second)
	c, err := dial(dctx, srv, e.secrets, e.hk, tm)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return DirSizeProgress{}, ctx.Err()
		}
		return DirSizeProgress{}, err
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, c.Close) // closing the window aborts a listing in progress
	defer stop()
	return WalkSize(ctx, p, func(d, n string) string { return path.Join(d, n) }, func(d string) ([]fs.FileInfo, error) {
		var l []fs.FileInfo
		err := callTimeout(c, 2*time.Minute, func() error {
			var err error
			l, err = c.FS.ReadDir(d)
			return err
		})
		if err != nil && c.Dead() && ctx.Err() == nil {
			return nil, errors.Join(errWalkConn, err) // not "one unreadable folder": the rest would be wrong too
		}
		return l, err
	}, report)
}
