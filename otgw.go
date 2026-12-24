package madhumakkhi

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
	"time"
)

// The OpenTherm Gateway (OTGW, OTGW-firmware on an ESP8266 with the PIC
// gateway firmware) sits between the thermostat and the boiler. We follow
// every OpenTherm message on its raw stream (TCP 25238) and steer the
// boiler's flow temperature with its control setpoint override: CS=°C and
// CH=0/1 through its REST API, repeated every 30 s. The gateway drops an
// override that isn't repeated within a minute and then passes on what the
// thermostat asks again, so if we stop, the thermostat takes over, at its
// own setting (or, with a LAN2RF, at otgwFallback).
//
// The flow temperature adapts:
//   - The boiler can't burn below ~7 kW. If the open radiators take less at
//     the current setpoint, the water overshoots it and the flame goes out:
//     we raise the setpoint (waterUp), and after a short burn wait a while
//     before the next (burnPause).
//   - If it burns steadily above its minimum modulation, the radiators take
//     more than the minimum: we lower it (waterDown every waterDownEvery),
//     for cooler return water and better condensing.
//   - Comfort: a floor that rises with how far the coldest asking room is
//     below its target, and a step up when an asking room doesn't warm.
//
// A heating period starts at the setpoint the previous one ended with.
const (
	otgwStreamPort = 25238
	otgwSilence    = time.Minute     // no line for this long: reconnect
	otgwBatch      = 80              // bytes to wait for, ~2 s: they come in ~14 pieces a second
	otgwStale      = 2 * time.Minute // no message for this long: don't steer
	otgwFallback   = 20              // °C: the thermostat's setpoint while we steer

	waterMin, waterMax = 40.0, 75.0 // °C
	waterStart         = 55.0
	// A heating period starts at the last setpoint, but at most this: a
	// high one from an evening with one room open needn't carry over.
	waterStartMax = 60.0
	// The efficiency raises stop here: above it we rather have on/off
	// burns with pauses (the pump keeps running) than poorer condensing.
	// Only the comfort floor and steps go higher.
	waterEffMax = 62.0
	waterUp     = 3.0 // after a burn the water ended above the setpoint
	// °C relative to the setpoint from which a burn's end counts as
	// overshoot: this boiler stops at about 1 °C above it, and the flow
	// temperature we see lags.
	overshoot = -1.0
	// A burn ending this soon after we lowered the setpoint ended because
	// of that: it doesn't count.
	afterLower     = 2 * time.Minute
	waterDown      = 1.0
	waterDownEvery = 5 * time.Minute
	modAboveMin    = 10.0 // %: modulating above the minimum
	shortBurn      = 10 * time.Minute
	burnPause      = 10 * time.Minute // after a short burn, from its end
	idleCS         = 10               // °C: CS while no room asks (with CH=0)

	comfortBase      = 45.0 // °C floor at no deficit,
	comfortPerDegree = 10.0 // plus this per °C the coldest asking room is below target
	// Sensors report in steps of 0.1–0.2 °C, so a slowly warming room can
	// show no rise for a while: judge over a long window.
	stallAfter    = 45 * time.Minute
	stallRise     = 0.1 // °C an asking room should rise in stallAfter
	comfortStep   = 2.0
	urgentDeficit = 2.0 // °C below target: no pause after short burns
)

// OTGWStatus is what we know from the OpenTherm Gateway, in GET /boiler.
type OTGWStatus struct {
	Host       string    `json:"host"`
	Connected  bool      `json:"connected"`
	Seen       time.Time `json:"seen,omitzero"` // last message
	Flame      bool      `json:"flame"`
	Heating    bool      `json:"heating"`   // CH active
	HotWater   bool      `json:"hot_water"` // DHW active
	Fault      bool      `json:"fault,omitempty"`
	Water      float64   `json:"water"`      // flow temperature, °C
	Setpoint   float64   `json:"setpoint"`   // the control setpoint the boiler got
	Thermostat float64   `json:"thermostat"` // the control setpoint the thermostat asked
	Modulation float64   `json:"modulation"` // %
	Pressure   float64   `json:"pressure"`   // bar
	Outside    float64   `json:"outside"`    // °C, as the boiler reports it
	HotWaterT  float64   `json:"hot_water_temp"`
	Starts     uint64    `json:"starts"`     // the boiler's burner start counter
	BurnHours  uint64    `json:"burn_hours"` // the boiler's burner hours counter
	// The thermostat's room temperature and setpoint (IDs 24 and 16).
	RoomTemp     float64 `json:"room_temp"`
	RoomSetpoint float64 `json:"room_setpoint"`
	// Seconds with the flame on and in hot-water mode since the daemon
	// started (for munin's share of time).
	FlameSeconds    float64 `json:"flame_seconds"`
	HotWaterSeconds float64 `json:"hot_water_seconds"`
	// Burns we saw end since the daemon started, by kind.
	HeatingBurns  uint64 `json:"heating_burns"`
	HotWaterBurns uint64 `json:"hot_water_burns"`
	// Our steering.
	Steering bool      `json:"steering"`
	Target   float64   `json:"target,omitempty"` // °C we ask (CS)
	CH       bool      `json:"ch"`               // burning allowed (not in a pause, when we pump only)
	Pause    time.Time `json:"pause,omitzero"`   // no burn before
	Reason   string    `json:"reason,omitempty"` // of the last change
}

type burnEnd struct {
	at       time.Time
	dur      time.Duration
	heating  bool // not hot water
	water    float64
	setpoint float64
}

type otgw struct {
	mu         sync.Mutex
	st         OTGWStatus
	flameFrom  time.Time // zero: no burn, or one we didn't see start
	statusSeen bool
	// The stream: down since, and whether we said so (the OTGW's Wi-Fi
	// drops it a few times a day for seconds; only longer is worth a line).
	downSince  time.Time
	downLogged bool
	cmdFails   int           // commands failed in a row
	dhwTime    time.Duration // of the current burn, with the hot-water bit
	lastStatus time.Time
	statusAt   time.Time // the last status message
	ends       []burnEnd

	// steering
	period     bool    // rooms ask
	sp         float64 // the adaptive setpoint (before the comfort floor)
	lastGood   float64
	lastDown   time.Time
	lastBump   time.Time
	lastLower  time.Time               // we lowered the setpoint
	statePath  string                  // where lastGood is kept across restarts
	history    map[string][]tempSample // asking rooms' temperatures
	overriding bool
	done       chan struct{} // closed when runOTGW has stopped
}

type tempSample struct {
	at time.Time
	t  float64
}

// otgwHost returns the OTGW from the config; "" if none.
func (ds *devices) otgwHost() string {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if ds.cfg == nil {
		return ""
	}
	return ds.cfg.Boiler.OTGW
}

var otMessageRE = regexp.MustCompile(`[TBRA][0-9A-F]{8}`)

// parseOT reads the OpenTherm messages in a line of the stream, as
// otmonitor shows them: source (T thermostat, B boiler, R and A the gateway
// to the boiler and to the thermostat), then the frame in hex. A line can
// hold two when the gateway dropped a newline.
func parseOT(line string) []otMessage {
	var out []otMessage
	for _, tok := range otMessageRE.FindAllString(line, -1) {
		b, err := hex.DecodeString(tok[1:])
		if err != nil {
			continue
		}
		out = append(out, otMessage{src: tok[0], typ: (b[0] >> 4) & 7, id: b[1], val: uint16(b[2])<<8 | uint16(b[3])})
	}
	return out
}

type otMessage struct {
	src, typ, id byte
	val          uint16
}

const (
	otReadAck  = 4
	otWriteAck = 5
	otWrite    = 1
)

func f88(v uint16) float64 { return float64(int16(v)) / 256 }

// handle notes one message.
func (o *otgw) handle(m otMessage, now time.Time) {
	st := &o.st
	st.Seen = now
	switch {
	case m.src == 'B' && (m.typ == otReadAck || m.typ == otWriteAck):
		switch m.id {
		case 0:
			lo := m.val & 0xff
			flame := lo&8 != 0
			// Time in the previous state; the boiler answers about every
			// second, so a longer gap is a dropped stream: count at most 5 s.
			if !o.statusAt.IsZero() {
				dt := min(now.Sub(o.statusAt), 5*time.Second).Seconds()
				if st.Flame {
					st.FlameSeconds += dt
				}
				if st.HotWater {
					st.HotWaterSeconds += dt
				}
			}
			o.statusAt = now
			st.Fault, st.Heating, st.HotWater = lo&1 != 0, lo&2 != 0, lo&4 != 0
			switch {
			case !o.statusSeen:
				// The first status since we started: a burn already going
				// has an unknown start, so its end doesn't count.
				o.statusSeen = true
			case flame && !st.Flame:
				o.flameFrom, o.dhwTime, o.lastStatus = now, 0, now
			case flame:
				// Time with the hot-water bit set counts for hot water: a
				// heating burn can end with a second of it.
				if st.HotWater {
					o.dhwTime += now.Sub(o.lastStatus)
				}
				o.lastStatus = now
			case !flame && st.Flame && !o.flameFrom.IsZero():
				dur := now.Sub(o.flameFrom)
				heating := o.dhwTime < dur/2
				if heating {
					st.HeatingBurns++
				} else {
					st.HotWaterBurns++
				}
				o.ends = append(o.ends, burnEnd{at: now, dur: dur, heating: heating,
					water: st.Water, setpoint: st.Setpoint})
				if len(o.ends) > 16 {
					o.ends = o.ends[1:]
				}
			}
			st.Flame = flame
		case 1:
			st.Setpoint = f88(m.val)
		case 16:
			st.RoomSetpoint = f88(m.val)
		case 24:
			st.RoomTemp = f88(m.val)
		case 17:
			st.Modulation = f88(m.val)
		case 18:
			st.Pressure = f88(m.val)
		case 25:
			st.Water = f88(m.val)
		case 26:
			st.HotWaterT = f88(m.val)
		case 27:
			st.Outside = f88(m.val)
		case 116:
			st.Starts = uint64(m.val)
		case 120:
			st.BurnHours = uint64(m.val)
		}
	case m.src == 'T' && m.typ == otWrite && m.id == 1:
		st.Thermostat = f88(m.val)
	}
}

// runOTGW follows the OTGW's stream while the stick is up.
func (d *Daemon) runOTGW() {
	defer close(d.ot.done)
	if d.RoomsPath != "" {
		d.ot.loadState(filepath.Join(filepath.Dir(d.RoomsPath), "otgw.json"))
	}
	delay := 5 * time.Second
	for {
		host := d.devices.otgwHost()
		if host != "" {
			start := time.Now()
			err := d.followOTGW(host)
			if time.Since(start) > time.Minute {
				delay = 5 * time.Second // it was connected: back off afresh
			}
			select {
			case <-d.conn.Done():
			default:
				d.ot.down(host, err, delay)
			}
			delay = min(delay*2, 5*time.Minute)
		}
		select {
		case <-time.After(delay):
		case <-d.conn.Done():
			<-d.boiler.done // it may be sending a setpoint
			d.ot.mu.Lock()
			was := d.ot.overriding
			d.ot.overriding = false
			d.ot.mu.Unlock()
			if was && host != "" {
				// The thermostat takes over now.
				if err := otgwCommand(host, "CS=0"); err != nil {
					log.Printf("otgw: handing back to the thermostat: %v", err)
				}
			}
			return
		}
		if host == "" {
			delay = 30 * time.Second
		}
	}
}

// wakeAfter has the kernel wake us only once n bytes have arrived (or the
// connection ends).
func wakeAfter(c *net.TCPConn, n int) error {
	raw, err := c.SyscallConn()
	if err != nil {
		return err
	}
	var err2 error
	err = raw.Control(func(fd uintptr) {
		err2 = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVLOWAT, n)
	})
	return errors.Join(err, err2)
}

func (d *Daemon) followOTGW(host string) error {
	c, err := net.DialTimeout("tcp", net.JoinHostPort(host, fmt.Sprint(otgwStreamPort)), 10*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := wakeAfter(c.(*net.TCPConn), otgwBatch); err != nil {
		log.Printf("otgw: SO_RCVLOWAT: %v", err) // works without, just wakes us more
	}
	go func() {
		<-d.conn.Done()
		c.Close()
	}()
	o := &d.ot
	o.mu.Lock()
	first := o.st.Host == ""
	o.st.Host, o.st.Connected = host, true
	logged := o.downLogged
	o.downSince, o.downLogged = time.Time{}, false
	o.mu.Unlock()
	if first || logged {
		log.Printf("otgw: following %s", host)
	}
	defer func() {
		o.mu.Lock()
		o.st.Connected = false
		o.mu.Unlock()
	}()
	r := bufio.NewReader(c)
	for {
		c.SetReadDeadline(time.Now().Add(otgwSilence))
		line, err := r.ReadString('\n')
		if err != nil {
			return err
		}
		if d.devices.otgwHost() != host {
			return fmt.Errorf("gateway changed in the config")
		}
		now := time.Now()
		o.mu.Lock()
		for _, m := range parseOT(line) {
			o.handle(m, now)
		}
		o.mu.Unlock()
	}
}

var otgwHTTP = &http.Client{Timeout: 8 * time.Second}

// otgwCommand sends a command to the gateway's PIC.
func otgwCommand(host, cmd string) error {
	body, _ := json.Marshal(map[string]string{"command": cmd})
	resp, err := otgwHTTP.Post("http://"+host+"/api/v2/otgw/commands", "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		return fmt.Errorf("%s: %s", cmd, resp.Status)
	}
	return nil
}

// steerOTGW runs every boilerPoll: it adapts the flow temperature and sends
// it (or heating off) to the gateway.
func (d *Daemon) steerOTGW(now time.Time) {
	host := d.devices.otgwHost()
	if host == "" {
		return
	}
	o := &d.ot
	demand := d.Boiler().Demand
	rooms := d.Rooms()

	o.mu.Lock()
	st := o.st
	ends := o.ends
	o.ends = nil
	fresh := !st.Seen.IsZero() && now.Sub(st.Seen) < otgwStale
	if !fresh {
		was := o.overriding
		o.overriding, o.st.Steering = false, false
		o.mu.Unlock()
		if was {
			log.Printf("otgw: no messages from %s: the thermostat takes over", host)
			otgwCommand(host, "CS=0")
		}
		return
	}
	asking := len(demand) > 0
	prevTarget, prevCH := o.st.Target, o.st.CH
	reason := ""
	if o.history == nil {
		o.history = make(map[string][]tempSample)
	}
	if asking && !o.period {
		o.period, o.sp = true, waterStart
		if o.lastGood != 0 {
			o.sp = math.Min(o.lastGood, waterStartMax)
		}
		o.history = make(map[string][]tempSample)
		reason = "rooms ask"
	}
	if !asking && o.period {
		o.period = false
		reason = "no room asks"
	}

	ch, target := false, 0.0
	if asking {
		// Efficiency: overshoot up, steady modulation down.
		for _, e := range ends {
			if e.at.Before(o.st.Pause) {
				continue // a burn in a pause (hot water, or the boiler's own) tells nothing
			}
			if e.heating && e.water >= e.setpoint+overshoot &&
				(o.lastLower.IsZero() || e.at.Sub(o.lastLower) >= afterLower) {
				// From what we asked: the comfort floor may be above sp.
				o.sp = math.Max(o.sp, math.Min(math.Max(o.sp, prevTarget)+waterUp, waterEffMax))
				reason = fmt.Sprintf("burn of %s ended at %.1f °C", e.dur.Round(time.Second), e.water)
				if e.dur < shortBurn {
					o.st.Pause = e.at.Add(burnPause)
				}
			}
		}
		// Comfort: the floor, and a step up for a room that doesn't warm,
		// but not while the boiler burns at its minimum with the water at
		// or above the setpoint: it can't give more then, and a higher
		// setpoint changes nothing.
		atMinimum := st.Flame && st.Modulation <= modAboveMin && st.Water >= o.st.Target-1
		deficit := 0.0
		for _, r := range rooms {
			if !contains(demand, r.Name) || r.Temperature == nil {
				continue
			}
			deficit = math.Max(deficit, r.Target-*r.Temperature)
			h := append(o.history[r.Name], tempSample{now, *r.Temperature})
			for len(h) > 1 && now.Sub(h[1].at) >= stallAfter {
				h = h[1:]
			}
			o.history[r.Name] = h
			if now.Sub(h[0].at) >= stallAfter && *r.Temperature-h[0].t < stallRise &&
				r.Target-*r.Temperature > 0.3 && now.Sub(o.lastBump) >= stallAfter && !atMinimum {
				o.sp += comfortStep
				o.lastBump = now
				reason = fmt.Sprintf("%s not warming (%.2f °C in %s)", r.Name, *r.Temperature-h[0].t, now.Sub(h[0].at).Round(time.Minute))
			}
		}
		for name := range o.history {
			if !contains(demand, name) {
				delete(o.history, name)
			}
		}
		// Down after the comfort step, which it mustn't undo.
		if st.Flame && st.Heating && !st.HotWater && st.Modulation > modAboveMin &&
			now.Sub(o.flameFrom) >= waterDownEvery && now.Sub(o.lastDown) >= waterDownEvery &&
			now.Sub(o.lastBump) >= waterDownEvery { // comfort wins
			o.sp -= waterDown
			o.lastDown = now
			reason = fmt.Sprintf("modulating at %.0f %%", st.Modulation)
		}
		o.sp = math.Min(math.Max(o.sp, waterMin), waterMax)
		floor := comfortBase + comfortPerDegree*deficit
		target = math.Round(math.Min(math.Max(o.sp, floor), waterMax))
		if reason == "" && prevTarget != target {
			if target > math.Round(o.sp) {
				reason = fmt.Sprintf("%.1f °C below target", deficit)
			} else {
				reason = "rooms closer to target"
			}
		}
		ch = now.After(o.st.Pause) || deficit >= urgentDeficit
		switch {
		case !ch && prevCH:
			reason = "pause after a short burn"
		case ch && !prevCH && reason == "":
			reason = "pause over"
		}
	}
	if asking && prevTarget != 0 && target < prevTarget {
		o.lastLower = now
	}
	if asking && target != prevTarget {
		o.lastGood = target
		o.saveLocked()
	}
	o.st.Target, o.st.CH, o.st.Steering = target, ch, true
	if reason != "" {
		o.st.Reason = reason
	}
	o.overriding = true
	pause := o.st.Pause
	o.mu.Unlock()

	if target != prevTarget || ch != prevCH {
		switch {
		case !asking:
			log.Printf("otgw: heating off (%s)", reason)
		case !ch:
			log.Printf("otgw: water %.0f °C, paused until %s (%s)", target, pause.Format("15:04:05"), reason)
		default:
			log.Printf("otgw: water %.0f °C (%s)", target, reason)
		}
	}
	cs, chv := target, 1
	switch {
	case !asking:
		cs, chv = idleCS, 0
	case !ch:
		// In a pause heating is off: with CH=1 and a low CS (we tried 20)
		// the Intergas heats to its own minimum, ~45 °C, burn after burn.
		// Its pump runs on ~7 minutes after the burner anyway.
		cs, chv = idleCS, 0
	}
	for _, cmd := range []string{fmt.Sprintf("CS=%.0f", cs), fmt.Sprintf("CH=%d", chv)} {
		if err := otgwCommand(host, cmd); err != nil {
			o.mu.Lock()
			o.cmdFails++
			n := o.cmdFails
			o.mu.Unlock()
			if n == 3 { // a single miss is the Wi-Fi; the gateway holds CS for a minute
				log.Printf("otgw: %v (%d times in a row)", err, n)
			}
			return
		}
	}
	o.mu.Lock()
	o.cmdFails = 0
	o.mu.Unlock()
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// OTGW returns what we know from the gateway; nil without one.
func (d *Daemon) OTGW() *OTGWStatus {
	if d.devices.otgwHost() == "" {
		return nil
	}
	d.ot.mu.Lock()
	defer d.ot.mu.Unlock()
	s := d.ot.st
	return &s
}

// loadState reads the setpoint the last heating period ended at (or was
// at), so a restart doesn't start over at waterStart.
func (o *otgw) loadState(path string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.statePath = path
	if path == "" {
		return
	}
	buf, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("otgw: %v", err)
		}
		return
	}
	var f struct {
		LastWater float64 `json:"last_water"`
	}
	if err := json.Unmarshal(buf, &f); err != nil {
		log.Printf("otgw: %s: %v", path, err)
		return
	}
	if f.LastWater >= waterMin && f.LastWater <= waterMax {
		o.lastGood = f.LastWater
	}
}

func (o *otgw) saveLocked() {
	if o.statePath == "" {
		return
	}
	buf, _ := json.Marshal(struct {
		LastWater float64 `json:"last_water"`
	}{o.lastGood})
	if err := writeFileAtomic(o.statePath, append(buf, '\n'), 0o600); err != nil {
		log.Printf("otgw: saving %s: %v", o.statePath, err)
	}
}

// otgwQuiet: a stream or commands down for less than this isn't logged.
const otgwQuiet = time.Minute

// down notes that the stream broke, and logs it once it lasts.
func (o *otgw) down(host string, err error, retry time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := time.Now()
	if o.downSince.IsZero() {
		o.downSince = now
	}
	if !o.downLogged && now.Sub(o.downSince) >= otgwQuiet {
		o.downLogged = true
		log.Printf("otgw: %s: %v (down since %s); again in %s", host, err, o.downSince.Format("15:04:05"), retry)
	}
}
