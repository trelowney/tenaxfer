package engine

import (
	"context"
	"encoding/base64"
	"encoding/json"

	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"
)

// linkHostDef: a file hosting service with its own way to the file. Services not listed here go through the
// generic path (a plain file link, or an XFileSharing download page).
type linkHostDef struct {
	name    string   // shown to the user
	domains []string // the service's domains (subdomains included)
	support string   // "ok" = tested, works with segments; "one" = works, one connection; "no" = cannot download
	files   int      // most files at once from this service (0 = no own limit)
	why     string   // "no": the reason, for the user
	resolve func(ctx context.Context, cl *linkClient, u *url.URL, off int64) (*linkTarget, error)
	expand  func(ctx context.Context, cl *linkClient, u *url.URL) ([]LinkFile, error) // a folder link → its files
}

var linkHosts = []*linkHostDef{
	{name: "filekeeper.net", domains: []string{"filekeeper.net"}, support: "ok"},
	{name: "catbox.moe", domains: []string{"catbox.moe", "files.catbox.moe"}, support: "ok"},
	{name: "gofile.io", domains: []string{"gofile.io"}, support: "ok", resolve: resolveGofile, expand: expandGofile},
	{name: "1fichier.com", domains: []string{"1fichier.com", "alterupload.com", "cjoint.net", "desfichiers.com", "dfichiers.com", "megadl.fr", "mesfichiers.org", "piecejointe.net", "pjointe.com", "tenvoi.com", "dl4free.com"},
		support: "one", files: 1, resolve: resolve1fichier},
	{name: "buzzheavier.com", domains: []string{"buzzheavier.com", "bzzhr.co", "flashbang.sh", "trashbytes.net"}, support: "no", why: "Cloudflare browser check"},
	{name: "rapidgator.net", domains: []string{"rapidgator.net", "rg.to"}, support: "no", why: "captcha for free downloads"},
	{name: "nitroflare.com", domains: []string{"nitroflare.com", "nitro.download"}, support: "no", why: "captcha for free downloads"},
	{name: "turbobit.net", domains: []string{"turbobit.net"}, support: "no", why: "captcha for free downloads"},
	{name: "katfile.com", domains: []string{"katfile.com"}, support: "no", why: "captcha for free downloads"},
	{name: "ddownload.com", domains: []string{"ddownload.com", "ddl.to"}, support: "no", why: "captcha for free downloads"},
	{name: "filespace.com", domains: []string{"filespace.com"}, support: "no", why: "captcha for free downloads"},
	{name: "send.now", domains: []string{"send.now", "send.cm"}, support: "no", why: "captcha for free downloads"},
	{name: "fast-down.com", domains: []string{"fast-down.com"}, support: "no", why: "captcha for free downloads"},
	{name: "mega.nz", domains: []string{"mega.nz", "mega.co.nz"}, support: "no", why: "add a MEGA server instead (Servers…)"},
}

// linkHostFiles: the files-at-once limit of the service behind a link server (0 = none).
func linkHostFiles(serverID string) int {
	n := linkLearnedLimit(serverID) // every file needs at least one connection
	if d := hostFor(&url.URL{Host: strings.TrimPrefix(serverID, LinksPrefix)}); d != nil && d.files > 0 && (n == 0 || d.files < n) {
		n = d.files
	}
	return n
}

func hostFor(u *url.URL) *linkHostDef {
	h := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	for _, d := range linkHosts {
		for _, dom := range d.domains {
			if h == dom || strings.HasSuffix(h, "."+dom) {
				return d
			}
		}
	}
	return nil
}

// LinkHostInfo: a service for the list "what Tenaxfer can download from".
type LinkHostInfo struct {
	Name    string `json:"name"`
	Support string `json:"support"` // ok | one | no
	Why     string `json:"why,omitempty"`
}

// LinkHosts: the known services, best first; anything else = plain file links and XFileSharing hosts (tried).
func LinkHosts() []LinkHostInfo {
	out := make([]LinkHostInfo, 0, len(linkHosts))
	for _, d := range linkHosts {
		why := ""
		if d.why != "" {
			why = T(d.why)
		}
		out = append(out, LinkHostInfo{Name: d.name, Support: d.support, Why: why})
	}
	rank := map[string]int{"ok": 0, "one": 1, "no": 2}
	sort.SliceStable(out, func(a, b int) bool { return rank[out[a].Support] < rank[out[b].Support] })
	return out
}

// --- 1fichier: free downloads wait (usually 60 s), the address is single-use → one connection ---

var (
	re1fWaitMin = regexp.MustCompile(`(?i)you must wait (?:at least )?(\d+) minutes?`)
	re1fCt      = regexp.MustCompile(`\bct\s*=\s*(\d+)(?:\s*\*\s*(\d+))?`) // "ct = 60" or "ct = 49*60" (seconds)
	re1fLink    = regexp.MustCompile(`https?://[a-z0-9-]+\.1fichier\.com/[A-Za-z0-9_-]{6,}`)
	re1fGone    = regexp.MustCompile(`(?i)(the requested file (?:could not be found|has been deleted)|file not found|le fichier demandé n'existe pas)`)
)

func resolve1fichier(ctx context.Context, cl *linkClient, u *url.URL, off int64) (*linkTarget, error) {
	r, page, err := cl.page(ctx, "GET", u.String(), nil, nil, true)
	if err != nil {
		return nil, err
	}
	if err := pageProblem(r, page); err != nil {
		return nil, err
	}
	if re1fGone.MatchString(page) {
		return nil, fatal(Errf("the file is not on %s – deleted or the link is wrong", u.Host))
	}
	if m := re1fWaitMin.FindStringSubmatch(page); m != nil {
		return nil, errHostWait{Tf("1fichier asks to wait %s min before the next free download", m[1]), minutes(m[1])}
	}
	var form *htmlForm
	for _, f := range htmlForms(page) {
		if f.id == "f1" {
			form = &f
			break
		}
	}
	if form == nil {
		return nil, errHostPage{Tf("%s did not show the download button", u.Host)}
	}
	wait := 0
	if m := re1fCt.FindStringSubmatch(page); m != nil {
		wait, _ = strconv.Atoi(m[1])
		if m[2] != "" {
			k, _ := strconv.Atoi(m[2])
			wait *= k
		}
	}
	if wait > 120 { // a long wait between free downloads: the queue waits, nothing is asked in between
		return nil, errHostWait{Tf("1fichier asks to wait %s min before the next free download", strconv.Itoa((wait+59)/60)), time.Duration(wait) * time.Second}
	}
	if err := cl.wait(ctx, time.Duration(wait+1)*time.Second); err != nil {
		return nil, err
	}
	form.fields.Del("dl_no_ssl")
	form.fields.Del("dlinline")
	cur := r.Request.URL
	act, err := cur.Parse(form.action)
	if err != nil || form.action == "" {
		act = cur
	}
	r2, page2, err := cl.page(ctx, "POST", act.String(), form.fields, map[string]string{"Referer": cur.String()}, true)
	if err != nil {
		return nil, err
	}
	if err := pageProblem(r2, page2); err != nil {
		return nil, err
	}
	if m := re1fWaitMin.FindStringSubmatch(page2); m != nil {
		return nil, errHostWait{Tf("1fichier asks to wait %s min before the next free download", m[1]), minutes(m[1])}
	}
	d := pick1fLink(page2)
	if d == "" {
		return nil, errHostPage{Tf("%s did not give the download address", u.Host)}
	}
	return &linkTarget{direct: d, size: -1, single: true, conns: 1, hdr: http.Header{"Referer": {cur.String()}}}, nil
}

// pick1fLink: the download address on 1fichier's page – a download server (a-7.1fichier.com), not one
// of the site's own images or pages (img.1fichier.com, www.1fichier.com) that the page also links to.
func pick1fLink(page string) string {
	var other string
	for _, l := range re1fLink.FindAllString(page, -1) {
		u, err := url.Parse(l)
		if err != nil {
			continue
		}
		h := strings.ToLower(u.Hostname())
		sub := strings.SplitN(h, ".", 2)[0]
		switch {
		case re1fServer.MatchString(sub):
			return l
		case sub == "img" || sub == "www" || sub == "static" || sub == "cdn" || strings.HasSuffix(u.Path, ".png") ||
			strings.HasSuffix(u.Path, ".jpg") || strings.HasSuffix(u.Path, ".svg") || strings.HasSuffix(u.Path, ".css") || strings.HasSuffix(u.Path, ".js"):
		case other == "":
			other = l // tests and unknown server names
		}
	}
	return other
}

var re1fServer = regexp.MustCompile(`^[a-z]+-\d+$`)

// --- gofile: a guest account token + a "website token" computed by their (changing) script ---

var (
	gofileAPI    = "https://api.gofile.io"
	gofileScript = "https://gofile.io/js/wt.obf.js"
)

type gofileState struct {
	mu    sync.Mutex
	token string
}

var gofile gofileState

type gofileItem struct {
	ID       string                `json:"id"`
	Type     string                `json:"type"`
	Name     string                `json:"name"`
	Code     string                `json:"code"`
	Size     int64                 `json:"size"`
	MD5      string                `json:"md5"`
	Link     string                `json:"link"`
	Children map[string]gofileItem `json:"children"`
}

// gofileCode: https://gofile.io/d/<code>[#<file id>]
func gofileCode(u *url.URL) (code, file string, ok bool) {
	p := strings.Trim(u.Path, "/")
	if !strings.HasPrefix(p, "d/") {
		return "", "", false
	}
	return strings.TrimPrefix(p, "d/"), u.Fragment, true
}

func (g *gofileState) guestToken(ctx context.Context, cl *linkClient, renew bool) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.token != "" && !renew {
		return g.token, nil
	}
	_, body, err := cl.page(ctx, "POST", gofileAPI+"/accounts", nil, nil, true)
	if err != nil {
		return "", err
	}
	var r struct {
		Status string `json:"status"`
		Data   struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if json.Unmarshal([]byte(body), &r) != nil || r.Data.Token == "" {
		return "", Errf("gofile did not create a guest account (%s)", r.Status)
	}
	g.token = r.Data.Token
	return g.token, nil
}

// gofileContents: the folder (or file) behind a code.
func gofileContents(ctx context.Context, cl *linkClient, code string) (*gofileItem, string, error) {
	for try := 0; try < 2; try++ {
		tok, err := gofile.guestToken(ctx, cl, try > 0)
		if err != nil {
			return nil, "", err
		}
		wt, err := gofileWT(ctx, cl, tok)
		if err != nil {
			return nil, "", err
		}
		r, body, err := cl.page(ctx, "GET", gofileAPI+"/contents/"+url.PathEscape(code)+"?cache=true", nil,
			map[string]string{"Authorization": "Bearer " + tok, "X-Website-Token": wt, "X-BL": "en-US"}, true)
		if err != nil {
			return nil, "", err
		}
		var res struct {
			Status string     `json:"status"`
			Data   gofileItem `json:"data"`
		}
		if json.Unmarshal([]byte(body), &res) != nil {
			return nil, "", Errf("gofile answered HTTP %d", r.StatusCode)
		}
		switch res.Status {
		case "ok":
			return &res.Data, tok, nil
		case "error-notFound":
			return nil, "", fatal(Err("the file is not on gofile.io – deleted or the link is wrong"))
		case "error-passwordRequired":
			return nil, "", fatal(Err("this gofile folder is password-protected – not supported"))
		case "error-notPremium":
			return nil, "", fatal(Err("gofile allows this folder to premium accounts only"))
		case "error-token", "error-auth":
			continue // the guest account expired → a new one
		}
		return nil, "", Errf("gofile answered %q", res.Status)
	}
	return nil, "", Err("gofile refused the guest account")
}

func expandGofile(ctx context.Context, cl *linkClient, u *url.URL) ([]LinkFile, error) {
	code, file, ok := gofileCode(u)
	if !ok {
		return nil, fatal(Errf("not a gofile download link: %s", u))
	}
	it, _, err := gofileContents(ctx, cl, code)
	if err != nil {
		return nil, err
	}
	var out []LinkFile
	for _, c := range sortedGofile(it) {
		if c.Type != "file" || (file != "" && c.ID != file) {
			continue
		}
		out = append(out, LinkFile{URL: "https://gofile.io/d/" + code + "#" + c.ID, Name: safeLinkName(c.Name), Size: c.Size})
	}
	if it.Type == "file" {
		out = append(out, LinkFile{URL: u.String(), Name: safeLinkName(it.Name), Size: it.Size})
	}
	return out, nil
}

func sortedGofile(it *gofileItem) []gofileItem {
	out := make([]gofileItem, 0, len(it.Children))
	for _, c := range it.Children {
		out = append(out, c)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

func resolveGofile(ctx context.Context, cl *linkClient, u *url.URL, _ int64) (*linkTarget, error) {
	code, file, ok := gofileCode(u)
	if !ok {
		return nil, fatal(Errf("not a gofile download link: %s", u))
	}
	it, tok, err := gofileContents(ctx, cl, code)
	if err != nil {
		return nil, err
	}
	var f *gofileItem
	if it.Type == "file" {
		f = it
	} else {
		files := []gofileItem{}
		for _, c := range sortedGofile(it) {
			if c.Type == "file" && (file == "" || c.ID == file) {
				files = append(files, c)
			}
		}
		if len(files) == 0 {
			return nil, fatal(Err("the file is not in that gofile folder any more"))
		}
		if len(files) > 1 {
			return nil, fatal(Err("this gofile link is a folder with several files – add the link again to get them all"))
		}
		f = &files[0]
	}
	if f.Link == "" {
		return nil, errHostPage{T("gofile did not give the download address")}
	}
	return &linkTarget{direct: f.Link, name: safeLinkName(f.Name), size: -1, md5: strings.ToLower(f.MD5),
		hdr: http.Header{"Cookie": {"accountToken=" + tok}}}, nil
}

// gofileWT: runs gofile's own script (it changes often, so it is never copied) in a sandboxed JS engine:
// no network, no files – only the browser values the script reads.
var gofileJS struct {
	mu  sync.Mutex
	src string
	at  time.Time
}

func gofileWT(ctx context.Context, cl *linkClient, token string) (string, error) {
	gofileJS.mu.Lock()
	src := gofileJS.src
	if src == "" || time.Since(gofileJS.at) > time.Hour {
		_, body, err := cl.page(ctx, "GET", gofileScript, nil, map[string]string{"Referer": "https://gofile.io/"}, true)
		if err != nil {
			gofileJS.mu.Unlock()
			return "", err
		}
		src, gofileJS.src, gofileJS.at = body, body, time.Now()
	}
	gofileJS.mu.Unlock()
	return runWT(src, token)
}

func runWT(src, token string) (out string, err error) {
	vm := goja.New()
	defer func() {
		if r := recover(); r != nil {
			out, err = "", Errf("gofile's token script failed: %v", r)
		}
	}()
	t := time.AfterFunc(5*time.Second, func() { vm.Interrupt("timeout") })
	defer t.Stop()
	g := vm.GlobalObject()
	g.Set("window", g)
	g.Set("self", g)
	g.Set("globalThis", g)
	g.Set("navigator", map[string]any{"userAgent": linkUA, "language": "en-US", "languages": []string{"en-US", "en"},
		"platform": "Win32", "hardwareConcurrency": 8, "webdriver": false})
	g.Set("location", map[string]any{"href": "https://gofile.io/", "hostname": "gofile.io", "host": "gofile.io",
		"origin": "https://gofile.io", "protocol": "https:", "pathname": "/"})
	g.Set("document", map[string]any{"cookie": "", "referrer": "", "title": "Gofile"})
	g.Set("screen", map[string]any{"width": 1920, "height": 1080, "colorDepth": 24})
	g.Set("atob", func(s string) string { b, _ := base64.StdEncoding.DecodeString(s); return string(b) })
	g.Set("btoa", func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) })
	g.Set("console", map[string]any{"log": func(...any) {}, "warn": func(...any) {}, "error": func(...any) {}})
	if _, err := vm.RunString(`var TextEncoder=function(){};TextEncoder.prototype.encode=function(s){var u=unescape(encodeURIComponent(s)),a=new Uint8Array(u.length);for(var i=0;i<u.length;i++)a[i]=u.charCodeAt(i);return a};`); err != nil {
		return "", err
	}
	if _, err := vm.RunString(src); err != nil {
		return "", Errf("gofile's token script failed: %v", err)
	}
	fn, ok := goja.AssertFunction(g.Get("generateWT"))
	if !ok {
		return "", Err("gofile changed its download check – Tenaxfer needs an update")
	}
	v, err := fn(goja.Undefined(), vm.ToValue(token))
	if err != nil {
		return "", Errf("gofile's token script failed: %v", err)
	}
	if p, ok := v.Export().(*goja.Promise); ok {
		if p.State() != goja.PromiseStateFulfilled {
			return "", Err("gofile's token script did not finish")
		}
		v = p.Result()
	}
	s := v.String()
	if s == "" || s == "undefined" {
		return "", Err("gofile's token script gave nothing")
	}
	return s, nil
}

// --- expanding: what a link stands for (a gofile folder = its files) ---

// LinkFile: one file to download from a link (Name/Size are known for .dlc files and folder links).
type LinkFile struct {
	URL     string `json:"url"`
	Name    string `json:"name,omitempty"`
	Size    int64  `json:"size,omitempty"`
	Host    string `json:"host"`
	Support string `json:"support"`       // ok | one | no | try (unknown service: tried as a plain link / XFileSharing)
	Why     string `json:"why,omitempty"` // no / an error while expanding
}

func describeLink(f *LinkFile) {
	f.Host = linkHost(f.URL)
	if f.Name == "" {
		f.Name = nameFromURL(f.URL)
	}
	u, err := url.Parse(f.URL)
	if err != nil || f.Host == "" {
		f.Support, f.Why = "no", T("not a web link")
		return
	}
	if d := hostFor(u); d != nil {
		f.Support = d.support
		if d.why != "" {
			f.Why = T(d.why)
		}
		return
	}
	f.Support = "try"
}

// expandLinks: folder links → their files (in parallel, a few at a time).
// Links of unknown services are asked for the file (size, name, whether it can be sent in parts); tick
// reports each finished link (the window shows 12/30).
func expandLinks(ctx context.Context, cl *linkClient, in []LinkFile, tick func()) []LinkFile {
	type res struct{ files []LinkFile }
	out := make([]res, len(in))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, f := range in {
		u, err := url.Parse(f.URL)
		d := (*linkHostDef)(nil)
		if err == nil {
			d = hostFor(u)
		}
		if d == nil && f.Support == "try" {
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer tick()
				sem <- struct{}{}
				defer func() { <-sem }()
				probeUnknown(ctx, cl, &f)
				out[i].files = []LinkFile{f}
			}()
			continue
		}
		if d == nil || d.expand == nil || d.support == "no" {
			out[i].files = []LinkFile{f}
			tick()
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer tick()
			sem <- struct{}{}
			defer func() { <-sem }()
			fs, err := d.expand(ctx, cl, u)
			if err != nil {
				f.Support, f.Why = "no", humanErr(err)
				out[i].files = []LinkFile{f}
				return
			}
			for j := range fs {
				describeLink(&fs[j])
			}
			out[i].files = fs
		}()
	}
	wg.Wait()
	var all []LinkFile
	for _, r := range out {
		all = append(all, r.files...)
	}
	return all
}

// probeUnknown: a link of a service Tenaxfer does not know – a direct file gets its size and name (and
// "works" or "1 connection"), a missing one "cannot"; a web page stays "will try" (resolved when it starts).
func probeUnknown(ctx context.Context, cl *linkClient, f *LinkFile) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	r, err := cl.request(ctx, "GET", f.URL, nil, map[string]string{"Range": "bytes=0-0"}, true)
	if err != nil {
		return
	}
	defer drain(r)
	if r.StatusCode == http.StatusNotFound || r.StatusCode == http.StatusGone {
		f.Support, f.Why = "no", Tf("the file is not on %s (HTTP %d) – deleted or the link is wrong", r.Request.URL.Host, r.StatusCode)
		return
	}
	if directStatus(r) != nil || isHTML(r) {
		return
	}
	t := &linkTarget{size: -1}
	fillFromResponse(t, r)
	if t.size <= 0 {
		return
	}
	f.Size = t.size
	if t.name != "" {
		f.Name = t.name
	}
	if t.ranges {
		f.Support = "ok"
	} else {
		f.Support, f.Why = "one", T("the server cannot send parts of a file – one connection")
	}
}

func minutes(s string) time.Duration { n, _ := strconv.Atoi(s); return time.Duration(n) * time.Minute }
