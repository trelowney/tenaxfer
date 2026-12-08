//go:build linux

package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeOAuth: the service's sign-in page and token endpoint. The "user" allows access at once.
func fakeOAuth(t *testing.T) (*httptest.Server, *atomic.Int32) {
	var tokens atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth":
			q := r.URL.Query()
			if q.Get("client_id") != "cid" || q.Get("state") == "" {
				http.Error(w, "bad auth request", 400)
				return
			}
			u, _ := url.Parse(q.Get("redirect_uri"))
			v := u.Query()
			v.Set("code", "the-code")
			v.Set("state", q.Get("state"))
			u.RawQuery = v.Encode()
			http.Redirect(w, r, u.String(), http.StatusFound)
		case "/token":
			r.ParseForm()
			if r.Form.Get("code") != "the-code" {
				http.Error(w, "bad code", 400)
				return
			}
			tokens.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"access_token":"AT-1","token_type":"bearer","refresh_token":"RT-1","expires_in":3600}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &tokens
}

// fakeBrowser: rclone opens the sign-in page with xdg-open – ours "clicks Allow" by following the redirects.
func fakeBrowser(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "opened")
	os.WriteFile(filepath.Join(dir, "xdg-open"), []byte("#!/bin/sh\necho \"$1\" >> "+log+"\n"), 0o755)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		seen := 0
		for {
			select {
			case <-done:
				return
			case <-time.After(50 * time.Millisecond):
			}
			b, _ := os.ReadFile(log)
			l := strings.Fields(string(b))
			for ; seen < len(l); seen++ {
				if resp, err := http.Get(l[seen]); err == nil {
					resp.Body.Close()
				}
			}
		}
	}()
}

func TestRcloneSignIn(t *testing.T) {
	needRclone(t)
	oa, tokens := fakeOAuth(t)
	fakeBrowser(t)
	// every service signed in in the browser – except pCloud (it swaps the code for the token at the real
	// api.pcloud.com) and OneDrive (after the sign-in rclone asks Microsoft for the account's drive)
	for _, svc := range RcloneServices {
		backend := svc.Backend
		if !svc.browser() || backend == "pcloud" || backend == "onedrive" {
			continue
		}
		t.Run(backend, func(t *testing.T) {
			before := tokens.Load()
			extra := map[string]string{"client_id": "cid", "client_secret": "cs", "auth_url": oa.URL + "/auth", "token_url": oa.URL + "/token"}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			secret, err := RcloneSignIn(ctx, t.TempDir(), backend, extra, false)
			if err != nil {
				out, _ := exec.Command("sh", "-c", "ss -ltnp 'sport = :53682' 2>&1; ps -ef | grep [r]clone").CombinedOutput()
				t.Fatalf("%v\n%s", err, out)
			}
			var p map[string]string
			if err := json.Unmarshal([]byte(secret), &p); err != nil {
				t.Fatal(err)
			}
			if p["type"] != backend || !strings.Contains(p["token"], "AT-1") || !strings.Contains(p["token"], "RT-1") || tokens.Load() != before+1 {
				t.Fatalf("secret %q", secret)
			}
		})
	}
}

// The user closes the dialog instead of allowing access: the waiting rclone ends at once.
func TestRcloneSignInCancel(t *testing.T) {
	needRclone(t)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "xdg-open"), []byte("#!/bin/sh\n"), 0o755) // the browser opens, nobody clicks
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(2*time.Second, cancel)
	start := time.Now()
	_, err := RcloneSignIn(ctx, t.TempDir(), "dropbox", nil, false)
	if err == nil || time.Since(start) > 10*time.Second {
		t.Fatalf("err %v after %v", err, time.Since(start))
	}
	// the port rclone listened on for the answer is free again → the next sign-in can start
	ln, err := (&netListen{}).tcp("127.0.0.1:53682")
	if err != nil {
		out, _ := exec.Command("sh", "-c", "ss -ltnp 'sport = :53682' 2>&1; ps -ef | grep [r]clone").CombinedOutput()
		t.Fatalf("port still taken: %v\n%s", err, out)
	}
	ln.Close()
}

// Another program holds the port of the browser sign-in: a clear message, not rclone's own error.
func TestRcloneSignInPortTaken(t *testing.T) {
	needRclone(t)
	ln, err := (&netListen{}).tcp("127.0.0.1:53682")
	if err != nil {
		t.Skip("the port is taken on this machine")
	}
	defer ln.Close()
	old := rcloneAuthWait
	rcloneAuthWait = time.Second
	defer func() { rcloneAuthWait = old }()
	_, err = RcloneSignIn(context.Background(), t.TempDir(), "dropbox", nil, false)
	if err == nil || !strings.Contains(err.Error(), "another program is using it") {
		t.Fatalf("err %v", err)
	}
}

type netListen struct{}

func (netListen) tcp(a string) (interface{ Close() error }, error) { return net.Listen("tcp", a) }

// The engine side: Google Drive needs the user's own app; the next sign-in reuses it; the entry shows signed in.
func TestRcloneEngineSignIn(t *testing.T) {
	needRclone(t)
	oa, _ := fakeOAuth(t)
	fakeBrowser(t)
	rcloneSignInExtra = map[string]string{"auth_url": oa.URL + "/auth", "token_url": oa.URL + "/token"}
	defer func() { rcloneSignInExtra = nil }()
	ev := newEnv(t)
	e := ev.engine(settings(2, 1))
	defer e.Close()
	sv, err := e.SaveServer(Server{Proto: "rclone", Backend: "drive"}, nil)
	if err != nil || sv.Name != "Google Drive" {
		t.Fatalf("%v %+v", err, sv)
	}
	if e.RcloneSignedIn(sv.ID) {
		t.Fatal("signed in before signing in")
	}
	if err := e.RcloneSignIn(sv.ID, nil); err == nil || !strings.Contains(err.Error(), "own Google app") {
		t.Fatalf("no own app: %v", err)
	}
	if err := e.RcloneSignIn(sv.ID, map[string]string{"client_id": " cid ", "client_secret": "cs"}); err != nil {
		t.Fatal(err)
	}
	if !e.RcloneSignedIn(sv.ID) {
		t.Fatal("not signed in")
	}
	if err := e.RcloneSignIn(sv.ID, nil); err != nil { // again: the app from the previous sign-in
		t.Fatal(err)
	}
	sec, _ := ev.sec.Get(sv.ID)
	var p map[string]string
	json.Unmarshal([]byte(sec), &p)
	if p["client_id"] != "cid" || p["client_secret"] != "cs" || p["scope"] != "drive" || !strings.Contains(p["token"], "AT-1") {
		t.Fatalf("secret %v", p)
	}
	// another service in the entry → the old sign-in does not count
	sv.Backend = "dropbox"
	if sv, err = e.SaveServer(sv, nil); err != nil || e.RcloneSignedIn(sv.ID) {
		t.Fatalf("after switching service: %v", err)
	}
	rcloneSignInExtra["client_id"], rcloneSignInExtra["client_secret"] = "cid", "cs" // the fake service knows only "cid"
	if err := e.RcloneSignIn(sv.ID, nil); err != nil || !e.RcloneSignedIn(sv.ID) {
		t.Fatalf("dropbox: %v", err)
	}
}
