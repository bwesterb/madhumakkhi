package madhumakkhi

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bwesterb/madhumakkhi/zcl"
)

// heatedOffice is a daemon with one knob (0x450f) in the office, at 20 °C,
// written to the knob and answered.
func heatedOffice(t *testing.T) (*Daemon, *zstack) {
	a, b := net.Pipe()
	t.Cleanup(func() { b.Close() })
	z := newZstack(t, b, true)
	z.sent = make(chan []byte, 64)
	go z.run()
	state := strings.TrimSuffix(strings.TrimSpace(testState), "}") + `, "devices": [
	  {"ieee": "60:83:da:ff:fe:23:b4:6a", "short": "0x450f", "model": "TRVZB"}]}`
	dir := t.TempDir()
	np, cp := filepath.Join(dir, "network.json"), filepath.Join(dir, "config.toml")
	os.WriteFile(np, []byte(state), 0o600)
	os.WriteFile(cp, []byte("[devices.office]\nieee = \"60:83:da:ff:fe:23:b4:6a\"\nroom = \"office\"\n"), 0o644)
	d := &Daemon{Device: "fake", NetworkPath: np, ConfigPath: cp, RoomsPath: filepath.Join(dir, "rooms.json")}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := d.open(ctx, a); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	waitFor(t, "the first write", func() bool {
		d.rooms.mu.Lock()
		defer d.rooms.mu.Unlock()
		w := d.rooms.last[0x450f]
		return w != nil && w.applied && len(d.rooms.pending) == 0
	})
	return d, z
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func (z *zstack) setMute(m bool) {
	z.mu.Lock()
	z.mute = m
	z.mu.Unlock()
}

func setpointReport(d *Daemon, centi int64) {
	d.watchKnob(&ZCLMessage{Peer: 0x450f, Endpoint: 1, Cluster: clusterThermostat,
		Header: zcl.Header{Command: zcl.ReportAttributes},
		Attrs:  []zcl.Attr{{ID: attrHeatSetpoint, Type: zcl.TypeInt16, N: uint64(centi)}}})
}

func noPending(d *Daemon) func() bool {
	return func() bool {
		d.rooms.mu.Lock()
		defer d.rooms.mu.Unlock()
		return len(d.rooms.pending) == 0
	}
}

func officeTarget(t *testing.T, d *Daemon, want float64) {
	t.Helper()
	if got := d.Rooms()[0].Target; got != want {
		t.Fatalf("target %v, want %v", got, want)
	}
}

// A write that is confirmed but never applied: the knob reporting its old
// setpoint isn't a turned dial, and it's written again.
func TestLostWriteIsNoTurn(t *testing.T) {
	defer func(g time.Duration) { handGrace = g }(handGrace)
	handGrace = 0
	d, z := heatedOffice(t)
	d.rooms.setBoost([]string{"office"})
	d.applyRooms()
	waitFor(t, "the boost", noPending(d))
	setpointReport(d, 2050)

	z.setMute(true)
	d.rooms.setBoost(nil)
	d.applyRooms()
	waitFor(t, "the end of the boost", noPending(d))
	for len(z.sent) > 0 {
		<-z.sent
	}
	setpointReport(d, 2050)
	officeTarget(t, d, 20)

	z.setMute(false)
	d.applyRooms()
	select {
	case s := <-z.sent:
		if s[7] != afAckRequest {
			t.Errorf("options %#x, want an ACK requested", s[7])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("not written again")
	}
	waitFor(t, "the answer", func() bool {
		d.rooms.mu.Lock()
		defer d.rooms.mu.Unlock()
		return d.rooms.last[0x450f].applied
	})
	// Now that the knob has 20, the same report is a turned dial.
	waitFor(t, "the confirm", noPending(d))
	setpointReport(d, 2050)
	officeTarget(t, d, 20.5)
}

// Writes the stick never confirms: given up on after its reset or
// confirmWait, and a later confirm with the same ID isn't theirs.
func TestMissingConfirm(t *testing.T) {
	for _, reset := range []bool{true, false} {
		d, z := heatedOffice(t)
		for len(z.sent) > 0 {
			<-z.sent
		}
		sp := int16(2300)
		w := &knobWrite{knob: "office", short: 0x450f, setpoint: &sp, trans: 0xee, at: time.Now()}
		if !reset {
			w.at = w.at.Add(-2 * confirmWait)
		}
		d.rooms.mu.Lock()
		d.rooms.targets["office"].Target = sp
		d.rooms.pending[w.trans], d.rooms.last[w.short] = w, w
		d.rooms.mu.Unlock()
		if reset {
			d.applyRooms()
			if len(z.sent) != 0 {
				t.Fatal("written while a write is under way")
			}
			d.rooms.stickReset()
		}
		d.delivered(0xee, 0)
		d.rooms.mu.Lock()
		got := d.rooms.setpoint[0x450f]
		d.rooms.mu.Unlock()
		if got != 2000 {
			t.Fatalf("reset %v: another message's confirm counted: %d", reset, got)
		}
		d.applyRooms()
		select {
		case <-z.sent:
		case <-time.After(2 * time.Second):
			t.Fatalf("reset %v: not written again", reset)
		}
	}
}

func TestStaleAndInvalidReadings(t *testing.T) {
	for _, c := range []struct {
		what           string
		sensor         int64
		sensorAge, age time.Duration // of the knob
		demand         bool
		temp           float64 // 0: none
	}{
		{"fresh", 1950, 0, 0, true, 19.5},
		{"both gone", 1950, 72 * time.Hour, 72 * time.Hour, false, 0},
		{"sensor gone: the knob's own", 1950, 72 * time.Hour, 0, true, 19},
		{"sensor invalid: the knob's own", -32768, 0, 0, true, 19},
		{"knob gone", 1950, 0, 72 * time.Hour, false, 19.5},
	} {
		d := &Daemon{}
		d.boiler.poke = make(chan struct{}, 1)
		d.devices = devices{file: &NetworkFile{Devices: []*netDevice{
			{IEEE: 1, Short: 0x1001, Model: "TRVZB"}, {IEEE: 2, Short: 0x1002, Model: "SNZB-02P"}}}}
		d.devices.setConfig(parseConfig(t, `
[boiler]
otgw = "x"
[devices.office]
ieee = "00:00:00:00:00:00:00:01"
room = "office"
[devices.office-sensor]
ieee = "00:00:00:00:00:00:00:02"
room = "office"
`))
		d.rooms.init()
		d.rooms.targets["office"] = &roomTarget{Target: 2000}
		report := func(peer, cluster uint16, age time.Duration, attrs ...zcl.Attr) {
			d.live.update(&ZCLMessage{Peer: peer, Endpoint: 1, Cluster: cluster,
				Header: zcl.Header{Command: zcl.ReportAttributes}, Attrs: attrs}, time.Now().Add(-age))
		}
		report(0x1002, clusterTemperature, c.sensorAge, zcl.Attr{Type: zcl.TypeInt16, N: uint64(c.sensor)})
		report(0x1001, clusterThermostat, c.age, zcl.Attr{ID: attrLocalTemp, Type: zcl.TypeInt16, N: 1900},
			zcl.Attr{ID: attrRunningState, Type: zcl.TypeBitmap16, N: 1})
		d.decideHeat()
		if got := len(d.Boiler().Demand) > 0; got != c.demand {
			t.Errorf("%s: demand %v", c.what, got)
		}
		temp := 0.0
		if r := d.Rooms()[0]; r.Temperature != nil {
			temp = *r.Temperature
		}
		if temp != c.temp {
			t.Errorf("%s: temperature %v, want %v", c.what, temp, c.temp)
		}
	}
}

type slowGateway struct{ sent atomic.Int32 }

func (s *slowGateway) RoundTrip(r *http.Request) (*http.Response, error) {
	time.Sleep(50 * time.Millisecond)
	s.sent.Add(1)
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
}

// Close returns only after the boiler is handed back.
func TestCloseHandsBack(t *testing.T) {
	old := otgwHTTP
	defer func() { otgwHTTP = old }()
	gw := &slowGateway{}
	otgwHTTP = &http.Client{Transport: gw}
	a, b := net.Pipe()
	defer b.Close()
	go fakeStick(t, b, nil)
	cp := filepath.Join(t.TempDir(), "config.toml")
	os.WriteFile(cp, []byte("[boiler]\notgw = \"127.0.0.1\"\n"), 0o644)
	d := &Daemon{Device: "fake", ConfigPath: cp}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := d.open(ctx, a); err != nil {
		t.Fatal(err)
	}
	d.ot.mu.Lock()
	d.ot.overriding = true
	d.ot.mu.Unlock()
	d.Close()
	if n := gw.sent.Load(); n != 1 {
		t.Fatalf("%d commands sent when Close returned, want CS=0", n)
	}
}

func TestIEEEStrict(t *testing.T) {
	for _, s := range []string{"", "60:83", "6083:da:ff:fe:23:b4:6a:00", "60:83:da:ff:fe:23:b4:6a:99", "60:83:da:ff:fe:23:b4:6", "60:83:da:ff:fe:23:b4:+a"} {
		var a IEEE
		if err := a.UnmarshalText([]byte(s)); err == nil {
			t.Errorf("%q accepted as %s", s, a)
		}
	}
	var a IEEE
	if err := a.UnmarshalText([]byte("60:83:DA:ff:fe:23:b4:6a")); err != nil || a.String() != "60:83:da:ff:fe:23:b4:6a" {
		t.Errorf("%s, %v", a, err)
	}
}
