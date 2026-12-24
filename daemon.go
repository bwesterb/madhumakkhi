// Package madhumakkhi runs a Zigbee network on a TI Z-Stack stick and lets
// clients send and watch the stick's messages over a Unix socket.
package madhumakkhi

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"sync"
	"time"

	"github.com/bwesterb/madhumakkhi/znp"
)

// Version is what SYS_VERSION reports about the stick's firmware.
type Version struct {
	TransportRev byte   `json:"transport_rev"`
	Product      byte   `json:"product"`
	Release      string `json:"release"`
	// Build is the firmware's build date as YYYYMMDD. Koenkk's Z-Stack
	// builds append it to the response; TI's documentation doesn't have it.
	Build uint32 `json:"build,omitempty"`
}

func parseVersion(d []byte) (Version, error) {
	if len(d) < 5 {
		return Version{}, fmt.Errorf("SYS_VERSION: %d bytes, want at least 5", len(d))
	}
	v := Version{
		TransportRev: d[0],
		Product:      d[1],
		Release:      fmt.Sprintf("%d.%d.%d", d[2], d[3], d[4]),
	}
	if len(d) >= 9 {
		v.Build = binary.LittleEndian.Uint32(d[5:9])
	}
	return v, nil
}

// Daemon owns the connection to the stick.
type Daemon struct {
	Device  string
	Verbose bool // log every frame
	// TimeEpoch is how we count time when devices read the Time cluster.
	TimeEpoch TimeEpoch
	// NetworkPath is the network file: our network and devices. If set,
	// the daemon checks that the stick runs that network, starts it if the
	// stick holds it but isn't running it (after a reset), and refuses to
	// run with any other network. If empty, the network is left alone.
	NetworkPath string
	// ConfigPath is the config file (names, rooms); see Config.
	ConfigPath string
	// StatePath is where the daemon keeps what devices last reported, so
	// it survives a restart: saved every five minutes and on Close.
	StatePath string
	// RoomsPath is where the rooms' targets and modes are kept.
	RoomsPath string

	conn    *znp.Conn
	events  hub
	started time.Time
	version Version

	network      *network
	devices      devices
	live         live
	pt           passthrough
	rooms        rooms
	boiler       boiler
	sw           switches
	ot           otgw
	fan          fan
	netMu        sync.Mutex    // one ensureNetwork at a time
	homekit      chan struct{} // something HomeKit shows may have changed
	stateChanges chan byte     // ZDO_STATE_CHANGE_IND states
}

// Open opens the stick and checks that it answers.
func (d *Daemon) Open(ctx context.Context) error {
	port, err := znp.OpenPort(d.Device)
	if err != nil {
		return err
	}
	return d.open(ctx, port)
}

func (d *Daemon) open(ctx context.Context, port io.ReadWriteCloser) error {
	d.started = time.Now()
	d.stateChanges = make(chan byte, 16)
	d.boiler.poke = make(chan struct{}, 1)
	d.boiler.done = make(chan struct{})
	d.ot.done = make(chan struct{})
	d.fan.poke = make(chan struct{}, 1)
	d.homekit = make(chan struct{}, 1)
	d.fan.client.Timeout = 10 * time.Second
	if d.NetworkPath != "" {
		st, err := loadNetworkFile(d.NetworkPath)
		if err == nil {
			d.network, err = st.NetworkParams.parse()
		}
		if err != nil {
			port.Close()
			return err
		}
		d.devices = devices{file: st, path: d.NetworkPath}
	}
	if d.ConfigPath != "" {
		c, err := LoadConfig(d.ConfigPath)
		if err != nil {
			port.Close()
			return err
		}
		d.devices.setConfig(c)
	}
	if d.StatePath != "" {
		if err := d.live.load(d.StatePath, d.devices.list()); err != nil {
			log.Printf("device state: %v", err) // start empty
		}
	}
	if d.RoomsPath != "" {
		if err := d.rooms.load(d.RoomsPath); err != nil {
			port.Close()
			return err
		}
	}
	d.initRooms()
	d.conn = znp.NewConn(port, d.onFrame)
	if _, err := d.conn.Request(ctx, znp.NewFrame(znp.SREQ, znp.SYS, 0x01, nil)); err != nil {
		d.conn.Close()
		return fmt.Errorf("stick doesn't answer SYS_PING: %w", err)
	}
	rsp, err := d.conn.Request(ctx, znp.NewFrame(znp.SREQ, znp.SYS, 0x02, nil))
	if err != nil {
		d.conn.Close()
		return fmt.Errorf("SYS_VERSION: %w", err)
	}
	if d.version, err = parseVersion(rsp.Data); err != nil {
		d.conn.Close()
		return err
	}
	log.Printf("stick on %s: Z-Stack release %s, build %d", d.Device, d.version.Release, d.version.Build)
	if d.network != nil {
		if err := d.ensureNetwork(ctx); err != nil {
			d.conn.Close()
			return err
		}
	}
	if err := d.registerEndpoint(ctx); err != nil {
		d.conn.Close()
		return err
	}
	go d.saveStatePeriodically()
	go d.keepRooms()
	go d.keepNudging()
	go d.runBoiler()
	go d.runOTGW()
	go d.keepSwitches()
	go d.runFan()
	return nil
}

// ReloadConfig reads the config file again; on error the old one stays.
func (d *Daemon) ReloadConfig() error {
	if d.ConfigPath == "" {
		return nil
	}
	c, err := LoadConfig(d.ConfigPath)
	if err != nil {
		return err
	}
	d.devices.setConfig(c)
	log.Printf("config reloaded: %d devices", len(c.Devices))
	d.initRooms()
	go d.applyRooms()
	return nil
}

func (d *Daemon) saveState() {
	if d.StatePath == "" {
		return
	}
	if err := d.live.save(d.StatePath, d.devices.list()); err != nil {
		log.Printf("saving device state: %v", err)
	}
}

func (d *Daemon) saveStatePeriodically() {
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			d.saveState()
		case <-d.conn.Done():
			return
		}
	}
}

func (d *Daemon) onFrame(dir znp.Direction, f znp.Frame) {
	e := newEvent(dir, f)
	if m := e.Decoded; m != nil {
		switch {
		case m.ZCL != nil:
			d.live.update(m.ZCL, e.Time)
			d.passOn(m.ZCL)
			d.watchKnob(m.ZCL)
			d.watchModel(m.ZCL)
			if c := m.ZCL.Cluster; c == clusterTemperature || c == clusterThermostat {
				d.pokeBoiler()
			}
			if !m.ZCL.Outgoing {
				if m.ZCL.Cluster == clusterHumidity {
					d.pokeFan()
				}
				d.pokeHomeKit()
			}
		case m.Delivery != nil:
			d.delivered(m.Delivery.TransID, m.Delivery.Status)
		case m.Joined != nil:
			prev, _ := d.devices.seen(m.Joined.IEEE, m.Joined.Short)
			d.live.moved(prev, m.Joined.Short)
			d.askModelSoon(m.Joined.Short)
		case m.Announce != nil:
			prev, _ := d.devices.seen(m.Announce.IEEE, m.Announce.Short)
			d.live.moved(prev, m.Announce.Short)
			d.askModelSoon(m.Announce.Short)
		}
		m.Names = d.devices.names(m.shorts())
	}
	if d.Verbose {
		if e.Decoded != nil {
			log.Printf("%s %s", dir, e.Decoded)
		} else {
			log.Printf("%s %s", dir, logString(f))
		}
	}
	d.events.publish(e)
	if dir != znp.In || f.Type() != znp.AREQ {
		return
	}
	switch {
	case f.Subsystem() == znp.AF && f.ID() == afIncomingMsg:
		m, err := parseIncomingMsg(f.Data)
		if err != nil {
			log.Print(err)
			return
		}
		go d.handleIncoming(m)
	case f.Subsystem() == znp.ZDO && f.ID() == 0xc0 && len(f.Data) > 0: // ZDO_STATE_CHANGE_IND
		select {
		case d.stateChanges <- f.Data[0]:
		default:
		}
	case f.Subsystem() == znp.SYS && f.ID() == 0x80: // SYS_RESET_IND
		// The stick restarted: it stopped the network and forgot our
		// endpoint.
		log.Printf("stick reset (SYS_RESET_IND % x)", f.Data)
		go d.recoverFromReset()
	}
}

// recoverFromReset restarts the network and registers our endpoint again.
// If our network can't be started, it closes the connection, so that the
// daemon exits with an error rather than run without a network.
func (d *Daemon) recoverFromReset() {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	d.rooms.stickReset()
	if d.network != nil {
		if err := d.ensureNetwork(ctx); err != nil {
			log.Printf("after the stick's reset: %v", err)
			d.conn.Close()
			return
		}
	}
	if err := d.registerEndpoint(ctx); err != nil {
		log.Print(err)
	}
}

// Done is closed when the connection to the stick stops.
func (d *Daemon) Done() <-chan struct{} { return d.conn.Done() }

// Err says why the connection to the stick stopped.
func (d *Daemon) Err() error { return d.conn.Err() }

// closeWait is how long Close waits for the boiler to be handed back to the
// thermostat.
const closeWait = 5 * time.Second

// Close saves the device state, closes the stick and hands the boiler back
// to the thermostat.
func (d *Daemon) Close() error {
	d.saveState()
	err := d.conn.Close()
	select {
	case <-d.ot.done:
	case <-time.After(closeWait):
		log.Printf("otgw: not handed back in %s: the gateway drops our setpoint by itself", closeWait)
	}
	return err
}
