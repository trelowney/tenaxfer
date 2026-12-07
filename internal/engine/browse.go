package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

// The browser has its own connection to the server (not shared with transfers, so a big download does not clog it).
// Every operation has a hard limit; a dropped connection is reconnected once automatically and the operation repeated.

func (e *Engine) dropBrowse(id string) {
	e.browseMu.Lock()
	if c := e.browse[id]; c != nil {
		c.Close()
		delete(e.browse, id)
	}
	e.browseMu.Unlock()
}

func (e *Engine) browseConn(id string) (*Conn, error) {
	e.browseMu.Lock()
	c := e.browse[id]
	e.browseMu.Unlock()
	if c != nil && !c.Dead() {
		return c, nil
	}
	srv, ok := e.server(id)
	if !ok {
		return nil, Err("unknown server")
	}
	tm := e.dialOpts(srv)
	ctx, cancel := context.WithTimeout(e.ctx, tm.dial+5*time.Second)
	defer cancel()
	c, err := dial(ctx, srv, e.secrets, e.hk, tm)
	if err != nil {
		var uh *UnknownHostError
		if errors.As(err, &uh) {
			e.browseMu.Lock()
			e.unknown[id] = uh
			e.browseMu.Unlock()
		}
		return nil, err
	}
	e.browseMu.Lock()
	if old := e.browse[id]; old != nil {
		old.Close()
	}
	e.browse[id] = c
	e.browseMu.Unlock()
	return c, nil
}

func (e *Engine) browseDo(id string, limit time.Duration, fn func(c *Conn) error) error {
	for try := 0; try < 2; try++ {
		c, err := e.browseConn(id)
		if err != nil {
			return err
		}
		err = callTimeout(c, limit, func() error { return fn(c) })
		if err != nil && c.Dead() && try == 0 {
			continue // the connection dropped – a new one and again
		}
		return err
	}
	return nil
}

// HostKeyPrompt: when Connect returns an unknown server, the UI shows the fingerprint and calls AcceptHost.
type HostKeyPrompt struct {
	Host        string `json:"host"`
	Fingerprint string `json:"fingerprint"`
	Cert        bool   `json:"cert,omitempty"`
}

func (e *Engine) PendingHostKey(id string) *HostKeyPrompt {
	e.browseMu.Lock()
	defer e.browseMu.Unlock()
	if uh := e.unknown[id]; uh != nil {
		return &HostKeyPrompt{Host: uh.Host, Fingerprint: uh.Fingerprint, Cert: uh.Cert}
	}
	return nil
}

func (e *Engine) AcceptHost(id, fingerprint string) error {
	e.browseMu.Lock()
	uh := e.unknown[id]
	delete(e.unknown, id)
	e.browseMu.Unlock()
	if uh == nil || uh.Fingerprint != fingerprint {
		return Err("the fingerprint changed meanwhile – connect again")
	}
	if uh.Cert {
		return e.hk.addCert(uh.Host, uh.Fingerprint)
	}
	return e.hk.add(uh.Host, uh.Key)
}

func entry(dir string, fi os.FileInfo) Entry {
	m := fi.Mode()
	return Entry{Name: fi.Name(), Path: path.Join(dir, fi.Name()), Size: fi.Size(), Mtime: fi.ModTime().Unix(),
		IsDir: fi.IsDir(), IsLink: m&os.ModeSymlink != 0, Mode: m.String(), Perm: uint32(m.Perm())}
}

// Caps: what the server type supports (the UI hides e.g. "Permissions…" accordingly).
func (e *Engine) Caps(id string) Caps {
	srv, _ := e.server(id)
	return protoCaps(srv.Proto)
}

func (e *Engine) Home(id string) (string, error) {
	var wd string
	err := e.browseDo(id, 20*time.Second, func(c *Conn) error {
		var err error
		wd, err = c.FS.Getwd()
		return err
	})
	return wd, err
}

// ListDir: folders first, then by name. Symlinks to folders behave like folders.
func (e *Engine) ListDir(id, dir string) ([]Entry, error) {
	var out []Entry
	err := e.browseDo(id, 60*time.Second, func(c *Conn) error {
		out = out[:0]
		fis, err := c.FS.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, fi := range fis {
			en := entry(dir, fi)
			if en.IsLink {
				if t, err := c.FS.Stat(en.Path); err == nil {
					en.IsDir = t.IsDir()
					if !t.IsDir() {
						en.Size = t.Size()
					}
				}
			}
			out = append(out, en)
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, err
}

// FreeSpace: free space on the server for folder dir (statvfs@openssh.com extension).
// ok=false when the server does not support it – the UI then shows nothing.
func (e *Engine) FreeSpace(id, dir string) (free int64, ok bool) {
	err := e.browseDo(id, 10*time.Second, func(c *Conn) error {
		var err error
		free, err = c.FS.FreeSpace(dir)
		return err
	})
	return free, err == nil
}

// LocalFree: free space on the disk holding folder dir.
func LocalFree(dir string) (int64, bool) { return diskFree(dir) }

func (e *Engine) Mkdir(id, p string) error {
	return e.browseDo(id, 20*time.Second, func(c *Conn) error { return c.FS.Mkdir(p) })
}

func (e *Engine) Rename(id, from, to string) error {
	return e.browseDo(id, 20*time.Second, func(c *Conn) error {
		if _, err := c.FS.Lstat(to); err == nil {
			return Errf("%s already exists", path.Base(to))
		}
		return c.FS.Rename(from, to)
	})
}

func (e *Engine) Chmod(id string, paths []string, perm uint32) error {
	return e.browseDo(id, 60*time.Second, func(c *Conn) error {
		for _, p := range paths {
			if err := c.FS.Chmod(p, os.FileMode(perm&0o7777)); err != nil {
				return fmt.Errorf("%s: %w", path.Base(p), err)
			}
		}
		return nil
	})
}

// Delete deletes files and folders (recursively).
func (e *Engine) Delete(id string, paths []string) error { return e.DeleteCount(id, paths, nil) }

// DeleteCount: Delete that reports the number of files deleted so far (at most 4× a second, and once at the
// end); protocols that delete a folder in one request report nothing until it is done.
func (e *Engine) DeleteCount(id string, paths []string, progress func(files int64)) error {
	var cnt atomic.Int64
	n := func() { cnt.Add(1) }
	if progress != nil {
		stop := make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			t := time.NewTicker(250 * time.Millisecond)
			defer t.Stop()
			last := int64(-1)
			for {
				select {
				case <-t.C:
					if c := cnt.Load(); c != last {
						last = c
						progress(c)
					}
				case <-stop:
					return
				}
			}
		}()
		defer func() { close(stop); <-done; progress(cnt.Load()) }()
	}
	return e.browseDo(id, 10*time.Minute, func(c *Conn) error {
		for _, p := range paths {
			if p == "/" || p == "" || p == "." {
				return Err("this cannot be deleted")
			}
			fi, err := c.FS.Lstat(p)
			if err != nil {
				return err
			}
			if fi.IsDir() {
				var err error
				if cr, ok := c.FS.(countingRemover); ok {
					err = cr.RemoveAllCount(p, n)
				} else {
					err = c.FS.RemoveAll(p)
				}
				if err != nil {
					return fmt.Errorf("%s: %w", path.Base(p), err)
				}
			} else if err := c.FS.Remove(p); err != nil {
				return fmt.Errorf("%s: %w", path.Base(p), err)
			} else {
				n()
			}
		}
		return nil
	})
}

func (e *Engine) Disconnect(id string) { e.dropBrowse(id) }
