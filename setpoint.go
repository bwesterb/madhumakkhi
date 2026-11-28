package madhumakkhi

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwesterb/madhumakkhi/zcl"
)

// Following a setpoint: the daemon polls a URL that serves a temperature as
// a plain number (the HomeKit target, from incomfort-homekit-bridge's GET
// /target) and writes it into the heating setpoint of every knob when it
// changes. A knob turned by hand keeps its setpoint until the followed one
// changes again.
const (
	clusterThermostat = 0x0201
	attrHeatSetpoint  = 0x0012 // int16, 0.01 °C
	setpointPoll      = time.Minute
	// Readings outside this range are refused, in 0.01 °C.
	setpointMin, setpointMax = 500, 3000
)

type setpointSync struct {
	mu      sync.Mutex
	want    int16            // followed setpoint in 0.01 °C; 0 until the first reading
	have    map[uint16]int16 // what each knob has, as far as we know (by short)
	hand    map[uint16]bool  // knobs set by hand since want last changed
	failed  map[uint16]bool  // knobs whose write failed since want last changed (logged)
	pending map[byte]spPending
	fetch   string // the last fetch error we logged; "" if fine
}

type spPending struct {
	knob  string
	short uint16
	centi int16
}

func (s *setpointSync) init() {
	if s.have == nil {
		s.have = make(map[uint16]int16)
		s.hand = make(map[uint16]bool)
		s.failed = make(map[uint16]bool)
		s.pending = make(map[byte]spPending)
	}
}

func degrees(centi int16) string { return strconv.FormatFloat(float64(centi)/100, 'f', -1, 64) }

// followSetpoint polls the followed setpoint every minute, while the
// connection to the stick is up.
func (d *Daemon) followSetpoint() {
	t := time.NewTicker(setpointPoll)
	defer t.Stop()
	for {
		d.pollSetpoint()
		select {
		case <-t.C:
		case <-d.conn.Done():
			return
		}
	}
}

func (d *Daemon) pollSetpoint() {
	url := d.devices.setpointURL()
	if url == "" {
		return
	}
	centi, err := fetchSetpoint(url)
	d.sp.mu.Lock()
	if err != nil {
		if msg := err.Error(); msg != d.sp.fetch {
			log.Printf("setpoint: %v", err)
			d.sp.fetch = msg
		}
		d.sp.mu.Unlock()
		return
	}
	if d.sp.fetch != "" {
		log.Printf("setpoint: %s answers again", url)
		d.sp.fetch = ""
	}
	d.sp.mu.Unlock()
	d.applySetpoint(centi)
}

// fetchSetpoint gets the followed setpoint, rounded to half degrees (what
// the knobs take).
func fetchSetpoint(url string) (int16, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return 0, err
	}
	rsp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer rsp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(rsp.Body, 64))
	if err != nil {
		return 0, err
	}
	if rsp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("%s: %s", url, rsp.Status)
	}
	t, err := strconv.ParseFloat(strings.TrimSpace(string(body)), 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %q is not a temperature", url, body)
	}
	centi := math.Round(t*2) * 50
	if centi < setpointMin || centi > setpointMax {
		return 0, fmt.Errorf("%s: %v °C is implausible", url, t)
	}
	return int16(centi), nil
}

// applySetpoint makes centi the followed setpoint, and writes it to the
// knobs that don't have it (yet), except those set by hand since it last
// changed.
func (d *Daemon) applySetpoint(centi int16) {
	d.sp.mu.Lock()
	defer d.sp.mu.Unlock()
	d.sp.init()
	if centi != d.sp.want {
		log.Printf("setpoint: following %s °C", degrees(centi))
		d.sp.want = centi
		clear(d.sp.hand)
		clear(d.sp.failed)
	}
	busy := make(map[uint16]bool)
	for _, p := range d.sp.pending {
		busy[p.short] = true
	}
	for _, k := range d.devices.list() {
		short := uint16(k.Short)
		if !isKnobModel(k.Model) || busy[short] || d.sp.hand[short] {
			continue
		}
		if have, ok := d.sp.have[short]; ok && have == centi {
			continue
		}
		trans := byte(afTransID.Add(1))
		d.sp.pending[trans] = spPending{knob: k.label(), short: short, centi: centi}
		go d.writeSetpoint(trans, short, centi)
	}
}

func (k Device) label() string {
	if k.Name != "" {
		return k.Name
	}
	return k.Short.String()
}

func (d *Daemon) writeSetpoint(trans byte, short uint16, centi int16) {
	frame := zcl.Header{
		FrameType:              zcl.Global,
		DisableDefaultResponse: true,
		Seq:                    d.pt.zclSeq(),
		Command:                zcl.WriteAttributes,
	}.Append(nil)
	frame = binary.LittleEndian.AppendUint16(frame, attrHeatSetpoint)
	frame = append(frame, zcl.TypeInt16)
	frame = binary.LittleEndian.AppendUint16(frame, uint16(centi))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := d.sendDataTrans(ctx, trans, short, 1, ourEndpoint, clusterThermostat, frame); err != nil {
		d.sp.mu.Lock()
		p := d.sp.pending[trans]
		delete(d.sp.pending, trans)
		d.sp.failedLocked(p, err.Error())
		d.sp.mu.Unlock()
	}
}

// failedLocked logs a failed write, once per knob until the setpoint
// changes; the next poll tries again.
func (s *setpointSync) failedLocked(p spPending, why string) {
	if !s.failed[p.short] {
		log.Printf("setpoint %s °C for %s not delivered: %s", degrees(p.centi), p.knob, why)
		s.failed[p.short] = true
	}
}

// delivered handles AF_DATA_CONFIRM for our setpoint writes; it reports
// whether trans was one.
func (s *setpointSync) delivered(trans, status byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.pending[trans]
	if !ok {
		return false
	}
	delete(s.pending, trans)
	if status != 0 {
		s.failedLocked(p, znpStatusName(status))
		return true
	}
	if s.failed[p.short] {
		log.Printf("setpoint %s °C for %s delivered", degrees(p.centi), p.knob)
		delete(s.failed, p.short)
	}
	s.have[p.short] = p.centi
	return true
}

// watchSetpoint notes the setpoints knobs report: one we didn't write was
// set by hand, and is left alone until the followed setpoint changes.
func (d *Daemon) watchSetpoint(z *ZCLMessage) {
	if z.Outgoing || z.Cluster != clusterThermostat {
		return
	}
	attrs := append([]zcl.Attr(nil), z.Attrs...)
	if z.Header.Command != zcl.ReportAttributes {
		attrs = nil
	}
	for _, r := range z.Read {
		if r.Status == zcl.StatusSuccess {
			attrs = append(attrs, r.Attr)
		}
	}
	for _, a := range attrs {
		if a.ID != attrHeatSetpoint || a.Type != zcl.TypeInt16 {
			continue
		}
		v := int16(a.Int())
		d.sp.mu.Lock()
		d.sp.init()
		prev, known := d.sp.have[z.Peer]
		d.sp.have[z.Peer] = v
		if d.sp.want != 0 && v != d.sp.want && known && v != prev && !d.sp.hand[z.Peer] {
			name := Short(z.Peer).String()
			if k, ok := d.devices.byShort(z.Peer); ok {
				name = k.label()
			}
			log.Printf("setpoint: %s set to %s °C by hand", name, degrees(v))
			d.sp.hand[z.Peer] = true
		}
		d.sp.mu.Unlock()
	}
}
