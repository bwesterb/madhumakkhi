package madhumakkhi

import (
	"context"
	"encoding/binary"
	"log"
	"math"
	"time"

	"github.com/bwesterb/madhumakkhi/zcl"
)

// A TRVZB should open once its room is its control precision (we want
// 0.2 °C) below its setpoint. Ours keep that setting, but open only about
// 1 °C below. Once open, a knob stays open until the room is at its
// setpoint, also when that is lowered meanwhile. So when a room is
// nudgeBelow below its target and a knob in it is closed, we raise that
// knob's setpoint until it says it's open, and then put it back: it still
// closes at the target by itself.
//
// Before and during a nudge we ask the knob for its state: a report that it
// opened can get lost. A knob that doesn't open however often it's nudged
// likely has weak batteries (its motor needs far more than its radio, and
// the percentage it reports doesn't show it).
const (
	nudgeBelow = 20               // 0.01 °C below target
	nudgeBy    = 150              // 0.01 °C above target
	nudgeMax   = 3 * time.Minute  // how long a nudge lasts at most
	nudgeWait  = time.Minute      // after a write or start: it may open by itself
	nudgePause = 15 * time.Minute // between nudges of the same knob
	nudgeStuck = 3                // failed nudges before we call a knob stuck
	stuckPause = time.Hour        // between nudges of a stuck knob
	nudgeAsk   = 20 * time.Second // between questions to a knob
	nudgeAsks  = 3                // unanswered questions before we nudge anyway
	nudgeCheck = 10 * time.Second

	attrPrecision = 0x6011 // int16, 0.01 °C
	wantPrecision = -20
	// Between reads of the precision: a few quickly, then rarely.
	precisionAsk, precisionSlow = time.Minute, time.Hour
	precisionQuick              = 5
)

// nudge is what we know about opening one knob.
type nudge struct {
	raised time.Time // when we raised its setpoint; zero: it isn't
	asked  time.Time // when we last asked for its state
	asks   int       // questions since we wanted to nudge
	next   time.Time // no nudge before this
	failed int       // nudges in a row that didn't open it
}

// precision is whether a knob has the control precision we want.
type precision struct {
	ok    bool
	asked time.Time
	asks  int
}

// keepNudging opens knobs that should have opened, and keeps their control
// precision, while the stick is up.
func (d *Daemon) keepNudging() {
	t := time.NewTicker(nudgeCheck)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			d.nudgeKnobs(time.Now())
			d.keepPrecision(time.Now())
		case <-d.conn.Done():
			return
		}
	}
}

func (d *Daemon) nudgeKnobs(now time.Time) {
	byName := make(map[string]Room)
	for _, r := range d.Rooms() {
		byName[r.Name] = r
	}
	changed := false
	d.rooms.mu.Lock()
	d.rooms.init()
	d.rooms.expireLocked()
	for name, knobs := range knobRooms(d.devices.list()) {
		t, ok := d.rooms.targets[name]
		if !ok {
			continue
		}
		var below int64 // how far the room is below its target, if we know
		temp := byName[name].Temperature
		if !t.Off && temp != nil {
			below = int64(t.Target) - int64(math.Round(*temp*100))
		}
		for _, k := range knobs {
			b := below
			if !d.live.heardWithin(uint16(k.Short), heardMax) {
				b = 0
			}
			if d.nudgeLocked(name, t, k, b, now) {
				changed = true
			}
		}
	}
	d.rooms.mu.Unlock()
	if changed {
		d.applyRooms()
	}
}

// nudgeLocked decides on one knob; it reports whether its setpoint should
// change.
func (d *Daemon) nudgeLocked(room string, t *roomTarget, k Device, below int64, now time.Time) bool {
	r, short := &d.rooms, uint16(k.Short)
	n := r.nudges[short]
	if n == nil {
		n = &nudge{}
		r.nudges[short] = n
	}
	state, known := d.live.get(short, clusterThermostat, attrRunningState)
	open := known && state.N&1 != 0
	if open {
		if n.failed >= nudgeStuck {
			log.Printf("rooms: %s opens again", k.label())
		}
		n.failed = 0
	}
	ask := func() {
		n.asked = now
		n.asks++
		go d.readAttrs(short, clusterThermostat, attrRunningState)
	}

	if !n.raised.IsZero() {
		pause := nudgePause
		switch {
		case open:
			log.Printf("rooms: %s opened after %s", k.label(), now.Sub(n.raised).Round(time.Second))
		case below <= 0: // no longer wanted
		case now.Sub(n.raised) >= nudgeMax:
			n.failed++
			if n.failed == nudgeStuck {
				log.Printf("rooms: %s doesn't open, after %d nudges: weak batteries?", k.label(), n.failed)
			}
			if n.failed >= nudgeStuck {
				pause = stuckPause
			}
		default:
			if now.Sub(n.asked) >= nudgeAsk {
				ask()
			}
			return false
		}
		n.raised, n.asks, n.next = time.Time{}, 0, now.Add(pause)
		return true
	}

	if open || below < nudgeBelow {
		n.asks = 0
		return false
	}
	if now.Before(n.next) || !r.settledLocked(room, t, short, now) {
		return false
	}
	answered := n.asks > 0 && known && !state.Time.Before(n.asked)
	if !answered && n.asks < nudgeAsks {
		if n.asks == 0 || now.Sub(n.asked) >= nudgeAsk {
			ask()
		}
		return false
	}
	if !answered && now.Sub(n.asked) < nudgeAsk {
		return false
	}
	log.Printf("rooms: nudging %s open (%s %s °C below target)", k.label(), room, degrees(int16(below)))
	n.raised, n.asked, n.asks = now, now, 0
	return true
}

// settledLocked reports whether a knob has had its setpoint for a while,
// so that it could have opened by itself.
func (r *rooms) settledLocked(room string, t *roomTarget, short uint16, now time.Time) bool {
	for _, p := range r.pending {
		if p.short == short {
			return false
		}
	}
	if last := r.last[short]; last != nil && last.lost {
		return false
	}
	s, ok := r.setpoint[short]
	return ok && s == r.knobSetpoint(room, short, t) &&
		now.Sub(r.lastWrite[short]) >= nudgeWait && now.Sub(r.started[short]) >= nudgeWait
}

// failedNudges returns how many nudges in a row didn't open a knob.
func (r *rooms) failedNudges(short uint16) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n := r.nudges[short]; n != nil {
		return n.failed
	}
	return 0
}

// knobStarted handles a knob starting up (new batteries): it's back to its
// default precision and its own sensor.
func (d *Daemon) knobStarted(k Device) {
	short := uint16(k.Short)
	d.rooms.mu.Lock()
	delete(d.rooms.precision, short)
	d.rooms.mu.Unlock()
	d.pt.mu.Lock()
	delete(d.pt.external, short)
	d.pt.mu.Unlock()
	for _, s := range d.devices.inRoom(k.Room) {
		if isKnobModel(s.Model) || !d.live.heardWithin(uint16(s.Short), heardMax) {
			continue
		}
		if v, ok := d.live.get(uint16(s.Short), clusterTemperature, 0x0000); ok && plausibleTemp(v.Int()) {
			d.writeExternal(k, s, int16(v.Int()))
			return
		}
	}
}

// keepPrecision reads the control precision of knobs we don't know it of
// (since we or they started), and writes it if it isn't what we want.
func (d *Daemon) keepPrecision(now time.Time) {
	d.rooms.mu.Lock()
	defer d.rooms.mu.Unlock()
	d.rooms.init()
	for _, knobs := range knobRooms(d.devices.list()) {
		for _, k := range knobs {
			short := uint16(k.Short)
			p := d.rooms.precision[short]
			if p == nil {
				p = &precision{}
				d.rooms.precision[short] = p
			}
			if p.ok || !d.live.heardWithin(short, heardMax) {
				continue
			}
			v, known := d.live.get(short, clusterSonoff, attrPrecision)
			if known && p.asks > 0 && !v.Time.Before(p.asked) {
				if v.Int() == wantPrecision {
					p.ok = true
					continue
				}
				if p.asks <= precisionQuick {
					log.Printf("rooms: %s has control precision %s °C: setting it to %s", k.label(), degrees(int16(v.Int())), degrees(wantPrecision))
				}
				p.asked = now // read it back after a while
				go d.writePrecision(short)
				continue
			}
			wait := precisionAsk
			if p.asks >= precisionQuick {
				wait = precisionSlow
			}
			if p.asks == 0 || now.Sub(p.asked) >= wait {
				p.asked = now
				p.asks++
				go d.readAttrs(short, clusterSonoff, attrPrecision)
			}
		}
	}
}

func (d *Daemon) writePrecision(short uint16) {
	if d.conn == nil {
		return // not talking to a stick (tests)
	}
	v := int16(wantPrecision)
	frame := zcl.Header{
		FrameType:              zcl.Global,
		DisableDefaultResponse: true,
		Seq:                    d.pt.zclSeq(),
		Command:                zcl.WriteAttributes,
	}.Append(nil)
	frame = binary.LittleEndian.AppendUint16(frame, attrPrecision)
	frame = append(frame, zcl.TypeInt16)
	frame = binary.LittleEndian.AppendUint16(frame, uint16(v))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := d.sendData(ctx, short, 1, ourEndpoint, clusterSonoff, frame); err != nil {
		log.Printf("rooms: control precision for %s: %v", Short(short), err)
	}
}
