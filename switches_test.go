package madhumakkhi

import (
	"testing"
	"time"

	"github.com/bwesterb/madhumakkhi/zcl"
)

func TestSwitches(t *testing.T) {
	d := &Daemon{}
	d.devices = devices{file: &NetworkFile{Devices: []*netDevice{
		{IEEE: 1, Short: 0x1001},
		{IEEE: 2, Short: 0x1002, Model: "SNZB-02P"},
	}}}
	d.devices.setConfig(parseConfig(t, `
[devices.lamp]
ieee = "00:00:00:00:00:00:00:01"
homekit = "light"
[devices.sensor]
ieee = "00:00:00:00:00:00:00:02"
`))
	if len(d.Switches()) != 0 {
		t.Fatal("a switch without a model")
	}
	// It answers our question for its model.
	d.watchModel(&ZCLMessage{Peer: 0x1001, Endpoint: 1, Cluster: clusterBasic,
		Header: zcl.Header{Command: zcl.ReadAttributesResponse},
		Read:   []zcl.ReadResult{{Status: zcl.StatusSuccess, Attr: zcl.Attr{ID: attrModel, Type: zcl.TypeString, B: []byte("S60ZBTPF")}}}})
	report := func(cluster, id uint16, typ byte, n int64) {
		d.live.update(&ZCLMessage{Peer: 0x1001, Endpoint: 1, Cluster: cluster,
			Header: zcl.Header{Command: zcl.ReportAttributes},
			Attrs:  []zcl.Attr{{ID: id, Type: typ, N: uint64(n)}}}, time.Now())
	}
	report(clusterOnOff, attrOnOff, zcl.TypeBool, 1)
	report(clusterElectrical, attrVoltage, zcl.TypeUint16, 23783)
	report(clusterElectrical, 0x0601, zcl.TypeUint16, 100)
	report(clusterElectrical, attrPower, zcl.TypeInt16, 42)
	report(clusterMetering, attrEnergy, zcl.TypeUint48, 1234)
	report(clusterMetering, 0x0302, zcl.TypeUint24, 1000)
	l := d.Switches()
	if len(l) != 1 {
		t.Fatalf("switches %+v", l)
	}
	s := l[0]
	if s.Name != "lamp" || s.HomeKit != "light" || s.On == nil || !*s.On || *s.Power != 42 || *s.Voltage != 237.83 || *s.Energy != 1.234 || s.Current != nil {
		t.Fatalf("switch %+v", s)
	}
	if err := d.SetSwitch("sensor", true); err == nil {
		t.Error("switched a sensor")
	}
}

func TestConfigHomeKitKind(t *testing.T) {
	c := &Config{Devices: map[string]*DeviceConfig{"x": {IEEE: 1, HomeKit: "fan"}}}
	if c.index() == nil {
		t.Error("homekit = fan accepted")
	}
}
