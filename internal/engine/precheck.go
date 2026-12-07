package engine

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

// dataUsedLocked-free: how much data has been transferred in the current period (per the limit settings).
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

// precheck: does it fit on the disk (downloads) and into the data limit? "" = fine.
func (e *Engine) precheck(dir Direction, localDir string, need int64) string {
	if need <= 0 {
		return ""
	}
	s := e.Settings()
	// what is still left to transfer in the queue (and, for downloads, has no disk space reserved yet)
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
			queuedDisk += it.Size // not preallocated yet
		}
	}
	e.mu.Unlock()
	var warns []string
	if dir == Download && localDir != "" {
		d := localDir
		for i := 0; i < 64; i++ { // the destination folder may not exist yet → nearest existing parent
			if _, err := os.Stat(d); err == nil || filepath.Dir(d) == d {
				break
			}
			d = filepath.Dir(d)
		}
		if free, ok := diskFree(d); ok {
			const reserve = 256 << 20
			if need+queuedDisk+reserve > free {
				w := Tf("%s free on the disk, but the download needs %s", humanBytes(free), humanBytes(need))
				if queuedDisk > 0 {
					w += Tf(" (and the queue another %s)", humanBytes(queuedDisk))
				}
				warns = append(warns, w+".")
			}
		}
	}
	if s.DataLimitMB > 0 {
		limit := int64(s.DataLimitMB) << 20
		left := limit - e.dataUsed(s)
		if need+queued > left {
			per := map[bool]string{true: T("month"), false: T("day")}[s.DataLimitPeriod == "month"]
			warns = append(warns, Tf("The data limit will be exceeded (%s per %s): %s left, this is %s%s.",
				humanBytes(limit), per, humanBytes(max(0, left)), humanBytes(need),
				map[bool]string{true: Tf(" and the queue has another %s", humanBytes(queued)), false: ""}[queued > 0]))
		}
	}
	return strings.Join(warns, "\n")
}

// StartNow: "Start now" – to the top of the queue and start even above the files-at-once limit.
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

// Redo: "Transfer again" – transfer a finished (or failed) item again from zero.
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
		it.Arts, it.ArtsDone, it.Missing = nil, 0, 0
		it.Finished = time.Time{}
	}
	e.saveLocked()
	e.mu.Unlock()
	e.kick()
	e.emit()
}
