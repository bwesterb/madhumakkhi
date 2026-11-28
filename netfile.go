package madhumakkhi

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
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
	Note    string    `json:"note,omitempty"`
	Devices []*Device `json:"devices,omitempty"`
}

// Device is a device in our network.
type Device struct {
	IEEE  IEEE   `json:"ieee"`  // fixed
	Short Short  `json:"short"` // can change when the device rejoins
	Name  string `json:"name,omitempty"`
	Model string `json:"model,omitempty"`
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

// devices is the device list, kept in the network file.
type devices struct {
	mu   sync.Mutex
	file *NetworkFile // nil if we have no network file
	path string
}

var nameRE = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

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
				log.Printf("device %s: short address %s → %s", d.label(), d.Short, Short(short))
				d.Short = Short(short)
				ds.saveLocked()
			}
			return prev, false
		}
	}
	d := &Device{IEEE: ieee, Short: Short(short)}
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

// find looks a device up by name, short address ("0x450f") or IEEE
// address. Call with mu held.
func (ds *devices) findLocked(ref string) *Device {
	if ds.file == nil {
		return nil
	}
	ref = strings.ToLower(ref)
	for _, d := range ds.file.Devices {
		if d.Name == ref || d.Short.String() == ref || d.IEEE.String() == ref {
			return d
		}
	}
	return nil
}

// setName names a device; an empty name removes its name.
func (ds *devices) setName(ref, name string) (Device, error) {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if ds.file == nil {
		return Device{}, fmt.Errorf("no network file: no device list")
	}
	d := ds.findLocked(ref)
	if d == nil {
		return Device{}, fmt.Errorf("no device %q", ref)
	}
	if name != "" {
		if !nameRE.MatchString(name) {
			return Device{}, fmt.Errorf("name %q: use lowercase letters, digits and dashes, starting with a letter", name)
		}
		if o := ds.findLocked(name); o != nil && o != d {
			return Device{}, fmt.Errorf("name %q is taken by %s", name, o.IEEE)
		}
	}
	d.Name = name
	if err := ds.file.save(ds.path); err != nil {
		return Device{}, err
	}
	return *d, nil
}

// list returns a copy of the devices, sorted by name, unnamed last.
func (ds *devices) list() []Device {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if ds.file == nil {
		return nil
	}
	out := make([]Device, len(ds.file.Devices))
	for i, d := range ds.file.Devices {
		out[i] = *d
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
			if uint16(d.Short) == s && d.Name != "" {
				if m == nil {
					m = make(map[uint16]string)
				}
				m[s] = d.Name
			}
		}
	}
	return m
}

func (d *Device) label() string {
	if d.Name != "" {
		return d.Name
	}
	return d.Short.String()
}
