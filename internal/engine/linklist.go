package engine

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Link lists: pasted text, .txt files with links, JDownloader .dlc containers.

var reURL = regexp.MustCompile(`(?i)\bhttps?://[^\s"'<>\x60]+`)

// linksInText: every http(s) link in the text, once, in order.
func linksInText(s string) []LinkFile {
	seen := map[string]bool{}
	var out []LinkFile
	for _, m := range reURL.FindAllString(s, -1) {
		m = strings.TrimRight(m, ".,;:!?)]}")
		if seen[m] {
			continue
		}
		seen[m] = true
		out = append(out, LinkFile{URL: m})
	}
	return out
}

// --- .dlc (JDownloader container): AES with a key that JDownloader's service gives for the file's own key ---

var dlcService = "https://service.jdownloader.org/dlcrypt/service.php"

var (
	dlcKey = []byte("cb99b5cbc24db398")
	dlcIV  = []byte("9bc24cb995cb8db3")
)

type dlcDoc struct {
	Packages []struct {
		Name  string `xml:"name,attr"`
		Files []struct {
			URL      string `xml:"url"`
			FileName string `xml:"filename"`
			Size     string `xml:"size"`
		} `xml:"file"`
	} `xml:"content>package"`
}

func b64s(s string) string {
	s = strings.TrimSpace(s)
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return string(b)
	}
	if b, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(s, "=")); err == nil {
		return string(b)
	}
	return s
}

func cbcDecrypt(key, iv, data []byte) ([]byte, error) {
	if len(data) == 0 || len(data)%aes.BlockSize != 0 {
		return nil, Err("the .dlc file is damaged")
	}
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(data))
	cipher.NewCBCDecrypter(b, iv).CryptBlocks(out, data)
	return out, nil
}

// parseDLC: the links (with names and sizes) of a .dlc file and the name of its package.
func parseDLC(ctx context.Context, hc *http.Client, raw []byte) ([]LinkFile, string, error) {
	s := strings.Join(strings.Fields(string(raw)), "")
	if len(s) < 100 {
		return nil, "", Err("this is not a .dlc file")
	}
	key, body := s[len(s)-88:], s[:len(s)-88]
	data, err := base64.StdEncoding.DecodeString(body)
	if err != nil {
		return nil, "", Err("this is not a .dlc file")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", dlcService, strings.NewReader("destType=pylo&srcType=dlc&data="+key))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "Tenaxfer")
	r, err := hc.Do(req)
	if err != nil {
		return nil, "", Errf("JDownloader's .dlc service did not answer: %v", err)
	}
	reply, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	r.Body.Close()
	m := regexp.MustCompile(`<rc>\s*([^<]+?)\s*</rc>`).FindSubmatch(reply)
	if m == nil {
		return nil, "", Errf("JDownloader's .dlc service did not unlock the file (HTTP %d)", r.StatusCode)
	}
	rc, err := base64.StdEncoding.DecodeString(string(m[1]))
	if err != nil || len(rc) < 16 {
		return nil, "", Err("JDownloader's .dlc service refused this file (expired or damaged)")
	}
	k, err := cbcDecrypt(dlcKey, dlcIV, rc[:16])
	if err != nil {
		return nil, "", err
	}
	plain, err := cbcDecrypt(k, k, data[:len(data)/16*16])
	if err != nil {
		return nil, "", err
	}
	// the end is padded: zeros and/or a PKCS#7 block (0x10 × 16) – anything that is not base64 goes
	plain = bytes.TrimRightFunc(plain, func(r rune) bool {
		return !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '+' || r == '/' || r == '=')
	})
	x, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(plain)))
	if err != nil {
		x, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(strings.TrimSpace(string(plain)), "="))
	}
	if err != nil {
		return nil, "", Err("the .dlc file could not be decrypted (wrong key)")
	}
	var doc dlcDoc
	if err := xml.Unmarshal(x, &doc); err != nil {
		return nil, "", Errf("the .dlc file has no readable list: %v", err)
	}
	var out []LinkFile
	pkg := ""
	for _, p := range doc.Packages {
		if pkg == "" {
			pkg = b64s(p.Name)
		}
		for _, f := range p.Files {
			lf := LinkFile{URL: strings.TrimSpace(b64s(f.URL)), Name: safeLinkName(b64s(f.FileName))}
			lf.Size, _ = strconv.ParseInt(strings.TrimSpace(b64s(f.Size)), 10, 64)
			if lf.URL != "" {
				out = append(out, lf)
			}
		}
	}
	if len(out) == 0 {
		return nil, "", Err("the .dlc file lists no links")
	}
	return out, pkg, nil
}

// --- checking a list before it is added (the dialog shows what can be downloaded) ---

// LinkCheck: the files a pasted text / list files stand for.
type LinkCheck struct {
	Files   []LinkFile `json:"files"`
	Package string     `json:"package,omitempty"` // the .dlc package / list file name → subfolder
	Errors  []string   `json:"errors,omitempty"`
}

const maxLinkList = 8 << 20

// linkHTTP: a client for lists / folder links over the interface chosen in the settings.
// linkHTTP: allow = the hosts of the user's own links (only they may be in the local network).
func (e *Engine) linkHTTP(allow func(host string) bool) (*http.Transport, *sockets) {
	k := &sockets{tm: e.dialOpts(Server{}), tr: &traffic{}, v4first: true, privOK: allow}
	tr := &http.Transport{
		DialContext:         func(ctx context.Context, _, a string) (net.Conn, error) { return k.dial(ctx, "links", a, false) },
		TLSHandshakeTimeout: 20 * time.Second,
		IdleConnTimeout:     10 * time.Second,
		DisableCompression:  true,
		ForceAttemptHTTP2:   true,
	}
	return tr, k
}

// CheckLinks: the links in text and in list files (.dlc, .txt …), folder links expanded, each with
// whether Tenaxfer can download it.
func (e *Engine) CheckLinks(text string, files []string) LinkCheck {
	var res LinkCheck
	var ownMu sync.Mutex
	own := map[string]bool{}
	tr, k := e.linkHTTP(func(h string) bool { ownMu.Lock(); defer ownMu.Unlock(); return own[h] })
	defer k.closeAll()
	defer tr.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(e.ctx, 2*time.Minute)
	defer cancel()
	var all []LinkFile
	all = append(all, linksInText(text)...)
	for _, p := range files {
		raw, err := os.ReadFile(p)
		if err == nil && len(raw) > maxLinkList {
			err = Err("the file is too big for a list of links")
		}
		if err != nil {
			res.Errors = append(res.Errors, filepath.Base(p)+": "+humanErr(err))
			continue
		}
		if strings.EqualFold(filepath.Ext(p), ".dlc") {
			lf, pkg, err := parseDLC(ctx, &http.Client{Transport: tr}, raw)
			if err != nil {
				res.Errors = append(res.Errors, filepath.Base(p)+": "+humanErr(err))
				continue
			}
			if res.Package == "" {
				res.Package = pkg
			}
			all = append(all, lf...)
			continue
		}
		lf := linksInText(string(raw))
		if len(lf) == 0 {
			res.Errors = append(res.Errors, filepath.Base(p)+": "+T("no links in the file"))
			continue
		}
		if res.Package == "" && len(files) == 1 {
			res.Package = strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
		}
		all = append(all, lf...)
	}
	for i := range all {
		describeLink(&all[i])
	}
	// only links typed or pasted by the user may lead into the local network while checking – a list
	// from someone else must not make Tenaxfer knock on the router or a NAS (it may, once the user
	// downloads such a link after seeing it in the list)
	ownMu.Lock()
	for _, f := range linksInText(text) {
		own[linkHost(f.URL)] = true
	}
	ownMu.Unlock()
	var done atomic.Int32
	total := len(all)
	tick := func() {
		if e.OnLinkCheck != nil {
			e.OnLinkCheck(int(done.Add(1)), total)
		}
	}
	all = expandLinks(ctx, newLinkClient(tr, nil), all, tick)
	// the same link twice (a list + pasted text) only once
	seen := map[string]bool{}
	for _, f := range all {
		if !seen[f.URL] {
			seen[f.URL] = true
			res.Files = append(res.Files, f)
		}
	}
	if len(res.Files) == 0 && len(res.Errors) == 0 {
		res.Errors = append(res.Errors, T("no links found – paste links starting with http:// or https://"))
	}
	res.Package = SafeName(res.Package)
	if strings.Trim(res.Package, "_. -") == "" { // a list without a real name (JDownloader writes "_")
		res.Package = ""
	}
	if res.Files == nil {
		res.Files = []LinkFile{} // the window expects a list, also when nothing could be read
	}
	return res
}

// EnqueueLinks: the files into localDir (subfolder sub, if given) as one group. Services Tenaxfer cannot
// download from are left out.
func (e *Engine) EnqueueLinks(files []LinkFile, localDir, sub string, force bool) (EnqueueResult, error) {
	var res EnqueueResult
	folder := localDir
	if sub = strings.TrimSpace(sub); sub != "" {
		f, err := SafeJoin(localDir, SafeName(sub))
		if err != nil {
			return res, err
		}
		folder = f
	}
	var ok []LinkFile
	for _, f := range files {
		describeLink(&f)
		if f.Support == "no" {
			res.Skipped++
			continue
		}
		ok = append(ok, f)
		res.Need += max(f.Size, 0)
	}
	if len(ok) == 0 {
		return res, Err("none of the links can be downloaded")
	}
	if !force {
		if w := e.precheck(Download, localDir, res.Need); w != "" {
			res.Warn, res.Confirm = w, true
			return res, nil
		}
	}
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return res, err
	}
	group, gid := sub, ""
	if len(ok) > 1 {
		gid = newID()
		if group == "" {
			group = T("Web links")
		}
	}
	conflict := e.Settings().Conflict
	e.mu.Lock()
	claimed := e.claimedLocked(Download)
	for _, f := range ok {
		name := f.Name
		auto := false
		if name == "" {
			name, auto = "download", true
		}
		if f.Name != "" && f.Name == nameFromURL(f.URL) && !strings.Contains(name, ".") {
			auto = true // a guess from the address (…/file?id=1) – the real name comes with the download
		}
		local := filepath.Join(folder, name)
		if old := claimed[strings.ToLower(local)]; old != nil && old.Remote == f.URL {
			res.Dupes++
			continue
		}
		dup := false
		for _, it := range e.items {
			if it.Remote == f.URL && filepath.Dir(it.Local) == folder && it.Status != StDone {
				dup = true
				break
			}
		}
		if dup {
			res.Dupes++
			continue
		}
		if _, statErr := os.Stat(local); statErr == nil || claimed[strings.ToLower(local)] != nil {
			switch conflict {
			case "skip":
				res.Skipped++
				continue
			case "overwrite":
				if claimed[strings.ToLower(local)] == nil {
					break
				}
				fallthrough
			default:
				local = uniqueName(folder, name, func(p string) bool {
					_, err := os.Stat(p)
					return err == nil || claimed[strings.ToLower(p)] != nil
				}, filepath.Join)
			}
		}
		it := &Item{ID: newID(), ServerID: linkServerID(f.URL), Dir: Download, Remote: f.URL, Local: local,
			Size: max(f.Size, 0), Group: group, GroupID: gid, Status: StQueued, Created: time.Now(), AutoName: auto}
		claimed[strings.ToLower(local)] = it
		e.items = append(e.items, it)
		e.byID[it.ID] = it
		res.Added++
	}
	e.saveLocked()
	e.mu.Unlock()
	e.kick()
	return res, nil
}

// prepareLink: resolves the link before the download starts (outside the connection's time limit – a host
// may make us wait a minute) and takes the real file name when only a guess was known.
func (e *Engine) prepareLink(ctx context.Context, it *Item, srv Server) error {
	attempt, hostErrs := 0, 0
	for {
		own := linkHost(it.Remote)
		tr, k := e.linkHTTP(func(h string) bool { return h == own })
		e.mu.Lock()
		off := int64(0)
		if len(it.Segments) == 1 {
			off = it.Segments[0].Start + it.Segments[0].Done
		}
		e.mu.Unlock()
		t, err := linkResolved.get(ctx, it.Remote, newLinkClient(tr, nil), off)
		tr.CloseIdleConnections()
		if t == nil || !t.single {
			k.closeAll()
		}
		if err == nil {
			e.mu.Lock()
			for _, n := range []int{t.conns, linkLearnedLimit(srv.ID)} {
				if n > 0 && (it.Conns == 0 || n < it.Conns) {
					it.Conns = n
					e.dirty = true
				}
			}
			if it.AutoName && it.Segments == nil && t.name != "" && t.name != filepath.Base(it.Local) {
				dir := filepath.Dir(it.Local)
				claimed := e.claimedLocked(Download)
				delete(claimed, strings.ToLower(it.Local))
				it.Local = uniqueName(dir, t.name, func(p string) bool {
					_, err := os.Stat(p)
					return err == nil || claimed[strings.ToLower(p)] != nil
				}, filepath.Join)
				it.AutoName = false
				e.dirty = true
			}
			e.mu.Unlock()
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if IsFatal(err) {
			return err
		}
		// a page that does not look as expected will not change by retrying – unlike outages and waits
		var hp errHostPage
		if errors.As(err, &hp) {
			if hostErrs++; hostErrs >= 5 {
				return fatal(err)
			}
		}
		// the service names its waiting time: wait exactly that (+ a little), not asking every few seconds
		var hw errHostWait
		if errors.As(err, &hw) && hw.d > 0 {
			d := min(hw.d+5*time.Second, 6*time.Hour)
			logf("%s: %v – waiting %v", logURL(it.Remote), err, d.Round(time.Second))
			e.noteWait(ctx, err, d)
			select {
			case <-time.After(d):
			case <-ctx.Done():
				return ctx.Err()
			}
			continue
		}
		attempt++
		if mr := e.Settings().MaxRetries; mr > 0 && attempt > mr {
			return fatal(err)
		}
		logf("%s: getting the download address failed (attempt %d): %v", logURL(it.Remote), attempt, err)
		e.noteRetry(ctx, attempt, err)
		select {
		case <-time.After(max(backoff(attempt-1, maxDelay(e.Settings())), 5*time.Second)):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
