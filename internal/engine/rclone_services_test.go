package engine

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Every service signed in with a name and password or a key: rclone sets it up without asking more (its
// passwords stored hidden the way rclone reads them back). PikPak tries the name at once – here only that
// it answers (an invalid account).
func TestRcloneLoginServicesSetUp(t *testing.T) {
	needRclone(t)
	for _, svc := range RcloneServices {
		if svc.browser() {
			continue
		}
		t.Run(svc.Backend, func(t *testing.T) {
			vals := map[string]string{}
			for _, f := range svc.Fields {
				vals[f.Key] = "x-" + f.Key + "@example.com"
			}
			for k, v := range svc.Fixed {
				vals[k] = v
			}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			secret, err := RcloneSignIn(ctx, t.TempDir(), svc.Backend, vals, false)
			if svc.Backend == "pikpak" {
				if err == nil || !strings.Contains(err.Error(), "invalid_account") {
					t.Fatalf("pikpak: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var p map[string]string
			json.Unmarshal([]byte(secret), &p)
			for _, f := range svc.Fields {
				if f.Secret && rclonePasswordOption(t, svc.Backend, f.Key) {
					if p[f.Key] == "" || p[f.Key] == vals[f.Key] {
						t.Fatalf("%s stored as typed: %q", f.Key, p[f.Key])
					}
				} else if p[f.Key] != vals[f.Key] {
					t.Fatalf("%s = %q", f.Key, p[f.Key])
				}
			}
		})
	}
}

var rcloneProviders []struct {
	Name    string
	Options []struct {
		Name       string
		IsPassword bool
	}
}

func rclonePasswordOption(t *testing.T, backend, key string) bool {
	t.Helper()
	if rcloneProviders == nil {
		out, err := exec.Command(os.Getenv("TENAXFER_RCLONE"), "config", "providers").Output()
		if err != nil || json.Unmarshal(out, &rcloneProviders) != nil {
			t.Fatalf("rclone config providers: %v", err)
		}
	}
	for _, p := range rcloneProviders {
		if p.Name != backend {
			continue
		}
		pw, found := false, false
		for _, o := range p.Options {
			if o.Name == key {
				found, pw = true, pw || o.IsPassword
			}
		}
		if !found {
			t.Fatalf("%s has no option %q", backend, key)
		}
		return pw
	}
	t.Fatalf("rclone has no %q", backend)
	return false
}

// The fields offered exist in rclone; a field kept from the previous sign-in is never one rclone stores
// hidden (it would be hidden twice).
func TestRcloneServiceFields(t *testing.T) {
	needRclone(t)
	for _, svc := range RcloneServices {
		rclonePasswordOption(t, svc.Backend, firstKey(svc)) // the service exists in rclone
		for _, f := range svc.Fields {
			if pw := rclonePasswordOption(t, svc.Backend, f.Key); pw && f.Keep {
				t.Fatalf("%s.%s: kept but hidden by rclone", svc.Backend, f.Key)
			}
		}
	}
}

func firstKey(s RcloneService) string {
	if len(s.Fields) > 0 {
		return s.Fields[0].Key
	}
	return "client_id" // every browser sign-in has it
}

// A name and password are tried right after signing in: wrong → the sign-in fails with rclone's reason;
// right → signed in. (A stand-in "login" service over a local folder.)
func TestRcloneLoginChecked(t *testing.T) {
	needRclone(t)
	old := RcloneServices
	RcloneServices = append(append(RcloneServices[:0:0], old...), RcloneService{Backend: "alias", Name: "Folder", Group: "login", Fields: []RcloneField{{Key: "remote", Label: "User"}}})
	defer func() { RcloneServices = old }()
	ctx := context.Background()
	if _, err := RcloneSignIn(ctx, t.TempDir(), "alias", map[string]string{"remote": filepath.Join(t.TempDir(), "missing")}, true); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("wrong: %v", err)
	}
	if _, err := RcloneSignIn(ctx, t.TempDir(), "alias", map[string]string{"remote": t.TempDir()}, true); err != nil {
		t.Fatalf("right: %v", err)
	}
	// the engine asks for every field
	ev := newEnv(t)
	e := ev.engine(settings(2, 1))
	defer e.Close()
	sv, err := e.SaveServer(Server{Proto: "rclone", Backend: "alias"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.RcloneSignIn(sv.ID, nil); err == nil || !strings.Contains(err.Error(), "fill in") {
		t.Fatalf("empty: %v", err)
	}
	if err := e.RcloneSignIn(sv.ID, map[string]string{"remote": t.TempDir()}); err != nil || !e.RcloneSignedIn(sv.ID) {
		t.Fatalf("signed in: %v", err)
	}
}

// Every label and hint of the services has a Czech translation in the UI.
func TestRcloneServiceTexts(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "frontend", "dist", "i18n-cs.js"))
	if err != nil {
		t.Fatal(err)
	}
	cs := string(b)
	for _, svc := range RcloneServices {
		texts := []string{}
		if svc.Hint != "" {
			texts = append(texts, svc.Hint)
		}
		for _, f := range svc.Fields {
			texts = append(texts, f.Label)
		}
		for _, x := range texts {
			q, _ := json.Marshal(x)
			if !strings.Contains(cs, string(q)+":") {
				t.Errorf("%s: no Czech for %s", svc.Backend, q)
			}
		}
	}
}
