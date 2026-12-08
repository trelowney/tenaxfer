package engine

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"fmt"
	"hash/crc32"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// --- test news server (in-process) ---

type newsServer struct {
	ln         net.Listener
	addr       string
	user, pass string
	mu         sync.Mutex
	arts       map[string]string // message-ID (without <>) → article body (yEnc, not dot-stuffed)
	served     atomic.Int64      // articles sent (222)
	open       atomic.Int32
	maxConns   atomic.Int32 // >0: further connections get "502 too many connections"
	tooMany    atomic.Int64
	delay      atomic.Int64 // ns before every reply (a far-away server / a hotspot's round trip)
	quits      atomic.Int64
}

func startNews(t *testing.T, user, pass string, tlsCert *tls.Certificate) *newsServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &newsServer{ln: ln, addr: ln.Addr().String(), user: user, pass: pass, arts: map[string]string{}}
	if tlsCert != nil {
		s.ln = tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{*tlsCert}})
	}
	go func() {
		for {
			c, err := s.ln.Accept()
			if err != nil {
				return
			}
			go s.handle(c)
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return s
}

func (s *newsServer) handle(c net.Conn) {
	defer c.Close()
	n := s.open.Add(1)
	defer s.open.Add(-1)
	if m := s.maxConns.Load(); m > 0 && n > m {
		s.tooMany.Add(1)
		fmt.Fprintf(c, "502 too many connections\r\n")
		return
	}
	fmt.Fprintf(c, "200 test news server ready\r\n")
	r := bufio.NewReader(c)
	w := bufio.NewWriter(c)
	authed, user := s.user == "", ""
	for {
		ln, err := r.ReadString('\n')
		if err != nil {
			return
		}
		ln = strings.TrimRight(ln, "\r\n")
		time.Sleep(time.Duration(s.delay.Load()))
		cmd, arg, _ := strings.Cut(ln, " ")
		switch strings.ToUpper(cmd) {
		case "AUTHINFO":
			k, v, _ := strings.Cut(arg, " ")
			switch strings.ToUpper(k) {
			case "USER":
				user = v
				fmt.Fprintf(w, "381 password required\r\n")
			case "PASS":
				if user == s.user && v == s.pass {
					authed = true
					fmt.Fprintf(w, "281 ok\r\n")
				} else {
					fmt.Fprintf(w, "481 authentication failed\r\n")
				}
			}
		case "BODY":
			if !authed {
				fmt.Fprintf(w, "480 authentication required\r\n")
				break
			}
			id := strings.Trim(arg, "<>")
			s.mu.Lock()
			body, ok := s.arts[id]
			s.mu.Unlock()
			if !ok {
				fmt.Fprintf(w, "430 no such article\r\n")
				break
			}
			s.served.Add(1)
			fmt.Fprintf(w, "222 0 <%s>\r\n", id)
			for _, l := range strings.Split(strings.TrimSuffix(body, "\r\n"), "\r\n") {
				if strings.HasPrefix(l, ".") {
					l = "." + l // dot-stuffing
				}
				w.WriteString(l + "\r\n")
			}
			w.WriteString(".\r\n")
		case "QUIT":
			s.quits.Add(1)
			fmt.Fprintf(w, "205 bye\r\n")
			w.Flush()
			return
		default:
			fmt.Fprintf(w, "500 unknown command\r\n")
		}
		if err := w.Flush(); err != nil {
			return
		}
	}
}

// yencPart: one article the way posting tools make it. Leading dots stay unescaped (the server dot-stuffs them).
func yencPart(name string, data []byte, part, total int, begin, fileSize int64) string {
	var b strings.Builder
	fmt.Fprintf(&b, "=ybegin part=%d total=%d line=128 size=%d name=%s\r\n", part, total, fileSize, name)
	fmt.Fprintf(&b, "=ypart begin=%d end=%d\r\n", begin+1, begin+int64(len(data)))
	col := 0
	for _, c := range data {
		e := c + 42
		switch e {
		case 0, '\n', '\r', '=':
			b.WriteByte('=')
			b.WriteByte(e + 64)
			col += 2
		default:
			b.WriteByte(e)
			col++
		}
		if col >= 128 {
			b.WriteString("\r\n")
			col = 0
		}
	}
	if col > 0 {
		b.WriteString("\r\n")
	}
	fmt.Fprintf(&b, "=yend size=%d part=%d pcrc32=%08x\r\n", len(data), part, crc32.ChecksumIEEE(data))
	return b.String()
}

type nzbTestFile struct {
	name string
	data []byte
}

// post: the files as articles of partSize on the servers; skip(server, file, part) = that server lacks the article,
// damage(...) = it has it with a broken byte. Returns the .nzb path.
func post(t *testing.T, dir string, files []nzbTestFile, partSize int, servers []*newsServer,
	skip func(srv, file, part int) bool, damage func(srv, file, part int) bool) string {
	t.Helper()
	var x strings.Builder
	x.WriteString(`<?xml version="1.0" encoding="iso-8859-1" ?>` + "\n" + `<!DOCTYPE nzb PUBLIC "-//newzBin//DTD NZB 1.1//EN" "http://www.newzbin.com/DTD/nzb/nzb-1.1.dtd">` + "\n")
	x.WriteString(`<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">` + "\n")
	for fi, f := range files {
		total := (len(f.data) + partSize - 1) / partSize
		fmt.Fprintf(&x, `<file poster="t" date="1700000000" subject="[1/%d] - &quot;%s&quot; yEnc (1/%d)"><groups><group>alt.binaries.test</group></groups><segments>`+"\n", len(files), f.name, total)
		// in reverse order: the client must sort by number
		for p := total; p >= 1; p-- {
			beg := (p - 1) * partSize
			end := min(beg+partSize, len(f.data))
			id := fmt.Sprintf("%s.%d.%d@test", strings.ReplaceAll(f.name, " ", "_"), fi, p)
			art := yencPart(f.name, f.data[beg:end], p, total, int64(beg), int64(len(f.data)))
			for si, s := range servers {
				if skip != nil && skip(si, fi, p) {
					continue
				}
				a := art
				if damage != nil && damage(si, fi, p) {
					d := append([]byte(nil), f.data[beg:end]...)
					d[len(d)/2] ^= 0x55
					// the broken data with the ORIGINAL checksum
					a = strings.Replace(yencPart(f.name, d, p, total, int64(beg), int64(len(f.data))),
						fmt.Sprintf("pcrc32=%08x", crc32.ChecksumIEEE(d)), fmt.Sprintf("pcrc32=%08x", crc32.ChecksumIEEE(f.data[beg:end])), 1)
				}
				s.mu.Lock()
				s.arts[id] = a
				s.mu.Unlock()
			}
			fmt.Fprintf(&x, `<segment bytes="%d" number="%d">%s</segment>`+"\n", len(art), p, id)
		}
		x.WriteString("</segments></file>\n")
	}
	x.WriteString("</nzb>\n")
	p := filepath.Join(dir, "Test Release.nzb")
	if err := os.WriteFile(p, []byte(x.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

type newsEnv struct {
	t      *testing.T
	state  string
	ldir   string
	in     string // where the .nzb files are
	sec    *MemSecrets
	news   []*newsServer
	px     []*proxy
	ids    []string
	conns  int
	proto  string
	accept bool
}

func newNewsEnv(t *testing.T, n int) *newsEnv {
	base := t.TempDir()
	ev := &newsEnv{t: t, state: filepath.Join(base, "state"), ldir: filepath.Join(base, "dl"), in: filepath.Join(base, "in"), sec: NewMemSecrets(), conns: 4, proto: "nntp"}
	os.MkdirAll(ev.ldir, 0o755)
	os.MkdirAll(ev.in, 0o755)
	for i := 0; i < n; i++ {
		s := startNews(t, "u", "secret", nil)
		ev.news = append(ev.news, s)
		ev.px = append(ev.px, startProxy(t, s.addr))
	}
	return ev
}

func (ev *newsEnv) engine(s Settings) *Engine {
	ev.t.Helper()
	e, err := New(ev.state, ev.sec)
	if err != nil {
		ev.t.Fatal(err)
	}
	if _, err := e.SetSettings(s); err != nil {
		ev.t.Fatal(err)
	}
	if ev.ids == nil {
		pw := "secret"
		for i, px := range ev.px {
			sv, err := e.SaveServer(Server{Name: fmt.Sprintf("news%d", i+1), Proto: ev.proto, Host: "127.0.0.1", Port: px.port(), User: "u", Conns: ev.conns}, &pw)
			if err != nil {
				ev.t.Fatal(err)
			}
			ev.ids = append(ev.ids, sv.ID)
		}
	}
	return e
}

func (ev *newsEnv) out(name string) string { return filepath.Join(ev.ldir, "Test Release", name) }

func waitSettled(t *testing.T, e *Engine, d time.Duration) {
	t.Helper()
	waitFor(t, d, "all items finished", func() bool {
		for _, v := range e.Snapshot() {
			if v.Status != StDone && v.Status != StError {
				return false
			}
		}
		return true
	})
}

// yEnc: every byte value (incl. the critical ones and leading dots) survives encoding, dot-stuffing and decoding.
func TestYEncAllBytes(t *testing.T) {
	data := make([]byte, 0, 4096)
	for i := 0; i < 16; i++ {
		for b := 0; b < 256; b++ {
			data = append(data, byte(b))
		}
	}
	data = append(data, bytes.Repeat([]byte{'.' - 42}, 300)...) // lines that start with a dot
	ev := newNewsEnv(t, 1)
	nzb := post(t, ev.in, []nzbTestFile{{"all.bin", data}}, 1000, ev.news, nil, nil)
	e := ev.engine(settings(1, 1))
	defer e.Close()
	if _, err := e.EnqueueNZB(ev.ids[0], nzb, ev.ldir, true); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e, 30*time.Second)
	checkFile(t, ev.out("all.bin"), data)
}

// The whole .nzb downloads into a folder named after it: exact files, exact sizes, articles checked by CRC32,
// the .nzb copy disappears with the queue items.
func TestNZBDownload(t *testing.T) {
	ev := newNewsEnv(t, 1)
	files := []nzbTestFile{{"Release.part01.rar", rnd(3 << 20)}, {"Release.part02.rar", rnd(1<<20 + 12345)}, {"Release.par2", rnd(20000)}, {"tiny.nfo", rnd(10)}}
	nzb := post(t, ev.in, files, 100<<10, ev.news, nil, nil)
	st := settings(4, 2)
	e := ev.engine(st)
	defer e.Close()
	// paused while the duplicate check runs: a tiny file could otherwise finish in between (flaky on CI)
	paused := st
	paused.ScheduleOn, paused.Schedule = true, []SchedRule{{From: "00:00", To: "24:00", Mode: "pause"}}
	e.SetSettings(paused)
	r, err := e.EnqueueNZB("", nzb, ev.ldir, true)
	if err != nil || r.Added != 4 {
		t.Fatalf("enqueue: %+v %v", r, err)
	}
	if r2, _ := e.EnqueueNZB("", nzb, ev.ldir, true); r2.Dupes != 4 || r2.Added != 0 {
		t.Fatalf("the same .nzb twice: %+v", r2)
	}
	e.SetSettings(st)
	waitDone(t, e, 60*time.Second)
	for _, f := range files {
		checkFile(t, ev.out(f.name), f.data)
	}
	for _, v := range e.Snapshot() {
		if v.Verified != "crc" || v.Size != v.Done || v.Group != "Test Release" || v.Missing != 0 {
			t.Fatalf("item %s: verified=%q size=%d done=%d group=%q missing=%d", v.Name, v.Verified, v.Size, v.Done, v.Group, v.Missing)
		}
	}
	if fi, _ := os.Stat(ev.out("tiny.nfo")); fi.ModTime().Unix() != 1700000000 {
		t.Fatalf("file time is not the post date: %v", fi.ModTime())
	}
	if l, _ := filepath.Glob(filepath.Join(ev.ldir, "Test Release", "*"+partExt)); len(l) > 0 {
		t.Fatalf("partial files left: %v", l)
	}
	l, _ := filepath.Glob(filepath.Join(ev.state, "nzb", "*.nzb"))
	if len(l) != 1 {
		t.Fatalf(".nzb copies: %v", l)
	}
	e.ClearDone()
	if _, err := os.Stat(l[0]); !os.IsNotExist(err) {
		t.Fatal("the .nzb copy stayed after the queue items were cleared")
	}
}

// Connections are repeatedly killed and go silent: everything finishes bit for bit, and articles already on disk
// are not downloaded again (little more than the file itself crosses the network).
func TestNZBSurvivesKillsAndSilence(t *testing.T) {
	ev := newNewsEnv(t, 1)
	data := rnd(12 << 20)
	nzb := post(t, ev.in, []nzbTestFile{{"big.mkv", data}}, 256<<10, ev.news, nil, nil)
	e := ev.engine(settings(4, 1))
	defer e.Close()
	ev.px[0].rate.Store(1 << 20) // 1 MB/s per connection
	e.EnqueueNZB("", nzb, ev.ldir, true)
	stop := make(chan struct{})
	go func() {
		for i := 0; i < 4; i++ {
			select {
			case <-stop:
				return
			case <-time.After(1200 * time.Millisecond):
			}
			if i%2 == 0 {
				ev.px[0].killAll()
			} else {
				ev.px[0].hole.Store(true) // the hotspot goes silent, TCP stays up
				time.Sleep(3 * time.Second)
				ev.px[0].hole.Store(false)
			}
		}
	}()
	waitDone(t, e, 120*time.Second)
	close(stop)
	checkFile(t, ev.out("big.mkv"), data)
	v := item(e, 0)
	if v.Outages == 0 {
		t.Fatal("the outages were not noticed")
	}
	if got := ev.px[0].fromSrv.Load(); got > int64(len(data))*14/10 {
		t.Fatalf("%d MB over the network for a 12 MB file – finished articles were downloaded again", got>>20)
	}
}

// Closing the app (or a crash) midway → the next start continues from the articles already on disk.
func TestNZBRestartContinues(t *testing.T) {
	for _, crash := range []bool{false, true} {
		t.Run(fmt.Sprintf("crash=%v", crash), func(t *testing.T) {
			ev := newNewsEnv(t, 1)
			data := rnd(16 << 20)
			nzb := post(t, ev.in, []nzbTestFile{{"b.iso", data}}, 256<<10, ev.news, nil, nil)
			e := ev.engine(settings(4, 1))
			ev.px[0].rate.Store(2 << 20)
			e.EnqueueNZB("", nzb, ev.ldir, true)
			waitFor(t, 30*time.Second, "half", func() bool { return item(e, 0).Done > 8<<20 })
			if crash {
				time.Sleep(2500 * time.Millisecond)
				e.mu.Lock()
				e.noSave = true
				e.mu.Unlock()
			}
			e.Close()
			before := ev.news[0].served.Load()

			e2 := ev.engine(settings(4, 1))
			defer e2.Close()
			if d := item(e2, 0).Done; d < 4<<20 {
				t.Fatalf("progress lost after restart: %d", d)
			}
			waitDone(t, e2, 60*time.Second)
			checkFile(t, ev.out("b.iso"), data)
			if again := ev.news[0].served.Load() - before; again > 40 { // 64 articles in total
				t.Fatalf("after restart %d of 64 articles downloaded – it did not continue", again)
			}
		})
	}
}

// An article the first server lacks (or has damaged) comes from the second one; one no server has leaves a hole,
// the file is still finished (the .par2 files can repair it) and says so.
func TestNZBMissingArticles(t *testing.T) {
	ev := newNewsEnv(t, 2)
	a, b := rnd(1<<20), rnd(1<<20)
	nzb := post(t, ev.in, []nzbTestFile{{"a.rar", a}, {"b.rar", b}}, 100<<10, ev.news,
		func(srv, file, part int) bool {
			return (srv == 0 && file == 0 && (part == 2 || part == 5)) || // only on the second server
				(file == 1 && part == 3) // on none
		},
		func(srv, file, part int) bool { return srv == 0 && file == 0 && part == 7 }) // damaged on the first one
	s := settings(4, 2)
	s.NzbKeepHopeless = true // no .par2 here: the hole would otherwise give the release up (TestNZBHopeless)
	e := ev.engine(s)
	defer e.Close()
	e.EnqueueNZB(ev.ids[0], nzb, ev.ldir, true)
	waitDone(t, e, 60*time.Second)
	checkFile(t, ev.out("a.rar"), a)
	got, _ := os.ReadFile(ev.out("b.rar"))
	want := append([]byte(nil), b...)
	copy(want[200<<10:300<<10], make([]byte, 100<<10)) // article 3 = zeros
	if !bytes.Equal(got, want) {
		t.Fatal("b.rar: wrong content around the missing article")
	}
	for _, v := range e.Snapshot() {
		switch v.Name {
		case "a.rar":
			if v.Missing != 0 || v.Verified != "crc" {
				t.Fatalf("a.rar: missing=%d verified=%q", v.Missing, v.Verified)
			}
		case "b.rar":
			if v.Missing != 1 || v.Verified != "" || !strings.Contains(v.Note, "par2") {
				t.Fatalf("b.rar: missing=%d verified=%q note=%q", v.Missing, v.Verified, v.Note)
			}
		}
	}
}

// A file no server has at all = an error, not an empty "done" file.
func TestNZBAllMissing(t *testing.T) {
	ev := newNewsEnv(t, 1)
	nzb := post(t, ev.in, []nzbTestFile{{"gone.rar", rnd(300 << 10)}}, 100<<10, ev.news, func(int, int, int) bool { return true }, nil)
	e := ev.engine(settings(4, 1))
	defer e.Close()
	e.EnqueueNZB("", nzb, ev.ldir, true)
	waitSettled(t, e, 30*time.Second)
	if v := item(e, 0); v.Status != StError {
		t.Fatalf("status %s", v.Status)
	}
}

// Wrong password = an error right away, no endless retrying.
func TestNZBLoginRejected(t *testing.T) {
	ev := newNewsEnv(t, 1)
	nzb := post(t, ev.in, []nzbTestFile{{"x.rar", rnd(300 << 10)}}, 100<<10, ev.news, nil, nil)
	e := ev.engine(settings(4, 1))
	defer e.Close()
	if _, err := e.SaveServer(Server{ID: ev.ids[0], Name: "news1", Proto: "nntp", Host: "127.0.0.1", Port: ev.px[0].port(), User: "u", Conns: 4}, ptr("bad")); err != nil {
		t.Fatal(err)
	}
	e.EnqueueNZB("", nzb, ev.ldir, true)
	waitSettled(t, e, 30*time.Second)
	if v := item(e, 0); v.Status != StError || !strings.Contains(v.Error, "login rejected") {
		t.Fatalf("status %s: %s", v.Status, v.Error)
	}
}

// More connections set than the provider allows: the extra ones are refused ("502"), the rest finish the job.
func TestNZBTooManyConnections(t *testing.T) {
	ev := newNewsEnv(t, 1)
	ev.conns = 8
	ev.news[0].maxConns.Store(2)
	data := rnd(2 << 20)
	nzb := post(t, ev.in, []nzbTestFile{{"c.rar", data}}, 100<<10, ev.news, nil, nil)
	e := ev.engine(settings(4, 1))
	defer e.Close()
	e.EnqueueNZB("", nzb, ev.ldir, true)
	waitDone(t, e, 60*time.Second)
	checkFile(t, ev.out("c.rar"), data)
	if ev.news[0].tooMany.Load() == 0 {
		t.Fatal("the test did not exceed the connection limit")
	}
}

// Encrypted NNTP with a self-signed certificate: asks like for an SSH fingerprint, then downloads.
func TestNZBTLSCertificate(t *testing.T) {
	cert := selfSigned(t)
	base := t.TempDir()
	ev := &newsEnv{t: t, state: filepath.Join(base, "state"), ldir: filepath.Join(base, "dl"), in: base, sec: NewMemSecrets(), conns: 2, proto: "nntps"}
	s := startNews(t, "u", "secret", &cert)
	ev.news = []*newsServer{s}
	ev.px = []*proxy{startProxy(t, s.addr)}
	data := rnd(500 << 10)
	nzb := post(t, ev.in, []nzbTestFile{{"s.rar", data}}, 100<<10, ev.news, nil, nil)
	e := ev.engine(settings(2, 1))
	defer e.Close()
	if _, err := e.Home(ev.ids[0]); err == nil {
		t.Fatal("expected a certificate prompt")
	}
	hp := e.PendingHostKey(ev.ids[0])
	if hp == nil || !hp.Cert || e.AcceptHost(ev.ids[0], hp.Fingerprint) != nil {
		t.Fatal("cannot confirm the certificate")
	}
	if c := e.Caps(ev.ids[0]); !c.News {
		t.Fatalf("caps: %+v", c)
	}
	e.EnqueueNZB("", nzb, ev.ldir, true)
	waitDone(t, e, 30*time.Second)
	checkFile(t, ev.out("s.rar"), data)
}

// Not an .nzb → a clear error, nothing queued.
func TestNZBInvalid(t *testing.T) {
	ev := newNewsEnv(t, 1)
	e := ev.engine(settings(1, 1))
	defer e.Close()
	p := filepath.Join(ev.in, "bad.nzb")
	os.WriteFile(p, []byte("<html>not an nzb</html>"), 0o644)
	if _, err := e.EnqueueNZB("", p, ev.ldir, true); err == nil {
		t.Fatal("an invalid .nzb was accepted")
	}
	if len(e.Snapshot()) != 0 {
		t.Fatal("something was queued")
	}
}

func ptr(s string) *string { return &s }

// More missing than the .par2 recovery volumes can replace → the rest of the release is given up and not
// downloaded; within what can be repaired (or with the setting off) everything downloads.
func TestNZBHopeless(t *testing.T) {
	for _, tc := range []struct {
		name     string
		missing  int  // articles of a.rar on no server (100 kB each)
		keep     bool // NzbKeepHopeless
		hopeless bool
	}{
		{"cannot-be-repaired", 3, false, true},
		{"repairable", 1, false, false},
		{"setting-off", 3, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev := newNewsEnv(t, 2)
			files := []nzbTestFile{
				{"rel.vol00+02.par2", rnd(200 << 10)}, // 200 kB of recovery data – listed first, downloaded last
				{"rel.part2.rar", rnd(1 << 20)},
				{"rel.part1.rar", rnd(1 << 20)},
				{"rel.par2", rnd(5000)},
			}
			nzb := post(t, ev.in, files, 100<<10, ev.news, func(srv, file, part int) bool { return file == 2 && part <= tc.missing }, nil)
			s := settings(4, 1)
			s.NzbKeepHopeless = tc.keep
			s.NzbNoRepair = true // fake .par2 files: this tests the size estimate alone
			e := ev.engine(s)
			defer e.Close()
			var order []string
			var omu sync.Mutex
			testOnStart = func(r string) { omu.Lock(); order = append(order, r); omu.Unlock() }
			defer func() { testOnStart = nil }()
			e.EnqueueNZB("", nzb, ev.ldir, true)
			waitSettled(t, e, 60*time.Second)
			if want := []string{"Test Release/rel.par2", "Test Release/rel.part1.rar"}; len(order) < 2 || order[0] != want[0] || order[1] != want[1] {
				t.Fatalf("download order: %v", order)
			}
			st := map[string]ItemView{}
			for _, v := range e.Snapshot() {
				st[v.Name] = v
			}
			if v := st["rel.part1.rar"]; v.Status != StDone || v.Missing != tc.missing {
				t.Fatalf("part1: %s missing=%d", v.Status, v.Missing)
			}
			for _, n := range []string{"rel.part2.rar", "rel.vol00+02.par2"} {
				v := st[n]
				if tc.hopeless {
					if v.Status != StError || !strings.Contains(v.Error, "cannot be repaired") {
						t.Fatalf("%s: %s %q", n, v.Status, v.Error)
					}
					if _, err := os.Stat(ev.out(n)); err == nil {
						t.Fatalf("%s was downloaded anyway", n)
					}
				} else if v.Status != StDone {
					t.Fatalf("%s: %s %q", n, v.Status, v.Error)
				}
			}
			if tc.hopeless {
				if got := ev.news[0].served.Load() + ev.news[1].served.Load(); got > 1+10 {
					t.Fatalf("%d articles downloaded – the hopeless rest was fetched", got)
				}
			}
		})
	}
}

// A long run of articles the server does not have: "430 no such article" replies are tiny (a few dozen bytes),
// far below the data-flow watchdog's minimum – yet they prove the link lives. They must not be taken for a dead
// connection (that reconnected forever and used up the provider's connection limit).
func TestNZBMissingRunIsNotAnOutage(t *testing.T) {
	ev := newNewsEnv(t, 1)
	ev.conns = 1
	ev.news[0].delay.Store(int64(120 * time.Millisecond)) // ~12 replies within the 1.5 s window = ~400 B
	a := rnd(6 << 10)
	nzb := post(t, ev.in, []nzbTestFile{{"a.bin", a}}, 128, ev.news, func(_, _, part int) bool { return part > 1 }, nil)
	s := settings(1, 1)
	s.NzbKeepHopeless = true
	e := ev.engine(s)
	defer e.Close()
	e.EnqueueNZB("", nzb, ev.ldir, true)
	waitSettled(t, e, 60*time.Second)
	v := item(e, 0)
	if v.Status != StDone || v.Missing != 47 || v.Outages != 0 || v.Attempts != 0 {
		t.Fatalf("status %s, missing %d, outages %d, attempts %d (%s)", v.Status, v.Missing, v.Outages, v.Attempts, v.Error)
	}
	if n := ev.px[0].accepted.Load(); n != 1 {
		t.Fatalf("%d connections for one – it reconnected", n)
	}
}

// Closing the app says QUIT to the news server, so the provider frees the connection at once.
func TestNZBQuitOnClose(t *testing.T) {
	ev := newNewsEnv(t, 1)
	nzb := post(t, ev.in, []nzbTestFile{{"q.bin", rnd(200 << 10)}}, 100<<10, ev.news, nil, nil)
	e := ev.engine(settings(1, 1))
	e.EnqueueNZB("", nzb, ev.ldir, true)
	waitDone(t, e, 30*time.Second)
	e.Close()
	waitFor(t, 5*time.Second, "QUIT", func() bool { return ev.news[0].quits.Load() > 0 })
}

// A broken / hostile server cannot make Tenaxfer hold more than maxPart of one article in memory.
func TestYEncSizeCap(t *testing.T) {
	d := yDecoder{}
	if err := d.line([]byte(fmt.Sprintf("=ybegin line=128 size=%d name=x", int64(maxPart)+1))); err != errBadArticle {
		t.Fatalf("a %d B single-part article was accepted: %v", maxPart+1, err)
	}
	d = yDecoder{}
	d.line([]byte("=ybegin line=128 size=10 name=x"))
	if err := d.line(bytes.Repeat([]byte{'a'}, 11)); err != errBadArticle {
		t.Fatalf("more data than announced was accepted: %v", err)
	}
}

// Several different files with the same name in one .nzb: each is kept, as "name (1).ext", "name (2).ext" –
// whatever the "file already exists" setting (overwrite included).
func TestNZBSameNames(t *testing.T) {
	ev := newNewsEnv(t, 1)
	a, b, c := rnd(150<<10), rnd(70<<10), rnd(5)
	nzb := post(t, ev.in, []nzbTestFile{{"video.mkv", a}, {"video.mkv", b}, {"video.mkv", c}}, 100<<10, ev.news, nil, nil)
	s := settings(2, 2)
	s.Conflict = "overwrite"
	e := ev.engine(s)
	defer e.Close()
	if r, err := e.EnqueueNZB("", nzb, ev.ldir, true); err != nil || r.Added != 3 {
		t.Fatalf("enqueue: %+v %v", r, err)
	}
	waitDone(t, e, 30*time.Second)
	checkFile(t, ev.out("video.mkv"), a)
	checkFile(t, ev.out("video (1).mkv"), b)
	checkFile(t, ev.out("video (2).mkv"), c)
}

// A crafted .nzb with tens of thousands of files of one name is queued quickly (no quadratic renaming).
func TestNZBManySameNamesFast(t *testing.T) {
	ev := newNewsEnv(t, 1)
	var x strings.Builder
	x.WriteString(`<?xml version="1.0" encoding="utf-8"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">`)
	const n = 30000
	for i := 0; i < n; i++ {
		fmt.Fprintf(&x, `<file subject="&quot;x.bin&quot; yEnc (1/1)"><segments><segment bytes="10" number="1">%d@t</segment></segments></file>`, i)
	}
	x.WriteString(`</nzb>`)
	p := filepath.Join(ev.in, "many.nzb")
	os.WriteFile(p, []byte(x.String()), 0o644)
	s := settings(1, 1)
	e := ev.engine(s)
	defer e.Close()
	e.StopAll()
	st := time.Now()
	r, err := e.EnqueueNZB("", p, ev.ldir, true)
	if err != nil || r.Added != n {
		t.Fatalf("%+v %v", r, err)
	}
	if d := time.Since(st); d > 10*time.Second {
		t.Fatalf("queueing %d same-named files took %v", n, d)
	}
	names := map[string]bool{}
	for _, v := range e.Snapshot() {
		if names[v.Name] {
			t.Fatalf("two items named %s", v.Name)
		}
		names[v.Name] = true
	}
}

// Several files from one news server at once: its connections are split evenly (7 conns, 3 files → 3+2+2),
// not all held by the file that started first while the others wait with 0.
func TestNZBFairShare(t *testing.T) {
	ev := newNewsEnv(t, 1)
	ev.conns = 7
	ev.news[0].delay.Store(int64(3 * time.Millisecond))
	files := []nzbTestFile{{"a.rar", rnd(4 << 20)}, {"b.rar", rnd(4 << 20)}, {"c.rar", rnd(4 << 20)}}
	nzb := post(t, ev.in, files, 32<<10, ev.news, nil, nil)
	e := ev.engine(settings(4, 3))
	defer e.Close()
	if _, err := e.EnqueueNZB("", nzb, ev.ldir, true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 60*time.Second, "the 7 connections split 3+2+2 among the 3 files", func() bool {
		var act, tot []int
		for _, v := range e.Snapshot() {
			if v.Status == StRunning {
				act, tot = append(act, v.Active), append(tot, v.Total)
			}
		}
		slices.Sort(act)
		slices.Sort(tot)
		return slices.Equal(act, []int{2, 2, 3}) && slices.Equal(tot, []int{2, 2, 3})
	})
	waitDone(t, e, 120*time.Second)
	for _, f := range files {
		checkFile(t, ev.out(f.name), f.data)
	}
}

// The exact split: the odd connections go to the files that started first; leaving gives them to the rest.
func TestFairShareSplit(t *testing.T) {
	f := newFairShare()
	a, leaveA := f.join("s")
	b, _ := f.join("s")
	c, _ := f.join("s")
	other, _ := f.join("x")
	got := []int{f.share(a, 16), f.share(b, 16), f.share(c, 16), f.share(other, 16)}
	if !slices.Equal(got, []int{6, 5, 5, 16}) {
		t.Fatalf("16 conns among 3 files: %v", got)
	}
	if got := []int{f.share(a, 2), f.share(b, 2), f.share(c, 2)}; !slices.Equal(got, []int{1, 1, 0}) {
		t.Fatalf("2 conns among 3 files: %v", got)
	}
	leaveA()
	leaveA()
	if got := []int{f.share(a, 16), f.share(b, 16), f.share(c, 16)}; !slices.Equal(got, []int{16, 8, 8}) {
		t.Fatalf("after one left: %v", got)
	}
}
