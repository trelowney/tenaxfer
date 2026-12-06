package engine

import (
	"crypto/ed25519"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// --- testovací SSH/SFTP server (in-process) ---

type testServer struct {
	ln   net.Listener
	addr string
	// hashCmds: které hash příkazy "server" umí (nil = jen sha256sum, prázdná mapa = žádný)
	hashCmds  map[string]bool
	execs     atomic.Int32
	execNow   atomic.Int32 // právě běžící hashe
	execMax   atomic.Int32 // nejvíc souběžných hashů (musí zůstat 1)
	killExec  atomic.Int32
	hashDelay atomic.Int64 // ns: jak dlouho "server" počítá hash (velký soubor na pomalém disku) // tolik příštích hash příkazů "spadne" uprostřed: server zavře celé spojení
}

func startServer(t *testing.T, user, pass string) *testServer {
	t.Helper()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
			if c.User() == user && string(p) == pass {
				return nil, nil
			}
			return nil, io.EOF
		},
	}
	cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &testServer{ln: ln, addr: ln.Addr().String()}
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			go s.handle(nc, cfg)
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return s
}

func (s *testServer) handle(nc net.Conn, cfg *ssh.ServerConfig) {
	sc, chans, reqs, err := ssh.NewServerConn(nc, cfg)
	if err != nil {
		nc.Close()
		return
	}
	defer sc.Close()
	go func() {
		for r := range reqs { // keepalive@openssh.com → odpovědět
			if r.WantReply {
				r.Reply(true, nil)
			}
		}
	}()
	for nch := range chans {
		if nch.ChannelType() != "session" {
			nch.Reject(ssh.UnknownChannelType, "")
			continue
		}
		ch, creqs, err := nch.Accept()
		if err != nil {
			continue
		}
		go func() {
			for r := range creqs {
				switch r.Type {
				case "subsystem":
					if string(r.Payload[4:]) == "sftp" {
						r.Reply(true, nil)
						srv, _ := sftp.NewServer(ch)
						srv.Serve()
						srv.Close()
						ch.Close()
						return
					}
					r.Reply(false, nil)
				case "exec":
					r.Reply(true, nil)
					n := binary.BigEndian.Uint32(r.Payload)
					cmd := string(r.Payload[4 : 4+n])
					// klient posílá `sh -c '<wrapper>' spojka <limit s> '<text>' 'sha256sum' '--' '<cesta>'`;
					// hash spočítá test sám → funguje i na Windows
					code := uint32(127)
					s.execs.Add(1)
					if s.killExec.Add(-1) >= 0 {
						nc.Close() // výpadek přesně během výpočtu hashe
						return
					}
					now := s.execNow.Add(1)
					for m := s.execMax.Load(); now > m && !s.execMax.CompareAndSwap(m, now); m = s.execMax.Load() {
					}
					time.Sleep(time.Duration(s.hashDelay.Load()))
					s.execNow.Add(-1)
					allowed := s.hashCmds
					if allowed == nil {
						allowed = map[string]bool{"sha256sum": true}
					}
					if i := strings.Index(cmd, " spojka "); strings.HasPrefix(cmd, "sh -c ") && i > 0 {
						if a := shUnquote(cmd[i+len(" spojka "):]); len(a) == 5 && a[3] == "--" && allowed[a[2]] && (a[2] == "sha256sum" || a[2] == "md5sum") {
							a = a[1:] // bez limitu
							if b, err := os.ReadFile(a[3]); err == nil {
								if a[1] == "md5sum" {
									fmt.Fprintf(ch, "%x  %s\n", md5.Sum(b), a[3])
								} else {
									fmt.Fprintf(ch, "%x  %s\n", sha256.Sum256(b), a[3])
								}
								code = 0
							} else {
								code = 1
							}
						}
					}
					st := make([]byte, 4)
					binary.BigEndian.PutUint32(st, code)
					ch.SendRequest("exit-status", false, st)
					ch.Close()
					return
				default:
					if r.WantReply {
						r.Reply(false, nil)
					}
				}
			}
		}()
	}
}

// --- rozbitá síť: proxy mezi klientem a serverem ---

type proxy struct {
	ln       net.Listener
	target   string
	mu       sync.Mutex
	conns    map[net.Conn]net.Conn
	hole     atomic.Bool  // "hotspot ticho": nic neprojde, spojení zůstanou otevřená
	rate     atomic.Int64 // B/s na směr a SPOJENÍ (0 = bez limitu)
	maxConns atomic.Int32 // >0: další spojení nad limit se hned zavře (přetížený server / pomalý handshake)
	// link: B/s na směr SDÍLENÉ všemi spojeními – jako skutečný hotspot (jedna linka pro všechny)
	link     atomic.Int64
	linkMu   sync.Mutex
	linkNext map[*atomic.Int64]time.Time
	fromSrv  atomic.Int64 // bajtů ze serveru ke klientovi
	toSrv    atomic.Int64
	accepted atomic.Int64
}

func startProxy(t *testing.T, target string) *proxy {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{ln: ln, target: target, conns: map[net.Conn]net.Conn{}}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			p.accepted.Add(1)
			go p.serve(c)
		}
	}()
	t.Cleanup(func() { ln.Close(); p.killAll() })
	return p
}

func (p *proxy) port() int { return p.ln.Addr().(*net.TCPAddr).Port }

func (p *proxy) serve(c net.Conn) {
	s, err := net.Dial("tcp", p.target)
	if err != nil {
		c.Close()
		return
	}
	p.mu.Lock()
	if m := p.maxConns.Load(); m > 0 && len(p.conns) >= int(m) {
		p.mu.Unlock()
		c.Close()
		s.Close()
		return
	}
	p.conns[c] = s
	p.mu.Unlock()
	go p.pipe(s, c, &p.toSrv)
	p.pipe(c, s, &p.fromSrv)
	p.mu.Lock()
	delete(p.conns, c)
	p.mu.Unlock()
}

func (p *proxy) pipe(dst, src net.Conn, ctr *atomic.Int64) {
	defer dst.Close()
	defer src.Close()
	buf := make([]byte, 16<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			for p.hole.Load() { // díra: data se zadrží, nic neprojde, TCP nespadne
				time.Sleep(10 * time.Millisecond)
			}
			if r := p.rate.Load(); r > 0 {
				time.Sleep(time.Duration(float64(n) / float64(r) * float64(time.Second)))
			}
			if r := p.link.Load(); r > 0 { // fronta na sdílené lince
				p.linkMu.Lock()
				if p.linkNext == nil {
					p.linkNext = map[*atomic.Int64]time.Time{}
				}
				at := p.linkNext[ctr]
				if now := time.Now(); at.Before(now) {
					at = now
				}
				at = at.Add(time.Duration(float64(n) / float64(r) * float64(time.Second)))
				p.linkNext[ctr] = at
				p.linkMu.Unlock()
				time.Sleep(time.Until(at))
			}
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
			ctr.Add(int64(n))
		}
		if err != nil {
			return
		}
	}
}

func (p *proxy) killAll() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := len(p.conns)
	for c, s := range p.conns {
		c.Close()
		s.Close()
		delete(p.conns, c)
	}
	return n
}

func (p *proxy) open() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.conns)
}

// shUnquote: rozdělí řetězec slov v '…' (s '\” uvnitř) – přesně to, co tvoří shQuote.
func shUnquote(s string) []string {
	var out []string
	var cur strings.Builder
	in, have := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case in && c == '\'':
			in = false
		case in:
			cur.WriteByte(c)
		case c == '\'':
			in, have = true, true
		case c == '\\' && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
			have = true
		case c == ' ':
			if have {
				out = append(out, cur.String())
				cur.Reset()
				have = false
			}
		default:
			cur.WriteByte(c)
			have = true
		}
	}
	if have {
		out = append(out, cur.String())
	}
	return out
}
