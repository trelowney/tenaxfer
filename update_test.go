package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsNewer(t *testing.T) {
	for _, c := range []struct {
		latest, cur string
		want        bool
	}{
		{"v0.6.1", "v0.6.0", true},
		{"v0.10.0", "v0.9.9", true}, // numeric, not text comparison
		{"v1.0.0", "v0.99.99", true},
		{"v0.6.0", "v0.6.0", false},
		{"v0.5.9", "v0.6.0", false},
		{"v0.6.1", "dev", false},         // a dev build never updates itself
		{"v0.6.1", "dev-1a2b3c4", false}, // CI builds of main
		{"v0.6.1", "v0.6.0-rc1", false},  // test releases
		{"v0.6.1-rc1", "v0.6.0", false},  // a test release is never offered
		{"garbage", "v0.6.0", false},
	} {
		if got := isNewer(c.latest, c.cur); got != c.want {
			t.Errorf("isNewer(%q, %q) = %v", c.latest, c.cur, got)
		}
	}
}

func serve(t *testing.T, body []byte) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(body) }))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestDownloadVerifies(t *testing.T) {
	body := []byte(strings.Repeat("new version ", 100000))
	sum := sha256.Sum256(body)
	good := hex.EncodeToString(sum[:])
	url := serve(t, body)
	dst := filepath.Join(t.TempDir(), "Tenaxfer.exe.new")
	var last int64
	if err := download(context.Background(), updateAsset{URL: url, SHA256: good, Size: int64(len(body))}, dst, func(d, _ int64) { last = d }); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dst); string(got) != string(body) || last != int64(len(body)) {
		t.Fatal("downloaded file or progress differs")
	}
	bad := strings.Repeat("0", 64)
	for name, as := range map[string]updateAsset{
		"wrong checksum": {URL: url, SHA256: bad, Size: int64(len(body))},
		"too short":      {URL: url, SHA256: good, Size: int64(len(body)) + 1},
		"too long":       {URL: url, SHA256: good, Size: int64(len(body)) - 1},
	} {
		if err := download(context.Background(), as, dst, func(int64, int64) {}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestSwapExe(t *testing.T) {
	d := t.TempDir()
	exe, nw := filepath.Join(d, "Tenaxfer.exe"), filepath.Join(d, "Tenaxfer.exe.new")
	os.WriteFile(exe, []byte("old"), 0o755)
	os.WriteFile(exe+".old", []byte("leftover"), 0o755)
	os.WriteFile(nw, []byte("new"), 0o755)
	if err := swapExe(exe, nw); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(exe); string(b) != "new" {
		t.Fatalf("exe = %q", b)
	}
	if b, _ := os.ReadFile(exe + ".old"); string(b) != "old" {
		t.Fatalf("exe.old = %q", b)
	}
	// the new file is missing → the original stays in place
	if err := swapExe(exe, filepath.Join(d, "missing")); err == nil {
		t.Fatal("swap without a new file succeeded")
	}
	if b, _ := os.ReadFile(exe); string(b) != "new" {
		t.Fatalf("after a failed swap exe = %q", b)
	}
}

func TestManifestOnlyFromThisRepo(t *testing.T) {
	mk := func(u string) string {
		return fmt.Sprintf(`{"version":"v9.0.0","notes":"x","exe":{"url":%q,"sha256":"%s","size":10}}`, u, strings.Repeat("a", 64))
	}
	// the built-in address is checked by the asset prefix; a test address (TENAXFER_UPDATE_URL) may point anywhere
	t.Setenv("TENAXFER_UPDATE_URL", serve(t, []byte(mk("https://evil.example/x.exe"))))
	if _, err := fetchManifest(context.Background()); err != nil {
		t.Fatalf("test manifest refused: %v", err)
	}
	ok := &updateManifest{Version: "v9.0.0", Exe: updateAsset{URL: updateAssetPrefix + "v9.0.0/Tenaxfer.exe", SHA256: strings.Repeat("a", 64), Size: 10}}
	if err := validManifest(ok, false); err != nil {
		t.Fatalf("a release of this repository refused: %v", err)
	}
	for _, u := range []string{"https://evil.example/x.exe", "https://github.com/someone/tenaxfer/releases/download/v9.0.0/Tenaxfer.exe", "http://github.com/trelowney/tenaxfer/releases/download/v9.0.0/Tenaxfer.exe"} {
		m := *ok
		m.Exe.URL = u
		if validManifest(&m, false) == nil {
			t.Errorf("binary from %s accepted", u)
		}
	}
	for _, body := range []string{
		`{"version":"dev","exe":{"url":"u","sha256":"` + strings.Repeat("a", 64) + `","size":10}}`,
		`{"version":"v9.0.0","exe":{"url":"u","sha256":"short","size":10}}`,
		`{"version":"v9.0.0","exe":{"url":"u","sha256":"` + strings.Repeat("a", 64) + `","size":0}}`,
		`not json`,
	} {
		t.Setenv("TENAXFER_UPDATE_URL", serve(t, []byte(body)))
		if _, err := fetchManifest(context.Background()); err == nil {
			t.Errorf("accepted %s", body)
		}
	}
}

func TestInstalledUsesAppData(t *testing.T) {
	d := t.TempDir()
	exe := filepath.Join(d, "Tenaxfer.exe")
	if isInstalled(exe) {
		t.Fatal("portable seen as installed")
	}
	os.WriteFile(filepath.Join(d, installedMarker), nil, 0o644)
	if !isInstalled(exe) {
		t.Fatal("installed not recognised")
	}
}
