package madhumakkhi

import (
	"context"
	"hash/fnv"
	"log"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/brutella/hap"
	"github.com/brutella/hap/accessory"
	"github.com/brutella/hap/characteristic"
	"github.com/brutella/hap/service"
)

// HomeKit: one bridge with a thermostat per room with knobs, a
// temperature (and humidity) sensor per other room with a sensor, and an
// outlet or light per switch, and the ventilation fan. Rooms show the lowest battery among their
// devices. The accessories are fixed when the daemon starts: a new room
// or switch needs a restart.

// HomeKitConfig is the [homekit] section.
type HomeKitConfig struct {
	Pin    string   `toml:"pin"`    // eight digits
	Addr   string   `toml:"addr"`   // host:port to listen on
	Ifaces []string `toml:"ifaces"` // interfaces to announce on (mDNS)
}

const (
	// Changes come in bunches, and a switch takes a moment to report that it
	// did what HomeKit asked: wait this long before showing them.
	homekitSettle = 300 * time.Millisecond
	lowBattery    = 20 // %
)

type hkRoom struct {
	name    string
	therm   *service.Thermostat // nil for a sensor-only room
	temp    *characteristic.CurrentTemperature
	hum     *characteristic.CurrentRelativeHumidity
	battery *service.BatteryService
}

type hkSwitch struct {
	name  string
	on    *characteristic.On
	inUse *characteristic.OutletInUse // nil for a light
}

// hkFan is the ventilation: on while it does more than low. The fan is never
// really off: off means automatic, and on means high for a while.
type hkFan struct {
	a      *accessory.A
	active *characteristic.Active
	speed  *characteristic.RotationSpeed
}

func (d *Daemon) homekitFan() *hkFan {
	f := &hkFan{a: accessory.New(accessory.Info{Name: "Ventilation", Manufacturer: "madhumakkhi", Model: "fan", SerialNumber: "fan"}, accessory.TypeFan)}
	s := service.NewFanV2()
	f.active, f.speed = s.Active, characteristic.NewRotationSpeed()
	s.AddC(f.speed.C)
	f.a.AddS(s.S)
	f.a.Id = accessoryID("fan:ventilation")
	set := func(req FanRequest, r *http.Request) {
		req.Source = homekitSource(r)
		if err := d.SetFan(req); err != nil {
			log.Printf("homekit: %v", err)
			d.pokeHomeKit() // it shows what was asked
		}
	}
	f.speed.OnValueUpdate(func(v, _ float64, r *http.Request) {
		if r == nil {
			return // our own update
		}
		if v < fanMin {
			set(FanRequest{Auto: true}, r)
		} else {
			set(FanRequest{Percent: int(v)}, r)
		}
	})
	f.active.OnValueUpdate(func(v, _ int, r *http.Request) {
		if r == nil {
			return
		}
		if v == characteristic.ActiveInactive {
			set(FanRequest{Auto: true}, r)
		} else if st := d.Fan(); st.Chosen == 0 && st.Percent <= fanLow {
			// Without a choice of speed; one sent along may come before or after.
			set(FanRequest{Percent: fanHigh}, r)
		}
	})
	return f
}

func (f *hkFan) refresh(st FanStatus) {
	if st.Seen.IsZero() {
		return
	}
	// What the fan should do: it follows within a second or so, and until then
	// the old speed would undo what someone just picked in HomeKit.
	p := st.Auto
	if st.Chosen != 0 {
		p = st.Chosen
	}
	active := characteristic.ActiveInactive
	if p > fanLow {
		active = characteristic.ActiveActive
	}
	f.active.SetValue(active)
	f.speed.SetValue(float64(p))
}

// pokeHomeKit has the accessories updated.
func (d *Daemon) pokeHomeKit() {
	select {
	case d.homekit <- struct{}{}:
	default:
	}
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
	bridge, accs, rooms, sws := d.homekitAccessories()
	var hf *hkFan
	if d.fanConfig().Host != "" {
		hf = d.homekitFan()
		accs = append(accs, hf.a)
	}
	srv, err := hap.NewServer(hap.NewFsStore(db), bridge, accs...)
	if err != nil {
		return err
	}
	srv.Pin, srv.Addr, srv.Ifaces = cfg.Pin, cfg.Addr, cfg.Ifaces

	go func() {
		for {
			d.refreshHomeKit(rooms, sws)
			if hf != nil {
				hf.refresh(d.Fan())
			}
			select {
			case <-d.homekit:
			case <-ctx.Done():
				return
			}
			time.Sleep(homekitSettle)
		}
	}()
	log.Printf("homekit: %d rooms and %d switches on %s", len(rooms), len(sws), cfg.Addr)
	return srv.ListenAndServe(ctx)
}

// homekitAccessories makes the bridge and an accessory per room.
func (d *Daemon) homekitAccessories() (*accessory.A, []*accessory.A, []*hkRoom, []*hkSwitch) {
	bridge := accessory.NewBridge(accessory.Info{Name: "madhumakkhi", Manufacturer: "madhumakkhi", Model: "bridge"})
	bridge.Id = 1

	var rooms []*hkRoom
	var accs []*accessory.A
	knobs := knobRooms(d.devices.list())
	sensorRooms := map[string]bool{}
	for _, dev := range d.devices.list() {
		if dev.Room != "" && !isKnobModel(dev.Model) && !isSwitchModel(dev.Model) && knobs[dev.Room] == nil {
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
			th.TargetTemperature.OnCValueUpdate(func(_ *characteristic.C, nv, _ interface{}, req *http.Request) {
				v, ok := nv.(float64)
				if req == nil || !ok {
					return // our own update
				}
				on := false
				if err := d.SetRoom(name, RoomRequest{Target: &v, Off: &on, Source: homekitSource(req)}); err != nil {
					log.Printf("homekit: %s: %v", name, err)
					d.pokeHomeKit() // it shows what was asked
				}
			})
			th.TargetHeatingCoolingState.OnCValueUpdate(func(_ *characteristic.C, nv, _ interface{}, req *http.Request) {
				v, ok := nv.(int)
				if req == nil || !ok {
					return
				}
				off := v == characteristic.TargetHeatingCoolingStateOff
				if err := d.SetRoom(name, RoomRequest{Off: &off, Source: homekitSource(req)}); err != nil {
					log.Printf("homekit: %s: %v", name, err)
					d.pokeHomeKit() // it shows what was asked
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

	var sws []*hkSwitch
	for _, dev := range d.switchList() {
		if dev.HomeKit == "none" {
			continue
		}
		name := dev.Name
		info := accessory.Info{Name: title(name), Manufacturer: "madhumakkhi", Model: "switch", SerialNumber: name}
		s := &hkSwitch{name: name}
		var a *accessory.A
		if dev.HomeKit == "light" {
			l := accessory.NewLightbulb(info)
			a, s.on = l.A, l.Lightbulb.On
		} else {
			o := accessory.NewOutlet(info)
			a, s.on, s.inUse = o.A, o.Outlet.On, o.Outlet.OutletInUse
		}
		s.on.OnValueRemoteUpdate(func(on bool) {
			if err := d.SetSwitch(name, on); err != nil {
				log.Printf("homekit: %s: %v", name, err)
				d.pokeHomeKit() // it shows what was asked
			}
		})
		a.Id = accessoryID("switch:" + name)
		sws = append(sws, s)
		accs = append(accs, a)
	}
	return bridge.A, accs, rooms, sws
}

// refreshHomeKit copies the rooms' current state into the accessories.
func (d *Daemon) refreshHomeKit(rooms []*hkRoom, sws []*hkSwitch) {
	byName := map[string]Switch{}
	for _, s := range d.Switches() {
		byName[s.Name] = s
	}
	for _, hs := range sws {
		s, ok := byName[hs.name]
		if !ok {
			continue
		}
		if s.On != nil {
			hs.on.SetValue(*s.On)
		}
		if hs.inUse != nil {
			hs.inUse.SetValue(s.On != nil && *s.On && s.Power != nil && *s.Power > inUseWatts)
		}
	}
	d.refreshRooms(rooms)
}

func (d *Daemon) refreshRooms(rooms []*hkRoom) {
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
				if v, ok := d.live.get(short, clusterHumidity, 0x0000); ok {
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

// homekitSource names the controller that changed a value: its address
// (an iPhone, or a home hub running an automation).
func homekitSource(req *http.Request) string {
	host, _, err := net.SplitHostPort(req.RemoteAddr)
	if err != nil {
		host = req.RemoteAddr
	}
	return "homekit " + host
}
