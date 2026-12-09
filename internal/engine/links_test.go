package engine

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeHosts: one HTTP server that plays every kind of file host the link downloader knows.
type fakeHosts struct {
	waitAsked       atomic.Int32
	waitAt, waitGap atomic.Int64
	t               *testing.T
	files           map[string][]byte
	px              *proxy
	base            string // http://127.0.0.1:<proxy port>
	lbase           string // the same through "localhost" (special services are matched by host name)
	mu              sync.Mutex
	conc            int // requests for file data running now
	maxConc         int
	gets            atomic.Int64 // data requests
	// filekeeper-like CDN: every address works for cdnLife after its first use, then 403
	cdnLife   time.Duration
	cdnTokens map[string]time.Time
	resolves  atomic.Int64 // download2 POSTs = resolutions
	refused   atomic.Int64 // connections refused with 503
	// 1fichier-like single-use addresses
	oneUsed map[string]bool
}

func newFakeHosts(t *testing.T) *fakeHosts {
	f := &fakeHosts{t: t, files: map[string][]byte{}, cdnTokens: map[string]time.Time{}, oneUsed: map[string]bool{}, cdnLife: time.Hour}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	f.px = startProxy(t, strings.TrimPrefix(srv.URL, "http://"))
	f.base = fmt.Sprintf("http://127.0.0.1:%d", f.px.port())
	f.lbase = fmt.Sprintf("http://localhost:%d", f.px.port())
	return f
}

func (f *fakeHosts) add(name string, size int) []byte {
	b := make([]byte, size)
	rand.Read(b)
	f.mu.Lock()
	f.files[name] = b
	f.mu.Unlock()
	return b
}

func (f *fakeHosts) data(w http.ResponseWriter, r *http.Request, name string, ranges bool) {
	f.mu.Lock()
	b, ok := f.files[name]
	f.conc++
	f.maxConc = max(f.maxConc, f.conc)
	f.mu.Unlock()
	defer func() { f.mu.Lock(); f.conc--; f.mu.Unlock() }()
	if !ok {
		http.NotFound(w, r)
		return
	}
	f.gets.Add(1)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	if !ranges {
		w.Header().Set("Content-Length", fmt.Sprint(len(b)))
		w.Write(b)
		return
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(b))
}

func page(w http.ResponseWriter, code int, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	io.WriteString(w, "<!DOCTYPE html><html><head><title>Host</title></head><body>"+body+"</body></html>")
}

var waitedOK sync.Map // rand → time the countdown started

func (f *fakeHosts) serve(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	seg := strings.Split(strings.Trim(p, "/"), "/")
	host := "http://" + r.Host
	switch {
	case seg[0] == "files" && len(seg) == 2: // plain file links (nginx-like)
		f.data(w, r, seg[1], true)
	case seg[0] == "two" && len(seg) == 2: // a service that allows 2 connections, the 3rd gets 503
		f.mu.Lock()
		busy := f.conc >= 2
		f.mu.Unlock()
		if busy {
			f.refused.Add(1)
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		f.data(w, r, seg[1], true)
	case seg[0] == "norange" && len(seg) == 2: // a server that ignores Range
		f.data(w, r, seg[1], false)
	case seg[0] == "dl" && len(seg) == 1: // /dl?f=name – no name in the address, only in Content-Disposition
		f.data(w, r, r.URL.Query().Get("f"), true)

	// --- classic XFileSharing: download1 (free) → countdown → download2 → 302 to the file ---
	case seg[0] == "waitxfs" && len(seg) == 2: // "you have to wait 3 seconds" once, then the file
		if f.waitAsked.Add(1) == 1 {
			f.waitAt.Store(time.Now().UnixNano())
			page(w, 200, `<div class="err">You have to wait 3 seconds till next download</div>`)
			return
		}
		f.waitGap.Store(time.Now().UnixNano() - f.waitAt.Load())
		http.Redirect(w, r, host+"/files/"+seg[1], http.StatusFound)
		return

	case seg[0] == "xfs" && len(seg) == 2:
		name := seg[1]
		if r.Method == "GET" {
			page(w, 200, `<form method="POST" action=""><input type="hidden" name="op" value="download1"><input type="hidden" name="id" value="`+name+`">
<input type="submit" name="method_premium" value="Premium"><input type="submit" name="method_free" value="Free Download"></form>`)
			return
		}
		r.ParseForm()
		switch r.Form.Get("op") {
		case "download1":
			if r.Form.Get("method_free") == "" || r.Form.Get("method_premium") != "" {
				page(w, 200, "premium only")
				return
			}
			rnd := fmt.Sprint(time.Now().UnixNano())
			waitedOK.Store(rnd, time.Now())
			page(w, 200, `<span id="countdown"><span class="seconds">1</span></span><form name="F1" method="POST" action="">
<input type="hidden" name="op" value="download2"><input type="hidden" name="id" value="`+name+`"><input type="hidden" name="rand" value="`+rnd+`">
<input type="hidden" name="referer" value=""><input type="hidden" name="method_free" value="Free Download"></form>`)
		case "download2":
			at, ok := waitedOK.Load(r.Form.Get("rand"))
			if !ok || time.Since(at.(time.Time)) < time.Second {
				page(w, 200, "Skipped countdown")
				return
			}
			f.resolves.Add(1)
			http.Redirect(w, r, host+"/files/"+name, http.StatusFound)
		}

	// --- filekeeper-like: cookie + /download page with #download-countdown → POST → CDN address that expires ---
	case seg[0] == "fk" && len(seg) == 2:
		http.SetCookie(w, &http.Cookie{Name: "file_code", Value: seg[1], Path: "/"})
		http.Redirect(w, r, host+"/download", http.StatusFound)
	case seg[0] == "download":
		c, err := r.Cookie("file_code")
		if err != nil {
			page(w, 404, "<h1>File Not Found</h1>")
			return
		}
		if r.Method == "GET" {
			rnd := fmt.Sprint(time.Now().UnixNano())
			waitedOK.Store(rnd, time.Now())
			page(w, 200, `<div id="download-countdown" class="w-full" data-countdown="1" data-code="`+c.Value+`" data-referer="`+host+`/" data-rand="`+rnd+`" data-method="" data-has-password="false" data-has-captcha="false"></div>
<script>const hasCaptcha = el.getAttribute('data-has-captcha') === 'true'; // captcha text in a script must not count</script>`)
			return
		}
		r.ParseForm()
		at, ok := waitedOK.Load(r.Form.Get("rand"))
		if r.Form.Get("op") != "download2" || r.Form.Get("id") != c.Value || r.Form.Get("down_direct") != "1" || !ok || time.Since(at.(time.Time)) < time.Second {
			http.Redirect(w, r, host+"/download", http.StatusFound)
			return
		}
		f.resolves.Add(1)
		tok := fmt.Sprint(time.Now().UnixNano())
		f.mu.Lock()
		f.cdnTokens[tok] = time.Time{}
		f.mu.Unlock()
		http.Redirect(w, r, host+"/cdn/"+tok+"/"+c.Value, http.StatusFound)
	case seg[0] == "cdn" && len(seg) == 3:
		f.mu.Lock()
		first, ok := f.cdnTokens[seg[1]]
		if ok && first.IsZero() {
			first = time.Now()
			f.cdnTokens[seg[1]] = first
		}
		f.mu.Unlock()
		if !ok || time.Since(first) > f.cdnLife {
			http.Error(w, "expired", http.StatusForbidden)
			return
		}
		f.data(w, r, seg[2], true)

	// --- 1fichier-like: form f1, ct = N, POST → page with a single-use address ---
	case seg[0] == "1f" && len(seg) == 2:
		if r.Method == "GET" {
			page(w, 200, `<script>var ct = 1;</script><form id="f1" method="post" action="`+host+`/1f/`+seg[1]+`"><input type="hidden" name="adz" value="7"><input type="checkbox" name="dl_no_ssl"><input type="submit" value="Download"></form>`)
			return
		}
		r.ParseForm()
		if r.Form.Get("adz") != "7" {
			page(w, 200, "bad form")
			return
		}
		f.resolves.Add(1)
		tok := fmt.Sprintf("c%d", time.Now().UnixNano())
		page(w, 200, `<a href="http://a-5.1fichier.test/`+tok+`" class="ok btn-general">Click here</a><!-- real: `+host+`/one/`+tok+`/`+seg[1]+` -->`)
	case seg[0] == "one" && len(seg) == 3:
		f.mu.Lock()
		used := f.oneUsed[seg[1]]
		f.oneUsed[seg[1]] = true
		f.mu.Unlock()
		if used {
			http.Error(w, "gone", http.StatusGone)
			return
		}
		f.data(w, r, seg[2], true)

	// --- gofile-like API ---
	case seg[0] == "accounts":
		io.WriteString(w, `{"status":"ok","data":{"token":"guest123"}}`)
	case seg[0] == "wt.js":
		io.WriteString(w, `var _x=function(s){return s.split("").reverse().join("")};function generateWT(t){return "wt-"+_x(t)+"-"+navigator.language}`)
	case seg[0] == "contents" && len(seg) == 2:
		if r.Header.Get("Authorization") != "Bearer guest123" || r.Header.Get("X-Website-Token") != "wt-321tseug-en-US" {
			io.WriteString(w, `{"status":"error-notPremium"}`)
			return
		}
		f.mu.Lock()
		a, b := f.files["g1.bin"], f.files["g2.bin"]
		f.mu.Unlock()
		fmt.Fprintf(w, `{"status":"ok","data":{"type":"folder","code":"%s","children":{
"i1":{"id":"i1","type":"file","name":"g1.bin","size":%d,"md5":"%x","link":"%s/gstore/g1.bin"},
"i2":{"id":"i2","type":"file","name":"g2.bin","size":%d,"md5":"%x","link":"%s/gstore/g2.bin"}}}}`,
			seg[1], len(a), md5.Sum(a), host, len(b), md5.Sum(b), host)
	case seg[0] == "gstore" && len(seg) == 2:
		if c, err := r.Cookie("accountToken"); err != nil || c.Value != "guest123" {
			http.Redirect(w, r, host+"/", http.StatusFound)
			return
		}
		f.data(w, r, seg[1], true)

	case seg[0] == "tolocal": // a host page that sends us into the local network under another name
		http.Redirect(w, r, strings.Replace(f.base, "127.0.0.1", "localhost", 1)+"/files/"+seg[len(seg)-1], http.StatusFound)
		return

	case seg[0] == "stuck": // a form that never leads anywhere (the service changed its pages)
		if r.Method == "GET" {
			page(w, 200, `<form method="POST"><input type="hidden" name="op" value="download2"><input type="hidden" name="id" value="x"></form>`)
			return
		}
		f.resolves.Add(1)
		page(w, 200, "<p>Something new</p>")

	// --- pages that must end with a clear error ---
	case seg[0] == "captcha":
		page(w, 200, `<form><input type="hidden" name="op" value="download2"><div class="g-recaptcha" data-sitekey="x"></div></form>`)
	case seg[0] == "gone":
		page(w, 404, "<h1>File Not Found</h1>")
	case seg[0] == "cf":
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(403)
		io.WriteString(w, `<html><head><title>Just a moment...</title></head><body><script src="/cdn-cgi/challenge-platform/x"></script></body></html>`)
	case seg[0] == "page":
		page(w, 200, "<h1>Welcome to my blog</h1>")
	default:
		http.NotFound(w, r)
	}
}

// useHost: a special service answers on "localhost" for one test.
func useHost(t *testing.T, d *linkHostDef) {
	old := linkHosts
	d.domains = []string{"localhost"}
	linkHosts = append([]*linkHostDef{d}, linkHosts...)
	t.Cleanup(func() { linkHosts = old })
}

func linksEngine(t *testing.T, s Settings) (*Engine, string) {
	t.Helper()
	base := t.TempDir()
	if Log == nil { // the engine's log is printed when a link test fails
		lp := filepath.Join(base, "tenaxfer.log")
		if l, err := OpenRotLog(lp, 8<<20); err == nil {
			Log = l
			t.Cleanup(func() {
				Log = nil
				l.Close() // Windows cannot delete the test folder with the log still open
				if t.Failed() {
					b, _ := os.ReadFile(lp)
					t.Logf("engine log:\n%s", b[max(0, len(b)-12000):])
				}
			})
		}
	}
	ldir := filepath.Join(base, "local")
	os.MkdirAll(ldir, 0o755)
	e, err := New(filepath.Join(base, "state"), NewMemSecrets())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.SetSettings(s); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	linkResolved.mu.Lock()
	linkResolved.m = map[string]*linkEntry{} // every test resolves its own links
	linkResolved.mu.Unlock()
	linkHostStates.Range(func(k, _ any) bool { linkHostStates.Delete(k); return true }) // and learns its own limits
	return e, ldir
}

func addLinks(t *testing.T, e *Engine, dir, sub string, urls ...string) EnqueueResult {
	t.Helper()
	var fs []LinkFile
	for _, u := range urls {
		fs = append(fs, LinkFile{URL: u})
	}
	r, err := e.EnqueueLinks(fs, dir, sub, true)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func waitStatus(t *testing.T, e *Engine, d time.Duration) ItemView {
	t.Helper()
	var v ItemView
	waitFor(t, d, "item finished or failed", func() bool {
		v = item(e, 0)
		return v.Status == StDone || v.Status == StError
	})
	return v
}

// A plain file link (nginx without any login) downloads in several segments and survives drops and silence.
func TestLinkDirectSegmentsChaos(t *testing.T) {
	f := newFakeHosts(t)
	data := f.add("film.mkv", 40<<20)
	e, ldir := linksEngine(t, settings(4, 1))
	f.px.rate.Store(12 << 20)
	addLinks(t, e, ldir, "", f.base+"/files/film.mkv")
	stop := make(chan struct{})
	go chaos(f.px, stop)
	waitDone(t, e, 120*time.Second)
	close(stop)
	checkFile(t, filepath.Join(ldir, "film.mkv"), data)
	v := item(e, 0)
	if v.Attempts == 0 {
		t.Fatal("chaos did nothing")
	}
	if v.Verified != "sample" {
		t.Fatalf("verified=%q (no hash from the server → samples)", v.Verified)
	}
	if f.maxConc < 2 {
		t.Fatalf("segments did not run in parallel (max %d at once)", f.maxConc)
	}
	t.Logf("reconnects %d, max parallel %d, data requests %d", v.Attempts, f.maxConc, f.gets.Load())
}

// A server that ignores Range: one connection, resuming starts the stream again and skips what is on disk.
func TestLinkNoRangeOneConnection(t *testing.T) {
	f := newFakeHosts(t)
	data := f.add("a.iso", 12<<20)
	e, ldir := linksEngine(t, settings(4, 1))
	f.px.rate.Store(8 << 20)
	addLinks(t, e, ldir, "", f.base+"/norange/a.iso")
	go func() { time.Sleep(700 * time.Millisecond); f.px.killAll() }()
	var most atomic.Int64
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
			}
			if v := item(e, 0); v.Status == StRunning {
				most.Store(max(most.Load(), int64(v.Total)))
			}
		}
	}()
	waitDone(t, e, 60*time.Second)
	close(stop)
	checkFile(t, filepath.Join(ldir, "a.iso"), data)
	if v := item(e, 0); most.Load() != 1 || v.Verified != "skipped" {
		t.Fatalf("without Range: 1 segment and no samples (they would re-download the file); segments %d, verified %q", most.Load(), v.Verified)
	}
}

// The name comes from Content-Disposition when the address has none (…/dl?f=name).
func TestLinkNameFromServer(t *testing.T) {
	f := newFakeHosts(t)
	data := f.add("Real Name.zip", 1<<20)
	e, ldir := linksEngine(t, settings(2, 1))
	addLinks(t, e, ldir, "", f.base+"/dl?f=Real%20Name.zip")
	waitDone(t, e, 30*time.Second)
	checkFile(t, filepath.Join(ldir, "Real Name.zip"), data)
}

// XFileSharing host: free button → countdown → form → file, in segments.
func TestLinkXFS(t *testing.T) {
	f := newFakeHosts(t)
	data := f.add("x.rar", 8<<20)
	e, ldir := linksEngine(t, settings(4, 1))
	addLinks(t, e, ldir, "pkg", f.base+"/xfs/x.rar")
	waitDone(t, e, 60*time.Second)
	checkFile(t, filepath.Join(ldir, "pkg", "x.rar"), data)
	if n := f.resolves.Load(); n != 1 {
		t.Fatalf("the link should be resolved once (shared by segments), was %d×", n)
	}
}

// filekeeper-like host: cookie + countdown; the CDN address expires → a new one is fetched, data continue.
func TestLinkFilekeeperExpiringAddress(t *testing.T) {
	f := newFakeHosts(t)
	data := f.add("big.part01.rar", 24<<20)
	f.cdnLife = 1500 * time.Millisecond // every address expires 1.5 s after its first use
	e, ldir := linksEngine(t, settings(4, 1))
	f.px.rate.Store(10 << 20)
	addLinks(t, e, ldir, "", f.base+"/fk/big.part01.rar")
	stop := make(chan struct{})
	go onlyKills(f.px, 900*time.Millisecond, 4, stop)
	v := waitStatus(t, e, 120*time.Second)
	close(stop)
	if v.Status != StDone {
		t.Fatalf("status %s: %s", v.Status, v.Error)
	}
	checkFile(t, filepath.Join(ldir, "big.part01.rar"), data)
	if f.resolves.Load() < 2 {
		t.Fatalf("expired addresses were not replaced (resolved %d×)", f.resolves.Load())
	}
	t.Logf("resolved %d×, reconnects %d", f.resolves.Load(), v.Attempts)
}

// 1fichier-like: single-use address → one connection; a drop fetches a new address and continues.
func TestLinkSingleUseResumes(t *testing.T) {
	f := newFakeHosts(t)
	data := f.add("one.bin", 16<<20)
	old := re1fLink
	re1fLink = regexp.MustCompile(`http://localhost:\d+/one/[a-z0-9]+/[a-z0-9.]+`)
	t.Cleanup(func() { re1fLink = old })
	useHost(t, &linkHostDef{name: "1f-test", support: "one", resolve: resolve1fichier})
	e, ldir := linksEngine(t, settings(4, 1))
	f.px.rate.Store(6 << 20)
	addLinks(t, e, ldir, "", f.lbase+"/1f/one.bin")
	go func() {
		waitFor(t, 30*time.Second, "data flowing", func() bool { return item(e, 0).Done > 3<<20 })
		f.px.killAll()
	}()
	v := waitStatus(t, e, 90*time.Second)
	if v.Status != StDone {
		t.Fatalf("status %s: %s", v.Status, v.Error)
	}
	checkFile(t, filepath.Join(ldir, "one.bin"), data)
	if f.maxConc != 1 {
		t.Fatalf("a single-use address allows 1 connection, saw %d", f.maxConc)
	}
	if f.resolves.Load() < 2 {
		t.Fatalf("after the drop a new address should be fetched (resolved %d×)", f.resolves.Load())
	}
	if v.Verified != "skipped" {
		t.Fatalf("verified=%q (single-use: size only)", v.Verified)
	}
}

// gofile-like: a folder link → its files; the token script runs in the JS sandbox; MD5 verification.
func TestLinkGofileFolder(t *testing.T) {
	linkAnyLocal = true // the stand-in gofile API runs here
	t.Cleanup(func() { linkAnyLocal = false })
	f := newFakeHosts(t)
	a, b := f.add("g1.bin", 3<<20), f.add("g2.bin", 2<<20)
	oa, os_ := gofileAPI, gofileScript
	gofileAPI, gofileScript = f.lbase, f.lbase+"/wt.js"
	gofile = gofileState{}
	gofileJS.src = ""
	t.Cleanup(func() { gofileAPI, gofileScript = oa, os_; gofile = gofileState{}; gofileJS.src = "" })
	useHost(t, &linkHostDef{name: "gofile-test", support: "ok", resolve: resolveGofile, expand: expandGofile})
	e, ldir := linksEngine(t, settings(3, 2))
	chk := e.CheckLinks("look: "+f.lbase+"/d/FOLD1 thanks", nil)
	if len(chk.Errors) > 0 || len(chk.Files) != 2 || chk.Files[0].Name != "g1.bin" || chk.Files[1].Size != int64(len(b)) || chk.Files[0].Support != "ok" {
		t.Fatalf("check: %+v", chk)
	}
	if _, err := e.EnqueueLinks(chk.Files, ldir, "Folder", true); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e, 60*time.Second)
	checkFile(t, filepath.Join(ldir, "Folder", "g1.bin"), a)
	checkFile(t, filepath.Join(ldir, "Folder", "g2.bin"), b)
	for _, v := range e.Snapshot() {
		if v.Verified != "md5" {
			t.Fatalf("%s verified=%q (gofile gives MD5)", v.Remote, v.Verified)
		}
	}
}

// Pages that cannot work end with a clear error at once – never endless retrying.
func TestLinkHopelessPages(t *testing.T) {
	f := newFakeHosts(t)
	cases := map[string]string{
		"/captcha/x": "captcha",
		"/gone/x":    "not on",
		"/cf/x":      "Cloudflare",
		"/page/x":    "web page",
		"/tolocal/x": "local network",
	}
	for p, want := range cases {
		t.Run(strings.Trim(p, "/"), func(t *testing.T) {
			e, ldir := linksEngine(t, settings(2, 1))
			addLinks(t, e, ldir, "", f.base+p)
			v := waitStatus(t, e, 30*time.Second)
			if v.Status != StError || !strings.Contains(v.Error, want) {
				t.Fatalf("status %s, error %q (want %q)", v.Status, v.Error, want)
			}
			if v.Attempts > 0 {
				t.Fatalf("a hopeless page was retried %d×", v.Attempts)
			}
		})
	}
}

// What the dialog shows for each link: known service, unknown (tried), cannot.
func TestCheckLinksSupport(t *testing.T) {
	e, _ := linksEngine(t, settings(2, 1))
	txt := `Here: https://filekeeper.net/abc/File.part1.rar, https://rapidgator.net/file/xyz/a.rar
https://my.server.cz/movies/Film%20(2020).mkv  https://my.server.cz/movies/Film%20(2020).mkv
ftp://not.web/x`
	c := e.CheckLinks(txt, nil)
	if len(c.Files) != 3 {
		t.Fatalf("files: %+v", c.Files)
	}
	want := []struct{ host, sup, name string }{
		{"filekeeper.net", "ok", "File.part1.rar"},
		{"rapidgator.net", "no", "a.rar"},
		{"my.server.cz", "try", "Film (2020).mkv"},
	}
	for i, w := range want {
		g := c.Files[i]
		if g.Host != w.host || g.Support != w.sup || g.Name != w.name {
			t.Fatalf("%d: %+v, want %+v", i, g, w)
		}
	}
	if c.Files[1].Why == "" {
		t.Fatal("an unsupported service must say why")
	}
	r, err := e.EnqueueLinks(c.Files, t.TempDir(), "", true)
	if err != nil || r.Added != 2 || r.Skipped != 1 {
		t.Fatalf("enqueue: %+v %v", r, err)
	}
	if len(LinkHosts()) == 0 || LinkHosts()[0].Support != "ok" {
		t.Fatal("the list of services should start with the working ones")
	}
}

// .dlc: decrypted with the key JDownloader's service gives for the file's own key.
func TestParseDLC(t *testing.T) {
	linkAnyLocal = true // the stand-in .dlc service runs here
	t.Cleanup(func() { linkAnyLocal = false })
	xml := `<dlc><header><generator><app>` + b64("test") + `</app></generator></header><content><package name="` + b64("My Package") + `">` +
		`<file><url>` + b64("https://filekeeper.net/aaa/A.part1.rar") + `</url><filename>` + b64("A.part1.rar") + `</filename><size>` + b64("5368709120") + `</size></file>` +
		`<file><url>` + b64("https://send.now/bbb") + `</url><filename>` + b64("A.part2.rar") + `</filename><size>` + b64("100") + `</size></file>` +
		`</package></content></dlc>`
	key := make([]byte, 16)
	rand.Read(key)
	inner := []byte(base64.StdEncoding.EncodeToString([]byte(xml)))
	for len(inner)%16 != 0 { // padded like JDownloader's own files: zeros, then a whole PKCS#7 block
		inner = append(inner, 0)
	}
	inner = append(inner, bytes.Repeat([]byte{16}, 16)...)
	body := cbcEncrypt(t, key, key, inner)
	fileKey := strings.Repeat("K", 88)
	rc := cbcEncrypt(t, dlcKey, dlcIV, key)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.Form.Get("data") != fileKey || r.Form.Get("srcType") != "dlc" {
			io.WriteString(w, "<rc></rc>")
			return
		}
		io.WriteString(w, "<rc>"+base64.StdEncoding.EncodeToString(rc)+"</rc>")
	}))
	defer srv.Close()
	old := dlcService
	dlcService = srv.URL
	defer func() { dlcService = old }()
	dlc := base64.StdEncoding.EncodeToString(body) + fileKey
	p := filepath.Join(t.TempDir(), "list.dlc")
	os.WriteFile(p, []byte(dlc[:50]+"\r\n"+dlc[50:]), 0o644)
	e, _ := linksEngine(t, settings(2, 1))
	c := e.CheckLinks("", []string{p})
	if len(c.Errors) > 0 || c.Package != "My Package" || len(c.Files) != 2 {
		t.Fatalf("check: %+v", c)
	}
	if c.Files[0].Name != "A.part1.rar" || c.Files[0].Size != 5368709120 || c.Files[0].Support != "ok" || c.Files[1].Name != "A.part2.rar" {
		t.Fatalf("files: %+v", c.Files)
	}
	// a damaged file / refused key = a clear error, no crash
	os.WriteFile(p, []byte(strings.Repeat("A", 200)), 0o644)
	if c := e.CheckLinks("", []string{p}); len(c.Errors) != 1 || c.Files == nil {
		t.Fatalf("damaged: %+v (the window needs a list, not null)", c)
	}
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func cbcEncrypt(t *testing.T, key, iv, data []byte) []byte {
	b, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]byte, len(data))
	cipher.NewCBCEncrypter(b, iv).CryptBlocks(out, data)
	return out
}

func TestLinksInText(t *testing.T) {
	got := linksInText("a https://x.cz/a.rar, (https://x.cz/b.rar) http://y.cz/c?d=1&e=2. https://x.cz/a.rar <https://z.cz/q>")
	want := []string{"https://x.cz/a.rar", "https://x.cz/b.rar", "http://y.cz/c?d=1&e=2", "https://z.cz/q"}
	if len(got) != len(want) {
		t.Fatalf("%+v", got)
	}
	for i := range want {
		if got[i].URL != want[i] {
			t.Fatalf("%d: %q want %q", i, got[i].URL, want[i])
		}
	}
	for _, c := range []struct{ in, want string }{{`attachment; filename="a/b\\c.rar"`, "c.rar"}, {`attachment; filename*=UTF-8''%C5%BElu%C5%A5ou%C4%8Dk%C3%BD.mkv`, "žluťoučký.mkv"}, {`attachment; filename="..`, ""}, {`attachment; filename="x:y?.txt"`, "x_y_.txt"}} {
		if g := dispositionName(c.in); g != c.want {
			t.Fatalf("%s → %q want %q", c.in, g, c.want)
		}
	}
}

// Live check against real services (own test files with random data) – only on request.
func TestLinksLive(t *testing.T) {
	list := os.Getenv("TENAXFER_LIVE_LINKS")
	if list == "" {
		t.Skip("TENAXFER_LIVE_LINKS not set")
	}
	want := os.Getenv("TENAXFER_LIVE_SHA256")
	e, ldir := linksEngine(t, settings(4, 1))
	chk := e.CheckLinks(list, nil)
	t.Logf("check: %+v", chk)
	if os.Getenv("TENAXFER_LIVE_CHECKONLY") != "" { // only recognise and check the links, download nothing
		for _, f := range chk.Files {
			if f.Support == "no" || f.Support == "try" {
				t.Errorf("%s: not recognised (%+v)", f.URL, f)
			}
		}
		return
	}
	for _, f := range chk.Files {
		t.Run(f.Host, func(t *testing.T) {
			dir := filepath.Join(ldir, f.Host)
			r, err := e.EnqueueLinks([]LinkFile{f}, dir, "", true)
			if err != nil || r.Added != 1 {
				t.Fatalf("%+v %v", r, err)
			}
			var v ItemView
			limit := 5 * time.Minute
			if v, err := time.ParseDuration(os.Getenv("TENAXFER_LIVE_WAIT")); err == nil {
				limit = v // 1fichier: up to an hour between free downloads
			}
			waitFor(t, limit, "done", func() bool {
				for _, x := range e.Snapshot() {
					if x.Remote == f.URL {
						v = x
					}
				}
				return v.Status == StDone || v.Status == StError
			})
			if v.Status != StDone {
				t.Fatalf("%s: %s", f.URL, v.Error)
			}
			b, _ := os.ReadFile(v.Local)
			s := sum(b)
			if want != "" && hex.EncodeToString(s[:]) != want {
				t.Fatalf("%s: sha256 differs", f.URL)
			}
			t.Logf("%s: OK %d B, verified %s, segments %d, reconnects %d", f.Host, len(b), v.Verified, v.Total, v.Attempts)
		})
	}
	_ = context.Background
}

// Web links have their own files-at-once and segments (Settings); other transfers keep theirs.
func TestLinkOwnLimits(t *testing.T) {
	f := newFakeHosts(t)
	var data [][]byte
	var urls []string
	for i := 0; i < 3; i++ {
		n := fmt.Sprintf("f%d.bin", i)
		data = append(data, f.add(n, 6<<20))
		urls = append(urls, f.base+"/files/"+n)
	}
	s := settings(6, 4)
	s.LinkFiles, s.LinkSegments = 1, 2
	e, ldir := linksEngine(t, s)
	f.px.rate.Store(8 << 20)
	addLinks(t, e, ldir, "", urls...)
	var files, segs atomic.Int64
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
			}
			n := int64(0)
			for _, v := range e.Snapshot() {
				if v.Status == StRunning {
					n++
					segs.Store(max(segs.Load(), int64(v.Total)))
				}
			}
			files.Store(max(files.Load(), n))
		}
	}()
	waitDone(t, e, 60*time.Second)
	close(stop)
	for i, d := range data {
		checkFile(t, filepath.Join(ldir, fmt.Sprintf("f%d.bin", i)), d)
	}
	if files.Load() != 1 || segs.Load() != 2 {
		t.Fatalf("link limits 1 file × 2 segments, saw %d files × %d segments", files.Load(), segs.Load())
	}
	if f.maxConc > 2+1 { // + the probe of the next file
		t.Fatalf("too many connections at once: %d", f.maxConc)
	}
}

// A service that allows one download at a time (1fichier free) never gets two, whatever the settings.
func TestLinkHostOneFileAtATime(t *testing.T) {
	f := newFakeHosts(t)
	a, b := f.add("a.bin", 4<<20), f.add("b.bin", 4<<20)
	old := re1fLink
	re1fLink = regexp.MustCompile(`http://localhost:\d+/one/[a-z0-9]+/[a-z0-9.]+`)
	t.Cleanup(func() { re1fLink = old })
	useHost(t, &linkHostDef{name: "1f-test", support: "one", files: 1, resolve: resolve1fichier})
	e, ldir := linksEngine(t, settings(4, 4))
	f.px.rate.Store(6 << 20)
	addLinks(t, e, ldir, "", f.lbase+"/1f/a.bin", f.lbase+"/1f/b.bin")
	var most atomic.Int64
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
			}
			n := int64(0)
			for _, v := range e.Snapshot() {
				if v.Status == StRunning || v.Status == StRetrying {
					n++
				}
			}
			most.Store(max(most.Load(), n))
		}
	}()
	waitDone(t, e, 60*time.Second)
	close(stop)
	checkFile(t, filepath.Join(ldir, "a.bin"), a)
	checkFile(t, filepath.Join(ldir, "b.bin"), b)
	if most.Load() != 1 {
		t.Fatalf("one file at a time from this service, saw %d", most.Load())
	}
}

// Settings saved by an older version (no link fields) stay as they were: 0 = like other transfers.
func TestLinkSettingsDefaultUnchanged(t *testing.T) {
	var s Settings
	if err := json.Unmarshal([]byte(`{"maxFiles":3,"segments":5}`), &s); err != nil {
		t.Fatal(err)
	}
	s.normalize()
	if s.LinkFiles != 0 || s.LinkSegments != 0 || s.MaxFiles != 3 || s.Segments != 5 {
		t.Fatalf("%+v", s)
	}
	b, _ := json.Marshal(s)
	if strings.Contains(string(b), "link") {
		t.Fatalf("unset link fields must not be written: %s", b)
	}
}

// A service that refuses more than 2 connections: the file continues with 2, the next file starts with 2
// (no storm of refused connections – hosts answer that with a captcha).
func TestLinkLearnsConnectionLimit(t *testing.T) {
	f := newFakeHosts(t)
	a, b := f.add("a.bin", 12<<20), f.add("b.bin", 12<<20)
	e, ldir := linksEngine(t, settings(6, 1))
	f.px.rate.Store(8 << 20)
	addLinks(t, e, ldir, "", f.base+"/two/a.bin", f.base+"/two/b.bin")
	waitDone(t, e, 90*time.Second)
	checkFile(t, filepath.Join(ldir, "a.bin"), a)
	checkFile(t, filepath.Join(ldir, "b.bin"), b)
	if f.maxConc > 3 {
		t.Fatalf("max %d connections at once", f.maxConc)
	}
	if r := f.refused.Load(); r == 0 || r > 8 {
		t.Fatalf("refused %d× (expected a few while learning, then none)", r)
	}
	if n := linkLearnedLimit(linkServerID(f.base)); n < 1 || n > 2 { // a closing stream may still count on the server
		t.Fatalf("learned limit %d, want 2 (1 at worst)", n)
	}
	t.Logf("refused %d×", f.refused.Load())
}

// A service whose page leads nowhere gives up after a few tries (retry count 0 = forever must not mean
// forever here: the page will not change by itself).
func TestLinkChangedPageGivesUp(t *testing.T) {
	f := newFakeHosts(t)
	s := settings(2, 1)
	s.MaxRetries = 0
	s.RetryMaxDelaySec = 1
	e, ldir := linksEngine(t, s)
	addLinks(t, e, ldir, "", f.base+"/stuck/x")
	v := waitStatus(t, e, 90*time.Second)
	if v.Status != StError || !strings.Contains(v.Error, "did not give the download address") {
		t.Fatalf("status %s: %q", v.Status, v.Error)
	}
	if n := f.resolves.Load(); n != 5 {
		t.Fatalf("tried %d×, want 5", n)
	}
}

func TestLocalAddr(t *testing.T) {
	for a, want := range map[string]bool{"127.0.0.1": true, "10.1.2.3": true, "192.168.168.1": true, "172.16.0.1": true,
		"169.254.1.1": true, "100.100.1.1": true, "::1": true, "fe80::1": true, "fd00::1": true, "::ffff:192.168.1.1": true,
		"0.0.0.0": true, "0.1.2.3": true, "64:ff9b::a00:1": true, "2002:c0a8:101::1": true, "::127.0.0.1": true,
		"fec0::1": true, "198.18.0.1": true, "64:ff9b::808:808": false, "2002:808:808::1": false, "8.8.8.8": false, "2a00:1450::1": false, "100.128.0.1": false} {
		if got := localAddr(netip.MustParseAddr(a)); got != want {
			t.Errorf("%s: %v", a, got)
		}
	}
}

// 1fichier's page links its own images too – the download server must win.
func TestPick1fLink(t *testing.T) {
	page := `<img src="https://img.1fichier.com/logo_2026.png"><a href="https://www.1fichier.com/console/abo.pl">x</a>
<a href="https://img.1fichier.com/abcdefgh">i</a><a href="https://a-17.1fichier.com/c123456789" class="ok btn-general">Click here</a>`
	if got := pick1fLink(page); got != "https://a-17.1fichier.com/c123456789" {
		t.Fatalf("picked %q", got)
	}
	if got := pick1fLink(`<a href="https://img.1fichier.com/abcdefgh">`); got != "" {
		t.Fatalf("an image is not a download address: %q", got)
	}
}

// The check asks unknown servers for the file: size and segments for a direct link, "cannot" for a missing
// file, "will try" for a web page – and reports its progress.
func TestCheckLinksProbesDirect(t *testing.T) {
	f := newFakeHosts(t)
	f.add("film.mkv", 3<<20)
	f.add("raw.bin", 2<<20)
	e, _ := linksEngine(t, settings(2, 1))
	var mu sync.Mutex
	var ticks []int
	e.OnLinkCheck = func(done, total int) { mu.Lock(); ticks = append(ticks, done*100+total); mu.Unlock() }
	c := e.CheckLinks(strings.Join([]string{f.base + "/files/film.mkv", f.base + "/norange/raw.bin", f.base + "/gone/x", f.base + "/page/x"}, "\n"), nil)
	if len(c.Files) != 4 {
		t.Fatalf("%+v", c)
	}
	want := map[string]struct {
		sup  string
		size int64
	}{"film.mkv": {"ok", 3 << 20}, "raw.bin": {"one", 2 << 20}, "x": {"no", 0}}
	for _, fl := range c.Files {
		if strings.Contains(fl.URL, "/page/") {
			if fl.Support != "try" {
				t.Errorf("web page: %+v", fl)
			}
			continue
		}
		w := want[fl.Name]
		if fl.Support != w.sup || fl.Size != w.size {
			t.Errorf("%s: %s %d, want %s %d (%s)", fl.URL, fl.Support, fl.Size, w.sup, w.size, fl.Why)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(ticks) != 4 || slices.Max(ticks) != 404 {
		t.Fatalf("progress %v", ticks)
	}
}

func TestWaitFromText(t *testing.T) {
	for in, want := range map[string]time.Duration{"3 seconds": 3 * time.Second, "1 hour 5 minutes 10 seconds": time.Hour + 5*time.Minute + 10*time.Second,
		"49 minutes": 49 * time.Minute, "a moment": 0} {
		if got := waitFromText(in); got != want {
			t.Errorf("%q: %v", in, got)
		}
	}
	m := re1fCt.FindStringSubmatch("var ct = 49*60;")
	if m == nil || m[1] != "49" || m[2] != "60" {
		t.Fatalf("1fichier countdown: %q", m)
	}
}

// A service that names its waiting time is asked again only after that time – not every few seconds.
func TestLinkWaitsAsAsked(t *testing.T) {
	f := newFakeHosts(t)
	data := f.add("w.bin", 1<<20)
	e, ldir := linksEngine(t, settings(2, 1))
	addLinks(t, e, ldir, "", f.base+"/waitxfs/w.bin")
	waitDone(t, e, 60*time.Second)
	checkFile(t, filepath.Join(ldir, "w.bin"), data)
	if n := f.waitAsked.Load(); n != 2 {
		t.Fatalf("asked %d×, want 2", n)
	}
	if g := time.Duration(f.waitGap.Load()); g < 3*time.Second {
		t.Fatalf("asked again after %v, the service said 3 s", g)
	}
	for _, v := range e.Snapshot() {
		if v.Attempts != 0 || v.Outages != 0 {
			t.Fatalf("waiting counted as an outage: %+v", v)
		}
	}
}

// A list file's link into the local network is not asked anything while checking (pasted links are).
func TestCheckLinksListNoLocalProbe(t *testing.T) {
	f := newFakeHosts(t)
	f.add("nas.bin", 1<<20)
	e, _ := linksEngine(t, settings(2, 1))
	p := filepath.Join(t.TempDir(), "list.txt")
	os.WriteFile(p, []byte(f.base+"/files/nas.bin\n"), 0o644)
	c := e.CheckLinks("", []string{p})
	if len(c.Files) != 1 || c.Files[0].Size != 0 || c.Files[0].Support != "try" {
		t.Fatalf("a list link into the local network was probed: %+v", c.Files)
	}
	c = e.CheckLinks(f.base+"/files/nas.bin", nil)
	if len(c.Files) != 1 || c.Files[0].Size != 1<<20 {
		t.Fatalf("a pasted link was not probed: %+v", c.Files)
	}
}

// A server whose certificate does not verify ends at once with a clear message – no retrying forever.
func TestLinkBadCertIsFatal(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("x")) }))
	defer srv.Close()
	linkAnyLocal = true
	defer func() { linkAnyLocal = false }()
	e, _ := linksEngine(t, settings(2, 1))
	c := e.CheckLinks(srv.URL+"/file.bin", nil)
	if len(c.Files) != 1 {
		t.Fatalf("%+v", c)
	}
	if _, err := e.EnqueueLinks(c.Files, t.TempDir(), "", true); err != nil {
		t.Fatal(err)
	}
	var v ItemView
	waitFor(t, 20*time.Second, "error", func() bool {
		for _, x := range e.Snapshot() {
			v = x
		}
		return v.Status == StError || v.Status == StDone
	})
	if v.Status != StError || !strings.Contains(v.Error, "certificate") || v.Attempts > 1 {
		t.Fatalf("status %v attempts %d error %q", v.Status, v.Attempts, v.Error)
	}
}
