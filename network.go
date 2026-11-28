package madhumakkhi

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/bwesterb/madhumakkhi/znp"
)

// NetworkState is our Zigbee network as kept in the state file: what the
// stick must hold before we start it. The network key is secret.
type NetworkState struct {
	Channel       int    `json:"channel"`
	PanID         string `json:"pan_id"`                // "0x6be9"
	ExtendedPanID string `json:"extended_pan_id"`       // "5b:19:b2:0f:81:65:4c:e3"
	NetworkKey    string `json:"network_key,omitempty"` // 32 hex digits
}

// network is NetworkState parsed.
type network struct {
	channel int
	panID   uint16
	extPan  [8]byte // as written, most significant byte first
	key     [16]byte
}

// loadNetwork reads the network from the state file.
func loadNetwork(path string) (*network, error) {
	buf, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s NetworkState
	if err := json.Unmarshal(buf, &s); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return s.parse()
}

func (s NetworkState) parse() (*network, error) {
	var n network
	if s.Channel < 11 || s.Channel > 26 {
		return nil, fmt.Errorf("state: channel %d not in 11..26", s.Channel)
	}
	n.channel = s.Channel
	pan, err := strconv.ParseUint(strings.TrimPrefix(s.PanID, "0x"), 16, 16)
	if err != nil {
		return nil, fmt.Errorf("state: pan_id %q: %w", s.PanID, err)
	}
	n.panID = uint16(pan)
	ext, err := hex.DecodeString(strings.ReplaceAll(s.ExtendedPanID, ":", ""))
	if err != nil || len(ext) != 8 {
		return nil, fmt.Errorf("state: extended_pan_id %q: want 8 bytes", s.ExtendedPanID)
	}
	copy(n.extPan[:], ext)
	key, err := hex.DecodeString(s.NetworkKey)
	if err != nil || len(key) != 16 {
		return nil, errors.New("state: network_key: want 32 hex digits")
	}
	copy(n.key[:], key)
	return &n, nil
}

// extPanLE is the extended PAN ID as the stick stores and reports it.
func (n *network) extPanLE() []byte {
	b := make([]byte, 8)
	for i := range b {
		b[i] = n.extPan[7-i]
	}
	return b
}

func (n *network) String() string {
	return fmt.Sprintf("channel %d, PAN ID 0x%04x, extended PAN ID % x", n.channel, n.panID, n.extPan)
}

// NV items (zigpy-znp, zigbee-herdsman) and device states (SWRA198).
const (
	nvNIB           = 0x0021
	nvExtendedPanID = 0x002d
	nvActiveKeyInfo = 0x003a // KeySeqNum, then the 16-byte key
	nvPanID         = 0x0083

	devStateCoordinator = 0x09
)

// ErrNotOurNetwork means the stick holds a network other than ours, or
// none; we never overwrite it by ourselves.
var ErrNotOurNetwork = errors.New("the stick doesn't hold our network")

func (d *Daemon) sreq(ctx context.Context, subsystem, id byte, data ...byte) ([]byte, error) {
	rsp, err := d.conn.Request(ctx, znp.NewFrame(znp.SREQ, subsystem, id, data))
	if err != nil {
		return nil, err
	}
	return rsp.Data, nil
}

func (d *Daemon) nvLength(ctx context.Context, id uint16) (int, error) {
	r, err := d.sreq(ctx, znp.SYS, 0x13, byte(id), byte(id>>8))
	if err != nil {
		return 0, err
	}
	if len(r) < 2 {
		return 0, fmt.Errorf("SYS_OSAL_NV_LENGTH 0x%04x: % x", id, r)
	}
	return int(binary.LittleEndian.Uint16(r)), nil
}

func (d *Daemon) nvRead(ctx context.Context, id uint16) ([]byte, error) {
	r, err := d.sreq(ctx, znp.SYS, 0x08, byte(id), byte(id>>8), 0)
	if err != nil {
		return nil, err
	}
	if len(r) < 2 || r[0] != 0 || len(r) < 2+int(r[1]) {
		return nil, fmt.Errorf("SYS_OSAL_NV_READ 0x%04x: % x", id, r)
	}
	return r[2 : 2+int(r[1])], nil
}

// deviceState returns the stick's device state from UTIL_GET_DEVICE_INFO.
func (d *Daemon) deviceState(ctx context.Context) (byte, error) {
	r, err := d.sreq(ctx, znp.UTIL, 0x00)
	if err != nil {
		return 0, err
	}
	if len(r) < 13 || r[0] != 0 {
		return 0, fmt.Errorf("UTIL_GET_DEVICE_INFO: % x", r)
	}
	return r[12], nil
}

// checkRunning verifies that the running network is ours.
func (d *Daemon) checkRunning(ctx context.Context) error {
	r, err := d.sreq(ctx, znp.ZDO, 0x50) // ZDO_EXT_NWK_INFO
	if err != nil {
		return err
	}
	// ShortAddr(2) DevState PanID(2) ParentAddr(2) ExtPanID(8)
	// ExtParentAddr(8) Channel
	if len(r) < 24 {
		return fmt.Errorf("ZDO_EXT_NWK_INFO: %d bytes", len(r))
	}
	n := d.network
	pan := binary.LittleEndian.Uint16(r[3:])
	if pan != n.panID || !bytes.Equal(r[7:15], n.extPanLE()) || int(r[23]) != n.channel {
		return fmt.Errorf("%w: running PAN ID 0x%04x, extended % x, channel %d; want %s",
			ErrNotOurNetwork, pan, r[7:15], r[23], n)
	}
	return d.checkKey(ctx)
}

func (d *Daemon) checkKey(ctx context.Context) error {
	k, err := d.nvRead(ctx, nvActiveKeyInfo)
	if err != nil {
		return err
	}
	if len(k) < 17 || !bytes.Equal(k[1:17], d.network.key[:]) {
		return fmt.Errorf("%w: its network key differs", ErrNotOurNetwork)
	}
	return nil
}

// checkStored verifies that the stick's memory holds our network.
func (d *Daemon) checkStored(ctx context.Context) error {
	n := d.network
	l, err := d.nvLength(ctx, nvNIB)
	if err != nil {
		return err
	}
	if l == 0 {
		return fmt.Errorf("%w: it has no network (no NIB)", ErrNotOurNetwork)
	}
	pan, err := d.nvRead(ctx, nvPanID)
	if err != nil {
		return err
	}
	ext, err := d.nvRead(ctx, nvExtendedPanID)
	if err != nil {
		return err
	}
	if len(pan) != 2 || binary.LittleEndian.Uint16(pan) != n.panID || !bytes.Equal(ext, n.extPanLE()) {
		return fmt.Errorf("%w: stored PAN ID % x, extended % x; want %s", ErrNotOurNetwork, pan, ext, n)
	}
	return d.checkKey(ctx)
}

// ensureNetwork makes sure our network runs on the stick: it checks a
// running network, or starts the stored one, and refuses anything else.
func (d *Daemon) ensureNetwork(ctx context.Context) error {
	d.netMu.Lock()
	defer d.netMu.Unlock()

	state, err := d.deviceState(ctx)
	if err != nil {
		return err
	}
	if state == devStateCoordinator {
		if err := d.checkRunning(ctx); err != nil {
			return err
		}
		log.Printf("network running: %s", d.network)
		return nil
	}
	if err := d.checkStored(ctx); err != nil {
		return err
	}

	log.Printf("starting the stored network (device state 0x%02x): %s", state, d.network)
	for len(d.stateChanges) > 0 {
		<-d.stateChanges
	}
	r, err := d.sreq(ctx, znp.ZDO, 0x40, 100, 0) // ZDO_STARTUP_FROM_APP, 100 ms delay
	if err != nil {
		return err
	}
	if len(r) < 1 || r[0] > 1 { // 0: restored, 1: new network state
		return fmt.Errorf("ZDO_STARTUP_FROM_APP: % x", r)
	}
	wait := time.NewTimer(60 * time.Second)
	defer wait.Stop()
	for state != devStateCoordinator {
		select {
		case state = <-d.stateChanges:
		case <-wait.C:
			return fmt.Errorf("network didn't start: device state 0x%02x after 60 s", state)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := d.checkRunning(ctx); err != nil {
		return err
	}
	log.Printf("network running: %s", d.network)
	return nil
}
