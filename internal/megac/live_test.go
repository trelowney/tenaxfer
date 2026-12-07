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
	"time"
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

// Own changes are not replayed from the event stream (a late "new file" event used to undo a rename made
// right after the upload), while another session's changes still arrive.
func TestLiveOwnAndForeignEvents(t *testing.T) {
	email, pass := os.Getenv("MEGA_EMAIL"), os.Getenv("MEGA_PASS")
	if email == "" || pass == "" {
		t.Skip("no MEGA account in env")
	}
	login := func() *Mega {
		m := New().SetLogger(nil)
		if err := m.Login(email, pass); err != nil {
			t.Fatal("login failed")
		}
		return m
	}
	a, b := login(), login()
	defer a.Close()
	defer b.Close()
	dirOf := func(m *Mega) *Node {
		kids, _ := m.FS.GetChildren(m.FS.GetRoot())
		for _, k := range kids {
			if k.GetName() == "tenaxfer-test" && k.IsDir() {
				return k
			}
		}
		d, err := m.CreateDir("tenaxfer-test", m.FS.GetRoot())
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	da := dirOf(a)
	src := filepath.Join(t.TempDir(), "x")
	os.WriteFile(src, []byte("hello"), 0o644)
	var nodes []*Node
	for i := range 3 {
		n, err := a.UploadFile(src, da, fmt.Sprintf("ev-%d.part", i), nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.Rename(n, fmt.Sprintf("ev-%d.txt", i)); err != nil {
			t.Fatal(err)
		}
		nodes = append(nodes, n)
	}
	// the events of those changes arrive meanwhile – the name must never flip back, not even for a moment
	for end := time.Now().Add(8 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		for i, n := range nodes {
			if n.GetName() != fmt.Sprintf("ev-%d.txt", i) {
				for _, n := range nodes {
					a.Delete(n, true)
				}
				t.Fatalf("rename undone by a late event: %q", n.GetName())
			}
		}
	}
	// a change by the other session shows up in this one
	db := dirOf(b)
	name := fmt.Sprintf("foreign-%d", time.Now().UnixNano())
	fd, err := b.CreateDir(name, db)
	if err != nil {
		t.Fatal(err)
	}
	seen := false
	for i := 0; i < 60 && !seen; i++ {
		kids, _ := a.FS.GetChildren(da)
		for _, k := range kids {
			seen = seen || k.GetName() == name
		}
		time.Sleep(500 * time.Millisecond)
	}
	b.Delete(fd, true)
	for _, n := range nodes {
		a.Delete(n, true)
	}
	if !seen {
		t.Fatal("the other session's new folder never arrived")
	}
}
