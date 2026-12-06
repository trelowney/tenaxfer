package engine

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// An update from Spojka (≤ v0.4.1): a half-downloaded file left as ".spojka-part" is continued,
// not downloaded again, and no partial file of either name is left behind.
func TestLegacyPartDownloadContinues(t *testing.T) {
	ev := newEnv(t)
	data := randFile(t, filepath.Join(ev.rdir, "b.bin"), 32<<20)
	e := ev.engine(settings(4, 1))
	ev.px.rate.Store(6 << 20)
	e.EnqueueDownload(ev.sv.ID, []string{ev.rp("b.bin")}, ev.ldir, false)
	waitFor(t, 30*time.Second, "half", func() bool { return item(e, 0).Done > 16<<20 })
	e.Close()
	part := filepath.Join(ev.ldir, "b.bin")
	if err := os.Rename(part+partExt, part+legacyPartExt); err != nil { // as the old version left it
		t.Fatal(err)
	}
	ev.px.fromSrv.Store(0)

	e2 := ev.engine(settings(4, 1))
	defer e2.Close()
	waitDone(t, e2, 60*time.Second)
	checkFile(t, part, data)
	if got := ev.px.fromSrv.Load(); got > 24<<20 {
		t.Fatalf("after the update downloaded %d MB – the old partial file was not continued", got>>20)
	}
	for _, ext := range []string{partExt, legacyPartExt} {
		if _, err := os.Stat(part + ext); err == nil {
			t.Fatalf("%s left behind", ext)
		}
	}
}

// The same for an upload: the partial file on the server is ".spojka-part".
func TestLegacyPartUploadContinues(t *testing.T) {
	ev := newEnv(t)
	src := filepath.Join(ev.ldir, "backup.bin")
	data := randFile(t, src, 32<<20)
	e := ev.engine(settings(1, 1)) // one segment: SFTP uploads resume from what is confirmed
	ev.px.rate.Store(6 << 20)
	if _, err := e.EnqueueUpload(ev.sv.ID, []string{src}, ev.rp("up")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 30*time.Second, "half", func() bool { return item(e, 0).Done > 16<<20 })
	e.Close()
	remote := filepath.Join(ev.rdir, "up", "backup.bin")
	if err := os.Rename(remote+partExt, remote+legacyPartExt); err != nil {
		t.Fatal(err)
	}
	ev.px.toSrv.Store(0)

	e2 := ev.engine(settings(1, 1))
	defer e2.Close()
	waitDone(t, e2, 60*time.Second)
	checkFile(t, remote, data)
	if got := ev.px.toSrv.Load(); got > 24<<20 {
		t.Fatalf("after the update uploaded %d MB – the old partial file was not continued", got>>20)
	}
	for _, ext := range []string{partExt, legacyPartExt} {
		if _, err := os.Stat(remote + ext); err == nil {
			t.Fatalf("%s left on the server", ext)
		}
	}
}
