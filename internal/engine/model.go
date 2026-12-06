package engine

import (
	"os"
	"time"
)

type Direction string

const (
	Download Direction = "down"
	Upload   Direction = "up"
)

type Status string

const (
	StQueued    Status = "queued"    // čeká ve frontě
	StRunning   Status = "running"   // přenáší se
	StRetrying  Status = "retrying"  // spojení spadlo, navazuje se
	StVerifying Status = "verifying" // kontrola hashe
	StPaused    Status = "paused"
	StDone      Status = "done"
	StError     Status = "error" // trvalá chyba (práva, chybí soubor, hash nesedí 2x...)
)

// Server = uložená záložka. Heslo / passphrase NIKDY není tady, jen ve Správci pověření Windows.
type Server struct {
	ID        string   `json:"id"`
	Proto     string   `json:"proto,omitempty"` // "" = sftp (výchozí); ftp, ftps, ftpsi, dav, davs, s3
	Name      string   `json:"name"`
	Host      string   `json:"host"`
	Port      int      `json:"port"`
	User      string   `json:"user"`
	Auth      string   `json:"auth"`             // "password" | "key"
	KeyPath   string   `json:"keyPath"`          // OpenSSH privátní klíč
	Path      string   `json:"path,omitempty"`   // WebDAV: kořen na serveru (např. /remote.php/dav/files/jmeno)
	Region    string   `json:"region,omitempty"` // S3
	RemoteDir string   `json:"remoteDir"`
	LocalDir  string   `json:"localDir"`
	Interface string   `json:"interface"`           // "" = podle nastavení, "-" = automaticky, jinak jméno rozhraní
	IfaceDesc string   `json:"ifaceDesc"`           // popis adaptéru – záloha, kdyby Windows adaptér přejmenovalo
	Bookmarks []string `json:"bookmarks,omitempty"` // oblíbené složky na serveru
}

type Segment struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`  // exkluzivně
	Done  int64 `json:"done"` // bajtů hotovo od Start (zapsáno a potvrzeno)
}

type Item struct {
	ID           string    `json:"id"`
	ServerID     string    `json:"serverId"`
	Dir          Direction `json:"dir"`
	Remote       string    `json:"remote"` // cílová/zdrojová cesta na serveru
	Local        string    `json:"local"`  // cílová/zdrojová cesta lokálně
	Group        string    `json:"group,omitempty"`
	GroupID      string    `json:"groupId,omitempty"` // jedna stažená/nahraná složka = jedna skupina
	Size         int64     `json:"size"`
	Mtime        int64     `json:"mtime"` // mtime zdroje (unix) – detekce změny zdroje mezi navázáními
	Segments     []Segment `json:"segments"`
	Status       Status    `json:"status"`
	Error        string    `json:"error,omitempty"`
	Note         string    `json:"note,omitempty"`
	Attempts     int       `json:"attempts"`
	Restarts     int       `json:"restarts"` // kolikrát se začalo od nuly (hash nesedí / zdroj se změnil)
	Hash         string    `json:"hash,omitempty"`
	Verified     string    `json:"verified,omitempty"` // "ok" (SHA-256) | "md5" | "sample" (vzorky dat) | "skipped" | ""
	Existing     bool      `json:"existing,omitempty"` // cíl už existoval → navázat / ověřit místo stažení od nuly
	Adopted      int64     `json:"adopted,omitempty"`  // kolik bajtů se převzalo z existujícího souboru
	Outages      int       `json:"outages,omitempty"`  // kolikrát spojení vypadlo
	DownMs       int64     `json:"downMs,omitempty"`   // jak dlouho celkem nic neteklo (ms)
	Now          bool      `json:"now,omitempty"`      // „Spustit hned“ – mimo pořadí a limit souborů naráz
	OpenWhenDone bool      `json:"openWhenDone,omitempty"`
	Edit         bool      `json:"edit,omitempty"` // otevřeno v editoru: po dokončení hlídat změny a nahrávat zpět
	Created      time.Time `json:"created"`
	Finished     time.Time `json:"finished,omitempty"`
}

func (it *Item) DoneBytes() int64 {
	var n int64
	for _, s := range it.Segments {
		n += s.Done
	}
	return n
}

func (it *Item) TempLocal() string  { return it.Local + ".spojka-part" }
func (it *Item) TempRemote() string { return it.Remote + ".spojka-part" }

type Settings struct {
	MaxFiles          int    `json:"maxFiles"`          // souborů naráz
	ParallelFolders   bool   `json:"parallelFolders"`   // false = složky se stahují jedna po druhé
	Segments          int    `json:"segments"`          // segmentů (spojení) na soubor
	MinSegmentMB      int    `json:"minSegmentMB"`      // menší soubory se nedělí
	MaxConnsPerServer int    `json:"maxConnsPerServer"` // strop spojení na jeden server
	StallTimeoutSec   int    `json:"stallTimeoutSec"`   // žádná data tak dlouho = spojení je mrtvé
	KeepaliveSec      int    `json:"keepaliveSec"`      // jak často se ptát serveru "žiješ?"
	KeepaliveWaitSec  int    `json:"keepaliveWaitSec"`  // bez odpovědi (a bez dat) tak dlouho = mrtvé
	ConnectTimeoutSec int    `json:"connectTimeoutSec"` // připojení + přihlášení
	RetryMaxDelaySec  int    `json:"retryMaxDelaySec"`  // strop prodlevy mezi pokusy (1,2,4,8… s)
	Verify            bool   `json:"verify"`            // sha256 po dokončení
	AutoResume        bool   `json:"autoResume"`        // po spuštění pokračovat v rozdělaných
	Conflict          string `json:"conflict"`          // "resume" (navázat/ověřit) | "rename" | "overwrite" | "skip"
	// Mismatch: soubor v počítači nejde navázat (liší se od serveru / je větší):
	// "overwrite" = stáhnout znovu a po dokončení nahradit | "keep" = nechat a hlásit chybu |
	// "rename" = nechat a nový uložit vedle jako „název (1)“
	Mismatch    string `json:"mismatch"`
	MaxRetries  int    `json:"maxRetries"` // 0 = nekonečně
	DownloadDir string `json:"downloadDir"`
	LimitDownKB int    `json:"limitDownKB"` // KB/s, 0 = neomezeno (celkem za všechny přenosy)
	LimitUpKB   int    `json:"limitUpKB"`

	DataLimitMB     int    `json:"dataLimitMB"`     // 0 = vypnuto
	DataLimitPeriod string `json:"dataLimitPeriod"` // "day" | "month"
	DataLimitIface  string `json:"dataLimitIface"`  // "" = všechna rozhraní
	DataLimitAction string `json:"dataLimitAction"` // "warn" | "stop"

	CloseToTray bool `json:"closeToTray"` // zavření okna = schovat do lišty, přenosy běží dál
	Notify      bool `json:"notify"`      // notifikace Windows (hotovo / chyba / limit…)

	ScheduleOn bool        `json:"scheduleOn"`
	Schedule   []SchedRule `json:"schedule"`

	FallbackIface     string   `json:"fallbackIface"` // záložní rozhraní, když hlavní (Interface) nejde
	FallbackIfaceDesc string   `json:"fallbackIfaceDesc"`
	FallbackAfterSec  int      `json:"fallbackAfterSec"`
	LocalBookmarks    []string `json:"localBookmarks,omitempty"` // oblíbené složky v počítači
	Interface         string   `json:"interface"`                // "" = automaticky (podle Windows), jinak jméno rozhraní
	InterfaceDesc     string   `json:"interfaceDesc"`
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
			return
		}
	}
}

func (s *Settings) normalize() {
	d := DefaultSettings()
	clamp := func(v *int, lo, hi, def int) {
		if *v < lo || *v > hi {
			*v = def
		}
	}
	clamp(&s.MaxFiles, 1, 32, d.MaxFiles)
	clamp(&s.Segments, 1, 32, d.Segments)
	clamp(&s.MinSegmentMB, 1, 4096, d.MinSegmentMB)
	clamp(&s.MaxConnsPerServer, 1, 64, d.MaxConnsPerServer)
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
		s.Mismatch = "overwrite" // dosavadní chování – starým nastavením se nic nemění
	}
}

// ItemView = co dostane UI (snapshot + rychlost).
type ItemView struct {
	Item
	Done     int64   `json:"done"`
	Speed    float64 `json:"speed"` // B/s
	Active   int     `json:"active"`
	Total    int     `json:"total"`              // segmentů
	HashWait bool    `json:"hashWait,omitempty"` // čeká na kontrolu (běží kontrola jiného souboru)
	NextTry  int64   `json:"nextTry,omitempty"`  // unix ms
	Name     string  `json:"name"`
	ServerNm string  `json:"serverName"`
}
