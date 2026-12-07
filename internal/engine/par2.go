package engine

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Checking and repairing a downloaded .nzb release with its .par2 files (par2cmdline-turbo, like SABnzbd):
//
//  1. the recovery volumes wait in the queue "in reserve" (StSpare) – nothing of them is downloaded yet;
//  2. when the rest of the release is downloaded, par2 checks every file block by block;
//  3. all correct → the reserve is dropped (never downloaded), the .par2 files are deleted;
//  4. something damaged or missing → par2 says how many recovery blocks it needs, just enough reserve
//     volumes are downloaded, then par2 repairs – the repaired file keeps its name, an obfuscated file
//     gets its real name back (the .par2 knows it);
//  5. more missing than the release can repair → the release ends with an error saying so.
//
// No unpacking – that is for another program.

// postReadyLocked: the release is downloaded and waits for its check / repair.
func (e *Engine) postReadyLocked(gid string) bool {
	if gid == "" || e.settings.NzbNoRepair || e.post[gid] {
		return false
	}
	var idx *Item
	for _, it := range e.items {
		if it.GroupID != gid || it.Nzb == "" {
			continue
		}
		switch it.Status {
		case StQueued, StRunning, StRetrying, StVerifying, StPaused, StRepairing:
			return false // still downloading (or stopped by the user – waits for them)
		}
		if it.NzbIdx {
			idx = it
		}
	}
	if idx != nil && idx.Status == StError && idx.Par2 == "" {
		// the index .par2 is not on the news servers: every recovery volume carries the same description of
		// the release → the smallest one becomes the index (one already downloaded first)
		var best *Item
		for _, it := range e.items {
			if it.GroupID != gid || nzbOrder(it.Remote) != 2 || (it.Status != StDone && it.Status != StSpare) {
				continue
			}
			if best == nil || (it.Status == StDone) != (best.Status == StDone) && it.Status == StDone ||
				(it.Status == best.Status && it.Size < best.Size) {
				best = it
			}
		}
		if best == nil {
			return false
		}
		idx.NzbIdx, best.NzbIdx = false, true
		logf("%s: the index .par2 is missing – %s takes its place", idx.Group, filepath.Base(best.Local))
		e.dirty = true
		if best.Status == StSpare {
			best.Status = StQueued // downloaded now; the check runs when it is there
			return false
		}
		idx = best
	}
	return idx != nil && idx.Status == StDone && idx.Par2 == ""
}

// markPostLocked: the index goes to "checking" in the same moment the release's last file finishes – never a
// gap in which everything looks done (Clear finished could take the index away under the running check).
func (e *Engine) markPostLocked(gid string) {
	for _, it := range e.items {
		if it.GroupID == gid && it.NzbIdx {
			it.Status, it.Note = StRepairing, T("checking the files with .par2…")
			e.dirty = true
		}
	}
}

func (e *Engine) startPost(gid string) {
	e.mu.Lock()
	if e.post == nil {
		e.post = map[string]bool{}
	}
	if e.post[gid] || e.ctx.Err() != nil {
		e.mu.Unlock()
		return
	}
	e.post[gid] = true
	e.wg.Add(1)
	e.mu.Unlock()
	go func() {
		defer e.wg.Done()
		e.postNZB(gid)
		e.mu.Lock()
		delete(e.post, gid)
		e.mu.Unlock()
	}()
}

var (
	par2Need     = regexp.MustCompile(`You need (\d+) more recovery blocks`)
	par2Match    = regexp.MustCompile(`File: "([^"]+)" - is a match for "([^"]+)"`)
	par2Target   = regexp.MustCompile(`Target: "([^"]+)" - (damaged|missing)`)
	par2Progress = regexp.MustCompile(`^(Loading|Scanning|Verifying|Repairing|Solving|Constructing|Computing|Opening)[^:]*: ([0-9.]+)%`)
	par2Blocks   = regexp.MustCompile(`(?i)\+(\d+)\.par2$`)
)

// par2Args: the index .par2 plus the release's own files (from the queue – never anything else that happens
// to be in the folder) and the backups ("name.1") an interrupted repair may have left of them.
func par2Args(index string, files []string) []string {
	args := []string{"r", "-p", "-B" + filepath.Dir(index), index}
	n := 0
	for _, f := range files {
		for _, p := range []string{f, f + ".1"} {
			if p == index {
				continue
			}
			if _, err := os.Stat(p); err != nil {
				continue
			}
			n += len(p) + 3
			if n > 24000 { // Windows command line limit
				return args
			}
			args = append(args, p)
		}
	}
	return args
}

type par2Result struct {
	exit    int
	need    int               // recovery blocks still missing (exit 2)
	renamed map[string]string // obfuscated name → real name
	fixed   map[string]bool   // real names that were damaged / missing
	tail    string            // the last lines (for an error message)
}

// runPar2: par2 repair, with its progress in the index item's note.
func (e *Engine) runPar2(ctx context.Context, exe, index string, files []string, progress func(string)) (par2Result, error) {
	res := par2Result{renamed: map[string]string{}, fixed: map[string]bool{}}
	cmd := exec.CommandContext(ctx, exe, par2Args(index, files)...)
	hideProc(cmd)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return res, err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return res, err
	}
	var tail []string
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	sc.Split(func(data []byte, atEOF bool) (int, []byte, error) { // lines end with \n, progress with \r
		if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
			return i + 1, data[:i], nil
		}
		if atEOF && len(data) > 0 {
			return len(data), data, nil
		}
		return 0, nil, nil
	})
	last := time.Time{}
	for sc.Scan() {
		ln := strings.TrimSpace(sc.Text())
		if ln == "" {
			continue
		}
		if m := par2Progress.FindStringSubmatch(ln); m != nil {
			if time.Since(last) > 500*time.Millisecond {
				last = time.Now()
				progress(par2Phase(m[1]) + " " + m[2] + " %")
			}
			// a message may follow the progress on the same line ("Scanning: 100.0%File: … is a match …")
			if i := strings.LastIndex(ln, "%"); i >= 0 && i+1 < len(ln) {
				ln = strings.TrimSpace(ln[i+1:])
			} else {
				continue
			}
		}
		if m := par2Match.FindStringSubmatch(ln); m != nil {
			res.renamed[filepath.Base(m[1])] = filepath.Base(m[2]) // par2 prints the paths as given
		}
		if m := par2Target.FindStringSubmatch(ln); m != nil {
			res.fixed[filepath.Base(m[1])] = true
		}
		if m := par2Need.FindStringSubmatch(ln); m != nil {
			res.need, _ = strconv.Atoi(m[1])
		}
		tail = append(tail, ln)
		if len(tail) > 6 {
			tail = tail[1:]
		}
	}
	err = cmd.Wait()
	res.tail = strings.Join(tail, " · ")
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		res.exit = ee.ExitCode()
		err = nil
	}
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	return res, err
}

func par2Phase(p string) string {
	switch p {
	case "Repairing", "Solving", "Constructing", "Computing":
		return T("repairing")
	}
	return T("checking")
}

var testOnPost func(e *Engine)

// postNZB: the check / repair of one downloaded release (see the top of the file). Runs outside the lock.
func (e *Engine) postNZB(gid string) {
	e.mu.Lock()
	var idx *Item
	for _, it := range e.items {
		if it.GroupID == gid && it.NzbIdx {
			idx = it
		}
	}
	if idx == nil {
		e.mu.Unlock()
		return
	}
	if testOnPost != nil {
		e.mu.Unlock()
		testOnPost(e)
		e.mu.Lock()
	}
	idx.Status, idx.Note = StRepairing, T("checking the files with .par2…")
	index, name := idx.Local, idx.Group
	var files []string
	for _, it := range e.items {
		if it.GroupID == gid && it.Nzb != "" {
			files = append(files, it.Local)
		}
	}
	e.dirty = true
	e.mu.Unlock()
	e.emit()

	setNote := func(s string) {
		e.mu.Lock()
		idx.Note = s
		e.mu.Unlock()
		e.emit()
	}
	exe, err := e.par2Path()
	if err != nil {
		e.endPost(idx, "none", Tf("not checked: the .par2 tool is not available (%s)", humanErr(err)), "")
		return
	}
	logf("%s: par2 check / repair", name)
	res, err := e.runPar2(e.ctx, exe, index, files, setNote)
	if err != nil {
		if e.ctx.Err() != nil { // closing the app → runs again on the next start
			e.mu.Lock()
			idx.Status, idx.Note = StDone, ""
			e.dirty = true
			e.mu.Unlock()
			return
		}
		e.endPost(idx, "fail", "", Tf("%s: the .par2 check failed: %s", name, humanErr(err)))
		return
	}
	logf("%s: par2 exit %d, need %d, renamed %d, repaired %d: %s", name, res.exit, res.need, len(res.renamed), len(res.fixed), res.tail)
	switch res.exit {
	case 0:
		e.postDone(idx, res)
	case 2:
		if res.need <= 0 {
			e.endPost(idx, "fail", "", Tf("%s cannot be repaired: %s", name, res.tail))
			return
		}
		e.fetchSpares(idx, res.need)
	default:
		e.endPost(idx, "fail", "", Tf("%s: .par2 repair failed (code %d): %s", name, res.exit, res.tail))
	}
}

// fetchSpares: just enough recovery volumes for "need" blocks go from the reserve into the queue; when they
// are downloaded, the check runs again. Not enough of them → the release cannot be repaired.
func (e *Engine) fetchSpares(idx *Item, need int) {
	e.mu.Lock()
	var spares []*Item
	have := 0
	for _, it := range e.items {
		if it.GroupID == idx.GroupID && it.Status == StSpare {
			spares = append(spares, it)
			have += volBlocks(it.Remote)
		}
	}
	if have < need {
		e.mu.Unlock()
		e.endPost(idx, "fail", "", Tf("%s cannot be repaired: it needs %d more recovery blocks, the release has only %d left", idx.Group, need, have))
		return
	}
	// smallest volumes that cover the need (fewer bytes than taking big ones first)
	sort.SliceStable(spares, func(a, b int) bool { return volBlocks(spares[a].Remote) < volBlocks(spares[b].Remote) })
	got, n := 0, 0
	for _, it := range spares {
		if got >= need {
			break
		}
		got += max(volBlocks(it.Remote), 1)
		it.Status = StQueued
		n++
	}
	idx.Status = StDone
	idx.Note = Tf("%d blocks need repair – downloading %d recovery files", need, n)
	e.saveLocked()
	e.mu.Unlock()
	logf("%s: %d recovery blocks needed → %d recovery files from the reserve", idx.Group, need, n)
	e.kick()
	e.emit()
}

func volBlocks(name string) int {
	if m := par2Blocks.FindStringSubmatch(name); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	return 0
}

// postDone: the release is correct (checked or repaired). The .par2 files are gone (par2 -p), the reserve
// is dropped, renamed files get their real name in the queue too.
func (e *Engine) postDone(idx *Item, res par2Result) {
	e.mu.Lock()
	dir := filepath.Dir(idx.Local)
	var drop []string
	var saved int64
	fixed := 0
	for _, it := range e.items {
		if it.GroupID != idx.GroupID || it.Nzb == "" || it == idx {
			continue
		}
		if nzbOrder(it.Remote) == 2 { // recovery volumes: deleted by par2 / never downloaded
			if it.Status == StSpare {
				saved += it.Size
			}
			drop = append(drop, it.ID)
			continue
		}
		base := filepath.Base(it.Local)
		renamed := false
		if real, ok := res.renamed[base]; ok && real != base {
			// par2 lists a misnamed file as "missing" under its real name – it was found, not repaired
			it.Local = filepath.Join(dir, real)
			it.Note = Tf("renamed to its real name (it was posted as %s)", base)
			renamed = true
		}
		if res.fixed[base] && !renamed {
			fixed++
			it.Note = T("repaired from the .par2 files")
			if it.Status == StError {
				it.Status, it.Error, it.Finished = StDone, "", time.Now()
			}
		}
		if it.Status == StDone {
			it.Missing, it.MissSize, it.Verified = 0, 0, "par2"
		}
	}
	for _, id := range drop {
		e.dropLocked(id)
	}
	msg := T("checked with .par2 – all files are correct")
	if fixed > 0 {
		msg = Tf("checked with .par2 – %d damaged or missing files repaired", fixed)
	}
	if saved > 0 {
		msg += " · " + Tf("%s of recovery files not needed", humanBytes(saved))
	}
	e.mu.Unlock()
	e.endPost(idx, "ok", msg, "")
}

// endPost: the index item carries the outcome; an error also ends the rest of the release (the reserve).
func (e *Engine) endPost(idx *Item, state, note, errMsg string) {
	e.mu.Lock()
	idx.Par2 = state
	idx.Status = StDone
	idx.Note = note
	if errMsg != "" {
		idx.Note = errMsg
		for _, it := range e.items {
			if it.GroupID == idx.GroupID && it.Status == StSpare {
				it.Status, it.Error = StError, errMsg
			}
		}
	}
	if state == "ok" {
		idx.Verified = "par2"
	}
	e.saveLocked()
	e.mu.Unlock()
	if errMsg != "" {
		logf("%s", errMsg)
		e.event("nzb", errMsg)
	} else {
		logf("%s: %s", idx.Group, note)
		if state == "ok" {
			e.event("nzbok", idx.Group+": "+note)
		}
	}
	e.emit()
}
