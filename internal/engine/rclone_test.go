package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// rcloneEnv: an engine with a cloud entry served by a real rclone (TENAXFER_RCLONE) over its in-memory
// backend – the same path as OneDrive & co., only the storage behind rclone differs.
func rcloneEnv(t *testing.T) (*env, *Engine, Server) { return rcloneEnvB(t, "memory", settings(4, 2)) }

func rcloneEnvB(t *testing.T, backend string, st Settings) (*env, *Engine, Server) {
	t.Helper()
	needRclone(t)
	old := RcloneServices
	RcloneServices = append(append(RcloneServices[:0:0], old...), RcloneServices[0])
	RcloneServices[len(RcloneServices)-1].Backend, RcloneServices[len(RcloneServices)-1].Name = backend, "Memory"
	t.Cleanup(func() { RcloneServices = old })
	ev := newEnv(t)
	e := ev.engine(st)
	t.Cleanup(e.Close)
	sv, err := e.SaveServer(Server{Proto: "rclone", Backend: backend}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if sv.Name != "Memory" || sv.Host != "Memory" {
		t.Fatalf("entry %+v", sv)
	}
	return ev, e, sv
}

func TestRcloneNotSignedIn(t *testing.T) {
	_, e, sv := rcloneEnv(t)
	if _, err := e.ListDir(sv.ID, "/"); err == nil || !strings.Contains(err.Error(), "Sign in") {
		t.Fatalf("want a sign-in hint, got %v", err)
	}
}

func TestRcloneTransfers(t *testing.T) {
	ev, e, sv := rcloneEnv(t)
	if err := ev.sec.Set(sv.ID, `{"type":"memory"}`); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(ev.ldir, "velký soubor+%.bin")
	data := randFile(t, src, 30<<20+7)
	small := filepath.Join(ev.ldir, "malý 'x'.txt")
	os.WriteFile(small, []byte("ahoj\n"), 0o644)
	if _, err := e.EnqueueUpload(sv.ID, []string{src, small}, "/up dir"); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e, 120*time.Second)
	for i := range 2 {
		if v := item(e, i); v.Verified != "md5" {
			t.Fatalf("upload %s: verified=%q", v.Name, v.Verified)
		}
	}
	e.ClearDone()
	if err := e.Rename(sv.ID, "/up dir", "/moved"); err != nil {
		t.Fatal(err)
	}
	l, err := e.ListDir(sv.ID, "/moved")
	if err != nil || len(l) != 2 {
		t.Fatalf("list: %v %+v", err, l)
	}
	// the local rclone dies (crash, killed in Task Manager) → the next connection starts it again
	if !rcloneKillServer(sv.ID) {
		t.Fatal("no rclone running")
	}
	time.Sleep(300 * time.Millisecond)
	// the in-memory storage died with the killed rclone, a new one started: the files are gone (a real cloud
	// keeps them) – a clear error, no hang
	out := filepath.Join(ev.ldir, "back")
	if _, err := e.EnqueueDownload(sv.ID, []string{"/moved/velký soubor+%.bin"}, out, false); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("download from the emptied storage: %v", err)
	}
	// again, now with data
	if _, err := e.EnqueueUpload(sv.ID, []string{src}, "/again"); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e, 120*time.Second)
	e.ClearDone()
	if _, err := e.EnqueueDownload(sv.ID, []string{"/again/velký soubor+%.bin"}, out, false); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e, 120*time.Second)
	checkFile(t, filepath.Join(out, "velký soubor+%.bin"), data)
	n := int64(0)
	if err := e.DeleteCount(sv.ID, []string{"/again"}, func(c int64) { n = c }); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("deleted %d", n)
	}
}

// rclone renews OAuth tokens in its config file while it runs → Tenaxfer stores them in its secrets and
// removes the plain file when rclone ends.
func TestRcloneSavesRenewedToken(t *testing.T) {
	ev, e, sv := rcloneEnv(t)
	ev.sec.Set(sv.ID, `{"type":"memory","token":"old"}`)
	if _, err := e.ListDir(sv.ID, "/"); err != nil {
		t.Fatal(err)
	}
	confs, _ := filepath.Glob(filepath.Join(ev.state, "rclone", sv.ID+"-*.conf"))
	if len(confs) != 1 {
		t.Fatalf("conf files %v", confs)
	}
	conf := confs[0]
	b, err := os.ReadFile(conf)
	if err != nil || !strings.Contains(string(b), "token = old") {
		t.Fatalf("conf: %v %q", err, b)
	}
	os.WriteFile(conf, []byte(strings.Replace(string(b), "token = old", "token = new", 1)), 0o600)
	rcloneKillServer(sv.ID)
	waitFor(t, 10*time.Second, "token saved", func() bool {
		s, _ := ev.sec.Get(sv.ID)
		var p map[string]string
		json.Unmarshal([]byte(s), &p)
		return p["token"] == "new"
	})
	waitFor(t, 10*time.Second, "conf removed", func() bool { _, err := os.Stat(conf); return os.IsNotExist(err) })
}

func TestRcloneEscape(t *testing.T) {
	if g := rcloneEscape("/a b/c'd\\e+%ž.txt"); g != `/a\ b/c\'d\\e\+\%\ž.txt` {
		t.Fatal(g)
	}
	if _, err := rcloneConfText(map[string]string{"type": "x", "token": "a\nb"}); err == nil {
		t.Fatal("newline accepted")
	}
}

// The local rclone dies in the middle of a download and of an upload (crash, killed in Task Manager):
// a new one starts, the download continues where it was, the upload starts again – both end verified.
func TestRcloneKilledMidTransfer(t *testing.T) {
	st := settings(4, 1)
	st.LimitDownKB, st.LimitUpKB = 20<<10, 20<<10 // 20 MB/s: time to kill it mid-way
	ev, e, sv := rcloneEnvB(t, "alias", st)
	cloud := filepath.Join(t.TempDir(), "cloud")
	os.MkdirAll(filepath.Join(cloud, "in"), 0o755)
	b, _ := json.Marshal(map[string]string{"type": "alias", "remote": cloud})
	ev.sec.Set(sv.ID, string(b))
	data := randFile(t, filepath.Join(cloud, "in", "big file.bin"), 120<<20)
	kills := 0
	killAt := func(what string) {
		waitFor(t, 60*time.Second, what+" under way", func() bool {
			v := item(e, 0)
			return v.Done > 30<<20 || v.Status == StDone || v.Status == StError
		})
		if v := item(e, 0); v.Status == StDone || v.Status == StError {
			t.Fatalf("%s ended before the kill: %s %s", what, v.Status, v.Error)
		}
		if rcloneKillServer(sv.ID) {
			kills++
		}
	}
	out := filepath.Join(ev.ldir, "back")
	if _, err := e.EnqueueDownload(sv.ID, []string{"/in/big file.bin"}, out, false); err != nil {
		t.Fatal(err)
	}
	killAt("download")
	waitDone(t, e, 120*time.Second)
	if v := item(e, 0); v.Verified != "md5" {
		t.Fatalf("download verified=%q", v.Verified)
	}
	checkFile(t, filepath.Join(out, "big file.bin"), data)
	e.ClearDone()
	if _, err := e.EnqueueUpload(sv.ID, []string{filepath.Join(out, "big file.bin")}, "/up"); err != nil {
		t.Fatal(err)
	}
	killAt("upload")
	waitDone(t, e, 180*time.Second)
	if v := item(e, 0); v.Verified != "md5" {
		t.Fatalf("upload verified=%q", v.Verified)
	}
	checkFile(t, filepath.Join(cloud, "up", "big file.bin"), data)
	if kills != 2 {
		t.Fatalf("kills %d", kills)
	}
	left, _ := filepath.Glob(filepath.Join(cloud, "up", "*"))
	if len(left) != 1 {
		t.Fatalf("leftovers in the cloud: %v", left)
	}
}

var rcloneDLOnce sync.Once

// needRclone: TENAXFER_RCLONE = a ready rclone; TENAXFER_RCLONE_DL = a folder to download the pinned one to,
// the way the app does it (CI – checks the download and the checksums too); neither → skip.
func needRclone(t *testing.T) {
	t.Helper()
	if dl := os.Getenv("TENAXFER_RCLONE_DL"); dl != "" && os.Getenv("TENAXFER_RCLONE") == "" {
		var err error
		rcloneDLOnce.Do(func() {
			var bin string
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			if bin, err = rcloneBin(ctx, dl); err == nil {
				os.Setenv("TENAXFER_RCLONE", bin)
			}
		})
		if err != nil {
			t.Fatalf("downloading rclone: %v", err)
		}
	}
	if os.Getenv("TENAXFER_RCLONE") == "" {
		t.Skip("TENAXFER_RCLONE / TENAXFER_RCLONE_DL not set")
	}
}

// The pinned rclone is downloaded once and checked; a damaged copy is replaced, a wrong download refused.
func TestRcloneDownload(t *testing.T) {
	if os.Getenv("TENAXFER_RCLONE_DL") == "" {
		t.Skip("TENAXFER_RCLONE_DL not set")
	}
	t.Setenv("TENAXFER_RCLONE", "")
	dir := t.TempDir()
	ctx := context.Background()
	bin, err := rcloneBin(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(bin, []byte("damaged"), 0o700)
	if bin2, err := rcloneBin(ctx, dir); err != nil || bin2 != bin {
		t.Fatalf("redownload: %v", err)
	}
	if b, _ := os.ReadFile(bin); sha256hex(b) != rcloneBuilds[runtime.GOOS+"/"+runtime.GOARCH].exeSHA {
		t.Fatal("damaged copy kept")
	}
	old, oldMac := rcloneDownloadBase, rcloneMacBase
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("PK not rclone")) }))
	defer fake.Close()
	rcloneDownloadBase, rcloneMacBase = fake.URL+"/", fake.URL+"/" // a replaced / corrupted download
	defer func() { rcloneDownloadBase, rcloneMacBase = old, oldMac }()
	os.Remove(bin)
	if _, err := rcloneBin(ctx, dir); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("a wrong file accepted: %v", err)
	}
}

// A network interface chosen for the server (or in Settings) does not apply: the connection to rclone stays
// inside this PC – bound to e.g. Ethernet it would fail.
func TestRcloneIgnoresInterface(t *testing.T) {
	ev, e, sv := rcloneEnv(t)
	ev.sec.Set(sv.ID, `{"type":"memory"}`)
	var name string
	for _, n := range listIfaces() {
		if n.Name != "lo" && !strings.HasPrefix(n.Name, "Loopback") && len(n.Addrs) > 0 {
			name = n.Name
			break
		}
	}
	if name == "" {
		t.Skip("no network interface besides loopback")
	}
	sv.Interface = name
	if _, err := e.SaveServer(sv, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ListDir(sv.ID, "/"); err != nil {
		t.Fatalf("with interface %s: %v", name, err)
	}
}

// No plain copy of the sign-in stays on disk after rclone ends – also when the token was not renewed; signing
// in again while the old rclone still runs: the old one ending leaves the new one's file alone.
func TestRcloneConfLifecycle(t *testing.T) {
	old := rcloneIdle
	rcloneIdle = 3 * time.Second // long enough that the old rclone still runs when the new one starts (slow Windows runners)
	defer func() { rcloneIdle = old }()
	ev, e, sv := rcloneEnv(t)
	ev.sec.Set(sv.ID, `{"type":"memory","token":"one"}`)
	if _, err := e.ListDir(sv.ID, "/"); err != nil {
		t.Fatal(err)
	}
	confs := func() []string { l, _ := filepath.Glob(filepath.Join(ev.state, "rclone", "*.conf")); return l }
	if len(confs()) != 1 {
		t.Fatalf("running: %v", confs())
	}
	// a new sign-in while the first rclone runs
	ev.sec.Set(sv.ID, `{"type":"memory","token":"two"}`)
	e.pool.dropServer(sv.ID)
	e.Disconnect(sv.ID) // as RcloneSignIn does; the old rclone waits rcloneIdle before it ends
	if _, err := e.ListDir(sv.ID, "/"); err != nil {
		t.Fatal(err)
	}
	// both run (the old one until its connections end), each with its own file
	l := confs()
	if len(l) != 2 {
		t.Fatalf("two sign-ins: %v", l)
	}
	n := 0
	for _, f := range l {
		if strings.Contains(string(must(os.ReadFile(f))), "token = two") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("the new sign-in's file: %d", n)
	}
	waitFor(t, 20*time.Second, "the old rclone ends, its file goes", func() bool {
		l := confs()
		return len(l) == 1 && strings.Contains(string(must(os.ReadFile(l[0]))), "token = two")
	})
	// Tenaxfer quits → both end: nothing left, the stored sign-in unchanged
	e.Close()
	waitFor(t, 10*time.Second, "no conf left", func() bool { return len(confs()) == 0 })
	if s, _ := ev.sec.Get(sv.ID); !strings.Contains(s, `"two"`) {
		t.Fatalf("stored %s", s)
	}
}

func must(b []byte, _ error) []byte { return b }
