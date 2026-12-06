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

// --- test SSH/SFTP server (in-process) ---

type testServer struct {
	ln   net.Listener
	addr string
	// hashCmds: which hash commands the "server" supports (nil = only sha256sum, empty map = none)
	hashCmds  map[string]bool
	execs     atomic.Int32
	execNow   atomic.Int32 // hashes running right now
	execMax   atomic.Int32 // most concurrent hashes (must stay 1)
	killExec  atomic.Int32 // this many next hash commands "crash" midway: the server closes the whole connection
	hashDelay atomic.Int64 // ns: how long the "server" computes a hash (a big file on a slow disk)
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
		for r := range reqs { // keepalive@openssh.com → reply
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
					// the client sends `sh -c '<wrapper>' tenaxfer <limit s> '<text>' 'sha256sum' '--' '<path>'`;
					// the test computes the hash itself → works on Windows too
					code := uint32(127)
					s.execs.Add(1)
					if s.killExec.Add(-1) >= 0 {
						nc.Close() // outage exactly during hash computation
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
					if i := strings.Index(cmd, " tenaxfer "); strings.HasPrefix(cmd, "sh -c ") && i > 0 {
						if a := shUnquote(cmd[i+len(" tenaxfer "):]); len(a) == 5 && a[3] == "--" && allowed[a[2]] && (a[2] == "sha256sum" || a[2] == "md5sum") {
							a = a[1:] // no limit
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

// --- broken network: a proxy between client and server ---

type proxy struct {
	ln       net.Listener
	target   string
	mu       sync.Mutex
	conns    map[net.Conn]net.Conn
	hole     atomic.Bool  // "hotspot silence": nothing passes, connections stay open
	rate     atomic.Int64 // B/s per direction and CONNECTION (0 = no limit)
	maxConns atomic.Int32 // >0: further connections over the limit close immediately (overloaded server / slow handshake)
	// link: B/s per direction SHARED by all connections – like a real hotspot (one link for everyone)
	link     atomic.Int64
	linkMu   sync.Mutex
	linkNext map[*atomic.Int64]time.Time
	fromSrv  atomic.Int64 // bytes from the server to the client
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
			for p.hole.Load() { // a hole: data is held back, nothing passes, TCP stays up
				time.Sleep(10 * time.Millisecond)
			}
			if r := p.rate.Load(); r > 0 {
				time.Sleep(time.Duration(float64(n) / float64(r) * float64(time.Second)))
			}
			if r := p.link.Load(); r > 0 { // queue on the shared link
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

// shUnquote: splits a string of words in '…' (embedded single quotes escaped the shell way) – exactly what shQuote produces.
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
