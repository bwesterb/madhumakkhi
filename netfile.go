package madhumakkhi

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// NetworkFile is the network file: our network and our devices. It holds
// the network key, so it must stay private (mode 0600).
type NetworkFile struct {
	Formed          string `json:"formed,omitempty"`
	CoordinatorIEEE string `json:"coordinator_ieee,omitempty"`
	NetworkParams
	Note    string       `json:"note,omitempty"`
	Devices []*netDevice `json:"devices,omitempty"`
}

// netDevice is what the daemon learns about a device and keeps in the
// network file. Names and rooms are in the config file.
type netDevice struct {
	IEEE  IEEE   `json:"ieee"`  // fixed
	Short Short  `json:"short"` // can change when the device rejoins
	Model string `json:"model,omitempty"`
}

// Device is a device in our network: what the daemon learned, with its
// name and room from the config.
type Device struct {
	IEEE  IEEE   `json:"ieee"`
	Short Short  `json:"short"`
	Name  string `json:"name,omitempty"`
	Room  string `json:"room,omitempty"`
	Model string `json:"model,omitempty"`
	// From the config: how HomeKit shows a switch.
	HomeKit string `json:"homekit,omitempty"`
}

// Short is a short network address, written as "0x450f".
type Short uint16

func (s Short) String() string { return fmt.Sprintf("0x%04x", uint16(s)) }

func (s Short) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

func (s *Short) UnmarshalText(t []byte) error {
	v, err := strconv.ParseUint(strings.TrimPrefix(string(t), "0x"), 16, 16)
	if err != nil {
		return fmt.Errorf("short address %q: %w", t, err)
	}
	*s = Short(v)
	return nil
}

func loadNetworkFile(path string) (*NetworkFile, error) {
	buf, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s NetworkFile
	if err := json.Unmarshal(buf, &s); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &s, nil
}

// save writes the network file atomically, keeping it private.
func (s *NetworkFile) save(path string) error {
	buf, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(buf, '\n'), 0o600)
}

// writeFileAtomic writes a file through a temporary file and a rename, so
// that a crash leaves either the old or the new file.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // a no-op after the rename
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// devices is the device list: learned devices in the network file, their
// names and rooms from the config.
type devices struct {
	mu   sync.Mutex
	file *NetworkFile // nil if we have no network file
	path string
	cfg  *Config
}

// seen records a device's short address, from a join or an announce. It
// returns the short address the device had before, and whether it is new.
func (ds *devices) seen(ieee IEEE, short uint16) (prev uint16, isNew bool) {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if ds.file == nil {
		return short, false
	}
	for _, d := range ds.file.Devices {
		if d.IEEE == ieee {
			prev = uint16(d.Short)
			if d.Short != Short(short) {
				log.Printf("device %s: short address %s → %s", ds.labelLocked(d), d.Short, Short(short))
				d.Short = Short(short)
				ds.saveLocked()
			}
			return prev, false
		}
	}
	d := &netDevice{IEEE: ieee, Short: Short(short)}
	ds.file.Devices = append(ds.file.Devices, d)
	log.Printf("new device %s (%s)", d.Short, d.IEEE)
	ds.saveLocked()
	return short, true
}

func (ds *devices) saveLocked() {
	if err := ds.file.save(ds.path); err != nil {
		log.Printf("saving %s: %v", ds.path, err)
	}
}

func (ds *devices) labelLocked(d *netDevice) string {
	if c, ok := ds.cfg.device(d.IEEE); ok {
		return c.name
	}
	return d.Short.String()
}

// setConfig replaces the config (names and rooms).
func (ds *devices) setConfig(c *Config) {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	ds.cfg = c
}

func (ds *devices) deviceLocked(d *netDevice) Device {
	dev := Device{IEEE: d.IEEE, Short: d.Short, Model: d.Model}
	if c, ok := ds.cfg.device(d.IEEE); ok {
		dev.Name, dev.Room, dev.HomeKit = c.name, c.Room, c.HomeKit
	}
	return dev
}

// list returns the devices, sorted by name, unnamed last.
func (ds *devices) list() []Device {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if ds.file == nil {
		return nil
	}
	out := make([]Device, len(ds.file.Devices))
	for i, d := range ds.file.Devices {
		out[i] = ds.deviceLocked(d)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.Name == "") != (b.Name == "") {
			return a.Name != ""
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.Short < b.Short
	})
	return out
}

// setModel notes a device's model; it reports whether that is news.
func (ds *devices) setModel(short uint16, model string) bool {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if ds.file == nil {
		return false
	}
	for _, d := range ds.file.Devices {
		if uint16(d.Short) == short && d.Model != model {
			log.Printf("device %s: model %s", ds.labelLocked(d), model)
			d.Model = model
			ds.saveLocked()
			return true
		}
	}
	return false
}

// byShort returns the device with this short address.
func (ds *devices) byShort(short uint16) (Device, bool) {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if ds.file == nil {
		return Device{}, false
	}
	for _, d := range ds.file.Devices {
		if uint16(d.Short) == short {
			return ds.deviceLocked(d), true
		}
	}
	return Device{}, false
}

// inRoom returns the devices in a room.
func (ds *devices) inRoom(room string) []Device {
	var out []Device
	for _, d := range ds.list() {
		if room != "" && d.Room == room {
			out = append(out, d)
		}
	}
	return out
}

// names returns the names of the given short addresses, where known.
func (ds *devices) names(shorts []uint16) map[uint16]string {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if ds.file == nil {
		return nil
	}
	var m map[uint16]string
	for _, s := range shorts {
		for _, d := range ds.file.Devices {
			if uint16(d.Short) != s {
				continue
			}
			if c, ok := ds.cfg.device(d.IEEE); ok {
				if m == nil {
					m = make(map[uint16]string)
				}
				m[s] = c.name
			}
		}
	}
	return m
}
