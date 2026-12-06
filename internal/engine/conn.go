package engine

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// Výpadek mobilního hotspotu se typicky NEprojeví zavřením TCP – pakety prostě přestanou chodit.
// Proto: SSH keepalive každých keepEvery, bez odpovědi (a bez jediného bajtu) do keepWait => spojení se zavře
// natvrdo, čímž se odblokují všechna rozjetá sftp volání (vrátí chybu) a segment se naváže znovu.
type timeouts struct {
	keepEvery, keepWait, dial time.Duration
	iface, ifaceDesc          string // síťové rozhraní ("" = podle Windows) + popis adaptéru
	primary                   bool   // jde o hlavní rozhraní z nastavení (sleduje se kvůli záloze)
	usage                     func(iface string) *ifCounter
	result                    func(err error) // výsledek připojení přes hlavní rozhraní
}

// Přepisy pro testy (0 = z nastavení).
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

// traffic: bajty na socketech jednoho spojení (u FTP i datová spojení) – podle toho se pozná,
// jestli data opravdu tečou.
type traffic struct {
	rx, tx atomic.Int64
	lastRx atomic.Int64 // unix nano posledního přijatého bajtu
}

// countConn počítá bajty na socketu (oba směry).
type countConn struct {
	net.Conn
	t    *traffic
	sink *ifCounter // počítadlo dat rozhraní (tarif)
	k    *sockets
}

func (c *countConn) Close() error {
	if c.k != nil {
		c.k.drop(c) // zavřená datová spojení netřeba držet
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

// sockets: všechny TCP spojení jednoho Conn (SFTP jedno, FTP řídicí + datová, HTTP víc).
// Zavřou se najednou – tím se odblokuje vše, co na nich visí.
type sockets struct {
	tm     timeouts
	tr     *traffic
	mu     sync.Mutex
	list   []net.Conn
	closed bool
}

// dial: TCP přes zvolené rozhraní, jméno se překládá při každém volání. main = hlavní
// (řídicí) spojení – jen jeho chyba se počítá jako výpadek rozhraní.
func (k *sockets) dial(ctx context.Context, label, address string, main bool) (net.Conn, error) {
	d := net.Dialer{Timeout: k.tm.dial, KeepAlive: 10 * time.Second}
	report := func(err error) {
		if main && k.tm.primary && k.tm.result != nil {
			k.tm.result(err)
		}
	}
	network, err := ifaceDialer(k.tm.iface, k.tm.ifaceDesc, &d)
	if err != nil {
		logf("připojení k %s: %v", label, err)
		report(err)
		return nil, err // rozhraní je dole = výpadek, zkouší se dál (ne fatální)
	}
	nc, err := d.DialContext(ctx, network, address)
	if err != nil {
		if ctx.Err() == nil {
			logf("připojení k %s selhalo: %v", label, err)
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
	label    string // user@host (přes rozhraní) – pro log
	tr       *traffic
	socks    *sockets
	ssh      *ssh.Client // jen SFTP (příkazy na serveru, keepalive)
	FS       RemoteFS
	ping     func() error // keepalive podle protokolu; nil = jen hlídač toku dat
	dead     atomic.Bool
	done     chan struct{}
	waiting  atomic.Int32 // >0 = segment čeká na omezovač rychlosti (ticho je záměrné, ne výpadek)
	tm       timeouts
	once     sync.Once
	lastUse  time.Time
}

func (c *Conn) Close() {
	c.once.Do(func() {
		c.dead.Store(true)
		close(c.done)
		c.socks.closeAll() // natvrdo: odblokuje vše, co visí na socketu
		if c.FS != nil {
			c.FS.Close()
		}
		if c.ssh != nil {
			c.ssh.Close()
		}
	})
}

func (c *Conn) Dead() bool { return c.dead.Load() }

// Exec spustí příkaz na serveru (pro sha256sum). Vrací stdout.
//
// Příkaz běží přes execWrapper: bez pty server proces po zavření spojení NEZABIJE (sha256sum
// by dál četl celý soubor) – proto drží stdin otevřený a wrapper proces ukončí, jakmile stdin
// skončí (spojení zavřené, timeout, Stop, pád aplikace). Navíc před startem ukončí osiřelý
// stejný příkaz (např. z dřívější verze), jednou za 15 s pípne na stderr, aby se mrtvé TCP
// spojení na serveru vůbec poznalo, a po maxRun příkaz ukončí sám – i kdyby se o výpadku
// spojení nikdy nedozvěděl. Proces tak na serveru NIKDY nezůstane viset.
func (c *Conn) Exec(maxRun time.Duration, args ...string) (string, error) {
	if c.ssh == nil {
		return "", ErrUnsupported
	}
	s, err := c.ssh.NewSession()
	if err != nil {
		return "", err
	}
	defer s.Close()
	stdin, err := s.StdinPipe() // nic nepíšeme; EOF až po výsledku (nil Stdin by poslal EOF hned)
	if err != nil {
		return "", err
	}
	defer stdin.Close()
	out, err := s.Output(execCommand(maxRun, args))
	return string(out), err
}

// execWrapper: POSIX sh, bez apostrofů a zpětných lomítek (bezpečně v '…' i pro jiné shelly).
// $1 = nejdelší doba běhu v s, $2 = příkaz jako text (pro nalezení osiřelých kopií v ps),
// zbytek = příkaz.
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
	return "sh -c " + shQuote(execWrapper) + " spojka " + strconv.Itoa(max(1, int(maxRun/time.Second))) + " " + shQuote(strings.Join(args, " ")) + " " + strings.Join(q, " ")
}

// Alive: odpoví server hned teď? (rozliší „příkaz na serveru selhal“ od „spadlo spojení“)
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
			logf("spojení %s: keepalive bez odpovědi %v – čekám, jestli tečou data", c.label, c.tm.keepWait)
			// odpověď nepřišla; mrtvé je to jen když zároveň nepřišel ŽÁDNÝ bajt
			// (na ucpané pomalé lince může odpověď čekat za daty)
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
			logf("spojení %s: mrtvé (keepalive ani data) – zavírám", c.label)
			c.Close()
			return
		case <-c.done:
			return
		}
	next:
	}
}

// Traffic = bajty přijaté + odeslané na socketu.
func (c *Conn) Traffic() int64 { return c.tr.rx.Load() + c.tr.tx.Load() }

// --- chyby ---

// FatalError = nemá smysl zkoušet znovu (špatné heslo, práva, chybí soubor, změněný klíč serveru).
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

// UnknownHostError = server ještě nemáme v known_hosts → UI se zeptá a uloží otisk.
type UnknownHostError struct {
	Host        string
	Fingerprint string
	Key         ssh.PublicKey
	Cert        bool // TLS certifikát (FTPS, WebDAV, S3), ne SSH klíč
}

func (e *UnknownHostError) Error() string {
	if e.Cert {
		return fmt.Sprintf("neověřený certifikát serveru %s (otisk %s)", e.Host, e.Fingerprint)
	}
	return fmt.Sprintf("neznámý server %s (otisk %s)", e.Host, e.Fingerprint)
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
			return fatal(fmt.Errorf("POZOR: klíč serveru %s se změnil (%s) – může jít o podvržený server, spojení odmítnuto", hostname, ssh.FingerprintSHA256(key)))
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
		return nil, err // ne fatální: přenos počká, až uživatel zadá hlavní heslo
	}
	switch s.Auth {
	case "key":
		b, err := os.ReadFile(s.KeyPath)
		if err != nil {
			return nil, fatal(fmt.Errorf("nelze načíst klíč: %w", err))
		}
		signer, err := ssh.ParsePrivateKey(b)
		var pm *ssh.PassphraseMissingError
		if errors.As(err, &pm) {
			if secret == "" {
				return nil, fatal(errors.New("klíč je chráněný heslem – vyplň passphrase u serveru"))
			}
			signer, err = ssh.ParsePrivateKeyWithPassphrase(b, []byte(secret))
		}
		if err != nil {
			if strings.Contains(err.Error(), "PuTTY") || strings.HasPrefix(string(b), "PuTTY-User-Key-File") {
				return nil, fatal(errors.New("klíč je ve formátu PuTTY (.ppk) – převeď ho v PuTTYgen na OpenSSH (Conversions → Export OpenSSH key)"))
			}
			return nil, fatal(fmt.Errorf("klíč nejde přečíst: %w", err))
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
	// handshake s tvrdým limitem (na mrtvé síti by jinak visel)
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
			logf("SSH k %s@%s selhalo: %v", s.User, addr(s), err)
		}
		var uh *UnknownHostError
		if errors.As(err, &uh) {
			return nil, uh
		}
		if strings.Contains(err.Error(), "unable to authenticate") {
			return nil, fatal(errors.New("přihlášení odmítnuto – špatné jméno, heslo nebo klíč"))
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
	logf("připojeno %s@%s přes %s (%s)", s.User, addr(s), ifn, raw.LocalAddr())
	c := newConn(s, s.User+"@"+s.Host+" přes "+ifn, tm, k)
	c.ssh, c.FS = cl, sftpFS{sf}
	c.ping = func() error {
		_, _, err := cl.SendRequest("keepalive@openssh.com", true, nil)
		return err
	}
	go c.keepalive()
	return c, nil
}

// --- pool ---

// pool: znovupoužití spojení + strop spojení na server + max 3 souběžné handshaky
// (OpenSSH MaxStartups by jinak náhodně shazoval nová spojení).
type pool struct {
	mu      sync.Mutex
	idle    map[string][]*Conn
	slots   map[string]chan struct{}
	dialing map[string]chan struct{}
	limit   func() int
}

func newPool(limit func() int) *pool {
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

// get vrátí spojení; release MUSÍ být zavoláno (ok=false => spojení se zahodí).
func (p *pool) get(ctx context.Context, s Server, sec Secrets, hk *hostKeys, tm timeouts) (*Conn, func(ok bool), error) {
	return p.getX(ctx, s, sec, hk, tm, false)
}

// getX: extra = spojení MIMO strop přenosů (kontrola hashe – nejvýš jedna na server, viz
// hashSlot). Jinak by kontrola čekala na volné místo, které drží běžící přenosy, a uvolněné
// místo by pokaždé dřív obsadil čekající segment – kontrola by se nespustila, dokud
// nedostahuje další soubor.
func (p *pool) getX(ctx context.Context, s Server, sec Secrets, hk *hostKeys, tm timeouts, extra bool) (*Conn, func(ok bool), error) {
	slots := make(chan struct{}, 1)
	if !extra {
		slots = p.sem(p.slots, s.ID, p.limit())
	}
	select {
	case slots <- struct{}{}:
	case <-ctx.Done():
		return nil, nil, ctx.Err()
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
			<-slots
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
		<-slots
		return nil, nil, ctx.Err()
	}
	c, err := dial(ctx, s, sec, hk, tm)
	<-dl
	if err != nil {
		<-slots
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
	delete(p.slots, id) // nový limit při příští změně nastavení
}
