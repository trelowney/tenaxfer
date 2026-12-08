package engine

// Cloud services through rclone (OneDrive, Dropbox, Box, pCloud):
// services that need a registered OAuth app. rclone (MIT, https://rclone.org) has its own registered apps
// and does the sign-in itself, so Tenaxfer needs none. rclone is downloaded on first use (a pinned version,
// checked by SHA-256) and runs locally as an SFTP server (`rclone serve sftp`, 127.0.0.1 only, random
// password, our own host key); Tenaxfer talks to it over SFTP. Nothing here is used by the other server types.
//
// The account settings (rclone's config section with the OAuth token) are the server's secret – encrypted
// like every password. rclone needs them in a config file: written when its server starts, read back while
// it runs (rclone renews tokens and saves them there) and deleted when it stops.

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

const rcloneVersion = "1.76.0"

// rcloneAuthAddr: where rclone receives the answer of the browser sign-in (fixed by rclone and the services)
const rcloneAuthAddr = "127.0.0.1:53682"

var (
	rcloneSignInMu sync.Mutex
	rcloneAuthWait = 15 * time.Second // a sign-in that just ended frees the port in a moment
)

func waitPortFree(ctx context.Context, addr string, d time.Duration) error {
	end := time.Now().Add(d)
	for {
		ln, err := net.Listen("tcp", addr)
		if err == nil {
			ln.Close()
			return nil
		}
		if time.Now().After(end) {
			return fatal(Errf("the browser sign-in needs port %s on this computer, but another program is using it – close it (e.g. another rclone) and try again", strings.TrimPrefix(addr, "127.0.0.1:")))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

type rcloneBuild struct{ zip, zipSHA, exe, exeSHA string }

// rcloneBuilds: the files of the pinned release (SHA-256 from its SHA256SUMS and of the unpacked program).
var rcloneBuilds = map[string]rcloneBuild{
	"windows/amd64": {"rclone-v1.76.0-windows-amd64.zip", "8b4fd2737ade4e70c057ef4a49deb7cffe94b0fb9d7587c189d149823f21a1dc",
		"rclone-v1.76.0-windows-amd64/rclone.exe", "acd80683e23151e93bbe0d6ffa74d26e542ec510332f630beecb9944f8d1a623"},
	"linux/amd64": {"rclone-v1.76.0-linux-amd64.zip", "b00f00b3266c3764413afe599d3ec316f6f43b3e0ea8a0bc1d186d2133e46df7",
		"rclone-v1.76.0-linux-amd64/rclone", "62e4d3e5432f2c685f1834b8bb342058ff0611c99d048aeb44bb8d8fd611527e"},
	// macOS: rclone's own Mac builds need macOS 26, Tenaxfer supports macOS 12 → the same release built from
	// its source with Go 1.26 (the last Go for macOS 12) by .github/workflows/tools.yml, which checks that the
	// build gives exactly these programs; they are downloaded from Tenaxfer's own pre-release (rcloneMacBase).
	"darwin/amd64": {"rclone-v1.76.0-macos12-amd64.zip", "8da0e0e400cce05533f6f72cca21311907f2fcfcc37c8f3d2ccd9acc3cf734da",
		"rclone", "a97e5c79a0c59e1561e796817f184f29cb31fb1f3a62b94692b4b4f7e2961f7b"},
	"darwin/arm64": {"rclone-v1.76.0-macos12-arm64.zip", "37a626a6f6253a6473348ccebd3d46fd189742f710667a292c5038cab5c42e53",
		"rclone", "e034cda26b3d8f60ce88d441bcedb45eb26cb517d70d0787def459500425dd11"},
}

var rcloneMacBase = "https://github.com/trelowney/tenaxfer/releases/download/tools-rclone-v1.76.0/"

// rcloneRemote: the name of the account in rclone's config – never a single letter: on Windows rclone takes
// "r:" for drive R:.
const rcloneRemote = "tenaxfer"

var rcloneDownloadBase = "https://github.com/rclone/rclone/releases/download/v" + rcloneVersion + "/"

// RcloneField: what the user fills in for a service (labels and hints are English UI texts, translated there).
type RcloneField struct {
	Key    string `json:"key"`              // rclone's option
	Label  string `json:"label"`            // shown name
	Secret bool   `json:"secret,omitempty"` // a password field in the form
	Keep   bool   `json:"keep,omitempty"`   // empty = the value from the previous sign-in (never one rclone hides)
}

// RcloneService: a cloud offered in the UI. Group: "popular" (the big ones), "browser" (more – sign-in in
// the browser), "login" (more – a name and password or a key, checked right after signing in).
type RcloneService struct {
	Backend string            `json:"backend"`
	Name    string            `json:"name"`
	Group   string            `json:"group"`
	Fields  []RcloneField     `json:"fields,omitempty"`
	Hint    string            `json:"hint,omitempty"`
	Fixed   map[string]string `json:"-"` // set without asking
}

func (r RcloneService) browser() bool { return r.Group != "login" }

var (
	fUser   = RcloneField{Key: "user", Label: "User"}
	fMail   = RcloneField{Key: "user", Label: "E-mail"}
	fAPIKey = RcloneField{Key: "api_key", Label: "API key", Secret: true}
)

// RcloneServices: the services offered (rclone backend name → shown name). Only ones whose set-up rclone
// finishes without further questions (checked by TestRcloneServicesSetUp).
var RcloneServices = []RcloneService{
	{Backend: "onedrive", Name: "OneDrive", Group: "popular"},
	{Backend: "dropbox", Name: "Dropbox", Group: "popular"},
	{Backend: "drive", Name: "Google Drive", Group: "popular", Fixed: map[string]string{"scope": "drive"},
		Fields: []RcloneField{{Key: "client_id", Label: "Client ID", Keep: true}, {Key: "client_secret", Label: "Client secret", Secret: true, Keep: true}},
		Hint:   "Google no longer lets rclone sign in with a shared app – create your own free one (about 10 minutes, no fee): {0}. Filled in once; empty = the one from the last sign-in."},
	{Backend: "box", Name: "Box", Group: "popular"},
	{Backend: "pcloud", Name: "pCloud", Group: "popular"},

	{Backend: "yandex", Name: "Yandex Disk", Group: "browser"},
	{Backend: "hidrive", Name: "HiDrive", Group: "browser"},
	{Backend: "putio", Name: "Put.io", Group: "browser"},
	{Backend: "premiumizeme", Name: "premiumize.me", Group: "browser"},

	{Backend: "koofr", Name: "Koofr", Group: "login", Fixed: map[string]string{"provider": "koofr"},
		Fields: []RcloneField{fMail, {Key: "password", Label: "App password", Secret: true}},
		Hint:   "Koofr: create an app password in Preferences → Password → App passwords."},
	{Backend: "mailru", Name: "Mail.ru Cloud", Group: "login",
		Fields: []RcloneField{fMail, {Key: "pass", Label: "App password", Secret: true}},
		Hint:   "Mail.ru: create an app password in the account security settings (Passwords for external applications)."},
	{Backend: "opendrive", Name: "OpenDrive", Group: "login",
		Fields: []RcloneField{{Key: "username", Label: "User"}, {Key: "password", Label: "Password", Secret: true}}},
	{Backend: "pikpak", Name: "PikPak", Group: "login",
		Fields: []RcloneField{fUser, {Key: "pass", Label: "Password", Secret: true}}},
	{Backend: "fichier", Name: "1Fichier", Group: "login", Fields: []RcloneField{fAPIKey},
		Hint: "1Fichier: the API key is in Parameters → API Key (premium accounts)."},
	{Backend: "pixeldrain", Name: "Pixeldrain", Group: "login", Fields: []RcloneField{fAPIKey},
		Hint: "Pixeldrain: the API key is in your account → API keys."},
	{Backend: "gofile", Name: "Gofile", Group: "login", Fields: []RcloneField{{Key: "access_token", Label: "API token", Secret: true}},
		Hint: "Gofile: the API token is on your profile page (premium accounts)."},
	{Backend: "internetarchive", Name: "Internet Archive", Group: "login",
		Fields: []RcloneField{{Key: "access_key_id", Label: "Access key"}, {Key: "secret_access_key", Label: "Secret key", Secret: true}},
		Hint:   "Internet Archive: the keys are at archive.org/account/s3.php."},
}

// Google Drive: rclone's shared Google sign-in is retired (2026) → the user's own Google app (README).
// Google Cloud Storage: not here – the S3 server type with an HMAC key (storage.googleapis.com) does it.

func rcloneService(backend string) (RcloneService, bool) {
	for _, r := range RcloneServices {
		if r.Backend == backend {
			return r, true
		}
	}
	return RcloneService{}, false
}

func rcloneServiceName(backend string) string {
	if r, ok := rcloneService(backend); ok {
		return r.Name
	}
	return backend
}

var rcloneBinMu sync.Mutex

// rcloneBin: the rclone program in <data>/tools – downloaded once, checked by SHA-256 every time (a damaged
// or replaced file is downloaded again). TENAXFER_RCLONE = use that one (tests, development).
func rcloneBin(ctx context.Context, dataDir string) (string, error) {
	if p := os.Getenv("TENAXFER_RCLONE"); p != "" {
		return p, nil
	}
	b, ok := rcloneBuilds[runtime.GOOS+"/"+runtime.GOARCH]
	if !ok {
		return "", Errf("rclone is not available for %s", runtime.GOOS+"/"+runtime.GOARCH)
	}
	rcloneBinMu.Lock()
	defer rcloneBinMu.Unlock()
	dst := filepath.Join(dataDir, "tools", "rclone-"+rcloneVersion+map[bool]string{true: ".exe"}[runtime.GOOS == "windows"])
	if x, err := os.ReadFile(dst); err == nil && sha256hex(x) == b.exeSHA {
		return dst, nil
	}
	logf("downloading rclone %s", rcloneVersion)
	u := rcloneDownloadBase + b.zip
	if runtime.GOOS == "darwin" {
		u = rcloneMacBase + b.zip
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	resp, err := (&http.Client{Timeout: 10 * time.Minute}).Do(req)
	if err != nil {
		return "", Errf("downloading rclone: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", Errf("downloading rclone: HTTP %s", resp.Status)
	}
	z, err := io.ReadAll(io.LimitReader(resp.Body, 128<<20))
	if err != nil {
		return "", Errf("downloading rclone: %w", err)
	}
	if sha256hex(z) != b.zipSHA {
		return "", fatal(Err("the downloaded rclone does not match its checksum – not used"))
	}
	zr, err := zip.NewReader(bytes.NewReader(z), int64(len(z)))
	if err != nil {
		return "", err
	}
	for _, f := range zr.File {
		if f.Name != b.exe {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return "", err
		}
		x, err := io.ReadAll(io.LimitReader(rc, 256<<20))
		rc.Close()
		if err != nil {
			return "", err
		}
		if sha256hex(x) != b.exeSHA {
			return "", fatal(Err("the downloaded rclone does not match its checksum – not used"))
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return "", err
		}
		tmp := dst + ".tmp"
		if err := writeFileSync(tmp, x); err != nil {
			return "", err
		}
		os.Chmod(tmp, 0o700)
		os.Remove(dst)
		if err := os.Rename(tmp, dst); err != nil {
			return "", err
		}
		return dst, nil
	}
	return "", Err("rclone is missing in the downloaded archive")
}

// --- account settings (the server's secret) ---

// rcloneParams: the server's secret = rclone's config section as JSON ({"type": "onedrive", "token": …}).
func rcloneParams(secret string) (map[string]string, error) {
	var p map[string]string
	if err := json.Unmarshal([]byte(secret), &p); err != nil || p["type"] == "" {
		return nil, fatal(Err("not signed in – open Servers…, pick the server and click Sign in"))
	}
	return p, nil
}

func rcloneConfText(p map[string]string) (string, error) {
	keys := make([]string, 0, len(p))
	for k, v := range p {
		if strings.ContainsAny(k+v, "\r\n") || strings.ContainsAny(k, "=[] ") || k == "" {
			return "", Err("invalid rclone settings")
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString("[" + rcloneRemote + "]\n")
	for _, k := range keys {
		b.WriteString(k + " = " + p[k] + "\n")
	}
	return b.String(), nil
}

// rcloneReadConf: our section of an rclone config file.
func rcloneReadConf(path string) (map[string]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	p := map[string]string{}
	in := false
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "[") {
			in = l == "["+rcloneRemote+"]"
			continue
		}
		if k, v, ok := strings.Cut(l, "="); in && ok {
			p[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	if p["type"] == "" {
		return nil, Err("rclone saved no settings")
	}
	return p, nil
}

// --- the local rclone SFTP server, one per server entry, shared by its connections ---

type rcloneServe struct {
	key     string
	id      string
	conf    string
	port    int
	pass    string
	hostKey ssh.PublicKey
	cmd     *exec.Cmd
	exited  chan struct{}
	refs    int
	idle    *time.Timer
	sec     Secrets
	saved   string // the secret as last stored
}

var (
	rcloneMu     sync.Mutex
	rcloneServes = map[string]*rcloneServe{}
	rcloneIdle   = 2 * time.Minute
	rcloneListen = regexp.MustCompile(`SFTP server listening on 127\.0\.0\.1:(\d+)`)
)

// rcloneHostKey: Tenaxfer's own host key for the local rclone server (created once) – the SFTP connection
// accepts only that key, so nothing asks the user to trust an "unknown server".
func rcloneHostKey(dir string) (string, ssh.PublicKey, error) {
	p := filepath.Join(dir, "hostkey")
	if b, err := os.ReadFile(p); err == nil {
		if k, err := ssh.ParsePrivateKey(b); err == nil {
			return p, k.PublicKey(), nil
		}
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", nil, err
	}
	blk, err := ssh.MarshalPrivateKey(priv, "tenaxfer rclone")
	if err != nil {
		return "", nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, err
	}
	if err := writeFileSync(p, pem.EncodeToMemory(blk)); err != nil {
		return "", nil, err
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return "", nil, err
	}
	return p, s.PublicKey(), nil
}

func rcloneAcquire(ctx context.Context, s Server, sec Secrets, dataDir string) (*rcloneServe, error) {
	secret, err := sec.Get(s.ID)
	if err != nil {
		return nil, err
	}
	params, err := rcloneParams(secret)
	if err != nil {
		return nil, err
	}
	if params["type"] != s.Backend { // the service was changed in the entry after signing in
		return nil, fatal(Err("not signed in – open Servers…, pick the server and click Sign in"))
	}
	// before the lock: the first use downloads rclone (other clouds' connections must not wait for that)
	bin, err := rcloneBin(ctx, dataDir)
	if err != nil {
		return nil, err
	}
	key := s.ID + "\x00" + sha256hex([]byte(secret))
	rcloneMu.Lock()
	defer rcloneMu.Unlock()
	if rs := rcloneServes[key]; rs != nil {
		select {
		case <-rs.exited: // died (killed, crashed) → start again
			delete(rcloneServes, key)
		default:
			rs.refs++
			if rs.idle != nil {
				rs.idle.Stop()
				rs.idle = nil
			}
			return rs, nil
		}
	}
	dir := filepath.Join(dataDir, "rclone")
	keyFile, pub, err := rcloneHostKey(dir)
	if err != nil {
		return nil, err
	}
	// one file per sign-in: after signing in again the old rclone (ending) must not touch the new one's file
	conf := filepath.Join(dir, SafeName(s.ID)+"-"+sha256hex([]byte(secret))[:12]+".conf")
	txt, err := rcloneConfText(params)
	if err != nil {
		return nil, err
	}
	// a file left by a crash may hold a token renewed since → keep the newer one
	if old, err := rcloneReadConf(conf); err == nil && old["type"] == params["type"] && old["token"] != params["token"] && old["token"] != "" {
		params = old
		if b, err := json.Marshal(old); err == nil {
			sec.Set(s.ID, string(b))
			secret = string(b)
		}
		txt, _ = rcloneConfText(params)
	}
	if err := writeFileSync(conf, []byte(txt)); err != nil {
		return nil, err
	}
	os.Chmod(conf, 0o600)
	pw := make([]byte, 24)
	rand.Read(pw)
	rs := &rcloneServe{key: key, id: s.ID, conf: conf, pass: hex.EncodeToString(pw), hostKey: pub, exited: make(chan struct{}), refs: 1, sec: sec, saved: secret}
	cmd := exec.Command(bin, "serve", "sftp", rcloneRemote+":", "--config", conf, "--addr", "127.0.0.1:0", "--key", keyFile,
		"--user", "tenaxfer", "--vfs-cache-mode", "off", "--dir-cache-time", "10s", "--log-level", "NOTICE", "--ask-password=false")
	cmd.Env = append(os.Environ(), "RCLONE_PASS="+rs.pass) // never on the command line (other programs can read that)
	hideProc(cmd)
	killWithParent(cmd)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, Errf("starting rclone: %w", err)
	}
	afterStart(cmd)
	rs.cmd = cmd
	ready := make(chan int, 1)
	var lastErr string
	var mu sync.Mutex
	go func() {
		sc := bufio.NewScanner(stderr)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			l := sc.Text()
			if m := rcloneListen.FindStringSubmatch(l); m != nil {
				p, _ := strconv.Atoi(m[1])
				select {
				case ready <- p:
				default:
				}
				continue
			}
			if strings.Contains(l, "ERROR") || strings.Contains(l, "Failed") || strings.Contains(l, "CRITICAL") {
				mu.Lock()
				lastErr = l
				mu.Unlock()
			}
			logf("rclone %s: %s", rcloneServiceName(params["type"]), l)
		}
	}()
	go func() {
		cmd.Wait()
		close(rs.exited)
		rs.saveBack()
	}()
	go rs.watchConf()
	select {
	case p := <-ready:
		rs.port = p
	case <-rs.exited:
		mu.Lock()
		defer mu.Unlock()
		return nil, rcloneErr(lastErr)
	case <-ctx.Done():
		cmd.Process.Kill()
		return nil, ctx.Err()
	case <-time.After(60 * time.Second):
		cmd.Process.Kill()
		return nil, Err("rclone did not start within 60 s")
	}
	rcloneServes[key] = rs
	return rs, nil
}

// rcloneErr: rclone's last error line → a message for the user.
func rcloneErr(l string) error {
	switch {
	case l == "":
		return Err("rclone ended without saying why (see the log)")
	case strings.Contains(l, "token") && (strings.Contains(l, "expired") || strings.Contains(l, "invalid_grant") || strings.Contains(l, "revoked")):
		return fatal(Err("the sign-in has expired – open Servers…, pick the server and click Sign in again"))
	}
	if i := strings.Index(l, ": "); i >= 0 && strings.HasPrefix(l, "20") {
		l = l[i+2:] // the date
	}
	return Errf("rclone: %s", l)
}

// watchConf: rclone renews the OAuth token while it runs and saves it to the config file – store it.
func (rs *rcloneServe) watchConf() {
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			rs.saveBack()
		case <-rs.exited:
			return
		}
	}
}

func (rs *rcloneServe) saveBack() {
	rcloneMu.Lock()
	defer rcloneMu.Unlock()
	ended := false
	select {
	case <-rs.exited:
		ended = true
	default:
	}
	if p, err := rcloneReadConf(rs.conf); err == nil {
		if b, err := json.Marshal(p); err == nil && string(b) != rs.saved && rs.sec.Set(rs.id, string(b)) == nil {
			rs.saved = string(b)
			logf("rclone %s: renewed sign-in saved", rcloneServiceName(p["type"]))
		}
	}
	if ended {
		os.Remove(rs.conf) // the token lives in the encrypted secrets, not in a plain file
	}
}

func (rs *rcloneServe) release() {
	rcloneMu.Lock()
	defer rcloneMu.Unlock()
	rs.refs--
	if rs.refs > 0 {
		return
	}
	rs.idle = time.AfterFunc(rcloneIdle, func() {
		rcloneMu.Lock()
		stop := rs.refs == 0 && rcloneServes[rs.key] == rs
		if stop {
			delete(rcloneServes, rs.key)
		}
		rcloneMu.Unlock()
		if stop {
			rs.stop()
		}
	})
}

func (rs *rcloneServe) stop() {
	if rs.cmd != nil && rs.cmd.Process != nil {
		rs.cmd.Process.Kill()
	}
	<-rs.exited
}

// rcloneStopDir: when the engine closes (Tenaxfer quits) – its rclone servers end too.
func rcloneStopDir(dataDir string) {
	dir := filepath.Join(dataDir, "rclone") + string(filepath.Separator)
	rcloneMu.Lock()
	all := []*rcloneServe{}
	for k, rs := range rcloneServes {
		if strings.HasPrefix(rs.conf, dir) {
			all = append(all, rs)
			delete(rcloneServes, k)
		}
	}
	rcloneMu.Unlock()
	for _, rs := range all {
		rs.stop()
	}
}

// rcloneKillServer: tests – the local rclone dies (like a crash); the next connection starts it again.
func rcloneKillServer(id string) bool {
	rcloneMu.Lock()
	defer rcloneMu.Unlock()
	for _, rs := range rcloneServes {
		if rs.id == id {
			rs.cmd.Process.Kill()
			return true
		}
	}
	return false
}

func dialRclone(ctx context.Context, s Server, sec Secrets, hk *hostKeys, tm timeouts) (*Conn, error) {
	if _, err := sec.Get(s.ID); errors.Is(err, ErrLocked) {
		return nil, err
	}
	rs, err := rcloneAcquire(ctx, s, sec, filepath.Dir(hk.path))
	if err != nil {
		if ctx.Err() == nil {
			logf("rclone %s: %v", s.Name, err)
		}
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			rs.release()
		}
	}()
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(rs.port))
	// a connection inside this PC: no network interface choice (rclone itself goes out the normal way), and
	// the cloud's failures must not switch the interface fallback; the data counts for the interface rclone uses
	tm.iface, tm.ifaceDesc, tm.result = "", "", nil
	if u := tm.usage; u != nil {
		tm.usage = func(string) *ifCounter { return u(defaultIface()) }
	}
	k := &sockets{tm: tm, tr: &traffic{}}
	label := rcloneServiceName(s.Backend)
	raw, err := k.dial(ctx, label, address, true)
	if err != nil {
		return nil, err
	}
	raw.SetDeadline(time.Now().Add(tm.dial + 10*time.Second))
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	sc, chans, reqs, err := ssh.NewClientConn(raw, address, &ssh.ClientConfig{
		User: "tenaxfer", Auth: []ssh.AuthMethod{ssh.Password(rs.pass)}, HostKeyCallback: ssh.FixedHostKey(rs.hostKey), Timeout: tm.dial,
	})
	stop()
	if err != nil {
		raw.Close()
		return nil, Errf("connecting to rclone: %w", err)
	}
	raw.SetDeadline(time.Time{})
	cl := ssh.NewClient(sc, chans, reqs)
	// writes strictly in order: rclone without a local cache cannot write out of order
	sf, err := sftp.NewClient(cl, sftp.UseConcurrentReads(true), sftp.UseConcurrentWrites(false))
	if err != nil {
		cl.Close()
		return nil, err
	}
	logf("connected %s (rclone %s)", label, rcloneVersion)
	c := newConn(s, label, tm, k)
	c.ssh = cl
	c.FS = &rcloneFS{sftpFS: sftpFS{sf}, ssh: cl, rs: rs}
	c.ping = func() error {
		_, _, err := cl.SendRequest("keepalive@openssh.com", true, nil)
		return err
	}
	go c.keepalive()
	ok = true
	return c, nil
}

// rcloneFS: SFTP to the local rclone; what the cloud cannot do is switched off in Caps.
type rcloneFS struct {
	sftpFS
	ssh  *ssh.Client
	rs   *rcloneServe
	once sync.Once
}

func (f *rcloneFS) Caps() Caps                                 { return protoCaps("rclone") }
func (f *rcloneFS) Chmod(string, os.FileMode) error            { return ErrUnsupported }
func (f *rcloneFS) Truncate(string, int64) error               { return ErrUnsupported }
func (f *rcloneFS) Chtimes(string, time.Time, time.Time) error { return nil }
func (f *rcloneFS) FreeSpace(string) (int64, error)            { return 0, ErrUnsupported }

func (f *rcloneFS) Close() error {
	err := f.sftpFS.Close()
	f.once.Do(f.rs.release)
	return err
}

// rcloneEscape: rclone's SFTP server splits a command's arguments at spaces and unescapes backslashes
// (quotes are not understood).
func rcloneEscape(p string) string {
	var b strings.Builder
	for _, r := range p {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-", r)) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Hash: the hash the cloud keeps for the file (MD5 or SHA-1, depending on the service) – the service
// computed it from what it stored, so it is a real check of the transfer.
func (f *rcloneFS) Hash(p string) (string, string, error) {
	for _, h := range []struct{ cmd, kind string }{{"md5sum", "md5"}, {"sha1sum", "sha1"}} {
		ss, err := f.ssh.NewSession()
		if err != nil {
			return "", "", err
		}
		out, err := ss.CombinedOutput(h.cmd + " " + rcloneEscape(p))
		ss.Close()
		if err != nil {
			if strings.Contains(string(out), "not supported") {
				continue
			}
			return "", "", Errf("hash of %s: %s", p, strings.TrimSpace(string(out)))
		}
		if sum := parseHash(string(out), h.kind, false); sum != "" {
			return h.kind, sum, nil
		}
	}
	return "", "", ErrUnsupported
}

// --- sign-in ---

// RcloneSignIn: rclone opens the service's sign-in page in the browser and waits until the user allows
// access; returns the account settings (the server's secret). extra = more settings (e.g. project_number).
// check: list the top folder right after (rclone stores a name and password without trying them).
func RcloneSignIn(ctx context.Context, dataDir, backend string, extra map[string]string, check bool) (string, error) {
	svc, ok := rcloneService(backend)
	if !ok {
		return "", Errf("unknown service %q", backend)
	}
	if svc.browser() {
		// rclone waits for the browser's answer on one fixed port: one sign-in at a time, and a port that
		// another program holds gets a clear message instead of rclone's "address already in use"
		rcloneSignInMu.Lock()
		defer rcloneSignInMu.Unlock()
		if err := waitPortFree(ctx, rcloneAuthAddr, rcloneAuthWait); err != nil {
			return "", err
		}
	}
	bin, err := rcloneBin(ctx, dataDir)
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(filepath.Join(dataDir), "rclone-signin-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir) // holds the new token until it is in the secrets
	conf := filepath.Join(dir, "rclone.conf")
	// questions: rclone takes the defaults; --obscure: passwords typed in plain are stored the way rclone reads them
	args := []string{"config", "create", rcloneRemote, backend, "--config", conf, "--obscure", "--ask-password=false"}
	keys := make([]string, 0, len(extra))
	for k := range extra {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if v := strings.TrimSpace(extra[k]); v != "" {
			args = append(args, k+"="+v)
		}
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(cctx, bin, args...)
	hideProc(cmd)
	killWithParent(cmd)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if cctx.Err() != nil {
		return "", Err("the sign-in was not finished within 10 minutes")
	}
	// non-interactive mode answers with JSON when it needs another answer it cannot pick by default
	var q struct {
		State  string
		Option *struct{ Name, Help string }
		Error  string
	}
	if s := bytes.TrimSpace(out.Bytes()); bytes.HasPrefix(s, []byte("{")) && json.Unmarshal(s, &q) == nil && (q.State != "" || q.Error != "") {
		if q.Error != "" {
			return "", Errf("rclone: %s", q.Error)
		}
		name := ""
		if q.Option != nil {
			name = q.Option.Name
		}
		return "", Errf("rclone needs another setting (%s) – this service cannot be set up here yet", name)
	}
	if err != nil {
		return "", rcloneErr(lastLine(out.String()))
	}
	p, err := rcloneReadConf(conf)
	if err != nil {
		return "", rcloneErr(lastLine(out.String()))
	}
	if check {
		cmd := exec.CommandContext(cctx, bin, "lsf", rcloneRemote+":", "--max-depth", "1", "--config", conf, "--low-level-retries", "2", "--retries", "1", "--ask-password=false")
		hideProc(cmd)
		killWithParent(cmd)
		var cout bytes.Buffer
		cmd.Stdout, cmd.Stderr = io.Discard, &cout
		if err := cmd.Run(); err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "", rcloneErr(rcloneErrLine(cout.String()))
		}
	}
	b, err := json.Marshal(p)
	return string(b), err
}

func lastLine(s string) string {
	l := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(l[len(l)-1])
}

// RcloneSignIn: signs a saved cloud entry in (again) and stores the sign-in as its secret. vals: what the
// service asks for (its Fields); a Keep field left empty = its value from the previous sign-in.
func (e *Engine) RcloneSignIn(id string, vals map[string]string) error {
	s, ok := e.server(id)
	if !ok || s.Proto != "rclone" {
		return Err("unknown server")
	}
	svc, ok := rcloneService(s.Backend)
	if !ok {
		return Err("pick the cloud service")
	}
	var prev map[string]string
	if old, err := e.secrets.Get(id); err == nil {
		if p, err := rcloneParams(old); err == nil && p["type"] == s.Backend {
			prev = p
		}
	}
	extra := map[string]string{}
	for _, f := range svc.Fields {
		v := strings.TrimSpace(vals[f.Key])
		if v == "" && f.Keep {
			v = prev[f.Key]
		}
		if v == "" {
			if s.Backend == "drive" {
				return fatal(Err("Google Drive needs your own Google app – fill in its client ID and client secret (see the guide)"))
			}
			return fatal(Errf("fill in: %s", T(f.Label)))
		}
		extra[f.Key] = v
	}
	for k, v := range svc.Fixed {
		extra[k] = v
	}
	for k, v := range rcloneSignInExtra {
		extra[k] = v
	}
	ctx, cancel := context.WithCancel(e.ctx)
	e.mu.Lock()
	if e.signInCancel != nil {
		e.signInCancel()
	}
	e.signInCancel = cancel
	e.mu.Unlock()
	defer cancel()
	secret, err := RcloneSignIn(ctx, e.p.dir, s.Backend, extra, !svc.browser())
	if err != nil {
		return err
	}
	if err := e.secrets.Set(id, secret); err != nil {
		return err
	}
	e.pool.dropServer(id) // old connections still use the previous sign-in (often the expired one)
	e.dropBrowse(id)
	logf("%s: signed in", s.Name)
	return nil
}

// rcloneSignInExtra: tests – the fake sign-in pages of the service.
var rcloneSignInExtra map[string]string

// RcloneSignedIn: the entry has a sign-in for its service.
func (e *Engine) RcloneSignedIn(id string) bool {
	s, ok := e.server(id)
	if !ok || s.Proto != "rclone" {
		return false
	}
	sec, err := e.secrets.Get(id)
	if err != nil {
		return false
	}
	p, err := rcloneParams(sec)
	if err != nil || p["type"] != s.Backend {
		return false
	}
	svc, _ := rcloneService(s.Backend)
	if svc.browser() {
		return p["token"] != ""
	}
	for _, f := range svc.Fields { // a name and password / a key: all of them stored
		if p[f.Key] == "" {
			return false
		}
	}
	return true
}

// RcloneCancelSignIn: the user closed the dialog before allowing access in the browser.
func (e *Engine) RcloneCancelSignIn() {
	e.mu.Lock()
	if e.signInCancel != nil {
		e.signInCancel()
		e.signInCancel = nil
	}
	e.mu.Unlock()
}

func sha256hex(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// defaultIface: the interface of the default route (where rclone's traffic goes); no packet is sent.
func defaultIface() string {
	c, err := net.Dial("udp", "1.1.1.1:53")
	if err != nil {
		return ""
	}
	defer c.Close()
	return ifaceOfLocal(c.LocalAddr())
}

// rcloneErrLine: the first ERROR / Failed line rclone printed (the cause; later lines repeat it).
func rcloneErrLine(out string) string {
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "ERROR") || strings.Contains(l, "Failed") || strings.Contains(l, "CRITICAL") {
			return strings.TrimSpace(l)
		}
	}
	return lastLine(out)
}
