package madhumakkhi

import (
	"context"
	"hash/fnv"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/brutella/hap"
	"github.com/brutella/hap/accessory"
	"github.com/brutella/hap/characteristic"
	"github.com/brutella/hap/service"
)

// HomeKit: one bridge with a thermostat per room with knobs, and a
// temperature (and humidity) sensor per other room with a sensor. Each
// shows the lowest battery among the room's devices. The accessories are
// fixed when the daemon starts: a new room needs a restart.

// HomeKitConfig is the [homekit] section.
type HomeKitConfig struct {
	Pin    string   `toml:"pin"`    // eight digits
	Addr   string   `toml:"addr"`   // host:port to listen on
	Ifaces []string `toml:"ifaces"` // interfaces to announce on (mDNS)
}

const (
	homekitRefresh = 15 * time.Second
	lowBattery     = 20 // %
)

type hkRoom struct {
	name    string
	therm   *service.Thermostat // nil for a sensor-only room
	temp    *characteristic.CurrentTemperature
	hum     *characteristic.CurrentRelativeHumidity
	battery *service.BatteryService
}

// accessoryID is a stable ID for a room's accessory (1 is the bridge).
func accessoryID(room string) uint64 {
	h := fnv.New32a()
	h.Write([]byte(room))
	return uint64(h.Sum32()%(1<<30)) + 2
}

func title(s string) string {
	s = strings.ReplaceAll(s, "-", " ")
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// ServeHomeKit runs the HomeKit bridge until ctx is done. db is where it
// keeps its keys and pairings.
func (d *Daemon) ServeHomeKit(ctx context.Context, cfg HomeKitConfig, db string) error {
	bridge, accs, rooms := d.homekitAccessories()
	srv, err := hap.NewServer(hap.NewFsStore(db), bridge, accs...)
	if err != nil {
		return err
	}
	srv.Pin, srv.Addr, srv.Ifaces = cfg.Pin, cfg.Addr, cfg.Ifaces

	go func() {
		t := time.NewTicker(homekitRefresh)
		defer t.Stop()
		for {
			d.refreshHomeKit(rooms)
			select {
			case <-t.C:
			case <-ctx.Done():
				return
			}
		}
	}()
	log.Printf("homekit: %d rooms on %s", len(rooms), cfg.Addr)
	return srv.ListenAndServe(ctx)
}

// homekitAccessories makes the bridge and an accessory per room.
func (d *Daemon) homekitAccessories() (*accessory.A, []*accessory.A, []*hkRoom) {
	bridge := accessory.NewBridge(accessory.Info{Name: "madhumakkhi", Manufacturer: "madhumakkhi", Model: "bridge"})
	bridge.Id = 1

	var rooms []*hkRoom
	var accs []*accessory.A
	knobs := knobRooms(d.devices.list())
	sensorRooms := map[string]bool{}
	for _, dev := range d.devices.list() {
		if dev.Room != "" && !isKnobModel(dev.Model) && knobs[dev.Room] == nil {
			sensorRooms[dev.Room] = true
		}
	}
	var names []string
	for r := range knobs {
		names = append(names, r)
	}
	for r := range sensorRooms {
		names = append(names, r)
	}
	sort.Strings(names)
	for _, name := range names {
		info := accessory.Info{Name: title(name), Manufacturer: "madhumakkhi", Model: "room", SerialNumber: name}
		r := &hkRoom{name: name}
		var a *accessory.A
		if knobs[name] != nil {
			t := accessory.NewThermostat(info)
			a, r.therm, r.temp = t.A, t.Thermostat, t.Thermostat.CurrentTemperature
			th := t.Thermostat
			th.TargetTemperature.SetMinValue(float64(targetMin) / 100)
			th.TargetTemperature.SetMaxValue(float64(targetMax) / 100)
			th.TargetTemperature.SetStepValue(0.5)
			th.TargetHeatingCoolingState.ValidVals = []int{characteristic.TargetHeatingCoolingStateOff, characteristic.TargetHeatingCoolingStateHeat}
			th.CurrentHeatingCoolingState.ValidVals = []int{characteristic.CurrentHeatingCoolingStateOff, characteristic.CurrentHeatingCoolingStateHeat}
			th.TargetTemperature.OnValueRemoteUpdate(func(v float64) {
				on := false
				if err := d.SetRoom(name, RoomRequest{Target: &v, Off: &on}); err != nil {
					log.Printf("homekit: %s: %v", name, err)
				}
			})
			th.TargetHeatingCoolingState.OnValueRemoteUpdate(func(v int) {
				off := v == characteristic.TargetHeatingCoolingStateOff
				if err := d.SetRoom(name, RoomRequest{Off: &off}); err != nil {
					log.Printf("homekit: %s: %v", name, err)
				}
			})
			r.hum = characteristic.NewCurrentRelativeHumidity()
			th.AddC(r.hum.C)
		} else {
			t := accessory.NewTemperatureSensor(info)
			a, r.temp = t.A, t.TempSensor.CurrentTemperature
			hs := service.NewHumiditySensor()
			a.AddS(hs.S)
			r.hum = hs.CurrentRelativeHumidity
		}
		r.temp.SetMinValue(-20)
		r.battery = service.NewBatteryService()
		r.battery.ChargingState.SetValue(characteristic.ChargingStateNotChargeable)
		a.AddS(r.battery.S)
		a.Id = accessoryID(name)
		rooms = append(rooms, r)
		accs = append(accs, a)
	}

	return bridge.A, accs, rooms
}

// refreshHomeKit copies the rooms' current state into the accessories.
func (d *Daemon) refreshHomeKit(rooms []*hkRoom) {
	byName := map[string]Room{}
	for _, r := range d.Rooms() {
		byName[r.Name] = r
	}
	list := d.devices.list()
	for _, r := range rooms {
		// Temperature and humidity: the room's sensor, else (rooms with
		// knobs only) a knob's own.
		var temp, hum *float64
		if room, ok := byName[r.name]; ok {
			temp, hum = room.Temperature, room.Humidity
			th := r.therm
			th.TargetTemperature.SetValue(room.Target)
			cur, tgt := characteristic.CurrentHeatingCoolingStateOff, characteristic.TargetHeatingCoolingStateHeat
			if room.Off {
				tgt = characteristic.TargetHeatingCoolingStateOff
			} else if room.Heating {
				cur = characteristic.CurrentHeatingCoolingStateHeat
			}
			th.TargetHeatingCoolingState.SetValue(tgt)
			th.CurrentHeatingCoolingState.SetValue(cur)
		}
		battery := -1
		for _, dev := range list {
			if dev.Room != r.name {
				continue
			}
			short := uint16(dev.Short)
			if r.therm == nil && !isKnobModel(dev.Model) {
				if v, ok := d.live.get(short, clusterTemperature, 0x0000); ok {
					f := float64(v.Int()) / 100
					temp = &f
				}
				if v, ok := d.live.get(short, 0x0405, 0x0000); ok {
					f := float64(v.Int()) / 100
					hum = &f
				}
			}
			if v, ok := d.live.get(short, 0x0001, 0x0021); ok { // half percent
				if b := int(v.N / 2); battery < 0 || b < battery {
					battery = b
				}
			}
		}
		if temp != nil {
			r.temp.SetValue(*temp)
			if r.therm != nil {
				r.therm.CurrentTemperature.SetValue(*temp)
			}
		}
		if hum != nil {
			r.hum.SetValue(*hum)
		}
		if battery >= 0 {
			r.battery.BatteryLevel.SetValue(min(battery, 100))
			low := characteristic.StatusLowBatteryBatteryLevelNormal
			if battery < lowBattery {
				low = characteristic.StatusLowBatteryBatteryLevelLow
			}
			r.battery.StatusLowBattery.SetValue(low)
		}
	}
}
