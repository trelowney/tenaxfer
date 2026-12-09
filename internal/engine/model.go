package engine

import (
	"os"
	"strings"
	"time"
)

type Direction string

const (
	Download Direction = "down"
	Upload   Direction = "up"
)

type Status string

const (
	StQueued    Status = "queued"    // waiting in the queue
	StRunning   Status = "running"   // transferring
	StRetrying  Status = "retrying"  // connection dropped, reconnecting
	StVerifying Status = "verifying" // hash verification
	StPaused    Status = "paused"
	StDone      Status = "done"
	StError     Status = "error"     // permanent error (permissions, missing file, hash mismatch 2x...)
	StSpare     Status = "spare"     // .nzb recovery volume kept in reserve: downloaded only when a repair needs it
	StRepairing Status = "repairing" // .nzb: the release is being checked / repaired with its .par2 files
)

// Server = a saved server entry. The password / passphrase is NEVER here, only in the secret store.
type Server struct {
	ID        string   `json:"id"`
	Proto     string   `json:"proto,omitempty"` // "" = sftp (default); ftp, ftps, ftpsi, dav, davs, s3, smb, azure, mega, rclone, nntps, nntp
	Name      string   `json:"name"`
	Host      string   `json:"host"`
	Port      int      `json:"port"`
	User      string   `json:"user"`
	Auth      string   `json:"auth"`             // "password" | "key"
	KeyPath   string   `json:"keyPath"`          // OpenSSH private key
	Path      string   `json:"path,omitempty"`   // WebDAV: root on the server (e.g. /remote.php/dav/files/name)
	Region    string   `json:"region,omitempty"` // S3
	RemoteDir string   `json:"remoteDir"`
	LocalDir  string   `json:"localDir"`
	Interface string   `json:"interface"`           // "" = as in settings, "-" = automatic, otherwise interface name
	IfaceDesc string   `json:"ifaceDesc"`           // adapter description – fallback in case Windows renames the adapter
	Bookmarks []string `json:"bookmarks,omitempty"` // favourite folders on the server
	Conns     int      `json:"conns,omitempty"`     // connections allowed by the server / provider (0 = default)
	Backend   string   `json:"backend,omitempty"`   // rclone: the cloud service (rclone backend name, e.g. onedrive)
}

// IsLinks: the virtual server of web links of one host.
func (s Server) IsLinks() bool { return s.Proto == "http" }

// IsNews: a Usenet news server (downloads from .nzb files only).
func (s Server) IsNews() bool { return s.Proto == "nntps" || s.Proto == "nntp" }

// defaultNewsConns: most providers allow 20–50; fewer is gentler on a slow link.
const defaultNewsConns = 8

func (s Server) newsConns() int {
	if s.Conns > 0 {
		return min(s.Conns, 100)
	}
	return defaultNewsConns
}

// connLimit: how many transfer connections this server gets – its own number (server dialog), otherwise
// news: defaultNewsConns, other types: def (Settings.MaxConnsPerServer, the cap before servers had their own).
func (s Server) connLimit(def int) int {
	if s.IsNews() || s.Conns > 0 {
		return s.newsConns()
	}
	return def
}

type Segment struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`  // exclusive
	Done  int64 `json:"done"` // bytes done from Start (written and confirmed)
}

type Item struct {
	ID           string    `json:"id"`
	ServerID     string    `json:"serverId"`
	Dir          Direction `json:"dir"`
	Remote       string    `json:"remote"` // destination/source path on the server
	Local        string    `json:"local"`  // destination/source path locally
	Group        string    `json:"group,omitempty"`
	GroupID      string    `json:"groupId,omitempty"` // one downloaded/uploaded folder = one group
	Size         int64     `json:"size"`
	Mtime        int64     `json:"mtime"` // source mtime (unix) – detects source changes between resumes
	Segments     []Segment `json:"segments"`
	Status       Status    `json:"status"`
	Error        string    `json:"error,omitempty"`
	Note         string    `json:"note,omitempty"`
	Attempts     int       `json:"attempts"`
	Restarts     int       `json:"restarts"` // how many times it started over (hash mismatch / source changed)
	Hash         string    `json:"hash,omitempty"`
	Verified     string    `json:"verified,omitempty"` // "ok" (SHA-256) | "md5" | "mac" (MEGA) | "sample" (data samples) | "skipped" | ""
	Existing     bool      `json:"existing,omitempty"` // destination already existed → resume / verify instead of starting from zero
	Adopted      int64     `json:"adopted,omitempty"`  // bytes adopted from an existing file
	Outages      int       `json:"outages,omitempty"`  // how many times the connection dropped
	DownMs       int64     `json:"downMs,omitempty"`   // how long nothing flowed in total (ms)
	Now          bool      `json:"now,omitempty"`      // "Start now" – outside the order and the files-at-once limit
	OpenWhenDone bool      `json:"openWhenDone,omitempty"`
	Edit         bool      `json:"edit,omitempty"` // opened in the editor: when done, watch for changes and upload back
	// Usenet (.nzb): the copy of the .nzb in the data folder, the file's index in it, which articles are
	// safely on disk (bitmap, base64) and their decoded bytes; articles no news server had.
	Nzb      string `json:"nzb,omitempty"`
	NzbFile  int    `json:"nzbFile,omitempty"`
	Arts     []byte `json:"arts,omitempty"`
	ArtsDone int64  `json:"artsDone,omitempty"`
	Missing  int    `json:"missing,omitempty"`
	MissSize int64  `json:"missSize,omitempty"` // their size (estimate from the .nzb)
	NzbIdx   bool   `json:"nzbIdx,omitempty"`   // the release's index .par2 – the check / repair runs on it
	Par2     string `json:"par2,omitempty"`     // on the index: "" = check pending, "ok" / "fail" / "none" = finished
	// web links: the most connections the host allows (0 = no own limit); the name is only a guess from
	// the address until the host says the real one
	Conns    int       `json:"conns,omitempty"`
	AutoName bool      `json:"autoName,omitempty"`
	Created  time.Time `json:"created"`
	Finished time.Time `json:"finished,omitempty"`
}

func (it *Item) DoneBytes() int64 {
	var n int64
	for _, s := range it.Segments {
		n += s.Done
	}
	return n + it.ArtsDone
}

// partExt: unfinished transfers live under this suffix until verified and renamed.
// legacyPartExt: the same from versions named Spojka (≤ v0.4.1) – adopted on resume.
const (
	partExt       = ".tenaxfer-part"
	legacyPartExt = ".spojka-part"
)

// IsPartFile: a partial transfer file of this app (also from the Spojka era).
func IsPartFile(name string) bool {
	return strings.HasSuffix(name, partExt) || strings.HasSuffix(name, legacyPartExt)
}

func (it *Item) TempLocal() string  { return it.Local + partExt }
func (it *Item) TempRemote() string { return it.Remote + partExt }

type Settings struct {
	MaxFiles          int    `json:"maxFiles"`                // files at once
	ParallelFolders   bool   `json:"parallelFolders"`         // false = folders download one after another
	Segments          int    `json:"segments"`                // segments (connections) per file
	MinSegmentMB      int    `json:"minSegmentMB"`            // smaller files are not split
	LinkFiles         int    `json:"linkFiles,omitempty"`     // web links: files at once (0 = like other transfers)
	LinkSegments      int    `json:"linkSegments,omitempty"`  // web links: segments per file (0 = like other transfers)
	MaxConnsPerServer int    `json:"maxConnsPerServer"`       // default cap of a server with no own number (Server.Conns)
	MaxConnsTotal     int    `json:"maxConnsTotal,omitempty"` // all transfer connections together, every server (0 = no cap)
	StallTimeoutSec   int    `json:"stallTimeoutSec"`         // no data for this long = the connection is dead
	KeepaliveSec      int    `json:"keepaliveSec"`            // how often to ask the server "alive?"
	KeepaliveWaitSec  int    `json:"keepaliveWaitSec"`        // no reply (and no data) for this long = dead
	ConnectTimeoutSec int    `json:"connectTimeoutSec"`       // connect + login
	RetryMaxDelaySec  int    `json:"retryMaxDelaySec"`        // cap of the delay between attempts (1,2,4,8… s)
	Verify            bool   `json:"verify"`                  // sha256 when done
	AutoResume        bool   `json:"autoResume"`              // continue unfinished transfers on start
	Conflict          string `json:"conflict"`                // "resume" (resume/verify) | "rename" | "overwrite" | "skip"
	// Mismatch: the file on this PC cannot be resumed (differs from the server / is bigger):
	// "overwrite" = download again and replace when done | "keep" = keep it and report an error |
	// "rename" = keep it and save the new one next to it as "name (1)"
	Mismatch    string `json:"mismatch"`
	MaxRetries  int    `json:"maxRetries"` // 0 = forever
	DownloadDir string `json:"downloadDir"`
	LimitDownKB int    `json:"limitDownKB"` // KB/s, 0 = unlimited (total over all transfers)
	LimitUpKB   int    `json:"limitUpKB"`

	DataLimitMB     int    `json:"dataLimitMB"`     // 0 = off
	DataLimitPeriod string `json:"dataLimitPeriod"` // "day" | "month"
	DataLimitIface  string `json:"dataLimitIface"`  // "" = all interfaces
	DataLimitAction string `json:"dataLimitAction"` // "warn" | "stop"

	Lang  string `json:"lang"`  // "en" | "cs"; new installs "en", installs from before i18n keep "cs"
	Theme string `json:"theme"` // "" = follow Windows | "light" | "dark"

	CloseToTray bool `json:"closeToTray"` // closing the window = hide in the tray, transfers keep running
	Notify      bool `json:"notify"`      // Windows notifications (done / error / limit…)

	ScheduleOn bool        `json:"scheduleOn"`
	Schedule   []SchedRule `json:"schedule"`

	FallbackIface     string   `json:"fallbackIface"` // fallback interface when the main one (Interface) is down
	FallbackIfaceDesc string   `json:"fallbackIfaceDesc"`
	FallbackAfterSec  int      `json:"fallbackAfterSec"`
	LocalBookmarks    []string `json:"localBookmarks,omitempty"` // favourite folders on this PC
	Interface         string   `json:"interface"`                // "" = automatic (as Windows decides), otherwise interface name
	InterfaceDesc     string   `json:"interfaceDesc"`

	NoUpdateCheck bool `json:"noUpdateCheck,omitempty"` // do not look for new versions automatically (default: look once a day)
	// NzbKeepHopeless: keep downloading an .nzb even when more is missing on the news servers than its
	// .par2 files can repair (default: give it up – it would never work)
	NzbKeepHopeless bool `json:"nzbKeepHopeless,omitempty"`
	// NzbNoRepair: do not check / repair .nzb downloads with their .par2 files (default: do – recovery
	// volumes are downloaded only when needed, damaged files are repaired, obfuscated names restored)
	NzbNoRepair bool `json:"nzbNoRepair,omitempty"`
	// NzbServers: the news servers for .nzb downloads in order (main, then backups; at most 3). A server
	// not listed is never used for .nzb. Empty = the server chosen at the top first, then all the others.
	NzbServers []string `json:"nzbServers,omitempty"`
}

func DefaultSettings() Settings {
	return Settings{MaxFiles: 3, Segments: 4, MinSegmentMB: 16, MaxConnsPerServer: 12,
		Notify:          true,
		DataLimitPeriod: "month", DataLimitAction: "warn", FallbackAfterSec: 120,
		StallTimeoutSec: 30, KeepaliveSec: 5, KeepaliveWaitSec: 15, ConnectTimeoutSec: 15, RetryMaxDelaySec: 10,
		Verify: true, AutoResume: true, Conflict: "resume"}
}

// legacyDefaults: an install that already has state but never saved settings keeps the defaults
// it was actually running with (updates never change existing users' settings).
func (s *Settings) legacyDefaults(p paths) {
	for _, f := range []string{p.servers(), p.queue()} {
		if _, err := os.Stat(f); err == nil {
			s.CloseToTray = true // default until v0.3.1
			s.Lang = "cs"        // the app was Czech-only before
			s.Theme = "dark"     // and dark-only
			return
		}
	}
}

func (s *Settings) normalize() {
	d := DefaultSettings()
	if len(s.NzbServers) > 3 { // 1st + two backups
		s.NzbServers = s.NzbServers[:3]
	}
	if s.Lang != "en" && s.Lang != "cs" {
		s.Lang = "en"
	}
	if s.Theme != "light" && s.Theme != "dark" {
		s.Theme = ""
	}
	clamp := func(v *int, lo, hi, def int) {
		if *v < lo || *v > hi {
			*v = def
		}
	}
	clamp(&s.MaxFiles, 1, 32, d.MaxFiles)
	clamp(&s.Segments, 1, 32, d.Segments)
	clamp(&s.MinSegmentMB, 1, 4096, d.MinSegmentMB)
	clamp(&s.LinkFiles, 0, 32, 0)
	clamp(&s.LinkSegments, 0, 32, 0)
	clamp(&s.MaxConnsPerServer, 1, 64, d.MaxConnsPerServer)
	if s.MaxConnsTotal < 0 || s.MaxConnsTotal > 500 {
		s.MaxConnsTotal = 0
	}
	clamp(&s.StallTimeoutSec, 5, 600, d.StallTimeoutSec)
	clamp(&s.KeepaliveSec, 1, 120, d.KeepaliveSec)
	clamp(&s.KeepaliveWaitSec, 3, 600, d.KeepaliveWaitSec)
	clamp(&s.ConnectTimeoutSec, 3, 120, d.ConnectTimeoutSec)
	clamp(&s.RetryMaxDelaySec, 1, 600, d.RetryMaxDelaySec)
	if s.LimitDownKB < 0 {
		s.LimitDownKB = 0
	}
	if s.LimitUpKB < 0 {
		s.LimitUpKB = 0
	}
	if s.MaxRetries < 0 {
		s.MaxRetries = 0
	}
	clamp(&s.FallbackAfterSec, 10, 86400, d.FallbackAfterSec)
	if s.DataLimitMB < 0 {
		s.DataLimitMB = 0
	}
	if s.DataLimitPeriod != "day" {
		s.DataLimitPeriod = "month"
	}
	if s.DataLimitAction != "stop" {
		s.DataLimitAction = "warn"
	}
	switch s.Conflict {
	case "resume", "rename", "overwrite", "skip":
	default:
		s.Conflict = d.Conflict
	}
	switch s.Mismatch {
	case "overwrite", "keep", "rename":
	default:
		s.Mismatch = "overwrite" // previous behaviour – old settings do not change
	}
}

// ItemView = what the UI receives (snapshot + speed).
type ItemView struct {
	Item
	Done     int64   `json:"done"`
	Speed    float64 `json:"speed"` // B/s
	Active   int     `json:"active"`
	Total    int     `json:"total"`              // segments
	HashWait bool    `json:"hashWait,omitempty"` // waiting for verification (another file is being verified)
	NextTry  int64   `json:"nextTry,omitempty"`  // unix ms
	Name     string  `json:"name"`
	ServerNm string  `json:"serverName"`
}
