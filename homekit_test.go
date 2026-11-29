package madhumakkhi

import (
	"testing"
	"time"

	"github.com/brutella/hap/characteristic"
	"github.com/bwesterb/madhumakkhi/zcl"
)

func TestHomeKit(t *testing.T) {
	d := &Daemon{}
	d.boiler.poke = make(chan struct{}, 1)
	d.devices = devices{file: &NetworkFile{Devices: []*netDevice{
		{IEEE: 1, Short: 0x1001, Model: "TRVZB"},
		{IEEE: 2, Short: 0x1002, Model: "SNZB-02P"},
		{IEEE: 3, Short: 0x1003, Model: "SNZB-02P"},
	}}}
	d.devices.setConfig(parseConfig(t, `
[devices.office]
ieee = "00:00:00:00:00:00:00:01"
room = "office"
[devices.office-sensor]
ieee = "00:00:00:00:00:00:00:02"
room = "office"
[devices.bathroom-sensor]
ieee = "00:00:00:00:00:00:00:03"
room = "bathroom"
`))
	d.rooms.init()
	d.rooms.targets["office"] = &roomTarget{Target: 2150}
	report := func(short, cluster, id uint16, typ byte, n int64) {
		d.live.update(&ZCLMessage{Peer: short, Endpoint: 1, Cluster: cluster,
			Header: zcl.Header{Command: zcl.ReportAttributes},
			Attrs:  []zcl.Attr{{ID: id, Type: typ, N: uint64(n)}}}, time.Now())
	}
	report(0x1001, clusterThermostat, attrRunningState, zcl.TypeBitmap16, 1)
	report(0x1001, 0x0001, 0x0021, zcl.TypeUint8, 200)
	report(0x1002, clusterTemperature, 0, zcl.TypeInt16, 2080)
	report(0x1002, 0x0405, 0, zcl.TypeUint16, 3550)
	report(0x1002, 0x0001, 0x0021, zcl.TypeUint8, 30) // 15 %
	report(0x1003, clusterTemperature, 0, zcl.TypeInt16, 2610)

	_, accs, rooms := d.homekitAccessories()
	if len(accs) != 2 || rooms[0].name != "bathroom" || rooms[1].name != "office" || rooms[0].therm != nil {
		t.Fatalf("rooms %v", rooms)
	}
	if accs[0].Id == accs[1].Id || accs[1].Id != accessoryID("office") {
		t.Fatal("accessory IDs")
	}
	d.refreshHomeKit(rooms)
	bath, office := rooms[0], rooms[1]
	if bath.temp.Value() != 26.1 {
		t.Errorf("bathroom %v °C", bath.temp.Value())
	}
	th := office.therm
	if th.CurrentTemperature.Value() != 20.8 || th.TargetTemperature.Value() != 21.5 || office.hum.Value() != 35.5 {
		t.Errorf("office %v °C, target %v, %v %%", th.CurrentTemperature.Value(), th.TargetTemperature.Value(), office.hum.Value())
	}
	if th.CurrentHeatingCoolingState.Value() != characteristic.CurrentHeatingCoolingStateHeat ||
		th.TargetHeatingCoolingState.Value() != characteristic.TargetHeatingCoolingStateHeat {
		t.Error("office not heating")
	}
	if office.battery.BatteryLevel.Value() != 15 || office.battery.StatusLowBattery.Value() != characteristic.StatusLowBatteryBatteryLevelLow {
		t.Errorf("office battery %d", office.battery.BatteryLevel.Value())
	}

	// Turned off (SetRoom would also write to the knob).
	d.rooms.targets["office"].Off = true
	d.refreshHomeKit(rooms)
	if th.TargetHeatingCoolingState.Value() != characteristic.TargetHeatingCoolingStateOff {
		t.Error("office not off")
	}
}
