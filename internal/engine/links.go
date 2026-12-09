package engine

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Web links: plain HTTP(S) file links and links of file hosting services (filekeeper, gofile, 1fichier, …).
// Every service is a virtual server "links:<host>" (its own connections and fair share); an item's Remote is
// the link as the user gave it. A link is first turned into a direct download address ("resolved": the host's
// page, countdown, form …), which is cached and shared by all segments of the file.

const LinksPrefix = "links:"

// linkUA: hosts serve a browser, not a downloader (and gofile's token is computed for this exact string).
const linkUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/142.0.0.0 Safari/537.36"

// IsLinkServer: the virtual server of web links.
func IsLinkServer(id string) bool { return strings.HasPrefix(id, LinksPrefix) }

// linkHost: the host of a link without "www." ("" = not an http(s) link).
func linkHost(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
}

func linkServerID(raw string) string { return LinksPrefix + linkHost(raw) }

func linkServer(id string) Server {
	h := strings.TrimPrefix(id, LinksPrefix)
	return Server{ID: id, Proto: "http", Name: h, Host: h}
}

// --- resolved links ---

type linkTarget struct {
	direct string      // the address the data comes from
	hdr    http.Header // what the host wants with it (cookie, referer)
	name   string
	size   int64        // -1 = unknown
	ranges bool         // answers Range requests (segments, resuming)
	conns  int          // most connections the host allows for this file (0 = no own limit)
	single bool         // single-use address: one request, then the host refuses it
	fails  atomic.Int32 // requests in a row that got no answer (3 → the address is fetched again)
	md5    string
	sha256 string
	at     time.Time

	mu   sync.Mutex
	pend *pendingBody // single-use: the response already opened while resolving
}

type pendingBody struct {
	off int64
	rc  io.ReadCloser
}

// takePending: the already opened response if it starts at off.
func (t *linkTarget) takePending(off int64) io.ReadCloser {
	t.mu.Lock()
	defer t.mu.Unlock()
	p := t.pend
	t.pend = nil
	if p == nil {
		return nil
	}
	if p.off != off {
		p.rc.Close()
		return nil
	}
	return p.rc
}

func (t *linkTarget) dropPending() {
	if rc := t.takePending(-1); rc != nil {
		rc.Close()
	}
}

// linkTTL: direct addresses expire – after this time a new one is fetched before the next request.
const linkTTL = 2 * time.Hour

type linkEntry struct {
	t    *linkTarget
	err  error
	done chan struct{}
}

type linkCache struct {
	mu sync.Mutex
	m  map[string]*linkEntry
}

var linkResolved = &linkCache{m: map[string]*linkEntry{}}

// get: the resolved link (from the cache, or resolved now – once, the others wait for it). off = where the
// download continues (single-use addresses open their response from there).
func (lc *linkCache) get(ctx context.Context, raw string, cl *linkClient, off int64) (*linkTarget, error) {
	for {
		lc.mu.Lock()
		e := lc.m[raw]
		if e != nil {
			lc.mu.Unlock()
			select {
			case <-e.done:
			default: // another segment is resolving it (a countdown may run): the data watchdog sleeps meanwhile
				if cl.pause != nil {
					cl.pause(true)
				}
				select {
				case <-e.done:
				case <-ctx.Done():
				}
				if cl.pause != nil {
					cl.pause(false)
				}
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
			}
			if e.err != nil {
				return nil, e.err
			}
			if time.Since(e.t.at) < linkTTL && (!e.t.single || e.t.hasPending()) {
				return e.t, nil
			}
			lc.invalidate(raw, e.t)
			continue
		}
		e = &linkEntry{done: make(chan struct{})}
		lc.m[raw] = e
		lc.mu.Unlock()
		t, err := resolveLink(ctx, cl, raw, off)
		if err == nil {
			t.at = time.Now()
		}
		e.t, e.err = t, err
		close(e.done)
		if err != nil { // errors are not cached: the next attempt asks the host again
			lc.mu.Lock()
			if lc.m[raw] == e {
				delete(lc.m, raw)
			}
			lc.mu.Unlock()
		}
		return t, err
	}
}

// peek: the resolved link if it is cached (no network).
func (lc *linkCache) peek(raw string) *linkTarget {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	if e := lc.m[raw]; e != nil {
		select {
		case <-e.done:
			return e.t
		default:
		}
	}
	return nil
}

// invalidate: the next request resolves the link again (the host refused the address).
func (lc *linkCache) invalidate(raw string, t *linkTarget) {
	lc.mu.Lock()
	e := lc.m[raw]
	if e != nil && e.t == t {
		select {
		case <-e.done:
			delete(lc.m, raw)
		default:
		}
	}
	lc.mu.Unlock()
	if t != nil {
		t.dropPending()
	}
}

func (t *linkTarget) hasPending() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.pend != nil
}

// --- the client used while resolving (cookies, browser headers, waits the host asks for) ---

type linkClient struct {
	hc, noFollow *http.Client
	pause        func(on bool) // the data watchdog sleeps while the host makes us wait
}

func newLinkClient(rt http.RoundTripper, pause func(bool)) *linkClient {
	jar, _ := cookiejar.New(nil)
	return &linkClient{
		hc: &http.Client{Transport: rt, Jar: jar},
		noFollow: &http.Client{Transport: rt, Jar: jar,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		pause: pause,
	}
}

// linkPageTimeout: one page / API request of a host.
var linkPageTimeout = 60 * time.Second

func (c *linkClient) request(ctx context.Context, method, u string, form url.Values, hdr map[string]string, follow bool) (*http.Response, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, fatal(Errf("this is not a valid link: %v", err))
	}
	req.Header.Set("User-Agent", linkUA)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	req.Header.Set("Accept-Encoding", "identity")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	hc := c.noFollow
	if follow {
		hc = c.hc
	}
	r, err := hc.Do(req)
	if badCert(err) { // retrying will not fix the server's certificate – a browser refuses it too
		return nil, fatal(Errf("%s has an invalid security certificate (the browser refuses it too) – the link cannot be downloaded: %v", req.URL.Hostname(), err))
	}
	return r, err
}

// badCert: the server's TLS certificate does not verify (wrong name, unknown issuer, expired).
func badCert(err error) bool {
	if err == nil {
		return false
	}
	var ve *tls.CertificateVerificationError
	var he x509.HostnameError
	var ue x509.UnknownAuthorityError
	var ie x509.CertificateInvalidError
	return errors.As(err, &ve) || errors.As(err, &he) || errors.As(err, &ue) || errors.As(err, &ie)
}

// maxLinkPage: host pages are small; more = not a page.
const maxLinkPage = 4 << 20

// page: a page of the host (HTML / JSON) as text.
func (c *linkClient) page(ctx context.Context, method, u string, form url.Values, hdr map[string]string, follow bool) (*http.Response, string, error) {
	ctx, cancel := context.WithTimeout(ctx, linkPageTimeout)
	defer cancel()
	r, err := c.request(ctx, method, u, form, hdr, follow)
	if err != nil {
		return nil, "", err
	}
	defer r.Body.Close()
	b, err := io.ReadAll(io.LimitReader(r.Body, maxLinkPage))
	if err != nil {
		return nil, "", err
	}
	return r, string(b), nil
}

// wait: the countdown a host asks for before it gives the file.
func (c *linkClient) wait(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	if c.pause != nil {
		c.pause(true)
		defer c.pause(false)
	}
	logf("links: the host asks to wait %v", d.Round(time.Second))
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// --- resolving ---

// resolveLink: the link → the direct address of the file, its name and size.
func resolveLink(ctx context.Context, cl *linkClient, raw string, off int64) (*linkTarget, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fatal(Errf("this is not a web link: %s", raw))
	}
	var t *linkTarget
	if h := hostFor(u); h != nil && h.resolve != nil {
		t, err = h.resolve(ctx, cl, u, off)
	} else {
		t, err = resolveGeneric(ctx, cl, u)
	}
	if err != nil {
		return nil, err
	}
	if t.single {
		if t.pend == nil {
			if err := openPending(ctx, cl, t, off); err != nil {
				return nil, err
			}
		}
	} else if t.size < 0 || !t.ranges {
		if err := probeDirect(ctx, cl, t); err != nil {
			return nil, err
		}
	}
	if t.name == "" {
		t.name = nameFromURL(t.direct)
	}
	if t.size < 0 {
		return nil, fatal(Errf("%s does not say how big the file is – such downloads are not supported", u.Host))
	}
	if !t.ranges {
		t.conns = 1 // without Range every connection would start from the beginning
	}
	logf("links: %s → %s (%d B, ranges %v, conns %d)", logURL(raw), t.name, t.size, t.ranges, t.conns)
	return t, nil
}

// probeDirect: asks for the first byte – learns the size, name and whether the server can resume (Range).
func probeDirect(ctx context.Context, cl *linkClient, t *linkTarget) error {
	ctx, cancel := context.WithTimeout(ctx, linkPageTimeout)
	defer cancel()
	r, err := cl.request(ctx, "GET", t.direct, nil, rangeHdr(t.hdr, 0, 0), true)
	if err != nil {
		return err
	}
	defer drain(r)
	if err := directStatus(r); err != nil {
		return err
	}
	if isHTML(r) {
		return fatal(Errf("%s gives a web page instead of the file", r.Request.URL.Host))
	}
	fillFromResponse(t, r)
	return nil
}

// openPending: a single-use address – the one request is the download itself (from off).
func openPending(ctx context.Context, cl *linkClient, t *linkTarget, off int64) error {
	off = max(off, 0)
	req, err := http.NewRequestWithContext(context.WithoutCancel(ctx), "GET", t.direct, nil)
	if err != nil {
		return err
	}
	for k, v := range t.hdr {
		req.Header[k] = v
	}
	req.Header.Set("User-Agent", linkUA)
	req.Header.Set("Accept-Encoding", "identity")
	if off > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(off, 10)+"-")
	}
	stop := context.AfterFunc(ctx, func() { cl.hc.Transport.(interface{ CloseIdleConnections() }).CloseIdleConnections() })
	r, err := cl.hc.Do(req)
	stop()
	if err != nil {
		return err
	}
	if err := directStatus(r); err != nil {
		drain(r)
		return err
	}
	if isHTML(r) {
		drain(r)
		return fatal(Errf("%s gives a web page instead of the file", r.Request.URL.Host))
	}
	fillFromResponse(t, r)
	if r.StatusCode == http.StatusOK && off > 0 {
		t.ranges = false
		if _, err := io.CopyN(io.Discard, r.Body, off); err != nil {
			drain(r)
			return err
		}
	}
	t.pend = &pendingBody{off: off, rc: r.Body}
	return nil
}

func rangeHdr(h http.Header, from, to int64) map[string]string {
	m := map[string]string{}
	for k := range h {
		m[k] = h.Get(k)
	}
	if to >= 0 {
		m["Range"] = fmt.Sprintf("bytes=%d-%d", from, to)
	} else {
		m["Range"] = fmt.Sprintf("bytes=%d-", from)
	}
	return m
}

// directStatus: the answer of a direct address as an error (gone = fatal, refused = fetch a new address).
func directStatus(r *http.Response) error {
	switch {
	case r.StatusCode == http.StatusOK, r.StatusCode == http.StatusPartialContent:
		return nil
	case r.StatusCode == http.StatusNotFound, r.StatusCode == http.StatusGone && r.Request.Method == "GET" && r.Request.Header.Get("Range") == "bytes=0-0":
		return fatal(Errf("the file is not on %s (HTTP %d) – deleted or the link is wrong", r.Request.URL.Host, r.StatusCode))
	case r.StatusCode == http.StatusUnauthorized, r.StatusCode == http.StatusForbidden, r.StatusCode == http.StatusGone:
		return errLinkRefused{host: r.Request.URL.Host, code: r.StatusCode}
	case r.StatusCode == http.StatusTooManyRequests:
		d := time.Duration(0)
		if s, err := strconv.Atoi(strings.TrimSpace(r.Header.Get("Retry-After"))); err == nil && s > 0 {
			d = time.Duration(s) * time.Second
		}
		return errHostWait{Tf("%s asks to slow down (HTTP 429) – trying again later", r.Request.URL.Host), d}
	}
	return Errf("%s answered HTTP %d", r.Request.URL.Host, r.StatusCode)
}

// --- what a host allows, learned while downloading ---

// linkHostState: data connections open to one service and the most it accepted before it refused more.
type linkHostState struct {
	inflight atomic.Int32 // requests sent, answer not here yet
	open     atomic.Int32
	limit    atomic.Int32 // 0 = not known (no refusal yet)
	at       atomic.Int64 // when it was learned (unix nano) – it is forgotten after linkLimitTTL
}

// linkLimitTTL: a refusal may have been a passing overload – the limit is tried again later.
var linkLimitTTL = 30 * time.Minute

var linkHostStates sync.Map // server ID → *linkHostState

func hostState(serverID string) *linkHostState {
	v, _ := linkHostStates.LoadOrStore(serverID, &linkHostState{})
	return v.(*linkHostState)
}

// linkLearnedLimit: the connections a service accepted at most (0 = no limit seen).
func linkLearnedLimit(serverID string) int {
	hs := hostState(serverID)
	if time.Since(time.Unix(0, hs.at.Load())) > linkLimitTTL {
		return 0
	}
	return int(hs.limit.Load())
}

// errConnLimit: the service refused one more connection while others run – it allows only n.
type errConnLimit struct {
	host string
	n    int
}

func (e errConnLimit) Error() string {
	return Tf("%s allows only %d connections at once – using fewer", e.host, e.n)
}

// countedBody: an open data stream to a service (counted for its learned limit).
type countedBody struct {
	io.ReadCloser
	hs   *linkHostState
	once sync.Once
}

func (b *countedBody) Close() error {
	b.once.Do(func() { b.hs.open.Add(-1) })
	return b.ReadCloser.Close()
}

func countOpen(serverID string, rc io.ReadCloser) io.ReadCloser {
	hs := hostState(serverID)
	hs.open.Add(1)
	return &countedBody{ReadCloser: rc, hs: hs}
}

// errHostWait: the service asks to wait before the next download – Tenaxfer waits that long (d; 0 = the
// usual retry delay) without asking again in between, and never gives up because of it.
type errHostWait struct {
	msg string
	d   time.Duration
}

var reWaitAmount = regexp.MustCompile(`(?i)(\d+)\s*(hours?|hrs?|h\b|minutes?|mins?|m\b|seconds?|secs?|s\b)`)

// waitFromText: "1 hour 5 minutes 10 seconds" → the duration (0 = none recognised).
func waitFromText(s string) time.Duration {
	var d time.Duration
	for _, m := range reWaitAmount.FindAllStringSubmatch(s, -1) {
		n, _ := strconv.Atoi(m[1])
		switch strings.ToLower(m[2])[0] {
		case 'h':
			d += time.Duration(n) * time.Hour
		case 'm':
			d += time.Duration(n) * time.Minute
		default:
			d += time.Duration(n) * time.Second
		}
	}
	return d
}

func (e errHostWait) Error() string { return e.msg }

// errHostPage: the service's page is not what Tenaxfer expects – a few retries, then it gives up.
type errHostPage struct{ msg string }

func (e errHostPage) Error() string { return e.msg }

// errLinkRefused: the host no longer accepts the direct address – a new one is fetched (not an outage).
type errLinkRefused struct {
	host string
	code int
}

func (e errLinkRefused) Error() string {
	return Tf("%s refused the download address (HTTP %d) – getting a new one", e.host, e.code)
}

func isHTML(r *http.Response) bool {
	if cd := r.Header.Get("Content-Disposition"); strings.Contains(strings.ToLower(cd), "attachment") {
		return false
	}
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	return strings.HasPrefix(ct, "text/html") || strings.HasPrefix(ct, "application/xhtml")
}

// fillFromResponse: size, Range support and name from the answer of the direct address.
func fillFromResponse(t *linkTarget, r *http.Response) {
	if r.StatusCode == http.StatusPartialContent {
		t.ranges = true
		if cr := r.Header.Get("Content-Range"); cr != "" {
			if i := strings.LastIndexByte(cr, '/'); i >= 0 {
				if n, err := strconv.ParseInt(strings.TrimSpace(cr[i+1:]), 10, 64); err == nil {
					t.size = n
				}
			}
		}
	} else {
		t.ranges = false
		if r.ContentLength >= 0 {
			t.size = r.ContentLength
		}
	}
	if n := dispositionName(r.Header.Get("Content-Disposition")); n != "" {
		t.name = n
	}
	t.direct = r.Request.URL.String() // after redirects
}

func dispositionName(cd string) string {
	if cd == "" {
		return ""
	}
	if _, p, err := mime.ParseMediaType(cd); err == nil {
		if n := p["filename"]; n != "" {
			return safeLinkName(n)
		}
	}
	// broken headers: filename="a b.rar" with characters mime rejects
	if m := reFilename.FindStringSubmatch(cd); m != nil {
		return safeLinkName(m[1])
	}
	return ""
}

var reFilename = regexp.MustCompile(`(?i)filename="?([^";]+)"?`)

func nameFromURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return safeLinkName(path.Base(u.Path))
}

// safeLinkName: a file name from a host never contains a path, nor characters Windows refuses.
func safeLinkName(n string) string {
	n = strings.TrimSpace(n)
	if i := strings.LastIndexAny(n, `/\`); i >= 0 {
		n = n[i+1:]
	}
	n = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`<>:"|?*`, r) {
			return '_'
		}
		return r
	}, n)
	n = strings.TrimRight(n, ". ")
	if n == "" || n == "." || n == ".." || n == "/" {
		return ""
	}
	return n
}

// resolveGeneric: a plain file link, or a page of a host built on XFileSharing (most file hosts).
func resolveGeneric(ctx context.Context, cl *linkClient, u *url.URL) (*linkTarget, error) {
	ctx2, cancel := context.WithTimeout(ctx, linkPageTimeout)
	r, err := cl.request(ctx2, "GET", u.String(), nil, map[string]string{"Range": "bytes=0-0"}, true)
	if err != nil {
		cancel()
		return nil, err
	}
	if !isHTML(r) {
		defer cancel()
		defer drain(r)
		if err := directStatus(r); err != nil {
			return nil, err
		}
		t := &linkTarget{size: -1}
		fillFromResponse(t, r)
		return t, nil
	}
	b, rerr := io.ReadAll(io.LimitReader(r.Body, maxLinkPage))
	r.Body.Close()
	cancel()
	if rerr != nil {
		return nil, rerr
	}
	return resolveHostPage(ctx, cl, r, string(b))
}

// resolveHostPage: the HTML page of a host → its download form, countdown … → the direct address.
func resolveHostPage(ctx context.Context, cl *linkClient, r *http.Response, page string) (*linkTarget, error) {
	host := r.Request.URL.Host
	if err := pageProblem(r, page); err != nil {
		return nil, err
	}
	cur := r.Request.URL
	for step := 0; step < 4; step++ {
		f := findDownloadForm(page, cur)
		if f == nil {
			if d := directInPage(page, cur); d != "" {
				return &linkTarget{direct: d, size: -1, hdr: http.Header{"Referer": {cur.String()}}}, nil
			}
			if m := reWaitMsg.FindStringSubmatch(page); m != nil {
				w := strings.TrimSpace(htmlText(m[1]))
				return nil, errHostWait{Tf("%s asks to wait %s before the next download", host, w), waitFromText(w)}
			}
			if step == 0 {
				return nil, fatal(Errf("%s shows a web page, not a file – this service is not supported", host))
			}
			return nil, errHostPage{Tf("%s did not give the download address", host)}
		}
		if err := cl.wait(ctx, f.wait); err != nil {
			return nil, err
		}
		pr, body, err := cl.page(ctx, "POST", f.action, f.fields, map[string]string{"Referer": cur.String(), "Origin": cur.Scheme + "://" + cur.Host}, false)
		if err != nil {
			return nil, err
		}
		if loc := pr.Header.Get("Location"); pr.StatusCode >= 300 && pr.StatusCode < 400 && loc != "" {
			lu, err := cur.Parse(loc)
			if err != nil {
				return nil, errHostPage{Tf("%s gave a broken download address", host)}
			}
			if lu.Host == cur.Host && lu.Path == cur.Path { // back to the same page (e.g. countdown skipped)
				return nil, errHostPage{Tf("%s did not accept the download request – trying again", host)}
			}
			return &linkTarget{direct: lu.String(), size: -1, hdr: http.Header{"Referer": {cur.String()}}}, nil
		}
		if err := pageProblem(pr, body); err != nil {
			return nil, err
		}
		page = body
	}
	return nil, errHostPage{Tf("%s did not give the download address", host)}
}

var (
	reWaitMsg     = regexp.MustCompile(`(?is)you (?:have|must|need) to wait\s*(?:<[^>]*>\s*)*([^<.!]{1,60})`)
	reCaptcha     = regexp.MustCompile(`(?i)class="[^"]*\b(g-recaptcha|h-captcha|cf-turnstile)\b|data-has-captcha="true"|name="(?:captcha_code|code)"`)
	reCloudflare  = regexp.MustCompile(`(?i)<title>\s*just a moment|challenge-platform|cf-chl-`)
	reTags        = regexp.MustCompile(`<[^>]*>`)
	reDirectHref  = regexp.MustCompile(`(?i)href="(https?://[^"]+)"`)
	reCountdownJS = regexp.MustCompile(`(?i)(?:data-countdown="|id="countdown"[^>]*>(?:\s*<[^>]*>)*\s*|class="seconds"[^>]*>\s*)(\d{1,4})`)
)

func htmlText(s string) string {
	return strings.Join(strings.Fields(reTags.ReplaceAllString(s, " ")), " ")
}

// pageProblem: pages that end the attempt – gone file, captcha, Cloudflare check, premium only.
func pageProblem(r *http.Response, page string) error {
	host := r.Request.URL.Host
	if reCloudflare.MatchString(page) && (r.StatusCode == 403 || r.StatusCode == 503) {
		return fatal(Errf("%s is behind a Cloudflare browser check that Tenaxfer cannot pass", host))
	}
	if r.StatusCode == http.StatusNotFound || r.StatusCode == http.StatusGone {
		return fatal(Errf("the file is not on %s (HTTP %d) – deleted or the link is wrong", host, r.StatusCode))
	}
	if r.StatusCode >= 500 {
		return Errf("%s answered HTTP %d", host, r.StatusCode)
	}
	if r.StatusCode >= 400 && !reCaptcha.MatchString(page) {
		return errHostPage{Tf("%s answered HTTP %d", host, r.StatusCode)}
	}
	if reCaptcha.MatchString(page) {
		return fatal(Errf("%s asks for a captcha – Tenaxfer cannot download from it without a premium account", host))
	}
	return nil
}

// downloadForm: the next request of a host's download page.
type downloadForm struct {
	action string
	fields url.Values
	wait   time.Duration
}

// findDownloadForm: XFileSharing "op=download1/2" form, or the newer page with #download-countdown (filekeeper).
func findDownloadForm(page string, base *url.URL) *downloadForm {
	wait := func() time.Duration {
		if m := reCountdownJS.FindStringSubmatch(page); m != nil {
			if n, _ := strconv.Atoi(m[1]); n > 0 {
				return time.Duration(min(n, 600))*time.Second + time.Second
			}
		}
		return 0
	}
	for _, f := range htmlForms(page) {
		op := f.fields.Get("op")
		if op != "download1" && op != "download2" {
			continue
		}
		act, err := base.Parse(f.action)
		if err != nil || f.action == "" {
			act = base
		}
		if op == "download1" && f.fields.Get("method_free") == "" {
			f.fields.Set("method_free", "Free Download")
		}
		f.fields.Del("method_premium")
		return &downloadForm{action: act.String(), fields: f.fields, wait: wait()}
	}
	if el := reCountdownEl.FindString(page); el != "" {
		a := htmlAttrs(el)
		if a["data-code"] == "" {
			return nil
		}
		v := url.Values{"op": {"download2"}, "id": {a["data-code"]}, "rand": {a["data-rand"]}, "referer": {a["data-referer"]},
			"method_free": {a["data-method"]}, "down_direct": {"1"}}
		return &downloadForm{action: base.String(), fields: v, wait: wait()}
	}
	return nil
}

var reCountdownEl = regexp.MustCompile(`(?is)<div[^>]*\bid="download-countdown"[^>]*>`)

// directInPage: an older XFileSharing page shows the final address as a link to the file.
func directInPage(page string, base *url.URL) string {
	for _, m := range reDirectHref.FindAllStringSubmatch(page, -1) {
		u, err := url.Parse(m[1])
		if err != nil {
			continue
		}
		p := strings.ToLower(u.Path)
		if strings.Contains(p, "/d/") || strings.Contains(p, "/files/") || strings.Contains(p, "/dl/") {
			if strings.Contains(path.Base(p), ".") && u.Host != base.Host {
				return u.String()
			}
		}
	}
	return ""
}

// --- the file system of a link server: just Stat and reading ---

type httpFS struct {
	id     string // the link server ("links:<host>")
	cl     *http.Client
	tr     *traffic
	lc     *linkClient
	ctx    context.Context
	cancel context.CancelFunc
}

func dialHTTP(ctx context.Context, s Server, _ Secrets, _ *hostKeys, tm timeouts) (*Conn, error) {
	own := s.Host
	k := &sockets{tm: tm, tr: &traffic{}, v4first: true, privOK: func(h string) bool { return h == own }}
	label := s.Host
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, a string) (net.Conn, error) {
			return k.dial(ctx, label, a, true)
		},
		TLSHandshakeTimeout: tm.dial,
		MaxIdleConnsPerHost: 2,
		IdleConnTimeout:     30 * time.Second,
		DisableCompression:  true, // Range and byte counting must match the file
		ForceAttemptHTTP2:   true,
	}
	cctx, cancel := context.WithCancel(context.Background())
	c := newConn(s, label, tm, k)
	f := &httpFS{id: s.ID, cl: &http.Client{Transport: tr}, tr: k.tr, ctx: cctx, cancel: cancel}
	f.lc = newLinkClient(tr, func(on bool) {
		if on {
			c.waiting.Add(1)
		} else {
			c.waiting.Add(-1)
		}
	})
	c.FS = f
	if tm.primary && tm.result != nil {
		tm.result(nil)
	}
	return c, nil
}

func (f *httpFS) target(p string, off int64) (*linkTarget, error) {
	return linkResolved.get(f.ctx, p, f.lc, off)
}

func (f *httpFS) Stat(p string) (os.FileInfo, error) {
	t, err := f.target(p, 0)
	if err != nil {
		return nil, err
	}
	return &finfo{name: t.name, size: t.size, perm: 0o644}, nil
}

func (f *httpFS) Lstat(p string) (os.FileInfo, error) { return f.Stat(p) }

func (f *httpFS) Open(p string) (RFile, error) {
	fi, err := f.Stat(p)
	if err != nil {
		return nil, err
	}
	return &rangeFile{fi: fi, open: func(off int64) (io.ReadCloser, error) { return f.openAt(p, off) }}, nil
}

func (f *httpFS) openAt(p string, off int64) (io.ReadCloser, error) {
	t, err := f.target(p, off)
	if err != nil {
		return nil, err
	}
	if off >= t.size {
		return io.NopCloser(strings.NewReader("")), nil
	}
	if rc := t.takePending(off); rc != nil {
		return f.adopt(rc), nil
	}
	if t.single { // used up: a new address (the host may make us wait again)
		linkResolved.invalidate(p, t)
		if t, err = f.target(p, off); err != nil {
			return nil, err
		}
		if rc := t.takePending(off); rc != nil {
			return f.adopt(rc), nil
		}
		return nil, errHostPage{Tf("%s did not give a new download address", linkHost(p))}
	}
	req, err := http.NewRequestWithContext(f.ctx, "GET", t.direct, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range t.hdr {
		req.Header[k] = v
	}
	req.Header.Set("User-Agent", linkUA)
	req.Header.Set("Accept-Encoding", "identity")
	if t.ranges {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(off, 10)+"-")
	}
	hs := hostState(f.id)
	hs.inflight.Add(1)
	r, err := f.cl.Do(req)
	hs.inflight.Add(-1)
	if err != nil {
		if t.fails.Add(1) >= 3 && f.ctx.Err() == nil { // the address' server does not answer: maybe moved
			linkResolved.invalidate(p, t)
		}
		return nil, err
	}
	t.fails.Store(0)
	if r.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		drain(r)
		return io.NopCloser(strings.NewReader("")), nil
	}
	if r.StatusCode == http.StatusServiceUnavailable || r.StatusCode == http.StatusTooManyRequests {
		// segments start together: the accepted ones may answer a moment after this refusal – wait for them,
		// so the limit is learned from the first refusal (another round of refusals is what earns a captcha)
		for wait := time.Now().Add(2 * time.Second); hs.inflight.Load() > 0 && time.Now().Before(wait) && f.ctx.Err() == nil; {
			time.Sleep(20 * time.Millisecond)
		}
		if n := hs.open.Load(); n > 0 { // others are downloading: the service refuses one more connection
			drain(r)
			if l := int32(linkLearnedLimit(f.id)); l == 0 || n < l {
				hs.limit.Store(n)
			}
			hs.at.Store(time.Now().UnixNano())
			logf("links: %s refused connection %d (HTTP %d) – allowing %d", r.Request.URL.Host, n+1, r.StatusCode, n)
			return nil, errConnLimit{host: linkHost(p), n: int(n)}
		}
	}
	if err := directStatus(r); err != nil || isHTML(r) {
		drain(r)
		linkResolved.invalidate(p, t)
		if err == nil || IsFatal(err) { // a page instead of data / "not found" from an address that worked: expired
			err = errLinkRefused{host: r.Request.URL.Host, code: r.StatusCode}
		}
		return nil, err
	}
	var total int64 = -1
	if r.StatusCode == http.StatusPartialContent {
		if cr := r.Header.Get("Content-Range"); cr != "" {
			if i := strings.LastIndexByte(cr, '/'); i >= 0 {
				total, _ = strconv.ParseInt(strings.TrimSpace(cr[i+1:]), 10, 64)
			}
		}
	} else {
		total = r.ContentLength
		if off > 0 {
			if _, err := io.CopyN(io.Discard, r.Body, off); err != nil {
				r.Body.Close()
				return nil, err
			}
		}
	}
	if total >= 0 && total != t.size {
		r.Body.Close()
		linkResolved.invalidate(p, t)
		return nil, Errf("the file on %s changed size (%d → %d B)", r.Request.URL.Host, t.size, total)
	}
	return countOpen(f.id, r.Body), nil
}

// adopt: a response opened while resolving (on another connection) – its bytes count for this connection's
// data watchdog, and closing the connection ends it.
func (f *httpFS) adopt(rc io.ReadCloser) io.ReadCloser {
	stop := context.AfterFunc(f.ctx, func() { rc.Close() })
	return countOpen(f.id, &adoptedBody{rc: rc, tr: f.tr, stop: stop})
}

type adoptedBody struct {
	rc   io.ReadCloser
	tr   *traffic
	stop func() bool
}

func (b *adoptedBody) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	b.tr.rx.Add(int64(n))
	return n, err
}

func (b *adoptedBody) Close() error {
	b.stop()
	return b.rc.Close()
}

// Hash: what the host says about the file (gofile: MD5, some hosts SHA-256); single-use addresses cannot be
// read again for samples → "size" (only the size is compared).
func (f *httpFS) Hash(p string) (string, string, error) {
	t := linkResolved.peek(p)
	switch {
	case t == nil:
		return "", "", ErrUnsupported
	case t.sha256 != "":
		return "sha256", t.sha256, nil
	case t.md5 != "":
		return "md5", t.md5, nil
	case t.single || !t.ranges: // samples would download the file again from its start
		return "size", "", nil
	}
	return "", "", ErrUnsupported
}

func (f *httpFS) Caps() Caps { return protoCaps("http") }

func (f *httpFS) Close() error {
	f.cancel()
	f.cl.CloseIdleConnections()
	return nil
}

var errLinkRO = errors.New("web links can only be downloaded")

func (f *httpFS) Getwd() (string, error)                     { return "/", nil }
func (f *httpFS) ReadDir(string) ([]os.FileInfo, error)      { return nil, errLinkRO }
func (f *httpFS) Mkdir(string) error                         { return errLinkRO }
func (f *httpFS) MkdirAll(string) error                      { return errLinkRO }
func (f *httpFS) Rename(string, string) error                { return errLinkRO }
func (f *httpFS) PosixRename(string, string) error           { return errLinkRO }
func (f *httpFS) Chmod(string, os.FileMode) error            { return errLinkRO }
func (f *httpFS) Chtimes(string, time.Time, time.Time) error { return errLinkRO }
func (f *httpFS) Remove(string) error                        { return errLinkRO }
func (f *httpFS) RemoveAll(string) error                     { return errLinkRO }
func (f *httpFS) Truncate(string, int64) error               { return errLinkRO }
func (f *httpFS) Create(string, bool) (WFile, error)         { return nil, errLinkRO }
func (f *httpFS) Walk(root string) Walker                    { return newWalker(f, root) }
func (f *httpFS) FreeSpace(string) (int64, error)            { return -1, ErrUnsupported }

// logURL: a link for the log – without a user name / password and without the query (signed addresses,
// tokens); the path is kept so the file can still be recognised.
func logURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "(link)"
	}
	u.User = nil
	if u.RawQuery != "" {
		u.RawQuery = "…"
	}
	u.Fragment = ""
	return u.String()
}
