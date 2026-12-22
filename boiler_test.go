package madhumakkhi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bwesterb/madhumakkhi/zcl"
)

// fakeGateway is a LAN2RF gateway with a thermostat.
type fakeGateway struct {
	mu       sync.Mutex
	room     int   // 0.01 °C
	setpoint int   // 0.01 °C
	sets     []int // setpoints received, in °C
}

func (f *fakeGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path {
	case "/heaterlist.json":
		fmt.Fprint(w, `{"heaterlist": ["1234", null, null, null, null, null, null, null]}`)
	case "/data.json":
		if sp := r.URL.Query().Get("setpoint"); sp != "" {
			v, _ := strconv.Atoi(sp)
			f.sets = append(f.sets, v/10+5)
		}
		fmt.Fprintf(w, `{"nodenr": 1, "ch_pressure_lsb": 134, "ch_pressure_msb": 0, "IO": 8,
			"room_temp_1_lsb": %d, "room_temp_1_msb": %d,
			"room_temp_set_1_lsb": %d, "room_temp_set_1_msb": %d}`,
			f.room%256, f.room/256, f.setpoint%256, f.setpoint/256)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeGateway) took() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int(nil), f.sets...)
}

func TestBoiler(t *testing.T) {
	gw := &fakeGateway{room: 2240, setpoint: 1500}
	srv := httptest.NewServer(gw)
	defer srv.Close()

	d := &Daemon{}
	d.devices = devices{file: &NetworkFile{Devices: []*netDevice{
		{IEEE: 1, Short: 0x1001, Model: "TRVZB"},
		{IEEE: 2, Short: 0x1002, Model: "SNZB-02P"},
		{IEEE: 3, Short: 0x1003, Model: "TRVZB"},
	}}}
	cfg := parseConfig(t, `
[boiler]
incomfort = "`+strings.TrimPrefix(srv.URL, "http://")+`"
[devices.office]
ieee = "00:00:00:00:00:00:00:01"
room = "office"
[devices.office-sensor]
ieee = "00:00:00:00:00:00:00:02"
room = "office"
[devices.guest]
ieee = "00:00:00:00:00:00:00:03"
room = "guest"
`)
	d.devices.setConfig(cfg)
	d.rooms.init()
	d.rooms.targets["office"] = &roomTarget{Target: 2200}
	d.rooms.targets["guest"] = &roomTarget{Target: 2270} // at 23.00: within the boost range (22.70 + 0.5)

	report := func(short, cluster, id uint16, typ byte, n int64) {
		d.live.update(&ZCLMessage{Peer: short, Endpoint: 1, Cluster: cluster,
			Header: zcl.Header{Command: zcl.ReportAttributes},
			Attrs:  []zcl.Attr{{ID: id, Type: typ, N: uint64(n)}}}, time.Now())
	}
	office := func(centi int64) { report(0x1002, clusterTemperature, 0, zcl.TypeInt16, centi) }
	heating := func(on bool) {
		n := int64(0)
		if on {
			n = 1
		}
		report(0x1001, clusterThermostat, attrRunningState, zcl.TypeBitmap16, n)
	}
	report(0x1003, clusterThermostat, attrLocalTemp, zcl.TypeInt16, 2300) // guest: warm enough
	step := func(wantSets ...int) {
		t.Helper()
		d.readGateway()
		d.decideHeat()
		time.Sleep(100 * time.Millisecond) // the set is sent in the background
		got := gw.took()
		if fmt.Sprint(got) != fmt.Sprint(wantSets) {
			t.Fatalf("thermostat sets %v, want %v", got, wantSets)
		}
	}

	// Office at 22.10, above its target 22: no demand even though its
	// knob is (still) heating; the thermostat already is at 15.
	office(2210)
	heating(true)
	step()
	// 21.60, but its knob isn't heating: still nothing.
	office(2160)
	heating(false)
	step()
	// Knob heating: thermostat to ceil(22.40 + 1) = 24.
	heating(true)
	step(24)
	if b := d.Boiler(); fmt.Sprint(b.Demand) != "[office]" || b.Want != 24 {
		t.Fatalf("status %+v", b)
	}
	// Guest, at 23.00 with target 22.70, takes heat too: its knobs get 23.20.
	if !d.rooms.boosted["guest"] || d.rooms.knobSetpoint("guest", 0, d.rooms.targets["guest"]) != 2320 {
		t.Fatalf("guest not boosted: %v", d.rooms.boosted)
	}
	// 21.95: still below 22 with the knob open, so still heating; the
	// thermostat hasn't taken it yet, but we don't resend within boilerFix.
	office(2195)
	step(24)
	// The living room warms: raised.
	gw.mu.Lock()
	gw.setpoint, gw.room = 2400, 2330
	gw.mu.Unlock()
	step(24, 25)
	// The living room cools a bit to 23.10 (24.10 + gap): 25 stays.
	gw.mu.Lock()
	gw.setpoint, gw.room = 2500, 2310
	gw.mu.Unlock()
	step(24, 25)
	// 22.95 is only just below the step: 25 stays. 22.70 is clearly below
	// it: lowered to 24.
	gw.mu.Lock()
	gw.room = 2295
	gw.mu.Unlock()
	step(24, 25)
	gw.mu.Lock()
	gw.room = 2270
	gw.mu.Unlock()
	step(24, 25, 24)
	// 22.00: done, back to 15, and the boost is over.
	office(2200)
	step(24, 25, 24, 15)
	if len(d.rooms.boosted) != 0 {
		t.Fatalf("still boosted: %v", d.rooms.boosted)
	}
	// The gateway loses the thermostat: 0x7fff. Nothing is sent meanwhile.
	gw.mu.Lock()
	gw.room, gw.setpoint = 0x7fff, 0x7fff
	gw.mu.Unlock()
	step(24, 25, 24, 15)
	if d.Boiler().Error == "" {
		t.Fatal("no error for 327.67 °C")
	}
	gw.mu.Lock()
	gw.room, gw.setpoint = 2270, 1500
	gw.mu.Unlock()
	step(24, 25, 24, 15)
	// The clock program puts it at 22: corrected after boilerFix.
	gw.mu.Lock()
	gw.setpoint = 2200
	gw.mu.Unlock()
	step(24, 25, 24, 15)
	d.boiler.mu.Lock()
	d.boiler.lastSet = time.Now().Add(-time.Hour)
	d.boiler.mu.Unlock()
	step(24, 25, 24, 15, 15)
	// A room that is off never asks for heat.
	d.rooms.targets["office"].Off = true
	office(1800)
	step(24, 25, 24, 15, 15)
}

// With only an OTGW (no LAN2RF) the demand is still worked out: the OTGW
// steers by it.
func TestBoilerOTGWOnly(t *testing.T) {
	d := &Daemon{}
	d.devices = devices{file: &NetworkFile{Devices: []*netDevice{
		{IEEE: 1, Short: 0x1001, Model: "TRVZB"},
		{IEEE: 2, Short: 0x1002, Model: "SNZB-02P"},
	}}}
	d.devices.setConfig(parseConfig(t, `
[boiler]
otgw = "127.0.0.1:1"
[devices.office]
ieee = "00:00:00:00:00:00:00:01"
room = "office"
[devices.office-sensor]
ieee = "00:00:00:00:00:00:00:02"
room = "office"
`))
	d.rooms.init()
	d.rooms.targets["office"] = &roomTarget{Target: 2200}
	report := func(short, cluster, id uint16, typ byte, n int64) {
		d.live.update(&ZCLMessage{Peer: short, Endpoint: 1, Cluster: cluster,
			Header: zcl.Header{Command: zcl.ReportAttributes},
			Attrs:  []zcl.Attr{{ID: id, Type: typ, N: uint64(n)}}}, time.Now())
	}
	report(0x1002, clusterTemperature, 0, zcl.TypeInt16, 2150)
	report(0x1001, clusterThermostat, attrRunningState, zcl.TypeBitmap16, 1)
	d.readGateway()
	d.decideHeat()
	if b := d.Boiler(); fmt.Sprint(b.Demand) != "[office]" || b.Gateway != "" || b.OTGW == nil {
		t.Fatalf("status %+v", b)
	}
	report(0x1002, clusterTemperature, 0, zcl.TypeInt16, 2210)
	d.decideHeat()
	if b := d.Boiler(); len(b.Demand) != 0 {
		t.Fatalf("status %+v", b)
	}
}
