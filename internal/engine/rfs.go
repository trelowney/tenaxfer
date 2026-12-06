package engine

import (
	"errors"
	"io"
	"os"
	"time"

	"github.com/pkg/sftp"
)

// RemoteFS: souborové operace na serveru nezávislé na protokolu. SFTP (výchozí, hlavní) je jen
// tenký průchod na pkg/sftp – chování se oproti dřívějšku nemění. Ostatní protokoly (FTP, WebDAV,
// S3) umí jen část: co neumí, vrací ErrUnsupported a Caps to řeknou předem.
type RemoteFS interface {
	Getwd() (string, error)
	ReadDir(p string) ([]os.FileInfo, error)
	Stat(p string) (os.FileInfo, error)
	Lstat(p string) (os.FileInfo, error)
	Mkdir(p string) error
	MkdirAll(p string) error
	Rename(from, to string) error      // cíl nesmí existovat (nebo ho protokol přepíše – viz PosixRename)
	PosixRename(from, to string) error // přepíše cíl
	Chmod(p string, m os.FileMode) error
	Chtimes(p string, atime, mtime time.Time) error
	Remove(p string) error
	RemoveAll(p string) error
	Truncate(p string, size int64) error
	Open(p string) (RFile, error)
	// Create otevře soubor pro zápis od offsetu off (trunc = nejdřív zkrátit na 0).
	// Protokoly bez náhodného zápisu (FTP, WebDAV, S3) umí jen sekvenční zápis od off.
	Create(p string, trunc bool) (WFile, error)
	Walk(root string) Walker
	FreeSpace(p string) (int64, error)
	Caps() Caps
	Close() error
}

type RFile interface {
	io.ReaderAt
	Stat() (os.FileInfo, error)
	Close() error
}

type WFile interface {
	io.WriterAt
	Close() error
}

type Walker interface {
	Step() bool
	Err() error
	Path() string
	Stat() os.FileInfo
}

// Caps: co protokol umí. Jádro podle toho volí postup (segmenty nahrávání, kontrola, menu v UI).
type Caps struct {
	Proto          string `json:"proto"`
	ParallelUpload bool   `json:"parallelUpload"` // zápis na libovolný offset (víc segmentů nahrávání)
	ResumeUpload   bool   `json:"resumeUpload"`   // navázání nahrávání po výpadku
	ServerExec     bool   `json:"serverExec"`     // příkazy na serveru (sha256sum)
	Chmod          bool   `json:"chmod"`
	Truncate       bool   `json:"truncate"`
	Mtime          bool   `json:"mtime"` // nastavení času změny na serveru
}

// ErrUnsupported: protokol operaci neumí (fatální – opakování nepomůže).
var ErrUnsupported = errors.New("tenhle typ serveru to neumí")

// --- SFTP ---

type sftpFS struct{ *sftp.Client }

func (f sftpFS) Open(p string) (RFile, error) {
	h, err := f.Client.Open(p)
	if err != nil {
		return nil, err
	}
	return h, nil
}

func (f sftpFS) Create(p string, trunc bool) (WFile, error) {
	fl := os.O_WRONLY | os.O_CREATE
	if trunc {
		fl |= os.O_TRUNC
	}
	h, err := f.Client.OpenFile(p, fl)
	if err != nil {
		return nil, err
	}
	return h, nil
}

func (f sftpFS) Walk(root string) Walker { return f.Client.Walk(root) }

func (f sftpFS) FreeSpace(p string) (int64, error) {
	v, err := f.Client.StatVFS(p)
	if err != nil {
		return 0, err
	}
	return int64(v.FreeSpace()), nil
}

func (f sftpFS) Caps() Caps { return protoCaps("sftp") }

// protoCaps: schopnosti podle typu serveru (známé předem, bez spojení).
func protoCaps(proto string) Caps {
	switch proto {
	case "", "sftp":
		return Caps{Proto: "sftp", ParallelUpload: true, ResumeUpload: true, ServerExec: true, Chmod: true, Truncate: true, Mtime: true}
	case "ftp", "ftps", "ftpsi":
		return Caps{Proto: proto, ResumeUpload: true, Chmod: true, Mtime: true}
	case "dav", "davs":
		return Caps{Proto: proto, Mtime: true}
	case "smb":
		return Caps{Proto: proto, ParallelUpload: true, ResumeUpload: true, Truncate: true, Mtime: true}
	}
	return Caps{Proto: proto}
}
