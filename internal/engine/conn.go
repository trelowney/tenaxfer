package engine

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// A mobile hotspot outage typically does NOT show up as a closed TCP connection – packets just stop.
// Hence: SSH keepalive every keepEvery; no reply (and not a single byte) within keepWait => the connection is
// closed hard, which unblocks every running sftp call (they return an error) and the segment resumes.
type timeouts struct {
	keepEvery, keepWait, dial time.Duration
	iface, ifaceDesc          string // network interface ("" = as Windows decides) + adapter description
	primary                   bool   // this is the main interface from settings (watched for the fallback)
	usage                     func(iface string) *ifCounter
	result                    func(err error) // result of connecting via the main interface
}

// Overrides for tests (0 = from settings).
var (
	KeepaliveEvery   time.Duration
	KeepaliveTimeout time.Duration
	DialTimeout      time.Duration
)

func timeoutsFrom(s Settings) timeouts {
	t := timeouts{keepEvery: time.Duration(s.KeepaliveSec) * time.Second, keepWait: time.Duration(s.KeepaliveWaitSec) * time.Second,
		dial: time.Duration(s.ConnectTimeoutSec) * time.Second}
	if KeepaliveEvery > 0 {
		t.keepEvery = KeepaliveEvery
	}
	if KeepaliveTimeout > 0 {
		t.keepWait = KeepaliveTimeout
	}
	if DialTimeout > 0 {
		t.dial = DialTimeout
	}
	return t
}

// traffic: bytes on the sockets of one connection (for FTP the data connections too) – shows
// whether data is really flowing.
type traffic struct {
	rx, tx atomic.Int64
	lastRx atomic.Int64 // unix nano of the last received byte
}

// countConn counts bytes on a socket (both directions).
type countConn struct {
	net.Conn
	t    *traffic
	sink *ifCounter // interface data counter (mobile plan)
	k    *sockets
}

func (c *countConn) Close() error {
	if c.k != nil {
		c.k.drop(c) // closed data connections need not be kept
	}
	return c.Conn.Close()
}

func (c *countConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 {
		c.t.rx.Add(int64(n))
		c.t.lastRx.Store(time.Now().UnixNano())
		if c.sink != nil {
			c.sink.rx.Add(int64(n))
		}
	}
	return n, err
}

func (c *countConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.t.tx.Add(int64(n))
	if c.sink != nil && n > 0 {
		c.sink.tx.Add(int64(n))
	}
	return n, err
}

// sockets: all TCP connections of one Conn (SFTP one, FTP control + data, HTTP several).
// They close together – which unblocks everything waiting on them.
type sockets struct {
	v4first bool // web links: IPv4 first – file hosts often refuse IPv6 tunnels / VPN ranges (1fichier: 403)
	// web links: may this host name lead into the local network (loopback, private, link-local, CGNAT)?
	// nil = no limit. Only the hosts of the user's own links may – a file host's page or redirect must not
	// send Tenaxfer to the router or a NAS.
	privOK func(host string) bool
	tm     timeouts
	tr     *traffic
	mu     sync.Mutex
	list   []net.Conn
	closed bool
}

// dial: TCP over the chosen interface, the name is resolved on every call. main = the main
// (control) connection – only its failure counts as an interface outage.
func (k *sockets) dial(ctx context.Context, label, address string, main bool) (net.Conn, error) {
	d := net.Dialer{Timeout: k.tm.dial, KeepAlive: 10 * time.Second}
	report := func(err error) {
		if main && k.tm.primary && k.tm.result != nil {
			k.tm.result(err)
		}
	}
	network, err := ifaceDialer(k.tm.iface, k.tm.ifaceDesc, &d)
	if err != nil {
		logf("connecting to %s: %v", label, err)
		report(err)
		return nil, err // the interface is down = outage, keep trying (not fatal)
	}
	if k.privOK != nil {
		h, _, _ := net.SplitHostPort(address)
		if !linkAnyLocal && !k.privOK(strings.TrimPrefix(strings.ToLower(h), "www.")) {
			prev := d.Control
			d.Control = func(nw, a string, c syscall.RawConn) error {
				if ap, err := netip.ParseAddrPort(a); err == nil && localAddr(ap.Addr()) {
					return fatal(Errf("%s leads into the local network (%s) – refused; such a link must be added directly", h, ap.Addr()))
				}
				if prev != nil {
					return prev(nw, a, c)
				}
				return nil
			}
		}
	}
	var nc net.Conn
	if k.v4first && network == "tcp" {
		nc, err = d.DialContext(ctx, "tcp4", address)
		if err != nil && ctx.Err() == nil && !IsFatal(err) {
			nc, err = d.DialContext(ctx, "tcp6", address)
		}
	} else {
		nc, err = d.DialContext(ctx, network, address)
	}
	if err != nil {
		if ctx.Err() == nil {
			logf("connecting to %s failed: %v", label, err)
			report(err)
		}
		return nil, err
	}
	cc := &countConn{Conn: nc, t: k.tr}
	if k.tm.usage != nil {
		cc.sink = k.tm.usage(ifaceOfLocal(nc.LocalAddr()))
	}
	k.tr.lastRx.Store(time.Now().UnixNano())
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed {
		nc.Close()
		return nil, net.ErrClosed
	}
	cc.k = k
	k.list = append(k.list, cc)
	return cc, nil
}

func (k *sockets) drop(c net.Conn) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for i, x := range k.list {
		if x == c {
			k.list = append(k.list[:i], k.list[i+1:]...)
			return
		}
	}
}

func (k *sockets) closeAll() {
	k.mu.Lock()
	k.closed = true
	l := k.list
	k.list = nil
	k.mu.Unlock()
	for _, c := range l {
		c.Close()
	}
}

type Conn struct {
	ServerID string
	label    string // user@host (via interface) – for the log
	tr       *traffic
	socks    *sockets
	ssh      *ssh.Client // SFTP only (commands on the server, keepalive)
	nntp     *nntpClient // news server only
	FS       RemoteFS
	ping     func() error // per-protocol keepalive; nil = data-flow watchdog only
	dead     atomic.Bool
	done     chan struct{}
	waiting  atomic.Int32 // >0 = a segment waits for the speed limiter (silence is intended, not an outage)
	replies  atomic.Int64 // complete replies from the server (NNTP: "430 no such article" is tiny but proves the link lives)
	tm       timeouts
	once     sync.Once
	lastUse  time.Time
}

func (c *Conn) Close() {
	c.once.Do(func() {
		c.dead.Store(true)
		close(c.done)
		if c.nntp != nil {
			c.nntp.quit() // the provider frees the connection right away (otherwise it may count it for minutes)
		}
		c.socks.closeAll() // hard: unblocks everything waiting on the socket
		if c.FS != nil {
			c.FS.Close()
		}
		if c.ssh != nil {
			c.ssh.Close()
		}
	})
}

func (c *Conn) Dead() bool { return c.dead.Load() }

// Exec runs a command on the server (for sha256sum). Returns stdout.
//
// The command runs via execWrapper: without a pty the server does NOT kill the process when the connection
// closes (sha256sum would keep reading the whole file) – so stdin is kept open and the wrapper ends the
// process as soon as stdin ends (connection closed, timeout, Stop, app crash). Before starting it also kills
// an orphaned identical command (e.g. from an older version), writes to stderr every 15 s so that a dead TCP
// connection is noticed on the server at all, and ends the command itself after maxRun – even if it never
// learns about the outage. So the process NEVER stays hanging on the server.
func (c *Conn) Exec(maxRun time.Duration, args ...string) (string, error) {
	if c.ssh == nil {
		return "", ErrUnsupported
	}
	s, err := c.ssh.NewSession()
	if err != nil {
		return "", err
	}
	defer s.Close()
	stdin, err := s.StdinPipe() // we write nothing; EOF only after the result (a nil Stdin would send EOF immediately)
	if err != nil {
		return "", err
	}
	defer stdin.Close()
	out, err := s.Output(execCommand(maxRun, args))
	return string(out), err
}

// execWrapper: POSIX sh, without apostrophes and backslashes (safe inside '…' for other shells too).
// $1 = maximum run time in s, $2 = the command as text (to find orphaned copies in ps),
// the rest = the command.
const execWrapper = `t=$1; w=$2; shift 2
ps -wweo pid=,args= 2>/dev/null | while read -r q a; do [ "$a" = "$w" ] && kill "$q" 2>/dev/null; done
exec 3<&0
"$@" </dev/null 3<&- &
p=$!
( cat <&3 >/dev/null 2>&1; kill $p 2>/dev/null ) >/dev/null 2>&1 &
( n=0; while kill -0 $p 2>/dev/null; do sleep 1 </dev/null >/dev/null 2>&1; n=$((n+1)); [ $n -ge $t ] && kill $p 2>/dev/null; [ $((n%15)) -eq 0 ] && { echo >&2 || kill $p 2>/dev/null; }; done ) 3<&- </dev/null &
h=$!
exec 3<&-
wait $p
r=$?
kill $h 2>/dev/null
exit $r`

func execCommand(maxRun time.Duration, args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = shQuote(a)
	}
	return "sh -c " + shQuote(execWrapper) + " tenaxfer " + strconv.Itoa(max(1, int(maxRun/time.Second))) + " " + shQuote(strings.Join(args, " ")) + " " + strings.Join(q, " ")
}

// Alive: does the server answer right now? (tells "command failed on the server" from "connection dropped")
func (c *Conn) Alive(wait time.Duration) bool {
	if c.Dead() {
		return false
	}
	if c.ping == nil {
		return true
	}
	res := make(chan error, 1)
	go func() { res <- c.ping() }()
	select {
	case err := <-res:
		return err == nil && !c.Dead()
	case <-time.After(wait):
		return false
	}
}

func (c *Conn) keepalive() {
	t := time.NewTicker(c.tm.keepEvery)
	defer t.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-t.C:
		}
		res := make(chan error, 1)
		go func() { res <- c.ping() }()
		select {
		case err := <-res:
			if err != nil {
				c.Close()
				return
			}
		case <-time.After(c.tm.keepWait):
			logf("connection %s: keepalive unanswered for %v – checking whether data flows", c.label, c.tm.keepWait)
			// no reply; it is only dead if NO byte arrived either
			// (on a congested slow link the reply may queue behind the data)
			for time.Since(time.Unix(0, c.tr.lastRx.Load())) < c.tm.keepWait {
				select {
				case err := <-res:
					if err != nil {
						c.Close()
						return
					}
					goto next
				case <-c.done:
					return
				case <-time.After(time.Second):
				}
			}
			logf("connection %s: dead (no keepalive, no data) – closing", c.label)
			c.Close()
			return
		case <-c.done:
			return
		}
	next:
	}
}

// Traffic = bytes received + sent on the socket.
func (c *Conn) Traffic() int64 { return c.tr.rx.Load() + c.tr.tx.Load() }

// --- errors ---

// FatalError = retrying makes no sense (wrong password, permissions, missing file, changed server key).
type FatalError struct{ Err error }

func (e *FatalError) Error() string { return e.Err.Error() }
func (e *FatalError) Unwrap() error { return e.Err }

func fatal(err error) error {
	if err == nil {
		return nil
	}
	var fe *FatalError
	if errors.As(err, &fe) {
		return err
	}
	return &FatalError{err}
}

func IsFatal(err error) bool {
	var fe *FatalError
	if errors.As(err, &fe) {
		return true
	}
	var se *sftp.StatusError
	if errors.As(err, &se) {
		switch se.FxCode() {
		case sftp.ErrSSHFxNoSuchFile, sftp.ErrSSHFxPermissionDenied, sftp.ErrSSHFxOpUnsupported:
			return true
		}
	}
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) || errors.Is(err, ErrUnsupported) {
		return true
	}
	return false
}

// UnknownHostError = the server is not in known_hosts yet → the UI asks and saves the fingerprint.
type UnknownHostError struct {
	Host        string
	Fingerprint string
	Key         ssh.PublicKey
	Cert        bool // TLS certificate (FTPS, WebDAV, S3), not an SSH key
}

func (e *UnknownHostError) Error() string {
	if e.Cert {
		return Tf("unverified server certificate %s (fingerprint %s)", e.Host, e.Fingerprint)
	}
	return Tf("unknown server %s (fingerprint %s)", e.Host, e.Fingerprint)
}

// --- hostkey ---

type hostKeys struct {
	path string
	mu   sync.Mutex
}

func (h *hostKeys) callback() ssh.HostKeyCallback {
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, err := os.Stat(h.path); errors.Is(err, os.ErrNotExist) {
			os.WriteFile(h.path, nil, 0o600)
		}
		cb, err := knownhosts.New(h.path)
		if err != nil {
			return err
		}
		err = cb(hostname, remote, key)
		var ke *knownhosts.KeyError
		if errors.As(err, &ke) {
			if len(ke.Want) == 0 {
				return &UnknownHostError{Host: hostname, Fingerprint: ssh.FingerprintSHA256(key), Key: key}
			}
			return fatal(Errf("WARNING: the key of server %s has changed (%s) – it may be an impostor server, connection refused", hostname, ssh.FingerprintSHA256(key)))
		}
		return err
	}
}

func (h *hostKeys) add(host string, key ssh.PublicKey) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	f, err := os.OpenFile(h.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(knownhosts.Line([]string{knownhosts.Normalize(host)}, key) + "\n")
	return err
}

// --- dial ---

func addr(s Server) string {
	p := s.Port
	if p == 0 {
		p = 22
	}
	return net.JoinHostPort(s.Host, strconv.Itoa(p))
}

func authMethods(s Server, sec Secrets) ([]ssh.AuthMethod, error) {
	secret, err := sec.Get(s.ID)
	if errors.Is(err, ErrLocked) {
		return nil, err // not fatal: the transfer waits until the user enters the master password
	}
	switch s.Auth {
	case "key":
		b, err := os.ReadFile(s.KeyPath)
		if err != nil {
			return nil, fatal(Errf("cannot load the key: %w", err))
		}
		signer, err := ssh.ParsePrivateKey(b)
		var pm *ssh.PassphraseMissingError
		if errors.As(err, &pm) {
			if secret == "" {
				return nil, fatal(Err("the key is passphrase-protected – fill in the passphrase for the server"))
			}
			signer, err = ssh.ParsePrivateKeyWithPassphrase(b, []byte(secret))
		}
		if err != nil {
			if strings.Contains(err.Error(), "PuTTY") || strings.HasPrefix(string(b), "PuTTY-User-Key-File") {
				return nil, fatal(Err("the key is in PuTTY format (.ppk) – convert it to OpenSSH in PuTTYgen (Conversions → Export OpenSSH key)"))
			}
			return nil, fatal(Errf("the key cannot be read: %w", err))
		}
		return []ssh.AuthMethod{ssh.PublicKeys(signer)}, nil
	default:
		pw := secret
		return []ssh.AuthMethod{
			ssh.Password(pw),
			ssh.KeyboardInteractive(func(_, _ string, qs []string, _ []bool) ([]string, error) {
				a := make([]string, len(qs))
				for i := range a {
					a[i] = pw
				}
				return a, nil
			}),
		}, nil
	}
}

func dial(ctx context.Context, s Server, sec Secrets, hk *hostKeys, tm timeouts) (*Conn, error) {
	switch s.Proto {
	case "", "sftp":
		return dialSFTP(ctx, s, sec, hk, tm)
	}
	return dialOther(ctx, s, sec, hk, tm)
}

func newConn(s Server, label string, tm timeouts, k *sockets) *Conn {
	return &Conn{ServerID: s.ID, label: label, tm: tm, tr: k.tr, socks: k, done: make(chan struct{}), lastUse: time.Now()}
}

func dialSFTP(ctx context.Context, s Server, sec Secrets, hk *hostKeys, tm timeouts) (*Conn, error) {
	auth, err := authMethods(s, sec)
	if err != nil {
		return nil, err
	}
	cfg := &ssh.ClientConfig{
		User:            s.User,
		Auth:            auth,
		HostKeyCallback: hk.callback(),
		Timeout:         tm.dial,
	}
	report := func(err error) {
		if tm.primary && tm.result != nil {
			tm.result(err)
		}
	}
	k := &sockets{tm: tm, tr: &traffic{}}
	raw, err := k.dial(ctx, s.User+"@"+addr(s), addr(s), true)
	if err != nil {
		return nil, err
	}
	// handshake with a hard limit (on a dead network it would hang otherwise)
	raw.SetDeadline(time.Now().Add(tm.dial))
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	sc, chans, reqs, err := ssh.NewClientConn(raw, addr(s), cfg)
	stop()
	if err != nil {
		raw.Close()
		if ctx.Err() == nil && !strings.Contains(err.Error(), "unable to authenticate") {
			report(err)
		}
		if ctx.Err() == nil {
			logf("SSH to %s@%s failed: %v", s.User, addr(s), err)
		}
		var uh *UnknownHostError
		if errors.As(err, &uh) {
			return nil, uh
		}
		if strings.Contains(err.Error(), "unable to authenticate") {
			return nil, fatal(Err("login rejected – wrong user name, password or key"))
		}
		return nil, err
	}
	raw.SetDeadline(time.Time{})
	report(nil)
	cl := ssh.NewClient(sc, chans, reqs)
	sf, err := sftp.NewClient(cl,
		sftp.UseConcurrentReads(true),
		sftp.UseConcurrentWrites(true),
		sftp.MaxConcurrentRequestsPerFile(64),
	)
	if err != nil {
		cl.Close()
		return nil, err
	}
	ifn := ifaceOfLocal(raw.LocalAddr())
	logf("connected %s@%s via %s (%s)", s.User, addr(s), ifn, raw.LocalAddr())
	c := newConn(s, s.User+"@"+s.Host+" via "+ifn, tm, k)
	c.ssh, c.FS = cl, sftpFS{sf}
	c.ping = func() error {
		_, _, err := cl.SendRequest("keepalive@openssh.com", true, nil)
		return err
	}
	go c.keepalive()
	return c, nil
}

// --- pool ---

// pool: connection reuse + a per-server connection cap + at most 3 concurrent handshakes
// (OpenSSH MaxStartups would otherwise randomly drop new connections).
type pool struct {
	mu      sync.Mutex
	idle    map[string][]*Conn
	slots   map[string]chan struct{}
	dialing map[string]chan struct{}
	limit   func(s Server) int

	// the cap on all transfer connections together (Settings.MaxConnsTotal, 0 = none); changes apply live
	totalLim func() int
	totalMu  sync.Mutex
	totalN   int
	waiters  []chan struct{}
}

// takeTotal: wait for a place under the total cap (after the server's own slot, always in that order).
func (p *pool) takeTotal(ctx context.Context) error {
	p.totalMu.Lock()
	if lim := p.lim(); lim <= 0 || p.totalN < lim {
		p.totalN++
		p.totalMu.Unlock()
		return nil
	}
	w := make(chan struct{})
	p.waiters = append(p.waiters, w)
	p.totalMu.Unlock()
	select {
	case <-w: // the place was handed over (totalN already counts it)
		return nil
	case <-ctx.Done():
		p.totalMu.Lock()
		for i, x := range p.waiters {
			if x == w {
				p.waiters = append(p.waiters[:i], p.waiters[i+1:]...)
				p.totalMu.Unlock()
				return ctx.Err()
			}
		}
		p.totalMu.Unlock()
		p.giveTotal() // handed over meanwhile – give it back
		return ctx.Err()
	}
}

func (p *pool) giveTotal() {
	p.totalMu.Lock()
	p.totalN--
	p.wakeLocked()
	p.totalMu.Unlock()
}

func (p *pool) wakeTotal() {
	p.totalMu.Lock()
	p.wakeLocked()
	p.totalMu.Unlock()
}

func (p *pool) wakeLocked() {
	for len(p.waiters) > 0 {
		if lim := p.lim(); lim > 0 && p.totalN >= lim {
			return
		}
		p.totalN++
		close(p.waiters[0])
		p.waiters = p.waiters[1:]
	}
}

func (p *pool) lim() int {
	if p.totalLim == nil {
		return 0
	}
	return p.totalLim()
}

func newPool(limit func(s Server) int) *pool {
	return &pool{idle: map[string][]*Conn{}, slots: map[string]chan struct{}{}, dialing: map[string]chan struct{}{}, limit: limit}
}

func (p *pool) sem(m map[string]chan struct{}, id string, n int) chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	ch, ok := m[id]
	if !ok {
		ch = make(chan struct{}, n)
		m[id] = ch
	}
	return ch
}

// get returns a connection; release MUST be called (ok=false => the connection is discarded).
func (p *pool) get(ctx context.Context, s Server, sec Secrets, hk *hostKeys, tm timeouts) (*Conn, func(ok bool), error) {
	return p.getX(ctx, s, sec, hk, tm, false)
}

// getX: extra = a connection OUTSIDE the transfer cap (hash verification – at most one per server, see
// hashSlot). Otherwise verification would wait for a free slot held by running transfers, and a freed
// slot would always be taken first by a waiting segment – verification would not start until
// the next file finished downloading.
func (p *pool) getX(ctx context.Context, s Server, sec Secrets, hk *hostKeys, tm timeouts, extra bool) (*Conn, func(ok bool), error) {
	slots := make(chan struct{}, 1)
	if !extra {
		slots = p.sem(p.slots, s.ID, p.limit(s))
	}
	select {
	case slots <- struct{}{}:
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	if !extra {
		if err := p.takeTotal(ctx); err != nil {
			<-slots
			return nil, nil, err
		}
	}
	free := func() { // the server's slot + the place under the total cap
		<-slots
		if !extra {
			p.giveTotal()
		}
	}
	release := func(c *Conn) func(bool) {
		return func(ok bool) {
			if ok && !c.Dead() {
				c.lastUse = time.Now()
				p.mu.Lock()
				p.idle[s.ID] = append(p.idle[s.ID], c)
				p.mu.Unlock()
			} else {
				c.Close()
			}
			free()
		}
	}
	p.mu.Lock()
	for len(p.idle[s.ID]) > 0 {
		l := p.idle[s.ID]
		c := l[len(l)-1]
		p.idle[s.ID] = l[:len(l)-1]
		if !c.Dead() && time.Since(c.lastUse) < 60*time.Second {
			p.mu.Unlock()
			return c, release(c), nil
		}
		c.Close()
	}
	p.mu.Unlock()

	dl := p.sem(p.dialing, s.ID, 3)
	select {
	case dl <- struct{}{}:
	case <-ctx.Done():
		free()
		return nil, nil, ctx.Err()
	}
	c, err := dial(ctx, s, sec, hk, tm)
	<-dl
	if err != nil {
		free()
		return nil, nil, err
	}
	return c, release(c), nil
}

func (p *pool) closeAll() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for id, l := range p.idle {
		for _, c := range l {
			c.Close()
		}
		delete(p.idle, id)
	}
}

func (p *pool) dropServer(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.idle[id] {
		c.Close()
	}
	delete(p.idle, id)
	delete(p.slots, id) // new limit on the next settings change
}

// linkAnyLocal: tests whose stand-in services (gofile API, .dlc service) run on this computer.
var linkAnyLocal bool

var (
	nat64     = netip.MustParsePrefix("64:ff9b::/96")
	compat4   = netip.MustParsePrefix("::/96")
	sixToFour = netip.MustParsePrefix("2002::/16")
	reserved  = func() (l []netip.Prefix) {
		for _, p := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15",
			"198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "fec0::/10", "64:ff9b:1::/48", "2001:db8::/32", "100::/64"} {
			l = append(l, netip.MustParsePrefix(p))
		}
		return l
	}()
)

// localAddr: anything that is not a public internet address – this computer, the local network, reserved
// ranges, and IPv6 forms that carry such an IPv4 address (mapped, compatible, NAT64, 6to4).
func localAddr(a netip.Addr) bool {
	a = a.Unmap()
	if a.Is6() {
		b := a.As16()
		switch {
		case nat64.Contains(a), compat4.Contains(a):
			return localAddr(netip.AddrFrom4([4]byte(b[12:16])))
		case sixToFour.Contains(a):
			return localAddr(netip.AddrFrom4([4]byte(b[2:6])))
		}
	}
	if !a.IsGlobalUnicast() || a.IsPrivate() {
		return true
	}
	for _, p := range reserved {
		if p.Contains(a) {
			return true
		}
	}
	return false
}
