package engine

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cloudsoda/go-smb2"
)

// SMB2/3 (Windows shared folders, Samba, NAS). Path = /share/folder/file. Reads and writes at
// any offset → segments and resuming in both directions like SFTP. Verification: the protocol has
// no hash → size + data samples.

type smbFS struct {
	s      *smb2.Session
	mu     sync.Mutex
	shares map[string]*smb2.Share
	ctx    context.Context
	cancel context.CancelFunc
}

func dialSMB(ctx context.Context, s Server, sec Secrets, hk *hostKeys, tm timeouts) (*Conn, error) {
	pass, err := sec.Get(s.ID)
	if errors.Is(err, ErrLocked) {
		return nil, err
	}
	port := s.Port
	if port == 0 {
		port = 445
	}
	hostport := net.JoinHostPort(s.Host, strconv.Itoa(port))
	user, domain := s.User, ""
	if d, u, ok := strings.Cut(user, `\`); ok { // DOMAIN\user
		domain, user = d, u
	}
	label := s.User + "@" + hostport
	k := &sockets{tm: tm, tr: &traffic{}}
	nc, err := k.dial(ctx, label, hostport, true)
	if err != nil {
		return nil, err
	}
	dctx, dcancel := context.WithTimeout(ctx, tm.dial+5*time.Second)
	defer dcancel()
	d := &smb2.Dialer{Initiator: &smb2.NTLMInitiator{User: user, Password: pass, Domain: domain}}
	sess, err := d.DialConn(dctx, nc, hostport)
	if err != nil {
		k.closeAll()
		if e := smbErr(T("login"), "", err); errors.Is(e, os.ErrPermission) {
			return nil, fatal(Err("login rejected – wrong user name or password"))
		}
		if ctx.Err() == nil {
			logf("SMB to %s failed: %v", label, err)
		}
		return nil, err
	}
	if tm.primary && tm.result != nil {
		tm.result(nil)
	}
	cctx, cancel := context.WithCancel(context.Background())
	f := &smbFS{s: sess, shares: map[string]*smb2.Share{}, ctx: cctx, cancel: cancel}
	logf("connected %s (SMB)", label)
	c := newConn(s, label, tm, k)
	c.FS = f
	c.ping = func() error {
		f.mu.Lock()
		var sh *smb2.Share
		for _, x := range f.shares {
			sh = x
			break
		}
		f.mu.Unlock()
		if sh != nil {
			_, err := sh.Stat("")
			return err
		}
		_, err := sess.ListSharenames()
		return err
	}
	go c.keepalive()
	return c, nil
}

// NTSTATUS → engine errors.
func smbErr(op, p string, err error) error {
	if err == nil {
		return nil
	}
	var re *smb2.ResponseError
	if !errors.As(err, &re) {
		return err
	}
	switch re.Code {
	case 0xC0000034, 0xC000003A, 0xC000000F, 0xC00000CC, 0xC0000033: // not found / bad path / share
		return notExist(op, p)
	case 0xC0000022, 0xC000006D, 0xC000006E, 0xC0000072, 0xC0000234, 0xC0000071, 0xC0000064: // access / login
		return denied(op, p)
	case 0xC0000035: // name already exists
		return &os.PathError{Op: op, Path: p, Err: os.ErrExist}
	case 0xC000007F, 0xC0000044: // disk full / quota
		return fatal(Errf("%s %s: the server is out of space", op, p))
	}
	return fmt.Errorf("%s %s: %w", op, p, err)
}

// split: /share/path → share, path (Windows form, without a leading \).
func smbSplit(p string) (share, rel string) {
	p = strings.TrimPrefix(path.Clean("/"+p), "/")
	share, rel, _ = strings.Cut(p, "/")
	return share, strings.ReplaceAll(rel, "/", `\`)
}

func (f *smbFS) share(name string) (*smb2.Share, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if sh := f.shares[name]; sh != nil {
		return sh, nil
	}
	sh, err := f.s.Mount(name)
	if err != nil {
		return nil, smbErr(T("share"), "/"+name, err)
	}
	f.shares[name] = sh
	return sh, nil
}

// at: share + relative path; the root "/" has no share.
func (f *smbFS) at(op, p string) (*smb2.Share, string, error) {
	name, rel := smbSplit(p)
	if name == "" {
		return nil, "", Errf("%s: the root contains only shared folders: %w", op, ErrUnsupported)
	}
	sh, err := f.share(name)
	return sh, rel, err
}

func (f *smbFS) Getwd() (string, error) { return "/", nil }

func (f *smbFS) ReadDir(p string) ([]os.FileInfo, error) {
	if name, _ := smbSplit(p); name == "" {
		l, err := f.s.ListSharenames()
		if err != nil {
			return nil, smbErr(T("list"), p, err)
		}
		var out []os.FileInfo
		for _, n := range l {
			if strings.HasSuffix(n, "$") { // hidden/administrative (IPC$, C$…)
				continue
			}
			out = append(out, &finfo{name: n, dir: true})
		}
		return out, nil
	}
	sh, rel, err := f.at(T("list"), p)
	if err != nil {
		return nil, err
	}
	l, err := sh.ReadDir(rel)
	return l, smbErr(T("list"), p, err)
}

func (f *smbFS) Stat(p string) (os.FileInfo, error) {
	name, rel := smbSplit(p)
	if name == "" {
		return &finfo{name: "/", dir: true}, nil
	}
	sh, err := f.share(name)
	if err != nil {
		return nil, err
	}
	fi, err := sh.Stat(rel)
	if err != nil {
		return nil, smbErr("stat", p, err)
	}
	if rel == "" {
		return &finfo{name: name, dir: true, mtime: fi.ModTime()}, nil
	}
	return fi, nil
}

// Lstat: a symlink or junction is reported as itself (never as its target) – deleting one must delete only the
// link, never walk into what it points to.
func (f *smbFS) Lstat(p string) (os.FileInfo, error) {
	name, rel := smbSplit(p)
	if name == "" || rel == "" {
		return f.Stat(p)
	}
	sh, err := f.share(name)
	if err != nil {
		return nil, err
	}
	fi, err := sh.Lstat(rel)
	if err != nil {
		return nil, smbErr("stat", p, err)
	}
	return fi, nil
}

func (f *smbFS) Mkdir(p string) error {
	sh, rel, err := f.at("mkdir", p)
	if err != nil {
		return err
	}
	return smbErr("mkdir", p, sh.Mkdir(rel, 0o755))
}

func (f *smbFS) MkdirAll(p string) error {
	sh, rel, err := f.at("mkdir", p)
	if err != nil {
		return err
	}
	if rel == "" {
		return nil
	}
	return smbErr("mkdir", p, sh.MkdirAll(rel, 0o755))
}

func (f *smbFS) Rename(from, to string) error {
	if _, err := f.Stat(to); err == nil {
		return Errf("%s already exists", path.Base(to))
	}
	return f.rename(from, to)
}

func (f *smbFS) rename(from, to string) error {
	fs, fr := smbSplit(from)
	ts, tr := smbSplit(to)
	if fs != ts {
		return Errf("moving between shared folders: %w", ErrUnsupported)
	}
	sh, err := f.share(fs)
	if err != nil {
		return err
	}
	return smbErr(T("rename"), from, sh.Rename(fr, tr))
}

// PosixRename: SMB rename does not overwrite the destination → delete and rename.
func (f *smbFS) PosixRename(from, to string) error {
	err := f.rename(from, to)
	if errors.Is(err, os.ErrExist) {
		if err := f.Remove(to); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return f.rename(from, to)
	}
	return err
}

func (f *smbFS) Chmod(p string, m os.FileMode) error {
	sh, rel, err := f.at(T("permissions"), p)
	if err != nil {
		return err
	}
	return smbErr(T("permissions"), p, sh.Chmod(rel, m)) // SMB only knows "read-only"
}

func (f *smbFS) Chtimes(p string, a, m time.Time) error {
	sh, rel, err := f.at(T("time"), p)
	if err != nil {
		return err
	}
	return smbErr(T("time"), p, sh.Chtimes(rel, a, m))
}

func (f *smbFS) Remove(p string) error {
	sh, rel, err := f.at(T("delete"), p)
	if err != nil {
		return err
	}
	return smbErr(T("delete"), p, sh.Remove(rel))
}

// RemoveAllCount: file by file, counting (RemoveAll stays the library's for everything else).
func (f *smbFS) RemoveAllCount(p string, n func()) error {
	if _, rel, err := f.at(T("delete"), p); err != nil {
		return err
	} else if rel == "" {
		return Errf("a whole share cannot be deleted: %w", ErrUnsupported)
	}
	fi, err := f.Lstat(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return f.removeTree(p, fi, n)
}

// removeTree: tries to delete p itself FIRST and walks into it only when that fails (a non-empty folder).
// Samba shows a symlink inside a share as an ordinary folder, so its type cannot be known up front – but
// deleting it removes only the link. (The same order as the library's RemoveAll.)
func (f *smbFS) removeTree(p string, fi os.FileInfo, n func()) error {
	err := f.Remove(p)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		if err == nil && !fi.IsDir() && n != nil {
			n()
		}
		return nil
	}
	if !fi.IsDir() || fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return err
	}
	l, lerr := f.ReadDir(p)
	if lerr != nil {
		return lerr
	}
	for _, e := range l {
		if err := f.removeTree(path.Join(p, e.Name()), e, n); err != nil {
			return err
		}
	}
	return f.Remove(p)
}

func (f *smbFS) RemoveAll(p string) error {
	sh, rel, err := f.at(T("delete"), p)
	if err != nil {
		return err
	}
	if rel == "" {
		return Errf("a whole share cannot be deleted: %w", ErrUnsupported)
	}
	return smbErr(T("delete"), p, sh.RemoveAll(rel))
}

func (f *smbFS) Truncate(p string, n int64) error {
	sh, rel, err := f.at(T("truncate"), p)
	if err != nil {
		return err
	}
	return smbErr(T("truncate"), p, sh.Truncate(rel, n))
}

func (f *smbFS) Walk(root string) Walker { return newWalker(f, root) }

func (f *smbFS) FreeSpace(p string) (int64, error) {
	sh, rel, err := f.at(T("free space"), p)
	if err != nil {
		return 0, err
	}
	st, err := sh.Statfs(rel)
	if err != nil {
		return 0, smbErr(T("free space"), p, err)
	}
	// allocation units × sectors per unit × bytes per sector
	return int64(st.AvailableBlockCount() * max(1, st.FragmentSize()) * st.BlockSize()), nil
}

func (f *smbFS) Caps() Caps { return protoCaps("smb") }

func (f *smbFS) Close() error {
	f.cancel()
	go f.s.Logoff() // Conn.Close already closed the sockets – just release the library state
	return nil
}

func (f *smbFS) Open(p string) (RFile, error) {
	sh, rel, err := f.at(T("read"), p)
	if err != nil {
		return nil, err
	}
	h, err := sh.Open(rel)
	if err != nil {
		return nil, smbErr(T("read"), p, err)
	}
	return h, nil
}

func (f *smbFS) Create(p string, trunc bool) (WFile, error) {
	sh, rel, err := f.at(T("write"), p)
	if err != nil {
		return nil, err
	}
	fl := os.O_WRONLY | os.O_CREATE
	if trunc {
		fl |= os.O_TRUNC
	}
	h, err := sh.OpenFile(rel, fl, 0o644)
	if err != nil {
		return nil, smbErr(T("write"), p, err)
	}
	return h, nil
}
