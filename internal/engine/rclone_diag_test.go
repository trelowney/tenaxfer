package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// TEMPORARY: how rclone serve sftp answers paths on this OS.
func TestDiagRclonePaths(t *testing.T) {
	needRclone(t)
	cloud := filepath.Join(t.TempDir(), "cloud")
	os.MkdirAll(filepath.Join(cloud, "in", "sub dir"), 0o755)
	os.WriteFile(filepath.Join(cloud, "in", "a.txt"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(cloud, "in", "big file.bin"), []byte("x"), 0o644)
	for _, typ := range []string{"alias", "memory"} {
		sec := NewMemSecrets()
		b, _ := json.Marshal(map[string]string{"type": typ, "remote": cloud})
		sec.Set("diag"+typ, string(b))
		data := t.TempDir()
		rs, err := rcloneAcquire(context.Background(), Server{ID: "diag" + typ, Backend: typ}, sec, data)
		if err != nil {
			t.Fatal(err)
		}
		cl, err := ssh.Dial("tcp", "127.0.0.1:"+strconv.Itoa(rs.port), &ssh.ClientConfig{User: "tenaxfer", Auth: []ssh.AuthMethod{ssh.Password(rs.pass)}, HostKeyCallback: ssh.FixedHostKey(rs.hostKey)})
		if err != nil {
			t.Fatal(err)
		}
		sf, _ := sftp.NewClient(cl)
		wd, err := sf.Getwd()
		fmt.Printf("DIAG %s getwd %q %v\n", typ, wd, err)
		if typ == "memory" {
			fmt.Printf("DIAG memory mkdir /up dir: %v\n", sf.MkdirAll("/up dir"))
			f, err := sf.Create("/up dir/x.txt")
			fmt.Printf("DIAG memory create: %v\n", err)
			if f != nil {
				f.Write([]byte("hi"))
				fmt.Printf("DIAG memory close: %v\n", f.Close())
			}
		}
		for _, p := range []string{"/", "/in", "in", "/in/a.txt", "/in/big file.bin", "/in/sub dir", "/up dir", "/up dir/x.txt", "up dir/x.txt"} {
			fi, err := sf.Stat(p)
			n := ""
			if fi != nil {
				n = fi.Name()
			}
			l, lerr := sf.ReadDir(p)
			names := []string{}
			for _, x := range l {
				names = append(names, x.Name())
			}
			rp, rerr := sf.RealPath(p)
			fmt.Printf("DIAG %s %-18q stat=%q %v | readdir=%v %v | realpath=%q %v\n", typ, p, n, err, names, lerr, rp, rerr)
		}
		sf.Close()
		cl.Close()
		rs.release()
		rcloneStopDir(data)
	}
}
