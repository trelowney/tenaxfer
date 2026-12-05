package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// dataUsedLocked-free: kolik dat se v aktuálním období už přeneslo (podle nastavení limitu).
func (e *Engine) dataUsed(s Settings) int64 {
	now := time.Now()
	from := now.Format("2006-01-02")
	if s.DataLimitPeriod == "month" {
		from = now.Format("2006-01") + "-01"
	}
	e.usage.mu.Lock()
	defer e.usage.mu.Unlock()
	return e.usage.sum(s.DataLimitIface, from, now.Format("2006-01-02"))
}

// precheck: vejde se to na disk (stahování) a do datového limitu? "" = v pořádku.
func (e *Engine) precheck(dir Direction, localDir string, need int64) string {
	if need <= 0 {
		return ""
	}
	s := e.Settings()
	// co ve frontě ještě zbývá přenést (a u stahování ještě nemá místo na disku)
	var queued, queuedDisk int64
	vol := strings.ToLower(filepath.VolumeName(localDir))
	e.mu.Lock()
	for _, it := range e.items {
		if it.Status == StDone || it.Status == StError {
			continue
		}
		left := max(0, it.Size-it.DoneBytes())
		queued += left
		if dir == Download && it.Dir == Download && it.Segments == nil && strings.ToLower(filepath.VolumeName(it.Local)) == vol {
			queuedDisk += it.Size // ještě nepředalokované
		}
	}
	e.mu.Unlock()
	var warns []string
	if dir == Download && localDir != "" {
		d := localDir
		for i := 0; i < 64; i++ { // cílová složka ještě nemusí existovat → nejbližší existující nadřazená
			if _, err := os.Stat(d); err == nil || filepath.Dir(d) == d {
				break
			}
			d = filepath.Dir(d)
		}
		if free, ok := diskFree(d); ok {
			const reserve = 256 << 20
			if need+queuedDisk+reserve > free {
				w := fmt.Sprintf("Na disku je volných %s, ale stáhnout je potřeba %s", humanBytes(free), humanBytes(need))
				if queuedDisk > 0 {
					w += fmt.Sprintf(" (a fronta ještě %s)", humanBytes(queuedDisk))
				}
				warns = append(warns, w+".")
			}
		}
	}
	if s.DataLimitMB > 0 {
		limit := int64(s.DataLimitMB) << 20
		left := limit - e.dataUsed(s)
		if need+queued > left {
			per := map[bool]string{true: "měsíc", false: "den"}[s.DataLimitPeriod == "month"]
			warns = append(warns, fmt.Sprintf("Překročí se datový limit (%s za %s): zbývá %s, tohle je %s%s.",
				humanBytes(limit), per, humanBytes(max(0, left)), humanBytes(need),
				map[bool]string{true: fmt.Sprintf(" a ve frontě je ještě %s", humanBytes(queued)), false: ""}[queued > 0]))
		}
	}
	return strings.Join(warns, "\n")
}

// StartNow: „Spustit hned“ – na začátek fronty a spustit i nad limit souborů naráz.
func (e *Engine) StartNow(ids []string) {
	e.Move(ids, "top")
	e.mu.Lock()
	for _, id := range ids {
		if it := e.byID[id]; it != nil && e.running[id] == nil {
			if it.Status == StPaused || it.Status == StError {
				it.Status, it.Error = StQueued, ""
			}
			if it.Status == StQueued {
				it.Now = true
			}
		}
	}
	e.saveLocked()
	e.mu.Unlock()
	e.kick()
}

// Redo: „Přenést znovu“ – hotovou (nebo chybnou) položku přenést celou znovu od nuly.
func (e *Engine) Redo(ids []string) {
	e.mu.Lock()
	for _, id := range ids {
		it := e.byID[id]
		if it == nil || e.running[id] != nil || (it.Status != StDone && it.Status != StError) {
			continue
		}
		it.Status, it.Error, it.Note = StQueued, "", ""
		it.Segments, it.Verified, it.Hash = nil, "", ""
		it.Attempts, it.Restarts, it.Outages, it.DownMs = 0, 0, 0, 0
		it.Existing, it.Adopted = false, 0
		it.Finished = time.Time{}
	}
	e.saveLocked()
	e.mu.Unlock()
	e.kick()
	e.emit()
}
