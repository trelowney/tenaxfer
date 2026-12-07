package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Info on a folder on the server: everything inside counted, the walk stops when cancelled (window closed).
func TestDirSize(t *testing.T) {
	ev := newEnv(t)
	var want int64
	for i, d := range []string{"a", "a/b", "a/b/c", "d"} {
		os.MkdirAll(filepath.Join(ev.rdir, "top", d), 0o755)
		for j := 0; j < 3; j++ {
			n := 1000*(i+1) + j
			randFile(t, filepath.Join(ev.rdir, "top", d, string(rune('x'+j))), n)
			want += int64(n)
		}
	}
	e := ev.engine(settings(1, 1))
	defer e.Close()
	var reports int
	pr, err := e.DirSize(context.Background(), ev.sv.ID, ev.rp("top"), func(DirSizeProgress) { reports++ })
	if err != nil || !pr.Done || pr.Bytes != want || pr.Files != 12 || pr.Dirs != 4 {
		t.Fatalf("got %+v %v, want %d B, 12 files, 4 folders", pr, err, want)
	}
	if _, err := e.DirSize(context.Background(), ev.sv.ID, ev.rp("missing"), nil); err == nil {
		t.Fatal("a missing folder must fail")
	}
	// cancelled: stops, not done
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if pr, err := e.DirSize(ctx, ev.sv.ID, ev.rp("top"), nil); err == nil || pr.Done {
		t.Fatalf("cancelled walk: %+v %v", pr, err)
	}
	// local walk, and cancel in the middle (readDir slowed down)
	ctx, cancel = context.WithCancel(context.Background())
	n := 0
	_, err = WalkSize(ctx, filepath.Join(ev.rdir, "top"), func(d, n string) string { return filepath.Join(d, n) }, func(d string) ([]os.FileInfo, error) {
		n++
		if n == 2 {
			cancel()
		}
		time.Sleep(10 * time.Millisecond)
		l, _ := os.ReadDir(d)
		var out []os.FileInfo
		for _, x := range l {
			fi, _ := x.Info()
			out = append(out, fi)
		}
		return out, nil
	}, nil)
	if err == nil || n > 2 {
		t.Fatalf("cancel did not stop the walk: %v after %d listings", err, n)
	}
}
