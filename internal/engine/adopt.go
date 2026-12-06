package engine

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Navázání na soubor, který už v cíli existuje (stažený dřív, rozstažený jiným programem,
// nebo stažený z poloviny před smazáním z fronty):
//   - stejná velikost → převzít celý a ověřit (hash; když ho server neumí, vzorky dat)
//   - menší → porovnat konec (64 kB) se serverem; sedí → navázat od jeho konce, jinak znovu
//   - větší / prázdný / jiný obsah → přenést znovu (starý soubor se nahradí až po dokončení)

const sampleLen = 64 << 10

// sampleOffsets: kde porovnávat. full = začátek, střed i konec; jinak jen konec.
func sampleOffsets(n int64, full bool) []int64 {
	if n <= 0 {
		return nil
	}
	l := min(int64(sampleLen), n)
	if !full {
		return []int64{n - l}
	}
	offs := []int64{0}
	if n > 2*l {
		offs = append(offs, n/2-l/2)
	}
	if n > l {
		offs = append(offs, n-l)
	}
	return offs
}

func readAtFull(r io.ReaderAt, off, n int64) ([]byte, error) {
	b := make([]byte, n)
	m, err := r.ReadAt(b, off)
	if int64(m) == n {
		return b, nil
	}
	if err == nil {
		err = io.ErrUnexpectedEOF
	}
	return nil, err
}

// samplesMatch: porovná úseky lokálního a vzdáleného souboru v rozsahu [0, n).
func (e *Engine) samplesMatch(ctx context.Context, srv Server, local, remote string, n int64, full bool) (bool, error) {
	return e.samplesMatchX(ctx, srv, local, remote, n, full, false)
}

// samplesMatchX: extra = vlastní spojení mimo strop přenosů (při kontrole po přenosu).
func (e *Engine) samplesMatchX(ctx context.Context, srv Server, local, remote string, n int64, full, extra bool) (bool, error) {
	lf, err := os.Open(local)
	if err != nil {
		return false, nil
	}
	defer lf.Close()
	offs := sampleOffsets(n, full)
	l := min(int64(sampleLen), n)
	var lb [][]byte
	for _, o := range offs {
		b, err := readAtFull(lf, o, l)
		if err != nil {
			return false, nil
		}
		lb = append(lb, b)
	}
	same := true
	err = e.withConnX(ctx, srv, 0, extra, func(c *Conn) error {
		rf, err := c.SFTP.Open(remote)
		if err != nil {
			return err
		}
		defer rf.Close()
		for i, o := range offs {
			b, err := readAtFull(rf, o, l)
			if err != nil {
				return err
			}
			if !bytes.Equal(b, lb[i]) {
				same = false
				return nil
			}
		}
		return nil
	})
	return same, err
}

func (e *Engine) noteLocked(it *Item, note string) {
	it.Note = note
	it.Existing = false
	e.dirty = true
}

// adoptDownload: lokální cíl existuje → převzít ho jako hotovou část.
func (e *Engine) adoptDownload(ctx context.Context, it *Item, srv Server, size, mtime int64) error {
	fi, err := os.Stat(it.Local)
	if err != nil || !fi.Mode().IsRegular() {
		e.mu.Lock()
		it.Existing = false
		e.mu.Unlock()
		return nil
	}
	ls := fi.Size()
	if ls == 0 {
		e.mu.Lock()
		it.Existing = false
		e.mu.Unlock()
		return nil
	}
	if ls > size {
		return e.mismatchDownload(it, "soubor v počítači je větší než na serveru")
	}
	whole := ls == size
	verify := e.Settings().Verify
	// celý soubor + kontrola hashem zapnutá → vzorky netřeba, rozhodne hash
	if !(whole && verify) {
		ok, err := e.samplesMatch(ctx, srv, it.Local, it.Remote, ls, whole)
		if err != nil {
			return err // síť → navazování jako u přenosu
		}
		if !ok {
			return e.mismatchDownload(it, "soubor v počítači se liší od serveru")
		}
	}
	if err := os.Rename(it.Local, it.TempLocal()); err != nil {
		return fatal(fmt.Errorf("existující soubor nejde převzít: %w", err))
	}
	e.mu.Lock()
	it.Size, it.Mtime = size, mtime
	it.Segments = []Segment{{Start: 0, End: size, Done: ls}}
	it.Adopted = ls
	if whole {
		it.Note = "už je stažený – ověřuji"
		if !verify {
			it.Verified = "sample"
		}
	} else {
		it.Note = fmt.Sprintf("navazuji na rozstažený soubor (%s z %s)", humanBytes(ls), humanBytes(size))
	}
	e.dirty = true
	e.mu.Unlock()
	logf("%s: převzat existující soubor %s (%d/%d B)", it.Remote, it.Local, ls, size)
	return nil
}

// adoptUpload: na serveru už soubor je → převzít ho (přejmenovat na .spojka-part) a navázat/ověřit.
func (e *Engine) adoptUpload(ctx context.Context, it *Item, srv Server, size, mtime int64) error {
	var rs int64 = -1
	err := e.withConn(ctx, srv, func(c *Conn) error {
		fi, err := c.SFTP.Stat(it.Remote)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if fi.Mode().IsRegular() {
			rs = fi.Size()
		}
		return nil
	})
	if err != nil {
		return err
	}
	if rs <= 0 || rs > size {
		e.mu.Lock()
		if rs > size {
			e.noteLocked(it, "soubor na serveru je větší – nahrávám znovu")
		} else {
			it.Existing = false
		}
		e.mu.Unlock()
		return nil
	}
	whole := rs == size
	verify := e.Settings().Verify
	if !(whole && verify) {
		ok, err := e.samplesMatch(ctx, srv, it.Local, it.Remote, rs, whole)
		if err != nil {
			return err
		}
		if !ok {
			e.mu.Lock()
			e.noteLocked(it, "soubor na serveru se liší – nahrávám znovu")
			e.mu.Unlock()
			return nil
		}
	}
	err = e.withConn(ctx, srv, func(c *Conn) error {
		c.SFTP.Remove(it.TempRemote())
		if err := c.SFTP.PosixRename(it.Remote, it.TempRemote()); err != nil {
			return c.SFTP.Rename(it.Remote, it.TempRemote())
		}
		return nil
	})
	if err != nil {
		return err
	}
	e.mu.Lock()
	it.Size, it.Mtime = size, mtime
	it.Segments = []Segment{{Start: 0, End: size, Done: rs}}
	it.Adopted = rs
	if whole {
		it.Note = "na serveru už je – ověřuji"
		if !verify {
			it.Verified = "sample"
		}
	} else {
		it.Note = fmt.Sprintf("navazuji na rozpracovaný soubor na serveru (%s z %s)", humanBytes(rs), humanBytes(size))
	}
	e.dirty = true
	e.mu.Unlock()
	logf("%s: převzat existující soubor na serveru (%d/%d B)", it.Remote, rs, size)
	return nil
}

// restoreAdopted: položka s převzatým souborem se vyřazuje z fronty → vrátit soubor
// pod původní jméno (uživatel o něj nesmí přijít), jinak smazat rozdělaný .spojka-part.
func (e *Engine) restoreAdopted(it *Item) bool {
	if !it.Existing || it.Adopted <= 0 {
		return false
	}
	if it.Dir == Download {
		if _, err := os.Stat(it.Local); err == nil {
			return false // původní jméno mezitím obsadil jiný soubor → .spojka-part je jen náš rozdělaný
		}
		// Windows (antivir, indexování) drží čerstvě zapsaný soubor ještě chvíli otevřený → zkoušet znovu
		var err error
		for i := 0; i < 50; i++ {
			if err = os.Rename(it.TempLocal(), it.Local); err == nil {
				// .spojka-part je předalokovaný na plnou velikost → zkrátit na souvisle stažený začátek
				os.Truncate(it.Local, prefixDone(it.Segments))
				return true
			}
			if os.IsNotExist(err) {
				return true
			}
			time.Sleep(100 * time.Millisecond)
		}
		// nikdy nemazat data, která tam uživatel měl – nechat jako .spojka-part
		logf("%s: převzatý soubor nejde vrátit pod původní jméno, nechávám %s: %v", it.Remote, it.TempLocal(), err)
		return true
	}
	srv, ok := e.server(it.ServerID)
	if !ok {
		return false
	}
	keep := prefixDone(it.Segments)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		e.withConnT(ctx, srv, 15*time.Second, func(c *Conn) error {
			if _, err := c.SFTP.Stat(it.Remote); err == nil {
				return c.SFTP.Remove(it.TempRemote())
			}
			c.SFTP.Truncate(it.TempRemote(), keep)
			if err := c.SFTP.PosixRename(it.TempRemote(), it.Remote); err != nil {
				return c.SFTP.Rename(it.TempRemote(), it.Remote)
			}
			return nil
		})
	}()
	return true
}

// prefixDone: kolik bajtů od začátku souboru je souvisle hotových.
func prefixDone(segs []Segment) int64 {
	s := append([]Segment(nil), segs...)
	sort.Slice(s, func(i, j int) bool { return s[i].Start < s[j].Start })
	var end int64
	for _, g := range s {
		if g.Start > end {
			break
		}
		end = max(end, g.Start+g.Done)
	}
	return end
}

// mismatchDownload: existující soubor (ještě pod svým jménem) nejde navázat. Podle nastavení
// ho přepsat (stáhnout znovu, nahradit až po dokončení), nechat (chyba), nebo stáhnout vedle.
func (e *Engine) mismatchDownload(it *Item, why string) error {
	mode := e.Settings().Mismatch
	e.mu.Lock()
	defer e.mu.Unlock()
	it.Existing = false
	e.dirty = true
	switch mode {
	case "keep":
		return fatal(fmt.Errorf("%s – nechávám ho, jak je (Nastavení → Přenosy; nebo „Přenést znovu“)", why))
	case "rename":
		it.Local = e.freeLocalLocked(it)
		it.Note = fmt.Sprintf("%s – původní nechávám, stahuji jako %s", why, filepath.Base(it.Local))
	default:
		it.Note = why + " – stahuji znovu (po dokončení nahradí původní)"
	}
	return nil
}

// freeLocalLocked: „název (1).ext“, který neexistuje a nedrží ho jiná položka.
func (e *Engine) freeLocalLocked(it *Item) string {
	claimed := e.claimedLocked(Download)
	return uniqueName(filepath.Dir(it.Local), filepath.Base(it.Local), func(p string) bool {
		if o := claimed[p]; o != nil && o != it {
			return true
		}
		_, err := os.Stat(p)
		_, err2 := os.Stat(p + ".spojka-part")
		return err == nil || err2 == nil
	}, filepath.Join)
}

// restoreOriginalLocked: převzatý soubor (teď .spojka-part) vrátit pod původní jméno přesně tak,
// jak ho uživatel měl (prvních Adopted bajtů). true = podařilo se.
func (e *Engine) restoreOriginalLocked(it *Item) bool {
	if it.Dir != Download || it.Adopted <= 0 {
		return false
	}
	if _, err := os.Stat(it.Local); err == nil {
		return false
	}
	if os.Rename(it.TempLocal(), it.Local) != nil {
		return false
	}
	os.Truncate(it.Local, it.Adopted)
	return true
}
