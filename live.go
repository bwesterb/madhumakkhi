package madhumakkhi

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bwesterb/madhumakkhi/zcl"
)

// Value is the latest value of one attribute of a device, as last
// reported or read.
type Value struct {
	Endpoint byte      `json:"endpoint"`
	Cluster  uint16    `json:"cluster"`
	Time     time.Time `json:"time"`
	zcl.Attr
}

// String renders the value with its name and unit.
func (v Value) String() string { return formatAttr(v.Cluster, v.Attr) }

// Name is the attribute's name, or its ID in hex.
func (v Value) Name() string { return attrName(v.Cluster, v.ID) }

// Display is the value with its unit, or its enum name.
func (v Value) Display() string { return formatValue(v.Cluster, v.Attr) }

// Plain is the value without its unit.
func (v Value) Plain() string {
	s := formatValue(v.Cluster, v.Attr)
	if u := attrInfos[v.Cluster][v.ID].unit; u != "" {
		s = strings.TrimSuffix(s, " "+u)
	}
	return s
}

// Get returns the latest value of an attribute (on any endpoint).
func (d DeviceStatus) Get(cluster, id uint16) (Value, bool) {
	for _, v := range d.Values {
		if v.Cluster == cluster && v.ID == id {
			return v, true
		}
	}
	return Value{}, false
}

// get returns the latest value of an attribute of a device (on any
// endpoint).
func (l *live) get(short, cluster, id uint16) (Value, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	h := l.byShort[short]
	if h == nil {
		return Value{}, false
	}
	for k, v := range h.values {
		if k.cluster == cluster && k.id == id {
			return v, true
		}
	}
	return Value{}, false
}

// heardWithin reports whether we heard anything from a device in the last
// max. (Not whether a value is that recent: devices report some values,
// such as a knob's running state, only when they change.)
func (l *live) heardWithin(short uint16, max time.Duration) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	h := l.byShort[short]
	return h != nil && time.Since(h.lastSeen) <= max
}

// ClusterName returns the cluster's name, or its ID in hex.
func ClusterName(c uint16) string { return clusterName(c) }

// DeviceStatus is a device with what we last heard from it; the answer
// to GET /devices.
type DeviceStatus struct {
	Device
	LastSeen    time.Time `json:"last_seen,omitzero"`
	LinkQuality byte      `json:"lqi,omitempty"`
	Values      []Value   `json:"values,omitempty"`
	// Knobs: how many times in a row it didn't open when we made it.
	FailedNudges int `json:"failed_nudges,omitempty"`
}

type attrKey struct {
	endpoint byte
	cluster  uint16
	id       uint16
}

// heard is what we last heard from one device.
type heard struct {
	lastSeen time.Time
	lqi      byte
	values   map[attrKey]Value
}

// live keeps what we hear from devices, in memory only: after a restart
// it fills again as devices report.
type live struct {
	mu      sync.Mutex
	byShort map[uint16]*heard
	dirty   bool // changed since the last save
}

// update records an incoming ZCL message.
func (l *live) update(z *ZCLMessage, t time.Time) {
	if z.Outgoing {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.byShort == nil {
		l.byShort = make(map[uint16]*heard)
	}
	h := l.byShort[z.Peer]
	if h == nil {
		h = &heard{values: make(map[attrKey]Value)}
		l.byShort[z.Peer] = h
	}
	h.lastSeen, h.lqi = t, z.LinkQuality
	l.dirty = true
	set := func(a zcl.Attr) {
		h.values[attrKey{z.Endpoint, z.Cluster, a.ID}] = Value{Endpoint: z.Endpoint, Cluster: z.Cluster, Time: t, Attr: a}
	}
	if z.Header.Command == zcl.ReportAttributes {
		for _, a := range z.Attrs {
			set(a)
		}
	}
	for _, r := range z.Read {
		if r.Status == zcl.StatusSuccess {
			set(r.Attr)
		}
	}
}

// moved carries what we heard over when a device's short address changes.
func (l *live) moved(from, to uint16) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if h, ok := l.byShort[from]; ok && from != to {
		l.byShort[to] = h
		delete(l.byShort, from)
		l.dirty = true
	}
}

// status combines the device list with what we heard. Devices we heard
// from but don't know come last.
func (l *live) status(list []Device) []DeviceStatus {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]DeviceStatus, 0, len(list))
	known := make(map[uint16]bool)
	add := func(d Device, h *heard) {
		s := DeviceStatus{Device: d}
		if h != nil {
			s.LastSeen, s.LinkQuality = h.lastSeen, h.lqi
			for _, v := range h.values {
				s.Values = append(s.Values, v)
			}
			sort.Slice(s.Values, func(i, j int) bool {
				a, b := s.Values[i], s.Values[j]
				if a.Endpoint != b.Endpoint {
					return a.Endpoint < b.Endpoint
				}
				if a.Cluster != b.Cluster {
					return a.Cluster < b.Cluster
				}
				return a.ID < b.ID
			})
		}
		out = append(out, s)
	}
	for _, d := range list {
		known[uint16(d.Short)] = true
		add(d, l.byShort[uint16(d.Short)])
	}
	var unknown []uint16
	for s := range l.byShort {
		if !known[s] {
			unknown = append(unknown, s)
		}
	}
	sort.Slice(unknown, func(i, j int) bool { return unknown[i] < unknown[j] })
	for _, s := range unknown {
		add(Device{Short: Short(s)}, l.byShort[s])
	}
	return out
}

// Ago renders how long ago t was, compactly.
func Ago(t, now time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := now.Sub(t).Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh%02dm ago", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}

// liveEntry is one device in the live file.
type liveEntry struct {
	IEEE     *IEEE     `json:"ieee,omitempty"` // if the device is on our list
	Short    Short     `json:"short"`
	LastSeen time.Time `json:"last_seen"`
	LQI      byte      `json:"lqi,omitempty"`
	Values   []Value   `json:"values,omitempty"`
}

// save writes what we heard to path, if anything changed. Devices on the
// list are stored by IEEE address, so they survive a new short address.
func (l *live) save(path string, list []Device) error {
	l.mu.Lock()
	if !l.dirty {
		l.mu.Unlock()
		return nil
	}
	ieeeOf := make(map[uint16]IEEE)
	for _, d := range list {
		ieeeOf[uint16(d.Short)] = d.IEEE
	}
	var entries []liveEntry
	for short, h := range l.byShort {
		e := liveEntry{Short: Short(short), LastSeen: h.lastSeen, LQI: h.lqi}
		if a, ok := ieeeOf[short]; ok {
			e.IEEE = &a
		}
		for _, v := range h.values {
			e.Values = append(e.Values, v)
		}
		entries = append(entries, e)
	}
	l.dirty = false
	l.mu.Unlock()

	sort.Slice(entries, func(i, j int) bool { return entries[i].Short < entries[j].Short })
	buf, err := json.MarshalIndent(struct {
		Devices []liveEntry `json:"devices"`
	}{entries}, "", " ")
	if err != nil {
		return err
	}
	if err := writeFileAtomic(path, append(buf, '\n'), 0o600); err != nil {
		l.mu.Lock()
		l.dirty = true
		l.mu.Unlock()
		return err
	}
	return nil
}

// load reads what we heard before a restart. Devices stored by IEEE
// address get their current short address from the list.
func (l *live) load(path string, list []Device) error {
	buf, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var f struct {
		Devices []liveEntry `json:"devices"`
	}
	if err := json.Unmarshal(buf, &f); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	shortOf := make(map[IEEE]uint16)
	for _, d := range list {
		shortOf[d.IEEE] = uint16(d.Short)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.byShort == nil {
		l.byShort = make(map[uint16]*heard)
	}
	for _, e := range f.Devices {
		short := uint16(e.Short)
		if e.IEEE != nil {
			if s, ok := shortOf[*e.IEEE]; ok {
				short = s
			}
		}
		h := &heard{lastSeen: e.LastSeen, lqi: e.LQI, values: make(map[attrKey]Value)}
		for _, v := range e.Values {
			h.values[attrKey{v.Endpoint, v.Cluster, v.ID}] = v
		}
		l.byShort[short] = h
	}
	return nil
}
