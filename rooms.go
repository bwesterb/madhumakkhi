package madhumakkhi

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwesterb/madhumakkhi/zcl"
)

// Rooms: every room with a knob has a target temperature and a mode (heat
// or off), kept in the rooms file. The knobs in a room get its target as
// their heating setpoint and its mode as their system mode. A knob turned
// by hand changes its room's target (or mode); the room's other knobs
// follow.
const (
	clusterThermostat = 0x0201
	attrLocalTemp     = 0x0000 // int16, 0.01 °C
	attrHeatSetpoint  = 0x0012 // int16, 0.01 °C
	attrSystemMode    = 0x001c // enum8: 0 off, 4 heat
	attrRunningState  = 0x0029 // bitmap16: bit 0 heating
	// A knob reports its temperature calibration only when it starts up,
	// along with everything else: its setpoint then isn't a turned dial.
	attrCalibration   = 0x0010
	modeOff, modeHeat = 0, 4

	targetMin, targetMax = 500, 3000 // 0.01 °C
	defaultTarget        = 2000
	// How often we check that every knob has its room's target.
	roomsCheck = time.Minute
)

// While the boiler heats for some rooms, the others that are below their
// target + roomBoost get that on their knobs, so that they take heat from
// the running water too (longer burns, fewer starts). The knob opens below
// it minus its control precision and closes at it, when the boost ends.
const roomBoost = 50 // 0.01 °C

// knobSetpoint is what a room's knobs should have.
func (r *rooms) knobSetpoint(room string, t *roomTarget) int16 {
	if r.boosted[room] {
		return t.Target + roomBoost
	}
	return t.Target
}

// setBoost sets the rooms to boost; it reports whether that changed.
func (r *rooms) setBoost(rooms []string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.init()
	want := make(map[string]bool)
	for _, room := range rooms {
		want[room] = true
	}
	if fmt.Sprint(want) == fmt.Sprint(r.boosted) {
		return false
	}
	r.boosted = want
	return true
}

// Reports this soon after a knob started up don't count as turning it.
const startGrace = time.Minute

// Reports this soon after a write of ours may still show the old value:
// they don't count as turning the knob by hand.
var handGrace = 30 * time.Second

// Room is a room with knobs, as GET /rooms shows it.
type Room struct {
	Name        string   `json:"name"`
	Target      float64  `json:"target"` // °C
	Off         bool     `json:"off,omitempty"`
	Temperature *float64 `json:"temperature,omitempty"` // °C, from Sensor or else a knob
	Humidity    *float64 `json:"humidity,omitempty"`    // %
	Heating     bool     `json:"heating"`               // a knob reports heating
	Boost       float64  `json:"boost,omitempty"`       // °C the knobs get above target
	Knobs       []string `json:"knobs"`
	Sensor      string   `json:"sensor,omitempty"` // empty: the knob's own sensor
}

// RoomRequest is the body of POST /rooms/{name}: either may be left out.
type RoomRequest struct {
	Target *float64 `json:"target,omitempty"` // °C, rounded to half degrees
	Off    *bool    `json:"off,omitempty"`
	// Who asks, for the log: "homekit ADDR" or "api" (set by the daemon).
	Source string `json:"-"`
}

type roomTarget struct {
	Target int16 `json:"target"` // 0.01 °C
	Off    bool  `json:"off,omitempty"`
}

// knobWrite is a write of ours to a knob, awaiting AF_DATA_CONFIRM.
type knobWrite struct {
	knob     string
	short    uint16
	setpoint *int16
	mode     *byte
}

type rooms struct {
	mu      sync.Mutex
	path    string
	targets map[string]*roomTarget

	setpoint  map[uint16]int16 // what each knob has, as far as we know (by short)
	mode      map[uint16]byte
	lastWrite map[uint16]time.Time
	started   map[uint16]time.Time // when a knob last started up
	boosted   map[string]bool      // rooms whose knobs get target + roomBoost
	failed    map[uint16]bool      // logged a failed write; cleared by a success
	pending   map[byte]knobWrite
}

func (r *rooms) init() {
	if r.targets == nil {
		r.targets = make(map[string]*roomTarget)
		r.setpoint = make(map[uint16]int16)
		r.mode = make(map[uint16]byte)
		r.lastWrite = make(map[uint16]time.Time)
		r.started = make(map[uint16]time.Time)
		r.boosted = make(map[string]bool)
		r.failed = make(map[uint16]bool)
		r.pending = make(map[byte]knobWrite)
	}
}

func degrees(centi int16) string { return strconv.FormatFloat(float64(centi)/100, 'f', -1, 64) }

func (k Device) label() string {
	if k.Name != "" {
		return k.Name
	}
	return k.Short.String()
}

// load reads the rooms file, if there is one.
func (r *rooms) load(path string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.init()
	r.path = path
	buf, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var f struct {
		Rooms map[string]*roomTarget `json:"rooms"`
	}
	if err := json.Unmarshal(buf, &f); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	for name, t := range f.Rooms {
		r.targets[name] = t
	}
	return nil
}

func (r *rooms) saveLocked() {
	if r.path == "" {
		return
	}
	buf, err := json.MarshalIndent(struct {
		Rooms map[string]*roomTarget `json:"rooms"`
	}{r.targets}, "", " ")
	if err == nil {
		err = writeFileAtomic(r.path, append(buf, '\n'), 0o600)
	}
	if err != nil {
		log.Printf("saving %s: %v", r.path, err)
	}
}

// knobRooms returns the rooms that have knobs, with their knobs.
func knobRooms(list []Device) map[string][]Device {
	m := make(map[string][]Device)
	for _, d := range list {
		if d.Room != "" && isKnobModel(d.Model) {
			m[d.Room] = append(m[d.Room], d)
		}
	}
	return m
}

// initRooms gives every room with knobs a target, if it has none yet: the
// setpoint one of its knobs last reported, else 20 °C.
func (d *Daemon) initRooms() {
	d.rooms.mu.Lock()
	defer d.rooms.mu.Unlock()
	d.rooms.init()
	changed := false
	for room, knobs := range knobRooms(d.devices.list()) {
		if _, ok := d.rooms.targets[room]; ok {
			continue
		}
		t := int16(defaultTarget)
		for _, k := range knobs {
			if v, ok := d.live.get(uint16(k.Short), clusterThermostat, attrHeatSetpoint); ok {
				t = int16(v.Int())
				break
			}
		}
		d.rooms.targets[room] = &roomTarget{Target: t}
		log.Printf("rooms: %s starts at %s °C", room, degrees(t))
		changed = true
	}
	if changed {
		d.rooms.saveLocked()
	}
}

// keepRooms makes sure every knob has its room's target, now and every
// minute (for writes that failed), while the stick is up.
func (d *Daemon) keepRooms() {
	t := time.NewTicker(roomsCheck)
	defer t.Stop()
	for {
		d.applyRooms()
		select {
		case <-t.C:
		case <-d.conn.Done():
			return
		}
	}
}

// applyRooms writes their room's target and mode to the knobs that don't
// have them (as far as we know).
func (d *Daemon) applyRooms() {
	if d.conn == nil {
		return // not talking to a stick (tests)
	}
	d.rooms.mu.Lock()
	defer d.rooms.mu.Unlock()
	d.rooms.init()
	busy := make(map[uint16]bool)
	for _, p := range d.rooms.pending {
		busy[p.short] = true
	}
	for room, knobs := range knobRooms(d.devices.list()) {
		t, ok := d.rooms.targets[room]
		if !ok {
			continue
		}
		for _, k := range knobs {
			short := uint16(k.Short)
			if busy[short] {
				continue
			}
			w := knobWrite{knob: k.label(), short: short}
			wantMode := byte(modeHeat)
			if t.Off {
				wantMode = modeOff
			}
			if m, ok := d.rooms.mode[short]; !ok || m != wantMode {
				w.mode = &wantMode
			}
			if !t.Off {
				want := d.rooms.knobSetpoint(room, t)
				if s, ok := d.rooms.setpoint[short]; !ok || s != want {
					w.setpoint = &want
				}
			}
			if w.mode == nil && w.setpoint == nil {
				continue
			}
			trans := byte(afTransID.Add(1))
			d.rooms.pending[trans] = w
			d.rooms.lastWrite[short] = time.Now()
			go d.writeKnob(trans, w)
		}
	}
}

func (d *Daemon) writeKnob(trans byte, w knobWrite) {
	frame := zcl.Header{
		FrameType:              zcl.Global,
		DisableDefaultResponse: true,
		Seq:                    d.pt.zclSeq(),
		Command:                zcl.WriteAttributes,
	}.Append(nil)
	// The mode first: a knob that is off may refuse a setpoint.
	if w.mode != nil {
		frame = binary.LittleEndian.AppendUint16(frame, attrSystemMode)
		frame = append(frame, zcl.TypeEnum8, *w.mode)
	}
	if w.setpoint != nil {
		frame = binary.LittleEndian.AppendUint16(frame, attrHeatSetpoint)
		frame = append(frame, zcl.TypeInt16)
		frame = binary.LittleEndian.AppendUint16(frame, uint16(*w.setpoint))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := d.sendDataTrans(ctx, trans, w.short, 1, ourEndpoint, clusterThermostat, frame); err != nil {
		d.rooms.mu.Lock()
		delete(d.rooms.pending, trans)
		d.rooms.failedLocked(w, err.Error())
		d.rooms.mu.Unlock()
	}
}

func (w knobWrite) String() string {
	var parts []string
	if w.mode != nil {
		if *w.mode == modeOff {
			parts = append(parts, "off")
		} else {
			parts = append(parts, "heat")
		}
	}
	if w.setpoint != nil {
		parts = append(parts, degrees(*w.setpoint)+" °C")
	}
	return strings.Join(parts, ", ")
}

// failedLocked logs a failed write, once until a write to that knob
// succeeds; the next check tries again.
func (r *rooms) failedLocked(w knobWrite, why string) {
	if !r.failed[w.short] {
		log.Printf("rooms: %s for %s not delivered: %s", w, w.knob, why)
		r.failed[w.short] = true
	}
}

// delivered handles AF_DATA_CONFIRM for our knob writes; it reports
// whether trans was one.
func (r *rooms) delivered(trans, status byte) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	w, ok := r.pending[trans]
	if !ok {
		return false
	}
	delete(r.pending, trans)
	if status != 0 {
		r.failedLocked(w, znpStatusName(status))
		return true
	}
	if r.failed[w.short] {
		log.Printf("rooms: %s for %s delivered", w, w.knob)
		delete(r.failed, w.short)
	}
	if w.setpoint != nil {
		r.setpoint[w.short] = *w.setpoint
	}
	if w.mode != nil {
		r.mode[w.short] = *w.mode
	}
	r.lastWrite[w.short] = time.Now()
	return true
}

// watchKnob notes the setpoints and modes knobs report. One that changed
// without a write of ours was set by hand: it becomes the room's target
// (or mode), and the room's other knobs follow.
func (d *Daemon) watchKnob(z *ZCLMessage) {
	if z.Outgoing || z.Cluster != clusterThermostat {
		return
	}
	var attrs []zcl.Attr
	if z.Header.Command == zcl.ReportAttributes {
		attrs = append(attrs, z.Attrs...)
	}
	for _, r := range z.Read {
		if r.Status == zcl.StatusSuccess {
			attrs = append(attrs, r.Attr)
		}
	}
	if len(attrs) == 0 {
		return
	}
	k, ok := d.devices.byShort(z.Peer)
	if !ok || k.Room == "" || !isKnobModel(k.Model) {
		return
	}
	changed := false
	d.rooms.mu.Lock()
	d.rooms.init()
	t := d.rooms.targets[k.Room]
	for _, a := range attrs {
		if a.ID == attrCalibration {
			d.rooms.started[z.Peer] = time.Now()
		}
	}
	quiet := time.Since(d.rooms.lastWrite[z.Peer]) > handGrace &&
		time.Since(d.rooms.started[z.Peer]) > startGrace
	for _, p := range d.rooms.pending {
		if p.short == z.Peer {
			quiet = false
		}
	}
	for _, a := range attrs {
		switch {
		case a.ID == attrHeatSetpoint && a.Type == zcl.TypeInt16:
			v := int16(a.Int())
			prev, known := d.rooms.setpoint[z.Peer]
			d.rooms.setpoint[z.Peer] = v
			if t != nil && quiet && known && v != prev && v != d.rooms.knobSetpoint(k.Room, t) {
				log.Printf("rooms: %s target %s °C (turned on %s)", k.Room, degrees(v), k.label())
				t.Target = v
				changed = true
			}
		case a.ID == attrSystemMode && (a.N == modeOff || a.N == modeHeat):
			m := byte(a.N)
			prev, known := d.rooms.mode[z.Peer]
			d.rooms.mode[z.Peer] = m
			if t != nil && quiet && known && m != prev && (m == modeOff) != t.Off {
				t.Off = m == modeOff
				log.Printf("rooms: %s %s (turned on %s)", k.Room, modeName(t.Off), k.label())
				changed = true
			}
		}
	}
	if changed {
		d.rooms.saveLocked()
	}
	d.rooms.mu.Unlock()
	if changed {
		go d.applyRooms()
	}
}

func modeName(off bool) string {
	if off {
		return "off"
	}
	return "heating"
}

// SetRoom changes a room's target or mode.
func (d *Daemon) SetRoom(name string, req RoomRequest) error {
	d.rooms.mu.Lock()
	d.rooms.init()
	t, ok := d.rooms.targets[name]
	if !ok {
		d.rooms.mu.Unlock()
		return fmt.Errorf("no room %q with knobs", name)
	}
	if req.Target != nil {
		centi := math.Round(*req.Target*2) * 50
		if centi < targetMin || centi > targetMax {
			d.rooms.mu.Unlock()
			return fmt.Errorf("target %v °C: want %s to %s", *req.Target, degrees(targetMin), degrees(targetMax))
		}
		if int16(centi) != t.Target {
			t.Target = int16(centi)
			log.Printf("rooms: %s target %s °C%s", name, degrees(t.Target), sourceNote(req.Source))
		}
	}
	if req.Off != nil && *req.Off != t.Off {
		t.Off = *req.Off
		log.Printf("rooms: %s %s%s", name, modeName(t.Off), sourceNote(req.Source))
	}
	d.rooms.saveLocked()
	d.rooms.mu.Unlock()
	go d.applyRooms()
	d.pokeBoiler()
	return nil
}

// Rooms returns the rooms with knobs, sorted by name.
func (d *Daemon) Rooms() []Room {
	list := d.devices.list()
	sensors := make(map[string]Device)
	for _, dev := range list {
		if dev.Room != "" && !isKnobModel(dev.Model) {
			if _, ok := d.live.get(uint16(dev.Short), clusterTemperature, 0x0000); ok {
				sensors[dev.Room] = dev
			}
		}
	}
	d.rooms.mu.Lock()
	defer d.rooms.mu.Unlock()
	var out []Room
	for name, knobs := range knobRooms(list) {
		t, ok := d.rooms.targets[name]
		if !ok {
			continue
		}
		r := Room{Name: name, Target: float64(t.Target) / 100, Off: t.Off}
		if d.rooms.boosted[name] {
			r.Boost = float64(roomBoost) / 100
		}
		for _, k := range knobs {
			r.Knobs = append(r.Knobs, k.label())
			if v, ok := d.live.get(uint16(k.Short), clusterThermostat, attrRunningState); ok && v.N&1 != 0 {
				r.Heating = true
			}
		}
		sort.Strings(r.Knobs)
		centi := func(short uint16, cluster, id uint16) *float64 {
			if v, ok := d.live.get(short, cluster, id); ok {
				f := float64(v.Int()) / 100
				return &f
			}
			return nil
		}
		if s, ok := sensors[name]; ok {
			r.Sensor = s.label()
			r.Temperature = centi(uint16(s.Short), clusterTemperature, 0x0000)
			r.Humidity = centi(uint16(s.Short), 0x0405, 0x0000)
		} else {
			r.Temperature = centi(uint16(knobs[0].Short), clusterThermostat, attrLocalTemp)
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func sourceNote(src string) string {
	if src == "" {
		return ""
	}
	return " (" + src + ")"
}
