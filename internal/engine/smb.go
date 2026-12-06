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

	"github.com/hirochachacha/go-smb2"
)

// SMB2/3 (sdílené složky Windows, Samba, NAS). Cesta = /sdílení/složka/soubor. Umí čtení i zápis
// na libovolné místo → segmenty a navázání v obou směrech jako u SFTP. Kontrola: hash protokol
// nemá → velikost + vzorky dat.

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
	if d, u, ok := strings.Cut(user, `\`); ok { // DOMÉNA\uživatel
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
	sess, err := d.DialContext(dctx, nc)
	if err != nil {
		k.closeAll()
		if e := smbErr("přihlášení", "", err); errors.Is(e, os.ErrPermission) {
			return nil, fatal(errors.New("přihlášení odmítnuto – špatné jméno nebo heslo"))
		}
		if ctx.Err() == nil {
			logf("SMB k %s selhalo: %v", label, err)
		}
		return nil, err
	}
	if tm.primary && tm.result != nil {
		tm.result(nil)
	}
	cctx, cancel := context.WithCancel(context.Background())
	f := &smbFS{s: sess, shares: map[string]*smb2.Share{}, ctx: cctx, cancel: cancel}
	logf("připojeno %s (SMB)", label)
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

// NTSTATUS → chyby jádra.
func smbErr(op, p string, err error) error {
	if err == nil {
		return nil
	}
	var re *smb2.ResponseError
	if !errors.As(err, &re) {
		return err
	}
	switch re.Code {
	case 0xC0000034, 0xC000003A, 0xC000000F, 0xC00000CC, 0xC0000033: // nenalezeno / špatná cesta / sdílení
		return notExist(op, p)
	case 0xC0000022, 0xC000006D, 0xC000006E, 0xC0000072, 0xC0000234, 0xC0000071, 0xC0000064: // přístup / přihlášení
		return denied(op, p)
	case 0xC0000035: // jméno už existuje
		return &os.PathError{Op: op, Path: p, Err: os.ErrExist}
	case 0xC000007F, 0xC0000044: // plný disk / kvóta
		return fatal(fmt.Errorf("%s %s: na serveru došlo místo", op, p))
	}
	return fmt.Errorf("%s %s: %w", op, p, err)
}

// split: /sdílení/cesta → sdílení, cesta (Windows tvar, bez úvodního \).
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
		return nil, smbErr("sdílení", "/"+name, err)
	}
	f.shares[name] = sh
	return sh, nil
}

// at: sdílení + relativní cesta; kořen „/“ sdílení nemá.
func (f *smbFS) at(op, p string) (*smb2.Share, string, error) {
	name, rel := smbSplit(p)
	if name == "" {
		return nil, "", fmt.Errorf("%s: v kořeni jsou jen sdílené složky: %w", op, ErrUnsupported)
	}
	sh, err := f.share(name)
	return sh, rel, err
}

func (f *smbFS) Getwd() (string, error) { return "/", nil }

func (f *smbFS) ReadDir(p string) ([]os.FileInfo, error) {
	if name, _ := smbSplit(p); name == "" {
		l, err := f.s.ListSharenames()
		if err != nil {
			return nil, smbErr("výpis", p, err)
		}
		var out []os.FileInfo
		for _, n := range l {
			if strings.HasSuffix(n, "$") { // skrytá/administrativní (IPC$, C$…)
				continue
			}
			out = append(out, &finfo{name: n, dir: true})
		}
		return out, nil
	}
	sh, rel, err := f.at("výpis", p)
	if err != nil {
		return nil, err
	}
	l, err := sh.ReadDir(rel)
	return l, smbErr("výpis", p, err)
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

func (f *smbFS) Lstat(p string) (os.FileInfo, error) { return f.Stat(p) }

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
		return fmt.Errorf("%s už existuje", path.Base(to))
	}
	return f.rename(from, to)
}

func (f *smbFS) rename(from, to string) error {
	fs, fr := smbSplit(from)
	ts, tr := smbSplit(to)
	if fs != ts {
		return fmt.Errorf("přesun mezi sdílenými složkami: %w", ErrUnsupported)
	}
	sh, err := f.share(fs)
	if err != nil {
		return err
	}
	return smbErr("přejmenování", from, sh.Rename(fr, tr))
}

// PosixRename: SMB rename cíl nepřepíše → smazat a přejmenovat.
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
	sh, rel, err := f.at("práva", p)
	if err != nil {
		return err
	}
	return smbErr("práva", p, sh.Chmod(rel, m)) // SMB zná jen „jen pro čtení“
}

func (f *smbFS) Chtimes(p string, a, m time.Time) error {
	sh, rel, err := f.at("čas", p)
	if err != nil {
		return err
	}
	return smbErr("čas", p, sh.Chtimes(rel, a, m))
}

func (f *smbFS) Remove(p string) error {
	sh, rel, err := f.at("mazání", p)
	if err != nil {
		return err
	}
	return smbErr("mazání", p, sh.Remove(rel))
}

func (f *smbFS) RemoveAll(p string) error {
	sh, rel, err := f.at("mazání", p)
	if err != nil {
		return err
	}
	if rel == "" {
		return fmt.Errorf("celé sdílení nejde smazat: %w", ErrUnsupported)
	}
	return smbErr("mazání", p, sh.RemoveAll(rel))
}

func (f *smbFS) Truncate(p string, n int64) error {
	sh, rel, err := f.at("zkrácení", p)
	if err != nil {
		return err
	}
	return smbErr("zkrácení", p, sh.Truncate(rel, n))
}

func (f *smbFS) Walk(root string) Walker { return newWalker(f, root) }

func (f *smbFS) FreeSpace(p string) (int64, error) {
	sh, rel, err := f.at("volné místo", p)
	if err != nil {
		return 0, err
	}
	st, err := sh.Statfs(rel)
	if err != nil {
		return 0, smbErr("volné místo", p, err)
	}
	// jednotky alokace × sektorů na jednotku × bajtů na sektor
	return int64(st.AvailableBlockCount() * max(1, st.FragmentSize()) * st.BlockSize()), nil
}

func (f *smbFS) Caps() Caps { return protoCaps("smb") }

func (f *smbFS) Close() error {
	f.cancel()
	go f.s.Logoff() // sockety už zavřel Conn.Close – jen uvolnit stav knihovny
	return nil
}

func (f *smbFS) Open(p string) (RFile, error) {
	sh, rel, err := f.at("čtení", p)
	if err != nil {
		return nil, err
	}
	h, err := sh.Open(rel)
	if err != nil {
		return nil, smbErr("čtení", p, err)
	}
	return h, nil
}

func (f *smbFS) Create(p string, trunc bool) (WFile, error) {
	sh, rel, err := f.at("zápis", p)
	if err != nil {
		return nil, err
	}
	fl := os.O_WRONLY | os.O_CREATE
	if trunc {
		fl |= os.O_TRUNC
	}
	h, err := sh.OpenFile(rel, fl, 0o644)
	if err != nil {
		return nil, smbErr("zápis", p, err)
	}
	return h, nil
}
