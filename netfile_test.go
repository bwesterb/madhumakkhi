package madhumakkhi

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStateRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state.json")
	in := `{"formed": "2026-11-28", "channel": 25, "pan_id": "0x6be9",
	  "extended_pan_id": "5b:19:b2:0f:81:65:4c:e3", "network_key": "000102030405060708090a0b0c0d0e0f",
	  "note": "secret", "devices": [{"ieee": "cc:36:bb:ff:fe:df:a4:8e", "short": "0xb77f", "name": "kitchen", "model": "TRVZB"}]}`
	os.WriteFile(p, []byte(in), 0o600)
	s, err := loadNetworkFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if s.Devices[0].Short != 0xb77f || s.Devices[0].IEEE.String() != "cc:36:bb:ff:fe:df:a4:8e" || s.NetworkKey != "000102030405060708090a0b0c0d0e0f" {
		t.Fatalf("%+v %+v", s, s.Devices[0])
	}
	if err := s.save(p); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(p)
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
	s2, err := loadNetworkFile(p)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(s)
	b, _ := json.Marshal(s2)
	if string(a) != string(b) {
		t.Fatalf("changed by save:\n%s\n%s", a, b)
	}
}

func TestDevices(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state.json")
	ds := devices{file: &NetworkFile{NetworkParams: NetworkParams{Channel: 25, NetworkKey: "k"}}, path: p}
	if _, isNew := ds.seen(0xcc36bbfffedfa48e, 0xb77f); !isNew {
		t.Fatal("not new")
	}
	if _, err := ds.setName("0xb77f", "kitchen"); err != nil {
		t.Fatal(err)
	}
	ds.seen(0x6083dafffe23b46a, 0x450f)
	if _, err := ds.setName("60:83:da:ff:fe:23:b4:6a", "kitchen"); err == nil {
		t.Fatal("duplicate name accepted")
	}
	if _, err := ds.setName("0x450f", "Office!"); err == nil {
		t.Fatal("bad name accepted")
	}
	// The kitchen knob rejoins with a new short address.
	if prev, _ := ds.seen(0xcc36bbfffedfa48e, 0x1234); prev != 0xb77f {
		t.Fatalf("previous short 0x%04x", prev)
	}
	if n := ds.names([]uint16{0x1234, 0x450f}); n[0x1234] != "kitchen" || len(n) != 1 {
		t.Fatalf("names %v", n)
	}
	l := ds.list()
	if len(l) != 2 || l[0].Name != "kitchen" || l[1].Name != "" {
		t.Fatalf("list %+v", l)
	}
	s, err := loadNetworkFile(p)
	if err != nil || len(s.Devices) != 2 || s.Devices[0].Short != 0x1234 || s.NetworkKey != "k" {
		t.Fatalf("saved %+v, %v", s, err)
	}
}

func TestNamesInEvents(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	z := newZstack(t, b, true)
	state := strings.TrimSuffix(strings.TrimSpace(testState), "}") +
		`, "devices": [{"ieee": "cc:36:bb:ff:fe:df:a4:8e", "short": "0xb77f", "name": "kitchen"}]}`
	d, err := openWithState(t, z, a, state)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	ch := d.events.subscribe()
	defer d.events.unsubscribe(ch)

	// A report from the kitchen knob, then a new device joining.
	z.write(0x44, 0x81, 0x00, 0x00, 0x01, 0x02, 0x7f, 0xb7, 0x01, 0x01, 0x00, 0x41, 0x00, 0, 0, 0, 0, 0x00, 0x08,
		0x18, 0x4c, 0x0a, 0x00, 0x00, 0x29, 0xe8, 0x08, 0x7f, 0xb7, 0x1d)
	z.write(0x45, 0xca, 0x45, 0x32, 0x63, 0xb4, 0x23, 0xfe, 0xff, 0xda, 0x83, 0x60, 0x00, 0x00)
	want := []string{
		"from kitchen thermostat: report local temperature = 22.80 °C (LQI 65)",
		"device joined: 0x3245 (60:83:da:ff:fe:23:b4:63), parent 0x0000",
	}
	for _, w := range want {
		select {
		case e := <-ch:
			if e.Decoded == nil || e.Decoded.String() != w {
				t.Fatalf("got %v, want %s", e.Decoded, w)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("no event for %q", w)
		}
	}
	if l := d.devices.list(); len(l) != 2 || l[1].Short != 0x3245 {
		t.Fatalf("devices %+v", l)
	}
}
