package engine

import (
	"io"
	"os"
	"time"

	"github.com/pkg/sftp"
)

// RemoteFS: protocol-independent file operations on the server. SFTP (the default, primary one) is only
// a thin pass-through to pkg/sftp – its behaviour is unchanged. Other protocols (FTP, WebDAV,
// S3, SMB) support only part of it: what they cannot do returns ErrUnsupported, and Caps say so up front.
type RemoteFS interface {
	Getwd() (string, error)
	ReadDir(p string) ([]os.FileInfo, error)
	Stat(p string) (os.FileInfo, error)
	Lstat(p string) (os.FileInfo, error)
	Mkdir(p string) error
	MkdirAll(p string) error
	Rename(from, to string) error      // the destination must not exist (or the protocol overwrites it – see PosixRename)
	PosixRename(from, to string) error // overwrites the destination
	Chmod(p string, m os.FileMode) error
	Chtimes(p string, atime, mtime time.Time) error
	Remove(p string) error
	RemoveAll(p string) error
	Truncate(p string, size int64) error
	Open(p string) (RFile, error)
	// Create opens a file for writing from offset off (trunc = truncate to 0 first).
	// Protocols without random writes (FTP, WebDAV, S3) only support sequential writes from off.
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

// countingRemover: RemoveAll that reports every deleted file (n once per file) – the UI shows the count
// while a big folder is being deleted. Protocols that delete a whole folder in one request (WebDAV) lack it.
type countingRemover interface {
	RemoveAllCount(p string, n func()) error
}

// sizedCreator: a protocol that must know the file size before the first byte (MEGA).
type sizedCreator interface {
	CreateSized(p string, size int64) (WFile, error)
}

type Walker interface {
	Step() bool
	Err() error
	Path() string
	Stat() os.FileInfo
}

// Caps: what the protocol supports. The engine chooses its approach accordingly (upload segments, verification, UI menu).
type Caps struct {
	Proto          string `json:"proto"`
	ParallelUpload bool   `json:"parallelUpload"` // writes at any offset (several upload segments)
	ResumeUpload   bool   `json:"resumeUpload"`   // resuming uploads after an outage
	ServerExec     bool   `json:"serverExec"`     // commands on the server (sha256sum)
	Chmod          bool   `json:"chmod"`
	Truncate       bool   `json:"truncate"`
	Mtime          bool   `json:"mtime"`           // setting the modification time on the server
	News           bool   `json:"news,omitempty"`  // Usenet: nothing to browse, downloads from .nzb files
	Links          bool   `json:"links,omitempty"` // web links: nothing to browse, downloads links from lists
}

// ErrUnsupported: the protocol cannot do the operation (fatal – retrying will not help).
var ErrUnsupported error = tErr("this server type does not support that")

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

// RemoveAllCount: file by file (symlinks are deleted, never followed), counting.
func (f sftpFS) RemoveAllCount(p string, n func()) error {
	return removeAllN(f, p, f.Client.RemoveDirectory, n)
}

// protoCaps: capabilities by server type (known up front, without connecting).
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
	case "nntps", "nntp":
		return Caps{Proto: proto, News: true}
	case "http":
		return Caps{Proto: proto, Links: true}
	case "azure", "mega", "rclone":
		return Caps{Proto: proto}
	}
	return Caps{Proto: proto}
}
