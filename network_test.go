package madhumakkhi

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/bwesterb/madhumakkhi/znp"
)

const testState = `{
  "channel": 25,
  "pan_id": "0x6be9",
  "extended_pan_id": "5b:19:b2:0f:81:65:4c:e3",
  "network_key": "000102030405060708090a0b0c0d0e0f"
}`

// zstack is a fake Z-Stack coordinator with NV memory and a device state.
type zstack struct {
	t    *testing.T
	conn net.Conn

	mu       sync.Mutex
	state    byte
	nv       map[uint16][]byte
	startups int
	sent     chan []byte // AF_DATA_REQUEST data, if not nil
	confirm  byte        // status of the AF_DATA_CONFIRMs
	mute     bool        // knobs do not answer writes (they are lost)
}

// newZstack holds our test network in NV; running says whether it runs.
func newZstack(t *testing.T, conn net.Conn, running bool) *zstack {
	z := &zstack{t: t, conn: conn, nv: map[uint16][]byte{
		nvNIB:           make([]byte, 116),
		nvPanID:         {0xe9, 0x6b},
		nvExtendedPanID: {0xe3, 0x4c, 0x65, 0x81, 0x0f, 0xb2, 0x19, 0x5b},
		nvActiveKeyInfo: append([]byte{0}, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15),
	}}
	if running {
		z.state = devStateCoordinator
	}
	return z
}

func (z *zstack) write(cmd0, cmd1 byte, data ...byte) {
	pkt, _ := znp.Frame{Cmd0: cmd0, Cmd1: cmd1, Data: data}.Marshal()
	z.conn.Write(pkt)
}

// reset simulates the stick restarting: the network stops.
func (z *zstack) reset() {
	z.mu.Lock()
	z.state = 0
	z.mu.Unlock()
	z.write(0x41, 0x80, 0x00, 0x02, 0x01, 0x02, 0x07, 0x01)
}

func (z *zstack) run() {
	buf := make([]byte, 256)
	for {
		n, err := z.conn.Read(buf)
		if err != nil {
			return
		}
		f := buf[:n]
		data := f[4 : n-1]
		z.mu.Lock()
		state := z.state
		z.mu.Unlock()
		switch string(f[2:4]) {
		case "\x21\x01":
			z.write(0x61, 0x01, 0x59, 0x06)
		case "\x21\x02":
			z.write(0x61, 0x02, 0x02, 0x01, 0x02, 0x07, 0x01, 0xd1, 0xfe, 0x34, 0x01, 0x00)
		case "\x24\x00":
			z.write(0x64, 0x00, 0x00)
		case "\x24\x01": // AF_DATA_REQUEST: accept, confirm, record
			z.write(0x64, 0x01, 0x00)
			z.mu.Lock()
			st, mute := z.confirm, z.mute
			z.mu.Unlock()
			z.write(0x44, 0x80, st, 0x01, data[6])
			// A knob answers a write (command 2) to its thermostat.
			if st == 0 && !mute && data[4] == 0x01 && data[5] == 0x02 && data[12] == 0x02 {
				z.write(0x44, 0x81, 0, 0, 0x01, 0x02, data[0], data[1], 1, 1, 0, 0x50, 0, 0, 0, 0, 0, 0, 4,
					0x18, data[11], 0x04, 0x00, data[0], data[1], 0x1d)
			}
			if z.sent != nil {
				z.sent <- append([]byte(nil), data...)
			}
		case "\x27\x00": // UTIL_GET_DEVICE_INFO
			z.write(0x67, 0x00, 0, 0xf4, 0xe0, 0x04, 0x3a, 0x00, 0x4b, 0x12, 0x00, 0x00, 0x00, 0x07, state, 0)
		case "\x21\x13": // SYS_OSAL_NV_LENGTH
			z.mu.Lock()
			l := len(z.nv[binary.LittleEndian.Uint16(data)])
			z.mu.Unlock()
			z.write(0x61, 0x13, byte(l), byte(l>>8))
		case "\x21\x08": // SYS_OSAL_NV_READ
			z.mu.Lock()
			v, ok := z.nv[binary.LittleEndian.Uint16(data)]
			z.mu.Unlock()
			if !ok {
				z.write(0x61, 0x08, 0x01, 0)
				continue
			}
			z.write(0x61, 0x08, append([]byte{0, byte(len(v))}, v...)...)
		case "\x25\x50": // ZDO_EXT_NWK_INFO
			z.mu.Lock()
			r := []byte{0, 0, state}
			r = append(r, z.nv[nvPanID]...)
			r = append(r, 0, 0)
			r = append(r, z.nv[nvExtendedPanID]...)
			r = append(r, make([]byte, 8)...)
			r = append(r, 25)
			z.mu.Unlock()
			z.write(0x65, 0x50, r...)
		case "\x25\x40": // ZDO_STARTUP_FROM_APP
			z.mu.Lock()
			z.startups++
			z.mu.Unlock()
			z.write(0x65, 0x40, 0x00)
			go func() {
				z.write(0x45, 0xc0, 0x08)
				time.Sleep(10 * time.Millisecond)
				z.mu.Lock()
				z.state = devStateCoordinator
				z.mu.Unlock()
				z.write(0x45, 0xc0, 0x09)
			}()
		default:
			z.t.Logf("fake Z-Stack ignores % x", f)
		}
	}
}

func openWithState(t *testing.T, z *zstack, a net.Conn, state string) (*Daemon, error) {
	return openWithConfig(t, z, a, state, "")
}

func openWithConfig(t *testing.T, z *zstack, a net.Conn, state, config string) (*Daemon, error) {
	dir := t.TempDir()
	p := filepath.Join(dir, "network.json")
	if err := os.WriteFile(p, []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	go z.run()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	d := &Daemon{Device: "fake", NetworkPath: p}
	if config != "" {
		d.ConfigPath = filepath.Join(dir, "config.toml")
		os.WriteFile(d.ConfigPath, []byte(config), 0o644)
	}
	err := d.open(ctx, a)
	return d, err
}

func TestNetworkAlreadyRunning(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	z := newZstack(t, b, true)
	d, err := openWithState(t, z, a, testState)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if z.startups != 0 {
		t.Fatalf("started a running network")
	}
}

func TestNetworkStartedAndRestartedAfterReset(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	z := newZstack(t, b, false)
	d, err := openWithState(t, z, a, testState)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	z.mu.Lock()
	if z.startups != 1 || z.state != devStateCoordinator {
		t.Fatalf("startups %d, state %d", z.startups, z.state)
	}
	z.mu.Unlock()

	z.reset()
	deadline := time.Now().Add(3 * time.Second)
	for {
		z.mu.Lock()
		ok := z.startups == 2 && z.state == devStateCoordinator
		z.mu.Unlock()
		if ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("network not restarted after the reset")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRefusesOtherNetwork(t *testing.T) {
	cases := map[string]func(z *zstack){
		"other key": func(z *zstack) { z.nv[nvActiveKeyInfo][5] ^= 1 },
		"other PAN": func(z *zstack) { z.nv[nvPanID] = []byte{0x01, 0x02} },
		"blank":     func(z *zstack) { delete(z.nv, nvNIB) },
	}
	for name, change := range cases {
		for _, running := range []bool{false, true} {
			if name == "blank" && running {
				continue
			}
			a, b := net.Pipe()
			z := newZstack(t, b, running)
			change(z)
			_, err := openWithState(t, z, a, testState)
			if !errors.Is(err, ErrNotOurNetwork) {
				t.Errorf("%s (running %v): %v", name, running, err)
			}
			if z.startups != 0 {
				t.Errorf("%s: started anyway", name)
			}
			b.Close()
		}
	}
}

func TestBadState(t *testing.T) {
	for _, s := range []string{`{"channel": 9}`, `not json`} {
		a, b := net.Pipe()
		z := newZstack(t, b, true)
		if _, err := openWithState(t, z, a, s); err == nil {
			t.Errorf("%q accepted", s)
		}
		b.Close()
	}
}
