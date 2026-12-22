package main

import (
	"strings"
	"testing"
	"time"

	"github.com/bwesterb/madhumakkhi"
	"github.com/bwesterb/madhumakkhi/zcl"
)

func TestMunin(t *testing.T) {
	now := time.Date(2026, 11, 28, 23, 30, 0, 0, time.UTC)
	val := func(cl, id uint16, typ byte, n int64) madhumakkhi.Value {
		return madhumakkhi.Value{Endpoint: 1, Cluster: cl, Attr: zcl.Attr{ID: id, Type: typ, N: uint64(n)}}
	}
	l := []madhumakkhi.DeviceStatus{
		{Device: madhumakkhi.Device{Name: "office", Model: "TRVZB", Short: 0x450f}, LastSeen: now.Add(-90 * time.Second), LinkQuality: 142, FailedNudges: 3,
			Values: []madhumakkhi.Value{val(0x0201, 0x0000, zcl.TypeInt16, 2480), val(0x0201, 0x0012, zcl.TypeInt16, 1500),
				val(0x0201, 0x0029, zcl.TypeBitmap16, 1), val(0x0001, 0x0021, zcl.TypeUint8, 200)}},
		{Device: madhumakkhi.Device{Name: "baby-sensor", Model: "SNZB-02P", Short: 0xe2eb, Room: "baby"}},
		{Device: madhumakkhi.Device{Name: "baby", Model: "TRVZB", Short: 0xb8a0, Room: "baby"},
			Values: []madhumakkhi.Value{val(0x0201, 0x0000, zcl.TypeInt16, 2310), val(0xfc11, 0x600e, zcl.TypeUint8, 1)}},
		{Device: madhumakkhi.Device{Short: 0x1234}}, // unnamed: left out
	}
	var b strings.Builder
	writeMunin(&b, l, false, now)
	out := b.String()
	for _, want := range []string{
		"multigraph madhumakkhi_temperature\noffice_knob.value 24.80\noffice_set.value 15.00\nbaby_sensor.value U\nbaby_set.value U\n",
		"multigraph madhumakkhi_heating\noffice.value 1\n",
		"multigraph madhumakkhi_stuck\noffice.value 3\nbaby.value 0\n",
		"office.value 100.0\nbaby_sensor.value U\n",
		"multigraph madhumakkhi_lqi\noffice.value 142\nbaby_sensor.value U\n",
		"multigraph madhumakkhi_seen\noffice.value 1.5\nbaby_sensor.value U\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "baby_knob") {
		t.Error("knob temperature graphed in a room with a sensor")
	}
	if strings.Contains(out, "short_1234") {
		t.Error("unnamed device graphed")
	}
	b.Reset()
	writeMunin(&b, l, true, now)
	conf := b.String()
	for _, want := range []string{
		"graph_category heating\n",
		"office_knob.label office: knob\noffice_knob.draw LINE1\noffice_knob.colour 1f77b4\noffice_set.label office: setpoint\noffice_set.draw LINE1\noffice_set.colour aec7e8\n",
		"baby_sensor.label baby: room\nbaby_sensor.draw LINE2\nbaby_sensor.colour ff7f0e\n",
		"office.warning 20:\n",
		"office.warning 2\nbaby.label",
		"office.warning 180\noffice.critical 720\n",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("config missing %q in\n%s", want, conf)
		}
	}
}

func TestMuninBoiler(t *testing.T) {
	var b strings.Builder
	writeBoiler(&b, madhumakkhi.BoilerStatus{}, false)
	if b.Len() != 0 {
		t.Error("graphed without a gateway")
	}
	st := madhumakkhi.BoilerStatus{Gateway: "10.0.20.10", Seen: time.Now(), BurnSeconds: 90.4, PumpSeconds: 120, Starts: 3}
	writeBoiler(&b, st, false)
	if want := "multigraph madhumakkhi_boiler\nburning.value 90\ntapping.value 0\npumping.value 120\nmultigraph madhumakkhi_boiler_starts\nstarts.value 3\n"; b.String() != want {
		t.Errorf("got\n%s", b.String())
	}
	b.Reset()
	writeBoiler(&b, st, true)
	if !strings.Contains(b.String(), "burning.type DERIVE\nburning.min 0\nburning.cdef burning,100,*\n") {
		t.Errorf("config\n%s", b.String())
	}
	// Only an OTGW: burner and hot water from it, no pump.
	b.Reset()
	ot := madhumakkhi.BoilerStatus{OTGW: &madhumakkhi.OTGWStatus{Seen: time.Now(), FlameSeconds: 61.6,
		HotWaterSeconds: 10, Starts: 59300, HeatingBurns: 2, HotWaterBurns: 5}}
	writeBoiler(&b, ot, false)
	out := b.String()
	for _, want := range []string{"multigraph madhumakkhi_boiler\nburning.value 62\ntapping.value 10\nmultigraph madhumakkhi_boiler_starts\nboiler.value 59300\nheating.value 2\nhotwater.value 5\n",
		"multigraph madhumakkhi_otgw_modulation\nburning.value 62\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "pumping") || strings.Contains(out, "starts.value") {
		t.Errorf("LAN2RF fields without one:\n%s", out)
	}
	b.Reset()
	writeBoiler(&b, ot, true)
	if strings.Contains(b.String(), "pumping.label") || !strings.Contains(b.String(), "graph_order burning modulation") {
		t.Errorf("config\n%s", b.String())
	}
}

func TestWidth(t *testing.T) {
	for s, w := range map[string]int{"idle": 4, "🔥 heating": 10, "°C": 2, "🔥 heating +boost": 17} {
		if got := width(s); got != w {
			t.Errorf("width(%q) = %d, want %d", s, got, w)
		}
	}
}
