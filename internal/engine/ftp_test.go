package engine

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"log/slog"
	"math/big"
	mrand "math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	ftpserver "github.com/fclairamb/ftpserverlib"
	"github.com/spf13/afero"
)

type ftpDriver struct {
	root    string
	tls     *tls.Config
	set     *ftpserver.Settings
	pass    string
	clients chan struct{}
}

func (d *ftpDriver) GetSettings() (*ftpserver.Settings, error) { return d.set, nil }
func (d *ftpDriver) ClientConnected(ftpserver.ClientContext) (string, error) {
	return "test", nil
}
func (d *ftpDriver) ClientDisconnected(ftpserver.ClientContext) {}
func (d *ftpDriver) AuthUser(_ ftpserver.ClientContext, u, p string) (ftpserver.ClientDriver, error) {
	if u != "u" || p != d.pass {
		return nil, errors.New("bad login")
	}
	return afero.NewBasePathFs(afero.NewOsFs(), d.root), nil
}
func (d *ftpDriver) GetTLSConfig() (*tls.Config, error) { return d.tls, nil }

func selfSigned(t *testing.T) tls.Certificate {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "127.0.0.1"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// freeRange: n contiguous free ports.
func freeRange(t *testing.T, n int) int {
	for try := 0; try < 50; try++ {
		// random, not the clock: on Windows the clock may not move between tries → 50× the same (taken) range
		base := 41000 + mrand.IntN(15000)
		var ls []net.Listener
		ok := true
		for i := 0; i < n; i++ {
			l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(base+i))
			if err != nil {
				ok = false
				break
			}
			ls = append(ls, l)
		}
		for _, l := range ls {
			l.Close()
		}
		if ok {
			return base
		}
	}
	t.Fatal("no free ports")
	return 0
}

type ftpEnv struct {
	*protoEnv
	data []*proxy // proxies for data connections (passive ports)
	drv  *ftpDriver
}

func (fe *ftpEnv) all() []*proxy { return append([]*proxy{fe.px}, fe.data...) }

func newFTPEnv(t *testing.T, proto string, hash bool) *ftpEnv {
	ev := newEnv(t)
	const nData = 12
	base := freeRange(t, nData)
	drv := &ftpDriver{root: ev.rdir, pass: "secret", set: &ftpserver.Settings{ListenAddr: "127.0.0.1:0", PublicHost: "127.0.0.1",
		PassiveTransferPortRange: ftpserver.PortRange{Start: base, End: base + nData - 1}, EnableHASH: hash, IdleTimeout: 60}}
	if proto != "ftp" {
		drv.tls = &tls.Config{Certificates: []tls.Certificate{selfSigned(t)}}
		if proto == "ftpsi" {
			drv.set.TLSRequired = ftpserver.ImplicitEncryption
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if proto == "ftpsi" { // implicit TLS: the library will not wrap its own listener
		drv.set.Listener = tls.NewListener(ln, drv.tls)
	} else {
		drv.set.Listener = ln
	}
	srv := ftpserver.NewFtpServer(drv)
	srv.Logger = slog.New(slog.DiscardHandler)
	go srv.ListenAndServe()
	t.Cleanup(func() { srv.Stop() })
	ev.px = startProxy(t, ln.Addr().String())
	fe := &ftpEnv{protoEnv: &protoEnv{env: ev, root: "/"}, drv: drv}
	m := map[string]string{}
	for i := 0; i < nData; i++ {
		a := "127.0.0.1:" + strconv.Itoa(base+i)
		px := startProxy(t, a)
		fe.data = append(fe.data, px)
		m[a] = "127.0.0.1:" + strconv.Itoa(px.port())
	}
	ftpDataAddr = func(a string) string {
		if r, ok := m[a]; ok {
			return r
		}
		return a
	}
	t.Cleanup(func() { ftpDataAddr = nil })
	ev.sv = Server{Name: "ftp", Proto: proto, Host: "127.0.0.1", Port: ev.px.port(), User: "u"}
	return fe
}

func (fe *ftpEnv) rate(n int64) {
	for _, p := range fe.all() {
		p.rate.Store(n)
	}
}

// chaosAll: like chaos, but over the control and all data connections.
func chaosAll(ps []*proxy, stop chan struct{}) {
	for i := 0; ; i++ {
		select {
		case <-stop:
			for _, p := range ps {
				p.hole.Store(false)
			}
			return
		case <-time.After(700 * time.Millisecond):
		}
		if i%2 == 0 {
			for _, p := range ps {
				p.killAll()
			}
		} else {
			for _, p := range ps {
				p.hole.Store(true)
			}
			select {
			case <-stop:
			case <-time.After(2500 * time.Millisecond):
			}
			for _, p := range ps {
				p.hole.Store(false)
			}
		}
	}
}

func fromSrv(ps []*proxy) int64 {
	var n int64
	for _, p := range ps {
		n += p.fromSrv.Load()
	}
	return n
}

func TestFTPBrowse(t *testing.T) {
	for _, proto := range []string{"ftp", "ftps", "ftpsi"} {
		t.Run(proto, func(t *testing.T) {
			fe := newFTPEnv(t, proto, false)
			e := fe.engine(settings(1, 1))
			defer e.Close()
			if proto != "ftp" { // own certificate → fingerprint prompt like for SSH
				if _, err := e.ListDir(fe.sv.ID, "/"); err == nil {
					t.Fatal("expected a certificate prompt")
				}
				hp := e.PendingHostKey(fe.sv.ID)
				if hp == nil || !hp.Cert || e.AcceptHost(fe.sv.ID, hp.Fingerprint) != nil {
					t.Fatalf("cannot confirm the certificate: %+v", hp)
				}
			}
			os.MkdirAll(filepath.Join(fe.rdir, "a", "b"), 0o755)
			os.WriteFile(filepath.Join(fe.rdir, "a", "x.txt"), []byte("data"), 0o644)
			l, err := e.ListDir(fe.sv.ID, "/a")
			if err != nil {
				t.Fatal(err)
			}
			if len(l) != 2 || !l[0].IsDir || l[0].Name != "b" || l[1].Name != "x.txt" || l[1].Size != 4 {
				t.Fatalf("list: %+v", l)
			}
			if err := e.Mkdir(fe.sv.ID, "/a/nova"); err != nil {
				t.Fatal(err)
			}
			if err := e.Rename(fe.sv.ID, "/a/x.txt", "/a/y.txt"); err != nil {
				t.Fatal(err)
			}
			if err := e.Rename(fe.sv.ID, "/a/y.txt", "/a/b"); err == nil {
				t.Fatal("renaming onto an existing name should have failed")
			}
			if err := e.Delete(fe.sv.ID, []string{"/a/b", "/a/y.txt"}); err != nil {
				t.Fatal(err)
			}
			l, _ = e.ListDir(fe.sv.ID, "/a")
			if len(l) != 1 || l[0].Name != "nova" {
				t.Fatalf("after changes: %+v", l)
			}
			pw := "wrong"
			bad := fe.sv
			bad.ID = ""
			bad, _ = e.SaveServer(bad, &pw)
			if _, err := e.ListDir(bad.ID, "/"); err == nil || !IsFatal(err) {
				t.Fatalf("wrong password: %v", err)
			}
		})
	}
}

func testFTPDownload(t *testing.T, proto string, hash bool, want string) {
	fe := newFTPEnv(t, proto, hash)
	data := randFile(t, filepath.Join(fe.rdir, "film.mkv"), 48<<20)
	e := fe.engine(settings(4, 1))
	defer e.Close()
	if proto != "ftp" {
		e.ListDir(fe.sv.ID, "/")
		hp := e.PendingHostKey(fe.sv.ID)
		if hp == nil || e.AcceptHost(fe.sv.ID, hp.Fingerprint) != nil {
			t.Fatal("certificate")
		}
	}
	fe.rate(12 << 20)
	if _, err := e.EnqueueDownload(fe.sv.ID, []string{fe.rp("film.mkv")}, fe.ldir, false); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	go chaosAll(fe.all(), stop)
	waitDone(t, e, 120*time.Second)
	close(stop)
	checkFile(t, filepath.Join(fe.ldir, "film.mkv"), data)
	v := item(e, 0)
	if v.Attempts == 0 {
		t.Fatal("chaos did nothing – the test did not exercise resuming")
	}
	if v.Verified != want {
		t.Fatalf("verified=%q, want %q", v.Verified, want)
	}
	t.Logf("%s: reconnects %d, from the server %d MB (file 48 MB)", proto, v.Attempts, fromSrv(fe.all())>>20)
}

func TestFTPDownloadChaosHash(t *testing.T)    { testFTPDownload(t, "ftp", true, "ok") }
func TestFTPDownloadChaosSamples(t *testing.T) { testFTPDownload(t, "ftp", false, "sample") }
func TestFTPSDownloadChaos(t *testing.T)       { testFTPDownload(t, "ftps", true, "ok") }

func TestFTPUploadResumesAfterKills(t *testing.T) {
	fe := newFTPEnv(t, "ftp", true)
	src := filepath.Join(fe.ldir, "backup.bin")
	data := randFile(t, src, 40<<20)
	e := fe.engine(settings(4, 1))
	defer e.Close()
	fe.rate(12 << 20)
	if _, err := e.EnqueueUpload(fe.sv.ID, []string{src}, fe.rp("up")); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	go chaosAll(fe.all(), stop)
	waitDone(t, e, 120*time.Second)
	close(stop)
	checkFile(t, filepath.Join(fe.rdir, "up", "backup.bin"), data)
	v := item(e, 0)
	if v.Attempts == 0 {
		t.Fatal("chaos did nothing")
	}
	if v.Verified != "ok" {
		t.Fatalf("verified=%q", v.Verified)
	}
	if _, err := os.Stat(filepath.Join(fe.rdir, "up", "backup.bin.tenaxfer-part")); err == nil {
		t.Fatal(".tenaxfer-part left on the server")
	}
	// resumed = it did not transfer from zero every time
	sent := int64(0)
	for _, p := range fe.all() {
		sent += p.toSrv.Load()
	}
	t.Logf("reconnects %d, to the server %d MB (file 40 MB)", v.Attempts, sent>>20)
	if sent > 3*int64(len(data)) {
		t.Fatalf("uploads do not resume: %d MB went through", sent>>20)
	}
}

// Deleting a folder with a link (symlink) to another folder must not delete the target's contents.
func TestFTPDeleteDoesNotFollowSymlink(t *testing.T) {
	fe := newFTPEnv(t, "ftp", false)
	e := fe.engine(settings(1, 1))
	defer e.Close()
	os.MkdirAll(filepath.Join(fe.rdir, "outside"), 0o755)
	os.WriteFile(filepath.Join(fe.rdir, "outside", "precious.txt"), []byte("keep me"), 0o644)
	os.MkdirAll(filepath.Join(fe.rdir, "todelete"), 0o755)
	if err := os.Symlink(filepath.Join(fe.rdir, "outside"), filepath.Join(fe.rdir, "todelete", "link")); err != nil {
		t.Skip("cannot create a symlink:", err)
	}
	l, err := e.ListDir(fe.sv.ID, "/todelete")
	if err != nil || len(l) != 1 {
		t.Fatalf("list: %+v %v", l, err)
	}
	t.Logf("link in the listing: dir=%v link=%v", l[0].IsDir, l[0].IsLink)
	e.Delete(fe.sv.ID, []string{"/todelete/link"}) // the link itself, selected directly
	if b, err := os.ReadFile(filepath.Join(fe.rdir, "outside", "precious.txt")); err != nil || string(b) != "keep me" {
		t.Fatal("deleting the link deleted its target's contents")
	}
	os.Symlink(filepath.Join(fe.rdir, "outside"), filepath.Join(fe.rdir, "todelete", "link"))
	e.Delete(fe.sv.ID, []string{"/todelete"})
	if b, err := os.ReadFile(filepath.Join(fe.rdir, "outside", "precious.txt")); err != nil || string(b) != "keep me" {
		t.Fatal("the delete went through the link and deleted a file outside the deleted folder")
	}
}
