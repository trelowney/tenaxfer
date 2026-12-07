package megac

import (
	"errors"
	"net/url"
	"strings"
	"testing"
)

func TestMalformedServerDataIsAnError(t *testing.T) {
	key := make([]byte, 16)
	for _, d := range []string{"", "AA", "AAAAAAAA", base64urlencode(make([]byte, 17))} {
		if _, err := decryptAttr(key, d); err == nil {
			t.Fatalf("%q: no error", d)
		}
	}
	err := safeProcess(func([]byte) error { var m map[string]int; m["x"] = 1; return nil }, nil)
	if err == nil || !strings.Contains(err.Error(), "malformed event") {
		t.Fatalf("panic in an event not turned into an error: %v", err)
	}
}

func TestErrorsCarryNoURL(t *testing.T) {
	e := &url.Error{Op: "Post", URL: "https://g.api.mega.co.nz/cs?id=1&sid=SECRETSID", Err: errors.New("connection reset")}
	if s := stripURL(e).Error(); strings.Contains(s, "SECRETSID") || !strings.Contains(s, "connection reset") {
		t.Fatalf("got %q", s)
	}
}
