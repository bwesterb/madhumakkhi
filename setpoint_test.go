package madhumakkhi

import (
	"bytes"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFollowSetpoint(t *testing.T) {
	var mu sync.Mutex
	target := "20.3"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintln(w, target)
	}))
	defer srv.Close()
	setTarget := func(s string) {
		mu.Lock()
		target = s
		mu.Unlock()
	}

	a, b := net.Pipe()
	defer b.Close()
	z := newZstack(t, b, true)
	z.sent = make(chan []byte, 8)
	state := strings.TrimSuffix(strings.TrimSpace(testState), "}") + `, "devices": [
	  {"ieee": "60:83:da:ff:fe:23:b4:6a", "short": "0x450f", "model": "TRVZB"},
	  {"ieee": "f0:44:d3:ff:fe:bb:77:25", "short": "0x9d9f", "model": "SNZB-02P"},
	  {"ieee": "cc:36:bb:ff:fe:df:a4:8e", "short": "0xb77f", "model": "TRVZB"}]}`
	config := testConfig + "\n[setpoint]\nfollow = \"" + srv.URL + "/target\"\n"
	d, err := openWithConfig(t, z, a, state, config)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	// expect checks the next sends: setpoint writes of centi to these knobs.
	expect := func(centi int16, knobs ...uint16) {
		t.Helper()
		want := map[uint16]bool{}
		for _, k := range knobs {
			want[k] = true
		}
		record := []byte{0x12, 0x00, 0x29, byte(centi), byte(uint16(centi) >> 8)}
		for range knobs {
			select {
			case s := <-z.sent:
				dst := uint16(s[0]) | uint16(s[1])<<8
				if !want[dst] || s[4] != 0x01 || s[5] != 0x02 {
					t.Fatalf("sent to the wrong place: % x", s)
				}
				delete(want, dst)
				zcl := s[10:]
				if zcl[0] != 0x10 || zcl[2] != 0x02 || !bytes.Equal(zcl[3:], record) {
					t.Fatalf("ZCL % x, want record % x", zcl, record)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("not sent to %v", want)
			}
		}
	}
	none := func() {
		t.Helper()
		select {
		case s := <-z.sent:
			t.Fatalf("unexpected send % x", s)
		case <-time.After(200 * time.Millisecond):
		}
	}
	settle := func() { time.Sleep(50 * time.Millisecond) } // for the confirms
	report := func(src uint16, centi int16) {
		zcl := []byte{0x18, 0x01, 0x0a, 0x12, 0x00, 0x29, byte(centi), byte(uint16(centi) >> 8)}
		msg := []byte{0, 0, 0x01, 0x02, byte(src), byte(src >> 8), 1, 1, 0, 0x50, 0, 0, 0, 0, 0, 0, byte(len(zcl))}
		msg = append(msg, zcl...)
		z.write(0x44, 0x81, append(msg, byte(src), byte(src>>8), 0x1d)...)
		settle()
	}

	// At startup: 20.3 rounds to 20.5, written to both knobs.
	expect(2050, 0x450f, 0xb77f)
	settle()
	// Nothing changed: nothing written.
	d.pollSetpoint()
	none()

	// The office knob is turned to 18 by hand: left alone.
	report(0x450f, 1800)
	d.pollSetpoint()
	none()

	// HomeKit changes to 19: both get it again.
	setTarget("19")
	d.pollSetpoint()
	expect(1900, 0x450f, 0xb77f)
	settle()

	// Not delivered: tried again at the next poll.
	setTarget("21")
	z.mu.Lock()
	z.confirm = 0xf0
	z.mu.Unlock()
	d.pollSetpoint()
	expect(2100, 0x450f, 0xb77f)
	settle()
	z.mu.Lock()
	z.confirm = 0
	z.mu.Unlock()
	d.pollSetpoint()
	expect(2100, 0x450f, 0xb77f)
	settle()
	d.pollSetpoint()
	none()

	// Implausible or unreachable: the knobs keep what they have.
	setTarget("0")
	d.pollSetpoint()
	srv.Close()
	d.pollSetpoint()
	none()
}

func TestSetpointConfig(t *testing.T) {
	if c := parseConfig(t, "[setpoint]\nfollow = \"http://10.25.0.6:8081/target\"\n"); c.Setpoint.Follow == "" {
		t.Error("follow not read")
	}
	for _, bad := range []string{"10.25.0.6:8081/target", "file:///etc/passwd", "http:///target"} {
		p := filepath.Join(t.TempDir(), "config.toml")
		os.WriteFile(p, []byte("[setpoint]\nfollow = \""+bad+"\"\n"), 0o644)
		if _, err := LoadConfig(p); err == nil {
			t.Errorf("follow %q accepted", bad)
		}
	}
}
