package madhumakkhi

import (
	"fmt"
	"log"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bwesterb/go-incomfort"
)

// The boiler fires only when the InComfort (Honeywell) thermostat in the
// living room asks for heat. While a room asks for heat, we set that
// thermostat's setpoint (through the LAN2RF gateway) above its own room
// temperature, so it does; otherwise to boilerIdle, so it doesn't.
//
// A room asks for heat while a knob in it reports heating (its valve is
// open) and it is below its target.
const (
	boilerPoll  = 30 * time.Second
	boilerIdle  = 15               // °C: the thermostat's setpoint while no room asks for heat
	boilerMax   = 28               // °C
	boilerFix   = 10 * time.Minute // between corrections of the same setpoint
	boilerLower = 0.2              // °C: lower the setpoint only this far past the step
)

// boilerGap is how far above its room temperature we set the thermostat:
// the further, the hotter the water it asks for. It can depend on how
// many rooms ask for heat. The thermostat rounds down to whole degrees, so
// the gap is between gap and gap+1.
func boilerGap(rooms int) float64 { return 1 }

// BoilerStatus is the answer to GET /boiler.
type BoilerStatus struct {
	Gateway  string      `json:"gateway"`
	Error    string      `json:"error,omitempty"` // the gateway's, if it doesn't answer
	Seen     time.Time   `json:"seen,omitzero"`   // last good reading
	RoomTemp float64     `json:"room_temp"`       // the thermostat's
	Setpoint float64     `json:"setpoint"`        // the thermostat's
	Want     int         `json:"want"`            // what we set it to
	FlowTemp float64     `json:"flow_temp"`
	Pressure float64     `json:"pressure"`
	Burning  bool        `json:"burning"`
	Pumping  bool        `json:"pumping"`
	Tapping  bool        `json:"tapping"` // hot water
	Display  string      `json:"display"`
	Demand   []string    `json:"demand,omitempty"` // rooms asking for heat
	OTGW     *OTGWStatus `json:"otgw,omitempty"`

	// Counters since the daemon started, from the readings: seconds in
	// each state (the state of a reading counts until the next one), and
	// burner starts.
	BurnSeconds float64 `json:"burn_seconds"`
	PumpSeconds float64 `json:"pump_seconds"`
	TapSeconds  float64 `json:"tap_seconds"`
	Starts      uint64  `json:"starts"`
}

type boiler struct {
	mu      sync.Mutex
	host    string
	heater  *incomfort.Heater
	status  BoilerStatus
	want    int
	lastSet time.Time
	setWant int // what we last sent
	poke    chan struct{}
	done    chan struct{} // closed when runBoiler has stopped
}

// boilerHost returns the gateway from the config; "" if none.
func (ds *devices) boilerHost() string {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if ds.cfg == nil {
		return ""
	}
	return ds.cfg.Boiler.InComfort
}

// HomeKit returns the [homekit] section of the config.
func (d *Daemon) HomeKit() HomeKitConfig {
	d.devices.mu.Lock()
	defer d.devices.mu.Unlock()
	if d.devices.cfg == nil {
		return HomeKitConfig{}
	}
	return d.devices.cfg.HomeKit
}

// pokeBoiler asks the boiler loop to look at the rooms again.
func (d *Daemon) pokeBoiler() {
	select {
	case d.boiler.poke <- struct{}{}:
	default:
	}
}

// runBoiler reads the gateway every minute and decides on heat after every
// reading and when poked, while the stick is up.
func (d *Daemon) runBoiler() {
	defer close(d.boiler.done)
	t := time.NewTicker(boilerPoll)
	defer t.Stop()
	d.readGateway()
	for {
		d.decideHeat()
		select {
		case <-t.C:
			d.readGateway()
			d.decideHeat()
			d.steerOTGW(time.Now())
		case <-d.boiler.poke:
		case <-d.conn.Done():
			return
		}
	}
}

func (d *Daemon) readGateway() {
	host := d.devices.boilerHost()
	b := &d.boiler
	b.mu.Lock()
	if host != b.host {
		b.host, b.heater = host, nil
		b.status = BoilerStatus{Gateway: host}
	}
	h := b.heater
	b.mu.Unlock()
	if host == "" {
		return
	}
	var err error
	if h == nil {
		var hs []incomfort.Heater
		if hs, err = incomfort.NewGateway(host).Heaters(); err == nil {
			if len(hs) == 0 {
				err = fmt.Errorf("no heaters")
			} else {
				h = &hs[0]
			}
		}
	} else {
		c := *h // decideHeat reads b.heater meanwhile
		err = c.Update()
		h = &c
	}
	// Right after a reboot the gateway reports (near) zero for everything.
	if err == nil && h.Pressure < 0.1 && h.RoomTemp < 1 {
		err = fmt.Errorf("implausible reading (rebooting?)")
	}
	// Without word from the thermostat it reports 327.67 (0x7fff) for its
	// temperature and setpoint: we can't steer then.
	if err == nil && (h.RoomTemp > 100 || h.Setpoint > 100) {
		err = fmt.Errorf("no thermostat readings (%.2f °C, setpoint %.2f °C)", h.RoomTemp, h.Setpoint)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err != nil {
		msg := fmt.Sprintf("gateway %s: %v", host, err)
		if msg != b.status.Error {
			log.Printf("boiler: %s", msg)
			b.status.Error = msg
		}
		return
	}
	if b.status.Error != "" {
		log.Printf("boiler: gateway %s answers again", host)
	}
	now := time.Now()
	prev := b.status
	b.heater = h
	b.status = BoilerStatus{
		Gateway: host, Seen: now,
		RoomTemp: round2(h.RoomTemp), Setpoint: round2(h.Setpoint), Want: b.want,
		FlowTemp: round2(h.HeaterTemp), Pressure: round2(h.Pressure),
		Burning: h.IsBurning, Pumping: h.IsPumping, Tapping: h.IsTapping,
		Display: h.DisplayCode, Demand: prev.Demand,
		BurnSeconds: prev.BurnSeconds, PumpSeconds: prev.PumpSeconds,
		TapSeconds: prev.TapSeconds, Starts: prev.Starts,
	}
	// Count the time since the last good reading in its state, if recent.
	if dt := now.Sub(prev.Seen).Seconds(); !prev.Seen.IsZero() && dt <= 3*boilerPoll.Seconds() {
		if prev.Burning {
			b.status.BurnSeconds += dt
		}
		if prev.Pumping {
			b.status.PumpSeconds += dt
		}
		if prev.Tapping {
			b.status.TapSeconds += dt
		}
		if h.IsBurning && !prev.Burning {
			b.status.Starts++
		}
	}
}

func round2(f float32) float64 { return math.Round(float64(f)*100) / 100 }

// decideHeat works out which rooms ask for heat, and sets the thermostat
// accordingly.
func (d *Daemon) decideHeat() {
	lan2rf, otgw := d.devices.boilerHost() != "", d.devices.otgwHost() != ""
	if !lan2rf && !otgw {
		return // we don't drive a boiler
	}
	rooms := d.Rooms()
	var asking, boost []string
	for _, r := range rooms {
		// The knob is the hysteresis: it opens just below its setpoint
		// (if need be nudged, see nudge.go) and closes at it.
		if !r.Off && r.Heating && r.Temperature != nil && *r.Temperature < r.Target {
			asking = append(asking, r.Name)
		}
	}
	if len(asking) > 0 {
		for _, r := range rooms {
			if !r.Off && r.Temperature != nil && !slices.Contains(asking, r.Name) &&
				*r.Temperature < r.Target+float64(roomBoost)/100 {
				boost = append(boost, r.Name)
			}
		}
	}
	sort.Strings(asking)
	if d.rooms.setBoost(boost) {
		if len(boost) > 0 {
			log.Printf("boiler: boost for %s", strings.Join(boost, ", "))
		} else {
			log.Printf("boiler: boost over")
		}
		go d.applyRooms()
	}
	b := &d.boiler
	b.mu.Lock()
	defer b.mu.Unlock()
	// The thermostat through the LAN2RF, if we have one and it answers.
	thermostat := lan2rf && b.heater != nil && b.status.Error == ""
	if !thermostat && !otgw {
		return // without a good reading we can't do anything sensible
	}
	if !thermostat {
		// The OTGW steers by the demand alone.
		if strings.Join(asking, ",") != strings.Join(b.status.Demand, ",") {
			if len(asking) > 0 {
				log.Printf("boiler: heat for %s", strings.Join(asking, ", "))
			} else {
				log.Printf("boiler: no room asks for heat")
			}
		}
		b.status.Demand = asking
		return
	}
	want := boilerIdle
	if otgw {
		// The OTGW steers; the thermostat is the fallback should we stop.
		want = otgwFallback
	} else if len(asking) > 0 {
		room := float64(b.heater.RoomTemp) + boilerGap(len(asking))
		want = int(math.Ceil(room))
		// While rooms ask, lower it only once clearly past the step, so it
		// doesn't flip at every whole degree.
		if len(b.status.Demand) > 0 && b.want > want && int(math.Ceil(room+boilerLower)) == b.want {
			want = b.want
		}
		want = min(max(want, boilerIdle), boilerMax)
	}
	if want != b.want || strings.Join(asking, ",") != strings.Join(b.status.Demand, ",") {
		if len(asking) > 0 {
			log.Printf("boiler: heat for %s (thermostat %d °C)", strings.Join(asking, ", "), want)
		} else if len(b.status.Demand) > 0 || b.want == 0 {
			log.Printf("boiler: no room asks for heat (thermostat %d °C)", want)
		}
	}
	b.want, b.status.Want, b.status.Demand = want, want, asking
	// The thermostat rounds down to whole degrees; its clock program may
	// change it. Set it when ours changed, else correct it now and then.
	have := int(math.Floor(float64(b.heater.Setpoint)))
	if have == want || (want == b.setWant && time.Since(b.lastSet) < boilerFix) {
		return
	}
	if want == b.setWant {
		log.Printf("boiler: thermostat at %d °C instead of %d: correcting", have, want)
	}
	b.setWant, b.lastSet = want, time.Now()
	h := b.heater
	go func() {
		if err := h.Set(float32(want)); err != nil {
			log.Printf("boiler: setting the thermostat to %d °C: %v", want, err)
		}
	}()
}

// Boiler returns what we know about the boiler.
func (d *Daemon) Boiler() BoilerStatus {
	d.boiler.mu.Lock()
	s := d.boiler.status
	d.boiler.mu.Unlock()
	s.Demand = append([]string(nil), s.Demand...)
	s.OTGW = d.OTGW()
	return s
}
