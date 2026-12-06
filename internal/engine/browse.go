package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"sort"
	"strings"
	"time"
)

// Prohlížeč má vlastní spojení na server (nesdílí se s přenosy, aby ho velké stahování neucpalo).
// Každá operace má tvrdý limit; spadlé spojení se jednou automaticky naváže a operace zopakuje.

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
		return nil, errors.New("neznámý server")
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
			continue // spojení spadlo – nové a znovu
		}
		return err
	}
	return nil
}

// HostKeyPrompt: když Connect vrátí neznámý server, UI zobrazí otisk a zavolá AcceptHost.
type HostKeyPrompt struct {
	Host        string `json:"host"`
	Fingerprint string `json:"fingerprint"`
}

func (e *Engine) PendingHostKey(id string) *HostKeyPrompt {
	e.browseMu.Lock()
	defer e.browseMu.Unlock()
	if uh := e.unknown[id]; uh != nil {
		return &HostKeyPrompt{Host: uh.Host, Fingerprint: uh.Fingerprint}
	}
	return nil
}

func (e *Engine) AcceptHost(id, fingerprint string) error {
	e.browseMu.Lock()
	uh := e.unknown[id]
	delete(e.unknown, id)
	e.browseMu.Unlock()
	if uh == nil || uh.Fingerprint != fingerprint {
		return errors.New("otisk se mezitím změnil – připoj se znovu")
	}
	return e.hk.add(uh.Host, uh.Key)
}

func entry(dir string, fi os.FileInfo) Entry {
	m := fi.Mode()
	return Entry{Name: fi.Name(), Path: path.Join(dir, fi.Name()), Size: fi.Size(), Mtime: fi.ModTime().Unix(),
		IsDir: fi.IsDir(), IsLink: m&os.ModeSymlink != 0, Mode: m.String(), Perm: uint32(m.Perm())}
}

func (e *Engine) Home(id string) (string, error) {
	var wd string
	err := e.browseDo(id, 20*time.Second, func(c *Conn) error {
		var err error
		wd, err = c.SFTP.Getwd()
		return err
	})
	return wd, err
}

// ListDir: složky první, pak podle jména. Symlinky na složky se chovají jako složky.
func (e *Engine) ListDir(id, dir string) ([]Entry, error) {
	var out []Entry
	err := e.browseDo(id, 60*time.Second, func(c *Conn) error {
		out = out[:0]
		fis, err := c.SFTP.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, fi := range fis {
			en := entry(dir, fi)
			if en.IsLink {
				if t, err := c.SFTP.Stat(en.Path); err == nil {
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

// FreeSpace: volné místo na serveru pro složku dir (rozšíření statvfs@openssh.com).
// ok=false, když ho server nepodporuje – UI pak nic neukáže.
func (e *Engine) FreeSpace(id, dir string) (free int64, ok bool) {
	err := e.browseDo(id, 10*time.Second, func(c *Conn) error {
		v, err := c.SFTP.StatVFS(dir)
		if err != nil {
			return err
		}
		free = int64(v.FreeSpace())
		return nil
	})
	return free, err == nil
}

// LocalFree: volné místo na disku se složkou dir.
func LocalFree(dir string) (int64, bool) { return diskFree(dir) }

func (e *Engine) Mkdir(id, p string) error {
	return e.browseDo(id, 20*time.Second, func(c *Conn) error { return c.SFTP.Mkdir(p) })
}

func (e *Engine) Rename(id, from, to string) error {
	return e.browseDo(id, 20*time.Second, func(c *Conn) error {
		if _, err := c.SFTP.Lstat(to); err == nil {
			return fmt.Errorf("%s už existuje", path.Base(to))
		}
		return c.SFTP.Rename(from, to)
	})
}

func (e *Engine) Chmod(id string, paths []string, perm uint32) error {
	return e.browseDo(id, 60*time.Second, func(c *Conn) error {
		for _, p := range paths {
			if err := c.SFTP.Chmod(p, os.FileMode(perm&0o7777)); err != nil {
				return fmt.Errorf("%s: %w", path.Base(p), err)
			}
		}
		return nil
	})
}

// Delete smaže soubory i složky (rekurzivně).
func (e *Engine) Delete(id string, paths []string) error {
	return e.browseDo(id, 10*time.Minute, func(c *Conn) error {
		for _, p := range paths {
			if p == "/" || p == "" || p == "." {
				return errors.New("tohle smazat nejde")
			}
			fi, err := c.SFTP.Lstat(p)
			if err != nil {
				return err
			}
			if fi.IsDir() {
				if err := c.SFTP.RemoveAll(p); err != nil {
					return fmt.Errorf("%s: %w", path.Base(p), err)
				}
			} else if err := c.SFTP.Remove(p); err != nil {
				return fmt.Errorf("%s: %w", path.Base(p), err)
			}
		}
		return nil
	})
}

func (e *Engine) Disconnect(id string) { e.dropBrowse(id) }
