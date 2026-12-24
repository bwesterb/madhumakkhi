package madhumakkhi

import (
	"context"
	"encoding/binary"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/bwesterb/madhumakkhi/zcl"
)

// Switches: smart plugs (Sonoff S60ZBTPF), switched on and off by name,
// with their power use. Their state is what they report; we also read it
// back after switching, and read everything now and then.
const (
	clusterBasic      = 0x0000
	attrModel         = 0x0005 // string
	clusterOnOff      = 0x0006
	attrOnOff         = 0x0000 // bool
	clusterMetering   = 0x0702
	attrEnergy        = 0x0000 // uint48, × 0x0301 / 0x0302 kWh
	clusterElectrical = 0x0b04
	clusterHumidity   = 0x0405
	attrVoltage       = 0x0505 // × 0x0600 / 0x0601 V
	attrCurrent       = 0x0508 // × 0x0602 / 0x0603 A
	attrPower         = 0x050b // × 0x0604 / 0x0605 W

	switchesPoll = time.Minute
	// A device without a model is asked for it at most this often.
	askModelEvery = 30 * time.Minute
	// An outlet drawing more than this is in use (HomeKit).
	inUseWatts = 2
)

func isSwitchModel(m string) bool { return strings.HasPrefix(m, "S60ZB") }

// Switch is a smart plug, as GET /switches shows it.
type Switch struct {
	Name    string   `json:"name"`
	HomeKit string   `json:"homekit,omitempty"` // outlet, light or none
	On      *bool    `json:"on,omitempty"`
	Power   *float64 `json:"power,omitempty"`   // W
	Energy  *float64 `json:"energy,omitempty"`  // kWh, since the plug was new
	Voltage *float64 `json:"voltage,omitempty"` // V
	Current *float64 `json:"current,omitempty"` // A
}

// SwitchRequest is the body of POST /switches/{name}.
type SwitchRequest struct {
	On bool `json:"on"`
}

type switches struct {
	mu    sync.Mutex
	asked map[uint16]time.Time // when we last asked a device for its model
}

// switchList returns the named switches.
func (d *Daemon) switchList() []Device {
	var out []Device
	for _, dev := range d.devices.list() {
		if dev.Name != "" && isSwitchModel(dev.Model) {
			out = append(out, dev)
		}
	}
	return out
}

// scaled is an attribute times its multiplier over its divisor (each 1 if
// we don't know it).
func (d *Daemon) scaled(short, cluster, id, mul, div uint16) *float64 {
	v, ok := d.live.get(short, cluster, id)
	if !ok {
		return nil
	}
	f := float64(v.Int())
	if m, ok := d.live.get(short, cluster, mul); ok && m.N != 0 {
		f *= float64(m.N)
	}
	if q, ok := d.live.get(short, cluster, div); ok && q.N != 0 {
		f /= float64(q.N)
	}
	return &f
}

// Switches returns the switches, sorted by name.
func (d *Daemon) Switches() []Switch {
	var out []Switch
	for _, dev := range d.switchList() {
		short := uint16(dev.Short)
		s := Switch{Name: dev.Name, HomeKit: dev.HomeKit}
		if s.HomeKit == "" {
			s.HomeKit = "outlet"
		}
		if v, ok := d.live.get(short, clusterOnOff, attrOnOff); ok {
			on := v.N != 0
			s.On = &on
		}
		s.Power = d.scaled(short, clusterElectrical, attrPower, 0x0604, 0x0605)
		s.Voltage = d.scaled(short, clusterElectrical, attrVoltage, 0x0600, 0x0601)
		s.Current = d.scaled(short, clusterElectrical, attrCurrent, 0x0602, 0x0603)
		s.Energy = d.scaled(short, clusterMetering, attrEnergy, 0x0301, 0x0302)
		out = append(out, s)
	}
	return out
}

// SetSwitch switches a switch on or off.
func (d *Daemon) SetSwitch(name string, on bool) error {
	var dev *Device
	for _, s := range d.switchList() {
		if s.Name == name {
			dev = &s
		}
	}
	if dev == nil {
		return fmt.Errorf("no switch %q", name)
	}
	if d.conn == nil {
		return fmt.Errorf("not talking to the stick")
	}
	cmd := byte(0x00) // off
	if on {
		cmd = 0x01
	}
	frame := zcl.Header{
		FrameType:              zcl.ClusterSpecific,
		DisableDefaultResponse: true,
		Seq:                    d.pt.zclSeq(),
		Command:                cmd,
	}.Append(nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	short := uint16(dev.Short)
	if err := d.sendData(ctx, short, 1, ourEndpoint, clusterOnOff, frame); err != nil {
		return err
	}
	log.Printf("switches: %s %s", name, onOffName(on))
	// Read it back, in case it doesn't report.
	go func() {
		time.Sleep(2 * time.Second)
		d.readAttrs(short, clusterOnOff, attrOnOff)
		d.readAttrs(short, clusterElectrical, attrPower)
		d.pokeHomeKit() // if it didn't answer, HomeKit shows the old state again
	}()
	return nil
}

func onOffName(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// readAttrs asks a device for attributes; the answer arrives as a read
// response, which updates what we know.
func (d *Daemon) readAttrs(short, cluster uint16, ids ...uint16) {
	if d.conn == nil {
		return
	}
	frame := zcl.Header{
		FrameType:              zcl.Global,
		DisableDefaultResponse: true,
		Seq:                    d.pt.zclSeq(),
		Command:                zcl.ReadAttributes,
	}.Append(nil)
	for _, id := range ids {
		frame = binary.LittleEndian.AppendUint16(frame, id)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := d.sendData(ctx, short, 1, ourEndpoint, cluster, frame); err != nil && d.Verbose {
		log.Printf("reading 0x%04x from %s: %v", cluster, Short(short), err)
	}
}

// readSwitch reads a switch's state, power and energy, and the first
// time also how to scale them.
func (d *Daemon) readSwitch(short uint16) {
	d.readAttrs(short, clusterOnOff, attrOnOff)
	d.readAttrs(short, clusterElectrical, attrVoltage, attrCurrent, attrPower)
	d.readAttrs(short, clusterMetering, attrEnergy)
	if _, ok := d.live.get(short, clusterElectrical, 0x0605); !ok {
		d.readAttrs(short, clusterElectrical, 0x0600, 0x0601, 0x0602, 0x0603, 0x0604, 0x0605)
	}
	if _, ok := d.live.get(short, clusterMetering, 0x0302); !ok {
		d.readAttrs(short, clusterMetering, 0x0301, 0x0302)
	}
}

// askModel asks a device for its model, unless we did recently.
func (d *Daemon) askModel(short uint16) {
	d.sw.mu.Lock()
	if d.sw.asked == nil {
		d.sw.asked = make(map[uint16]time.Time)
	}
	if time.Since(d.sw.asked[short]) < askModelEvery {
		d.sw.mu.Unlock()
		return
	}
	d.sw.asked[short] = time.Now()
	d.sw.mu.Unlock()
	d.readAttrs(short, clusterBasic, 0x0004, attrModel)
}

// askModelSoon asks a device that just joined or announced itself for its
// model, if we don't know it: a battery device is awake then. It gets a
// moment to settle first.
func (d *Daemon) askModelSoon(short uint16) {
	if dev, ok := d.devices.byShort(short); ok && dev.Model == "" {
		go func() { time.Sleep(5 * time.Second); d.askModel(short) }()
	}
}

// watchModel notes a model a device reports or answers.
func (d *Daemon) watchModel(z *ZCLMessage) {
	if z.Outgoing || z.Cluster != clusterBasic {
		return
	}
	attrs := append([]zcl.Attr(nil), z.Attrs...)
	for _, r := range z.Read {
		if r.Status == zcl.StatusSuccess {
			attrs = append(attrs, r.Attr)
		}
	}
	for _, a := range attrs {
		if a.ID == attrModel && a.Type == zcl.TypeString && len(a.B) > 0 {
			if d.devices.setModel(z.Peer, string(a.B)) && isSwitchModel(string(a.B)) {
				go d.readSwitch(z.Peer)
			}
		}
	}
}

// keepSwitches asks devices without a model for it, and reads the
// switches, every switchesPoll while the stick is up.
func (d *Daemon) keepSwitches() {
	t := time.NewTicker(switchesPoll)
	defer t.Stop()
	for {
		for _, dev := range d.devices.list() {
			short := uint16(dev.Short)
			switch {
			case dev.Model == "":
				d.askModel(short)
			case isSwitchModel(dev.Model):
				d.readSwitch(short)
			}
		}
		select {
		case <-t.C:
		case <-d.conn.Done():
			return
		}
	}
}
