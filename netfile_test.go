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

const testConfig = `
[devices.kitchen]
ieee = "cc:36:bb:ff:fe:df:a4:8e"
room = "living"

[devices.office]
ieee = "60:83:da:ff:fe:23:b4:6a"
room = "office"

[devices.office-sensor]
ieee = "f0:44:d3:ff:fe:bb:77:25"
room = "office"
`

func parseConfig(t *testing.T, s string) *Config {
	p := filepath.Join(t.TempDir(), "config.toml")
	os.WriteFile(p, []byte(s), 0o644)
	c, err := LoadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestConfigErrors(t *testing.T) {
	for _, bad := range []string{
		"[devices.Office]\nieee = \"60:83:da:ff:fe:23:b4:6a\"\n",                                             // bad name
		"[devices.a]\nieee = \"60:83:da:ff:fe:23:b4:6a\"\n[devices.b]\nieee = \"60:83:da:ff:fe:23:b4:6a\"\n", // same ieee
		"[devices.a]\nroom = \"x\"\n",                                    // no ieee
		"[devices.a]\nieee = \"60:83:da:ff:fe:23:b4:6a\"\nrom = \"x\"\n", // typo
		"[devices.a]\nieee = \"nonsense\"\n",
	} {
		p := filepath.Join(t.TempDir(), "config.toml")
		os.WriteFile(p, []byte(bad), 0o644)
		if _, err := LoadConfig(p); err == nil {
			t.Errorf("accepted:\n%s", bad)
		}
	}
}

func TestDevices(t *testing.T) {
	p := filepath.Join(t.TempDir(), "network.json")
	ds := devices{file: &NetworkFile{NetworkParams: NetworkParams{Channel: 25, NetworkKey: "k"}}, path: p}
	ds.setConfig(parseConfig(t, testConfig))
	if _, isNew := ds.seen(0xcc36bbfffedfa48e, 0xb77f); !isNew {
		t.Fatal("not new")
	}
	ds.seen(0x6083dafffe23b46a, 0x450f)
	ds.seen(0x1122334455667788, 0x0bad) // not in the config
	// The kitchen knob rejoins with a new short address.
	if prev, _ := ds.seen(0xcc36bbfffedfa48e, 0x1234); prev != 0xb77f {
		t.Fatalf("previous short 0x%04x", prev)
	}
	if n := ds.names([]uint16{0x1234, 0x450f, 0x0bad}); n[0x1234] != "kitchen" || n[0x450f] != "office" || len(n) != 2 {
		t.Fatalf("names %v", n)
	}
	l := ds.list()
	if len(l) != 3 || l[0].Name != "kitchen" || l[0].Room != "living" || l[1].Name != "office" || l[2].Name != "" {
		t.Fatalf("list %+v", l)
	}
	if r := ds.inRoom("office"); len(r) != 1 || r[0].Name != "office" {
		t.Fatalf("office %+v", r)
	}
	s, err := loadNetworkFile(p)
	if err != nil || len(s.Devices) != 3 || s.Devices[0].Short != 0x1234 || s.NetworkKey != "k" {
		t.Fatalf("saved %+v, %v", s, err)
	}
	if buf, _ := os.ReadFile(p); strings.Contains(string(buf), "kitchen") {
		t.Fatal("name saved in the network file")
	}
}

func TestNamesInEvents(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	z := newZstack(t, b, true)
	state := strings.TrimSuffix(strings.TrimSpace(testState), "}") +
		`, "devices": [{"ieee": "cc:36:bb:ff:fe:df:a4:8e", "short": "0xb77f"}]}`
	d, err := openWithConfig(t, z, a, state, testConfig)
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
	for i := 0; i < len(want); {
		w := want[i]
		select {
		case e := <-ch:
			if e.Dir == "out" {
				// keepSwitches asks the kitchen knob, which has no model, for it
				continue
			}
			if e.Decoded == nil || e.Decoded.String() != w {
				t.Fatalf("got %v, want %s", e.Decoded, w)
			}
			i++
		case <-time.After(2 * time.Second):
			t.Fatalf("no event for %q", w)
		}
	}
	if l := d.devices.list(); len(l) != 2 || l[1].Short != 0x3245 {
		t.Fatalf("devices %+v", l)
	}
}
