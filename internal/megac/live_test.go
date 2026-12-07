package megac

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"io"
	mrand "math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// Against the real MEGA (env MEGA_EMAIL / MEGA_PASS, else skipped); only inside /tenaxfer-test.
func TestLiveMAC(t *testing.T) {
	email, pass := os.Getenv("MEGA_EMAIL"), os.Getenv("MEGA_PASS")
	if email == "" || pass == "" {
		t.Skip("no MEGA account in env")
	}
	m := New().SetLogger(nil)
	defer m.Close()
	if err := m.Login(email, pass); err != nil {
		t.Fatal("login failed") // never the error text: it could contain the e-mail
	}
	root := m.FS.GetRoot()
	var dir *Node
	kids, _ := m.FS.GetChildren(root)
	for _, k := range kids {
		if k.GetName() == "tenaxfer-test" && k.IsDir() {
			dir = k
		}
	}
	if dir == nil {
		var err error
		if dir, err = m.CreateDir("tenaxfer-test", root); err != nil {
			t.Fatal(err)
		}
	}
	for _, size := range []int{1, 15, 16, 131072 + 7, 3<<20 + 12345} {
		data := make([]byte, size)
		rand.Read(data)
		p := filepath.Join(t.TempDir(), "f.bin")
		os.WriteFile(p, data, 0o644)
		n, err := m.UploadFile(p, dir, fmt.Sprintf("mac-%d.bin", size), nil)
		if err != nil {
			t.Fatalf("upload %d: %v", size, err)
		}
		got, err := n.FileMAC(bytes.NewReader(data), int64(size))
		if err != nil || !SameMAC(got, n.MetaMAC()) {
			t.Fatalf("size %d: local MAC %x, MEGA %x (%v)", size, got, n.MetaMAC(), err)
		}
		bad := append([]byte(nil), data...)
		bad[size/2] ^= 1
		if g, _ := n.FileMAC(bytes.NewReader(bad), int64(size)); SameMAC(g, n.MetaMAC()) {
			t.Fatalf("size %d: a changed byte gives the same MAC", size)
		}
		d, err := m.NewDownload(n)
		if err != nil {
			t.Fatal(err)
		}
		if d.Size() != int64(size) {
			t.Fatalf("download size %d, want %d", d.Size(), size)
		}
		for i := 0; i < 4; i++ {
			off := int64(mrand.IntN(size))
			end := min(int64(size), off+1+int64(mrand.IntN(200000)))
			resp, err := http.Get(fmt.Sprintf("%s/%d-%d", d.URL(), off, end-1))
			if err != nil {
				t.Fatal(err)
			}
			enc, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			s, err := d.Decrypter(off)
			if err != nil {
				t.Fatal(err)
			}
			s.XORKeyStream(enc, enc)
			if !bytes.Equal(enc, data[off:end]) {
				t.Fatalf("size %d: range %d-%d decrypts wrong", size, off, end)
			}
		}
		if err := m.Delete(n, true); err != nil {
			t.Fatal(err)
		}
		t.Logf("size %d: MAC and 4 random ranges OK", size)
	}
}
