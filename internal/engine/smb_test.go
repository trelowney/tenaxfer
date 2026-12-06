package engine

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// SMB proti skutečné Sambě: SPOJKA_SMB=host:port, sdílení "data" = SPOJKA_SMB_DIR, uživatel u/heslo.
// (V gorun kontejneru: apt install samba, viz paměť projektu.) Bez proměnné se přeskočí.
func newSMBEnv(t *testing.T) *protoEnv {
	a := os.Getenv("SPOJKA_SMB")
	if a == "" {
		t.Skip("SPOJKA_SMB není nastaveno")
	}
	ev := newEnv(t)
	ev.rdir = os.Getenv("SPOJKA_SMB_DIR")
	sub := "t" + strconv.FormatInt(time.Now().UnixNano(), 36)
	ev.rdir = filepath.Join(ev.rdir, sub)
	os.MkdirAll(ev.rdir, 0o777)
	os.Chmod(ev.rdir, 0o777)
	t.Cleanup(func() { os.RemoveAll(ev.rdir) })
	ev.px = startProxy(t, a)
	ev.sv = Server{Name: "smb", Proto: "smb", Host: "127.0.0.1", Port: ev.px.port(), User: "u"}
	return &protoEnv{env: ev, root: "/data/" + sub}
}

func TestSMBBrowse(t *testing.T) {
	pe := newSMBEnv(t)
	e := pe.engine(settings(1, 1))
	defer e.Close()
	os.MkdirAll(filepath.Join(pe.rdir, "a", "b"), 0o777)
	os.WriteFile(filepath.Join(pe.rdir, "a", "x.txt"), []byte("ahoj"), 0o666)
	for _, d := range []string{"a", "a/b", "a/x.txt"} { // umask: Samba píše jako jiný uživatel
		os.Chmod(filepath.Join(pe.rdir, d), 0o777)
	}
	l, err := e.ListDir(pe.sv.ID, "/")
	if err != nil || len(l) == 0 {
		t.Fatalf("sdílení: %+v %v", l, err)
	}
	l, err = e.ListDir(pe.sv.ID, pe.rp("a"))
	if err != nil {
		t.Fatal(err)
	}
	if len(l) != 2 || !l[0].IsDir || l[0].Name != "b" || l[1].Name != "x.txt" || l[1].Size != 4 {
		t.Fatalf("výpis: %+v", l)
	}
	if err := e.Mkdir(pe.sv.ID, pe.rp("a/nova")); err != nil {
		t.Fatal(err)
	}
	if err := e.Rename(pe.sv.ID, pe.rp("a/x.txt"), pe.rp("a/y.txt")); err != nil {
		t.Fatal(err)
	}
	if err := e.Rename(pe.sv.ID, pe.rp("a/y.txt"), pe.rp("a/b")); err == nil {
		t.Fatal("přejmenování na existující jméno mělo selhat")
	}
	if err := e.Delete(pe.sv.ID, []string{pe.rp("a/b"), pe.rp("a/y.txt")}); err != nil {
		t.Fatal(err)
	}
	l, _ = e.ListDir(pe.sv.ID, pe.rp("a"))
	if len(l) != 1 || l[0].Name != "nova" {
		t.Fatalf("po změnách: %+v", l)
	}
	if n, ok := e.FreeSpace(pe.sv.ID, pe.rp("a")); !ok || n <= 0 {
		t.Fatalf("volné místo: %d %v", n, ok)
	}
	pw := "spatne"
	bad := pe.sv
	bad.ID = ""
	bad, _ = e.SaveServer(bad, &pw)
	if _, err := e.ListDir(bad.ID, "/"); err == nil || !IsFatal(err) {
		t.Fatalf("špatné heslo: %v", err)
	}
}

func TestSMBDownloadChaos(t *testing.T) {
	pe := newSMBEnv(t)
	data := randFile(t, filepath.Join(pe.rdir, "film.mkv"), 48<<20)
	e := pe.engine(settings(4, 1))
	defer e.Close()
	pe.px.rate.Store(12 << 20)
	if _, err := e.EnqueueDownload(pe.sv.ID, []string{pe.rp("film.mkv")}, pe.ldir, false); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	go chaos(pe.px, stop)
	waitDone(t, e, 120*time.Second)
	close(stop)
	checkFile(t, filepath.Join(pe.ldir, "film.mkv"), data)
	v := item(e, 0)
	if v.Attempts == 0 || v.Verified != "sample" {
		t.Fatalf("navázání %d, verified %q", v.Attempts, v.Verified)
	}
	t.Logf("navázání %d, ze serveru prošlo %d MB (soubor 48 MB)", v.Attempts, pe.px.fromSrv.Load()>>20)
}

func TestSMBUploadChaos(t *testing.T) {
	pe := newSMBEnv(t)
	src := filepath.Join(pe.ldir, "zaloha.bin")
	data := randFile(t, src, 40<<20)
	e := pe.engine(settings(4, 1))
	defer e.Close()
	pe.px.rate.Store(12 << 20)
	if _, err := e.EnqueueUpload(pe.sv.ID, []string{src}, pe.rp("up")); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	go chaos(pe.px, stop)
	waitDone(t, e, 120*time.Second)
	close(stop)
	checkFile(t, filepath.Join(pe.rdir, "up", "zaloha.bin"), data)
	if item(e, 0).Attempts == 0 {
		t.Fatal("chaos nic nezpůsobil")
	}
}
