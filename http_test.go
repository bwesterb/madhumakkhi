package madhumakkhi

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLANAllow(t *testing.T) {
	d := &Daemon{}
	d.devices = devices{file: &NetworkFile{}}
	d.devices.setConfig(parseConfig(t, `
[http]
listen = "127.0.0.1:0"
allow = ["10.0.0.15"]
`))
	h := d.LANHandler()
	for _, c := range []struct {
		remote, method, path string
		code                 int
	}{
		{"10.0.0.15:5555", "GET", "/switches", http.StatusOK},
		{"10.0.0.16:5555", "GET", "/switches", http.StatusForbidden},
		{"10.0.0.15:5555", "GET", "/rooms", http.StatusNotFound},
		{"10.0.0.15:5555", "POST", "/znp", http.StatusNotFound},
	} {
		r := httptest.NewRequest(c.method, c.path, nil)
		r.RemoteAddr = c.remote
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.code {
			t.Errorf("%s %s from %s: %d, want %d", c.method, c.path, c.remote, w.Code, c.code)
		}
	}
}
