package engine

import (
	"context"
	"errors"
	"time"
)

// TestServer: connect with the settings from the server dialog – nothing is saved. secret == nil = the saved
// password of the server s.ID (editing without retyping it). A server whose key / certificate is not trusted yet
// returns its fingerprint (the UI asks, AcceptHost(TestHostID, …), then tests again).
const TestHostID = "\x00test"

func (e *Engine) TestServer(s Server, secret *string) (*HostKeyPrompt, error) {
	return e.TestServerCode(s, secret, "")
}

// TestServerCode: TestServer with a MEGA two-factor code.
func (e *Engine) TestServerCode(s Server, secret *string, code string) (*HostKeyPrompt, error) {
	s, err := normServer(s)
	if err != nil {
		return nil, err
	}
	sec := Secrets(testSecret{e.secrets, s.ID, secret})
	if s.ID == "" {
		s.ID = TestHostID
	}
	tm := e.dialOpts(s)
	tm.result = nil // a test never changes the state of the real connections (interface fallback)
	ctx, cancel := context.WithTimeout(e.ctx, tm.dial+5*time.Second)
	if code != "" {
		ctx = withMegaCode(ctx, code)
	}
	defer cancel()
	c, err := dial(ctx, s, sec, e.hk, tm)
	if err != nil {
		var uh *UnknownHostError
		if errors.As(err, &uh) {
			e.browseMu.Lock()
			e.unknown[TestHostID] = uh
			e.browseMu.Unlock()
			return &HostKeyPrompt{Host: uh.Host, Fingerprint: uh.Fingerprint, Cert: uh.Cert}, nil
		}
		return nil, err
	}
	defer c.Close()
	if s.IsNews() {
		return nil, nil // greeting + login passed
	}
	return nil, callTimeout(c, 20*time.Second, func() error { // the folder on the server must be readable
		dir := s.RemoteDir
		if dir == "" {
			var err error
			if dir, err = c.FS.Getwd(); err != nil {
				return err
			}
		}
		_, err := c.FS.ReadDir(dir)
		return err
	})
}

// testSecret: the password typed in the dialog, otherwise the saved one.
type testSecret struct {
	Secrets
	id     string
	secret *string
}

func (t testSecret) Get(k string) (string, error) {
	if k != t.id && k != TestHostID { // another value of the server (the saved MEGA session)
		if t.secret != nil || t.id == "" {
			return "", nil // testing a password not saved yet: sign in with it, not with the saved session
		}
		return t.Secrets.Get(k)
	}
	if t.secret != nil {
		return *t.secret, nil
	}
	if t.id == "" {
		return "", nil
	}
	return t.Secrets.Get(t.id)
}

// Set / Delete: a test with a password typed in the form keeps nothing (it is not saved yet).
func (t testSecret) Set(k, v string) error {
	if t.secret != nil || t.id == "" {
		return nil
	}
	return t.Secrets.Set(k, v)
}

func (t testSecret) Delete(k string) error {
	if t.secret != nil || t.id == "" {
		return nil
	}
	return t.Secrets.Delete(k)
}
