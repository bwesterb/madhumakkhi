package madhumakkhi

import (
	"context"
	"encoding/binary"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bwesterb/madhumakkhi/zcl"
)

// Passing room temperatures to radiator knobs: when a device with a room
// (a sensor) reports its temperature, the daemon writes it into the
// external temperature of the knobs (Sonoff TRVZB) in that room, and makes
// them use it. If the writes stop, the knobs fall back to their own sensor.
const (
	clusterTemperature = 0x0402
	clusterSonoff      = 0xfc11
	attrExternalTemp   = 0x600d // int16, 0.01 °C
	attrSensorSelect   = 0x600e // uint8: 0 own, 1 external, 2 external lost
)

func isKnobModel(m string) bool { return strings.HasPrefix(m, "TRV") }

type passthrough struct {
	mu       sync.Mutex
	external map[uint16]bool  // knobs we switched to external (by short)
	pending  map[byte]pending // our writes awaiting AF_DATA_CONFIRM
	seq      atomic.Uint32    // ZCL sequence numbers for our requests
}

type pending struct {
	knob, from string
	short      uint16
	at         time.Time
}

// zclSeq returns a sequence number for a request of ours, in 0x80..0xff:
// devices' own sequence numbers, which we echo in our answers, are
// unrelated, but this keeps ours recognisable.
func (p *passthrough) zclSeq() byte { return 0x80 | byte(p.seq.Add(1)) }

// onZCL looks at an incoming ZCL message for temperatures to pass on, and
// for knobs reporting that they don't use the external value.
func (d *Daemon) passOn(z *ZCLMessage) {
	if z.Outgoing {
		return
	}
	var attrs []zcl.Attr
	attrs = append(attrs, z.Attrs...)
	for _, r := range z.Read {
		if r.Status == zcl.StatusSuccess {
			attrs = append(attrs, r.Attr)
		}
	}
	if z.Cluster == clusterSonoff {
		for _, a := range attrs {
			if a.ID == attrSensorSelect && a.N != 1 {
				d.pt.mu.Lock()
				delete(d.pt.external, z.Peer) // switch it again with the next write
				d.pt.mu.Unlock()
			}
		}
		return
	}
	if z.Cluster != clusterTemperature {
		return
	}
	for _, a := range attrs {
		if a.ID != 0x0000 || a.Type != zcl.TypeInt16 || !plausibleTemp(a.Int()) {
			continue
		}
		from, ok := d.devices.byShort(z.Peer)
		if !ok || from.Room == "" {
			return
		}
		for _, k := range d.devices.inRoom(from.Room) {
			if isKnobModel(k.Model) && k.IEEE != from.IEEE {
				go d.writeExternal(k, from, int16(a.Int()))
			}
		}
	}
}

// writeExternal writes a room temperature into a knob, first switching it
// to the external value if we haven't (successfully) yet.
func (d *Daemon) writeExternal(knob, from Device, centi int16) {
	short := uint16(knob.Short)
	d.pt.mu.Lock()
	if d.pt.external == nil {
		d.pt.external = make(map[uint16]bool)
		d.pt.pending = make(map[byte]pending)
	}
	switched := d.pt.external[short]
	trans := byte(afTransID.Add(1))
	d.pt.pending[trans] = pending{knob: knob.Name, from: from.Name, short: short, at: time.Now()}
	d.pt.mu.Unlock()

	var p []byte
	if !switched {
		p = binary.LittleEndian.AppendUint16(p, attrSensorSelect)
		p = append(p, zcl.TypeUint8, 1)
	}
	p = binary.LittleEndian.AppendUint16(p, attrExternalTemp)
	p = append(p, zcl.TypeInt16)
	p = binary.LittleEndian.AppendUint16(p, uint16(centi))
	frame := zcl.Header{
		FrameType:              zcl.Global,
		DisableDefaultResponse: true,
		Seq:                    d.pt.zclSeq(),
		Command:                zcl.WriteAttributes,
	}.Append(nil)
	frame = append(frame, p...)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := d.sendDataTrans(ctx, trans, 0, short, 1, ourEndpoint, clusterSonoff, frame); err != nil {
		d.pt.mu.Lock()
		delete(d.pt.pending, trans)
		d.pt.mu.Unlock()
		log.Printf("external temperature for %s from %s: %v", knob.Name, from.Name, err)
	}
}

// delivered handles AF_DATA_CONFIRM for our writes.
func (d *Daemon) delivered(trans, status byte) {
	if d.rooms.delivered(trans, status) {
		return
	}
	d.pt.mu.Lock()
	defer d.pt.mu.Unlock()
	p, ok := d.pt.pending[trans]
	if !ok {
		return
	}
	delete(d.pt.pending, trans)
	if time.Since(p.at) > confirmWait {
		return // another message's: the ID was reused
	}
	if status != 0 {
		delete(d.pt.external, p.short)
		log.Printf("external temperature for %s from %s not delivered: %s", p.knob, p.from, znpStatusName(status))
		return
	}
	d.pt.external[p.short] = true
}
