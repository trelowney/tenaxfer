package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Against the real MEGA (env MEGA_EMAIL / MEGA_PASS, else skipped); only inside /tenaxfer-test/<run>.
func TestMEGALive(t *testing.T) {
	email, pass := os.Getenv("MEGA_EMAIL"), os.Getenv("MEGA_PASS")
	if email == "" || pass == "" {
		t.Skip("no MEGA account in env")
	}
	ev := newEnv(t)
	pe := &protoEnv{env: ev, root: "/tenaxfer-test", secret: pass}
	pe.sv = Server{Name: "mega", Proto: "mega", User: email}
	e := pe.engine(settings(4, 1))
	defer e.Close()
	run := fmt.Sprintf("/tenaxfer-test/run-%d", time.Now().UnixNano())
	if err := e.Mkdir(pe.sv.ID, "/tenaxfer-test"); err != nil && !strings.Contains(err.Error(), "exist") {
		t.Fatal(err)
	}
	defer e.Delete(pe.sv.ID, []string{run})
	big := filepath.Join(ev.ldir, "velký soubor+%.bin")
	data := randFile(t, big, 9<<20+12345)
	small := filepath.Join(ev.ldir, "malý.txt")
	sd := randFile(t, small, 1000)
	empty := filepath.Join(ev.ldir, "prázdný")
	randFile(t, empty, 0)
	if _, err := e.EnqueueUpload(pe.sv.ID, []string{big, small, empty}, run+"/up dir"); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e, 300*time.Second)
	for _, v := range e.Snapshot() {
		if v.Status != StDone || (v.Size > 0 && v.Verified != "mac") {
			t.Fatalf("upload %s: %s verified=%q %s", v.Name, v.Status, v.Verified, v.Error)
		}
	}
	e.ClearDone()
	// uploading the same file again replaces it (MEGA would otherwise keep two of the same name)
	if _, err := e.EnqueueUpload(pe.sv.ID, []string{small}, run+"/up dir"); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e, 120*time.Second)
	e.ClearDone()
	if err := e.Mkdir(pe.sv.ID, run+"/up dir/empty"); err != nil {
		t.Fatal(err)
	}
	if err := e.Rename(pe.sv.ID, run+"/up dir", run+"/moved"); err != nil {
		t.Fatal(err)
	}
	l, err := e.ListDir(pe.sv.ID, run+"/moved")
	if err != nil || len(l) != 4 {
		t.Fatalf("list after rename: %d entries %v", len(l), err)
	}
	out := filepath.Join(ev.ldir, "back")
	if _, err := e.EnqueueDownload(pe.sv.ID, []string{run + "/moved/velký soubor+%.bin", run + "/moved/malý.txt"}, out, false); err != nil {
		t.Fatal(err)
	}
	waitDone(t, e, 300*time.Second)
	checkFile(t, filepath.Join(out, "velký soubor+%.bin"), data)
	checkFile(t, filepath.Join(out, "malý.txt"), sd)
	for _, v := range e.Snapshot() {
		if v.Verified != "mac" {
			t.Fatalf("download %s verified=%q %s", v.Name, v.Verified, v.Error)
		}
	}
	if err := e.Delete(pe.sv.ID, []string{run}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ListDir(pe.sv.ID, run); err == nil {
		t.Fatal("the run folder is still there")
	}
}
