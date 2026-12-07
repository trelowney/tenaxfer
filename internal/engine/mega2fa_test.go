package engine

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// megaDropSessions: as if every shared MEGA session had ended (2 min idle) – the next connection signs in.
func megaDropSessions() {
	megaMu.Lock()
	defer megaMu.Unlock()
	for k, ss := range megaSessions {
		ss.m.Close()
		delete(megaSessions, k)
	}
}

// A stand-in for MEGA's API for an account with two-factor sign-in: no code → "code required" (-26), a wrong
// code → refused. (Signing in with a right code is tested against the real MEGA, see TestMEGALiveSession.)
func fakeMega2FA(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var msg []map[string]any
		json.Unmarshal(b, &msg)
		if len(msg) == 0 {
			http.Error(w, "bad", 400)
			return
		}
		switch msg[0]["a"] {
		case "us0":
			io.WriteString(w, `[{"v":1}]`)
		case "us":
			switch mfa, _ := msg[0]["mfa"].(string); mfa {
			case "":
				io.WriteString(w, `[-26]`)
			case "000000":
				io.WriteString(w, `[-8]`) // an old code
			default:
				io.WriteString(w, `[-5]`) // a wrong code
			}
		default:
			io.WriteString(w, `[-11]`)
		}
	}))
	t.Cleanup(srv.Close)
	old := megaAPIURL
	megaAPIURL = srv.URL
	t.Cleanup(func() { megaAPIURL = old; megaDropSessions() })
}

func TestMEGATwoFactorAsks(t *testing.T) {
	fakeMega2FA(t)
	ev := newEnv(t)
	e := ev.engine(settings(2, 1))
	defer e.Close()
	pw := "pw"
	sv, err := e.SaveServer(Server{Proto: "mega", User: "a@example.com"}, &pw)
	if err != nil {
		t.Fatal(err)
	}
	if MegaNeedsCode(sv.ID) {
		t.Fatal("asks before trying")
	}
	if _, err := e.Home(sv.ID); !errors.Is(err, ErrMegaCode) {
		t.Fatalf("connect: %v", err)
	}
	if !MegaNeedsCode(sv.ID) {
		t.Fatal("no code wanted")
	}
	for _, c := range []string{" 999 999 ", "000000"} {
		if err := e.MegaSignIn(sv.ID, c); !errors.Is(err, ErrMegaCodeWrong) {
			t.Fatalf("wrong code %q: %v", c, err)
		}
	}
	// queued transfers stop with a clear message instead of retrying for ever
	if _, err := e.EnqueueDownload(sv.ID, []string{"/x.bin"}, ev.ldir, false); err == nil || !strings.Contains(err.Error(), "two-factor") {
		t.Fatalf("enqueue: %v", err)
	}
	// Test in the server dialog with settings not saved yet
	other := "other"
	if _, err := e.TestServerCode(Server{Proto: "mega", User: "b@example.com"}, &other, ""); !errors.Is(err, ErrMegaCode) || !MegaNeedsCode("") {
		t.Fatalf("test: %v", err)
	}
	if _, err := e.TestServerCode(Server{Proto: "mega", User: "b@example.com"}, &other, "123456"); !errors.Is(err, ErrMegaCodeWrong) {
		t.Fatalf("test with a code: %v", err)
	}
	if s, _ := ev.sec.Get(megaSessionID(sv.ID)); s != "" {
		t.Fatal("a session stored without signing in")
	}
}

// The real MEGA: the first sign-in keeps the session; next sign-ins resume it without the password (and so
// without a two-factor code); an ended session → the password again; a sign-in with a code (MEGA ignores it
// on an account without two-factor) keeps the session too; a new password drops the kept session.
func TestMEGALiveSession(t *testing.T) {
	email, pass := os.Getenv("MEGA_EMAIL"), os.Getenv("MEGA_PASS")
	if email == "" || pass == "" {
		t.Skip("no MEGA account in env")
	}
	defer megaDropSessions()
	ev := newEnv(t)
	e := ev.engine(settings(2, 1))
	defer e.Close()
	sv, err := e.SaveServer(Server{Proto: "mega", User: email}, &pass)
	if err != nil {
		t.Fatal(err)
	}
	stored := func() megaStored {
		var st megaStored
		v, _ := ev.sec.Get(megaSessionID(sv.ID))
		json.Unmarshal([]byte(v), &st)
		return st
	}
	n0 := megaPasswordSignIns.Load()
	if _, err := e.Home(sv.ID); err != nil {
		t.Fatal(err)
	}
	first := stored()
	if first.Sid == "" || megaPasswordSignIns.Load() != n0+1 {
		t.Fatalf("first sign-in: session %v, password sign-ins %d", first.Sid != "", megaPasswordSignIns.Load()-n0)
	}
	e.Disconnect(sv.ID)
	megaDropSessions()
	if _, err := e.Home(sv.ID); err != nil {
		t.Fatal(err)
	}
	if megaPasswordSignIns.Load() != n0+1 || stored().Sid != first.Sid {
		t.Fatal("the kept session was not resumed")
	}
	// MEGA ended the session (logged out elsewhere, expired)
	bad := first
	bad.Sid = "AAAA" + first.Sid[4:]
	b, _ := json.Marshal(bad)
	ev.sec.Set(megaSessionID(sv.ID), string(b))
	e.Disconnect(sv.ID)
	megaDropSessions()
	if _, err := e.Home(sv.ID); err != nil {
		t.Fatalf("after the session ended: %v", err)
	}
	if megaPasswordSignIns.Load() != n0+2 || stored().Sid == "" || stored().Sid == bad.Sid {
		t.Fatal("no new sign-in after the session ended")
	}
	// the code path (MultiFactorLogin)
	e.Disconnect(sv.ID)
	megaDropSessions()
	if err := e.MegaSignIn(sv.ID, "123456"); err != nil {
		t.Fatalf("sign-in with a code: %v", err)
	}
	if megaPasswordSignIns.Load() != n0+3 || stored().Sid == "" || MegaNeedsCode(sv.ID) {
		t.Fatal("sign-in with a code")
	}
	// a new password (here the same one, typed again) → the kept session goes
	if _, err := e.SaveServer(sv, &pass); err != nil {
		t.Fatal(err)
	}
	if v, _ := ev.sec.Get(megaSessionID(sv.ID)); v != "" {
		t.Fatal("kept session survived a new password")
	}
	if err := e.DeleteServer(sv.ID); err != nil {
		t.Fatal(err)
	}
}
