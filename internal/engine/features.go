package engine

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ================= pořadí fronty =================

// Move přesune položky: "top" | "up" | "down" | "bottom". Plánovač bere frontu shora.
func (e *Engine) Move(ids []string, where string) {
	e.mu.Lock()
	sel := map[string]bool{}
	for _, id := range ids {
		sel[id] = true
	}
	var picked, rest []*Item
	for _, it := range e.items {
		if sel[it.ID] {
			picked = append(picked, it)
		} else {
			rest = append(rest, it)
		}
	}
	switch where {
	case "top":
		e.items = append(picked, rest...)
	case "bottom":
		e.items = append(rest, picked...)
	case "up", "down":
		l := e.items
		if where == "up" {
			for i := 1; i < len(l); i++ {
				if sel[l[i].ID] && !sel[l[i-1].ID] {
					l[i], l[i-1] = l[i-1], l[i]
				}
			}
		} else {
			for i := len(l) - 2; i >= 0; i-- {
				if sel[l[i].ID] && !sel[l[i+1].ID] {
					l[i], l[i+1] = l[i+1], l[i]
				}
			}
		}
	}
	e.saveLocked()
	e.mu.Unlock()
	e.kick()
	e.emit()
}

// ================= počítadlo dat (mobilní tarif) =================

type ifCounter struct{ rx, tx atomic.Int64 }

type usageStore struct {
	mu   sync.Mutex
	live map[string]*ifCounter          // iface → nezapsané bajty
	Days map[string]map[string][2]int64 `json:"days"` // iface → "2026-12-05" → [rx, tx]
}

func (u *usageStore) counter(iface string) *ifCounter {
	u.mu.Lock()
	defer u.mu.Unlock()
	c := u.live[iface]
	if c == nil {
		c = &ifCounter{}
		u.live[iface] = c
	}
	return c
}

// flush přesune živé čítače do dnešního dne. Vrací true, když se něco změnilo.
func (u *usageStore) flush(now time.Time) bool {
	day := now.Format("2006-01-02")
	u.mu.Lock()
	defer u.mu.Unlock()
	changed := false
	for ifn, c := range u.live {
		rx, tx := c.rx.Swap(0), c.tx.Swap(0)
		if rx == 0 && tx == 0 {
			continue
		}
		if u.Days[ifn] == nil {
			u.Days[ifn] = map[string][2]int64{}
		}
		v := u.Days[ifn][day]
		v[0] += rx
		v[1] += tx
		u.Days[ifn][day] = v
		changed = true
	}
	// starší než 400 dní pryč
	cut := now.AddDate(0, 0, -400).Format("2006-01-02")
	for _, m := range u.Days {
		for d := range m {
			if d < cut {
				delete(m, d)
			}
		}
	}
	return changed
}

// UsageView = co ukáže UI.
type UsageView struct {
	Iface string `json:"iface"`
	Today int64  `json:"today"`
	Month int64  `json:"month"`
}

func (u *usageStore) sum(iface string, from, to string) int64 {
	var n int64
	for ifn, m := range u.Days {
		if iface != "" && ifn != iface {
			continue
		}
		for d, v := range m {
			if d >= from && d <= to {
				n += v[0] + v[1]
			}
		}
	}
	return n
}

func (e *Engine) Usage() []UsageView {
	now := time.Now()
	e.usage.flush(now)
	day, month := now.Format("2006-01-02"), now.Format("2006-01")+"-01"
	e.usage.mu.Lock()
	defer e.usage.mu.Unlock()
	var out []UsageView
	for ifn := range e.usage.Days {
		out = append(out, UsageView{Iface: ifn, Today: e.usage.sum(ifn, day, day), Month: e.usage.sum(ifn, month, day)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Month > out[j].Month })
	return out
}

func (e *Engine) ResetUsage(iface string) {
	e.usage.mu.Lock()
	if iface == "" {
		e.usage.Days = map[string]map[string][2]int64{}
	} else {
		delete(e.usage.Days, iface)
	}
	writeJSON(e.p.usage(), e.usage)
	e.usage.mu.Unlock()
}

// ifaceOfLocal: jméno rozhraní, které má danou lokální IP (pro "automaticky").
func ifaceOfLocal(a net.Addr) string {
	ta, ok := a.(*net.TCPAddr)
	if !ok {
		return "?"
	}
	ifs, _ := net.Interfaces()
	for _, ifc := range ifs {
		addrs, _ := ifc.Addrs()
		for _, ad := range addrs {
			if n, ok := ad.(*net.IPNet); ok && n.IP.Equal(ta.IP) {
				return ifc.Name
			}
		}
	}
	return "?"
}

// checkDataLimit: překročení limitu → varování nebo Stop vše (jednou za období, dokud uživatel nepovolí).
func (e *Engine) checkDataLimit() {
	s := e.Settings()
	if s.DataLimitMB <= 0 {
		return
	}
	now := time.Now()
	from := now.Format("2006-01-02")
	period := from
	if s.DataLimitPeriod == "month" {
		from = now.Format("2006-01") + "-01"
		period = now.Format("2006-01")
	}
	e.usage.mu.Lock()
	used := e.usage.sum(s.DataLimitIface, from, now.Format("2006-01-02"))
	e.usage.mu.Unlock()
	if used < int64(s.DataLimitMB)<<20 {
		return
	}
	e.mu.Lock()
	if e.limitHitPeriod == period || e.limitOverride == period {
		e.mu.Unlock()
		return
	}
	e.limitHitPeriod = period
	e.mu.Unlock()
	where := "všechna rozhraní"
	if s.DataLimitIface != "" {
		where = s.DataLimitIface
	}
	msg := fmt.Sprintf("Limit dat překročen: %s (%s, %s)", humanBytes(used), where, map[bool]string{true: "tento měsíc", false: "dnes"}[s.DataLimitPeriod == "month"])
	if s.DataLimitAction == "stop" {
		go e.StopAll()
		msg += " – přenosy zastaveny"
	}
	e.event("datalimit", msg)
}

// OverrideDataLimit: uživatel chce pokračovat i přes limit (do konce období).
func (e *Engine) OverrideDataLimit() {
	s := e.Settings()
	p := time.Now().Format("2006-01-02")
	if s.DataLimitPeriod == "month" {
		p = time.Now().Format("2006-01")
	}
	e.mu.Lock()
	e.limitOverride = p
	e.mu.Unlock()
}

func humanBytes(n int64) string {
	f := float64(n)
	for _, u := range []string{"B", "kB", "MB", "GB"} {
		if f < 1024 {
			return strings.Replace(strconv.FormatFloat(f, 'f', 1, 64), ".", ",", 1) + " " + u
		}
		f /= 1024
	}
	return strings.Replace(strconv.FormatFloat(f, 'f', 1, 64), ".", ",", 1) + " TB"
}

func (e *Engine) event(kind, msg string) {
	logf("[%s] %s", kind, msg)
	if e.OnEvent != nil {
		go e.OnEvent(kind, msg)
	}
}

// ================= časový plán =================

type SchedRule struct {
	Days   []int  `json:"days"` // 1 = pondělí … 7 = neděle
	From   string `json:"from"` // "HH:MM"
	To     string `json:"to"`   // "HH:MM" (menší než From = přes půlnoc)
	Mode   string `json:"mode"` // "pause" | "limit"
	DownKB int    `json:"downKB"`
	UpKB   int    `json:"upKB"`
}

func hm(s string) (int, bool) {
	p := strings.Split(strings.TrimSpace(s), ":")
	if len(p) != 2 {
		return 0, false
	}
	h, e1 := strconv.Atoi(p[0])
	m, e2 := strconv.Atoi(p[1])
	if e1 != nil || e2 != nil || h < 0 || h > 24 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

func isoDay(t time.Time) int {
	d := int(t.Weekday())
	if d == 0 {
		return 7
	}
	return d
}

func hasDay(days []int, d int) bool {
	if len(days) == 0 {
		return true
	}
	for _, x := range days {
		if x == d {
			return true
		}
	}
	return false
}

// Match: platí pravidlo v čase t?
func (r SchedRule) Match(t time.Time) bool {
	f, ok1 := hm(r.From)
	to, ok2 := hm(r.To)
	if !ok1 || !ok2 {
		return false
	}
	cur := t.Hour()*60 + t.Minute()
	if f < to {
		return hasDay(r.Days, isoDay(t)) && cur >= f && cur < to
	}
	// přes půlnoc: večerní část patří dni, kdy okno začalo
	if cur >= f {
		return hasDay(r.Days, isoDay(t))
	}
	if cur < to {
		return hasDay(r.Days, isoDay(t.AddDate(0, 0, -1)))
	}
	return false
}

// effective: limity a pauza podle plánu v čase t (první platné pravidlo vyhrává).
func effective(s Settings, t time.Time) (down, up int, paused bool, why string) {
	down, up = s.LimitDownKB, s.LimitUpKB
	if !s.ScheduleOn {
		return
	}
	for _, r := range s.Schedule {
		if r.Match(t) {
			if r.Mode == "pause" {
				return down, up, true, fmt.Sprintf("plán: pozastaveno %s–%s", r.From, r.To)
			}
			return r.DownKB, r.UpKB, false, fmt.Sprintf("plán: limit %s–%s", r.From, r.To)
		}
	}
	return
}

// applySchedule: volá smyčka; mění limity a pozastavuje/obnovuje podle plánu.
func (e *Engine) applySchedule(now time.Time) {
	s := e.Settings()
	down, up, paused, why := effective(s, now)
	setLimit(e.limDown, down)
	setLimit(e.limUp, up)
	e.mu.Lock()
	was := e.schedPaused
	e.schedPaused = paused
	e.schedWhy = why
	if paused && !was {
		for id, rs := range e.running {
			rs.schedReq = true
			rs.cancel()
			if it := e.byID[id]; it != nil {
				it.Note = why
			}
		}
	}
	e.mu.Unlock()
	if !paused && was {
		e.event("schedule", "Plán: přenosy pokračují")
		e.kick()
	} else if paused && !was {
		e.event("schedule", "Plán: přenosy pozastaveny do konce okna")
	}
}

// ScheduleState pro UI.
func (e *Engine) ScheduleState() (paused bool, why string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.schedPaused, e.schedWhy
}

// ================= záložní rozhraní =================

type fallbackState struct {
	mu        sync.Mutex
	failSince time.Time
	active    bool
	probing   atomic.Bool
}

// usesFallback: hlavní rozhraní (z Nastavení) nejde déle než FallbackAfterSec → nová spojení přes záložní.
func (e *Engine) ifaceResult(err error) {
	s := e.Settings()
	if s.Interface == "" || s.FallbackIface == "" {
		return
	}
	f := &e.fb
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil {
		f.failSince = time.Time{}
		return
	}
	if f.failSince.IsZero() {
		f.failSince = time.Now()
	}
	if !f.active && time.Since(f.failSince) >= time.Duration(s.FallbackAfterSec)*time.Second {
		f.active = true
		e.event("fallback", fmt.Sprintf("„%s“ nejde %d s – přepínám na záložní „%s“", s.Interface, s.FallbackAfterSec, s.FallbackIface))
	}
}

// probeFallback: běží-li záloha, zkusit hlavní rozhraní (TCP na server); jde-li → zpět.
func (e *Engine) probeFallback() {
	f := &e.fb
	f.mu.Lock()
	active := f.active
	f.mu.Unlock()
	if !active || !f.probing.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer f.probing.Store(false)
		s := e.Settings()
		var target string
		e.mu.Lock()
		for id := range e.running {
			if it := e.byID[id]; it != nil {
				for _, sv := range e.servers {
					if sv.ID == it.ServerID && sv.Interface == "" {
						target = addr(sv)
					}
				}
			}
		}
		e.mu.Unlock()
		if target == "" {
			for _, sv := range e.Servers() {
				if sv.Interface == "" {
					target = addr(sv)
					break
				}
			}
		}
		if target == "" {
			return
		}
		d := net.Dialer{Timeout: 5 * time.Second}
		network, err := ifaceDialer(s.Interface, s.InterfaceDesc, &d)
		if err != nil {
			return
		}
		c, err := d.Dial(network, target)
		if err != nil {
			return
		}
		c.Close()
		f.mu.Lock()
		f.active = false
		f.failSince = time.Time{}
		f.mu.Unlock()
		e.event("fallback", fmt.Sprintf("„%s“ zase funguje – nová spojení jdou zpět přes něj", s.Interface))
	}()
}

func (e *Engine) FallbackActive() bool {
	e.fb.mu.Lock()
	defer e.fb.mu.Unlock()
	return e.fb.active
}

// ================= explicitní cíle (synchronizace, úpravy v editoru) =================

type Transfer struct {
	Remote string
	Local  string
}

// EnqueueExact zařadí přenosy s pevně daným cílem (cíl se PŘEPÍŠE – volající už rozhodl).
func (e *Engine) EnqueueExact(serverID string, dir Direction, list []Transfer, group string, edit, open bool) EnqueueResult {
	var res EnqueueResult
	gid := ""
	if group != "" {
		gid = newID()
	}
	e.mu.Lock()
	claimed := e.claimedLocked(dir)
	for _, t := range list {
		key := strings.ToLower(t.Local)
		if dir == Upload {
			key = serverID + "\x00" + t.Remote
		}
		if old := claimed[key]; old != nil {
			if old.Status == StQueued || old.Status == StPaused || old.Status == StError {
				// stejný cíl už čeká – nahradit čerstvým (např. editor uložil znovu)
				if e.running[old.ID] == nil {
					e.dropLocked(old.ID)
				} else {
					res.Dupes++
					continue
				}
			} else {
				res.Dupes++
				continue
			}
		}
		it := &Item{ID: newID(), ServerID: serverID, Dir: dir, Remote: t.Remote, Local: t.Local, Group: group, GroupID: gid,
			Status: StQueued, Created: time.Now(), OpenWhenDone: open, Edit: edit}
		claimed[key] = it
		e.items = append(e.items, it)
		e.byID[it.ID] = it
		res.Added++
	}
	e.saveLocked()
	e.mu.Unlock()
	e.kick()
	return res
}

// ================= synchronizace složek =================

type SyncPlan struct {
	ServerID string     `json:"serverId"`
	Dir      Direction  `json:"dir"`
	Remote   string     `json:"remote"`
	Local    string     `json:"local"`
	Files    []SyncFile `json:"files"`
	Bytes    int64      `json:"bytes"`
	Same     int        `json:"same"`
}

type SyncFile struct {
	Remote string `json:"remote"`
	Local  string `json:"local"`
	Size   int64  `json:"size"`
	Why    string `json:"why"` // "nový" | "jiná velikost" | "novější"
}

const mtimeSlack = 2 // s (FAT/NTFS/servery zaokrouhlují)

// PlanSync porovná složky (velikost + čas změny) a vrátí, co se přenese. Nic nemaže.
func (e *Engine) PlanSync(serverID, remoteDir, localDir string, dir Direction) (SyncPlan, error) {
	plan := SyncPlan{ServerID: serverID, Dir: dir, Remote: path.Clean(remoteDir), Local: filepath.Clean(localDir)}
	type meta struct {
		size  int64
		mtime int64
	}
	remote := map[string]meta{} // rel (/) → meta
	err := e.browseDo(serverID, 15*time.Minute, func(c *Conn) error {
		for k := range remote {
			delete(remote, k)
		}
		w := c.SFTP.Walk(plan.Remote)
		for w.Step() {
			if w.Err() != nil {
				if w.Path() == plan.Remote {
					if dir == Upload && errors.Is(w.Err(), os.ErrNotExist) {
						return nil // cílová složka na serveru ještě není
					}
					return w.Err()
				}
				continue
			}
			if w.Stat().Mode().IsRegular() {
				rel := strings.TrimPrefix(strings.TrimPrefix(w.Path(), plan.Remote), "/")
				remote[rel] = meta{w.Stat().Size(), w.Stat().ModTime().Unix()}
			}
		}
		return nil
	})
	if err != nil {
		return plan, err
	}
	local := map[string]meta{}
	localNames := map[string]string{} // rel (/) z lokálu
	filepath.WalkDir(plan.Local, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() || strings.HasSuffix(p, ".spojka-part") {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(plan.Local, p)
		r := filepath.ToSlash(rel)
		local[r] = meta{fi.Size(), fi.ModTime().Unix()}
		localNames[r] = p
		return nil
	})
	if dir == Download {
		for rel, rm := range remote {
			lp, err := SafeJoin(plan.Local, rel)
			if err != nil {
				continue
			}
			lrel, _ := filepath.Rel(plan.Local, lp)
			lm, ok := local[filepath.ToSlash(lrel)]
			why := ""
			switch {
			case !ok:
				why = "nový"
			case lm.size != rm.size:
				why = "jiná velikost"
			case rm.mtime > lm.mtime+mtimeSlack:
				why = "novější"
			}
			if why == "" {
				plan.Same++
				continue
			}
			plan.Files = append(plan.Files, SyncFile{Remote: path.Join(plan.Remote, rel), Local: lp, Size: rm.size, Why: why})
			plan.Bytes += rm.size
		}
	} else {
		for rel, lm := range local {
			rm, ok := remote[rel]
			why := ""
			switch {
			case !ok:
				why = "nový"
			case lm.size != rm.size:
				why = "jiná velikost"
			case lm.mtime > rm.mtime+mtimeSlack:
				why = "novější"
			}
			if why == "" {
				plan.Same++
				continue
			}
			plan.Files = append(plan.Files, SyncFile{Remote: path.Join(plan.Remote, rel), Local: localNames[rel], Size: lm.size, Why: why})
			plan.Bytes += lm.size
		}
	}
	sort.Slice(plan.Files, func(i, j int) bool { return plan.Files[i].Remote < plan.Files[j].Remote })
	return plan, nil
}

func (e *Engine) RunSync(p SyncPlan) EnqueueResult {
	list := make([]Transfer, 0, len(p.Files))
	for _, f := range p.Files {
		list = append(list, Transfer{Remote: f.Remote, Local: f.Local})
	}
	return e.EnqueueExact(p.ServerID, p.Dir, list, "sync "+path.Base(p.Remote), false, false)
}

var _ = context.Background
