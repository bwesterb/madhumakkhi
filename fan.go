package madhumakkhi

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

// The ventilation fan, through pankha (an ESP32 that speaks the fan's radio
// protocol). Two things decide its speed:
//
//   - What someone chose, on the fan's own remote, pankha's page, HomeKit or
//     our API. It holds for fanHold and never longer, so that a fan left on
//     high doesn't stay there.
//   - Otherwise automatic: low, unless something asks for more (fanDemands):
//     for now a humid bathroom.
//
// We see a choice made elsewhere as a speed we didn't set.
const (
	fanPoll = 30 * time.Second // as often as pankha asks the fan
	fanHold = time.Hour
	fanLow  = 30 // %: the fan's speed 1
	fanMid  = 50 // 2
	fanHigh = 90 // 3
	fanMin  = 20 // the least pankha accepts

	// A shower raises the bathroom's humidity 9 to 20 points in half an hour;
	// otherwise it is at or below the hall's. Percentage points above it:
	showerStart = 6.0  // the fan goes to mid,
	showerHigh  = 10.0 // to high,
	showerEnd   = 2.0  // and back to low
	// Wet towels or a failing sensor needn't keep the fan up for ever: after
	// this, wait until the bathroom has been dry once.
	showerMax = 3 * time.Hour

	fanSilence = 2 * time.Minute // not heard for this long: log it, forget the speed
)

// FanConfig is the [fan] section.
type FanConfig struct {
	Host string `toml:"host"` // pankha's address
	// Names of the humidity sensors: the bathroom's, and one to compare with.
	Humidity  string `toml:"humidity"`
	Reference string `toml:"reference"`
}

// FanStatus is the answer to GET /fan.
type FanStatus struct {
	Host    string    `json:"host"`
	Seen    time.Time `json:"seen,omitzero"`
	Percent int       `json:"percent"`         // what the fan does
	Timer   bool      `json:"timer,omitempty"` // the fan's own timer runs
	Auto    int       `json:"auto"`            // what automatic asks
	Reason  string    `json:"reason"`          // for Auto
	// Someone's choice, until when.
	Chosen int       `json:"chosen,omitempty"`
	Until  time.Time `json:"until,omitzero"`
}

// FanRequest is the body of POST /fan: a speed for fanHold, or automatic.
type FanRequest struct {
	Percent int    `json:"percent,omitempty"`
	Auto    bool   `json:"auto,omitempty"`
	Source  string `json:"-"`
}

type fan struct {
	mu     sync.Mutex
	st     FanStatus
	set    int // what we last set, or found and accepted; 0: nothing yet
	asked  int // what we're setting: the fan may do it though we got no answer
	shower shower
	failed bool // logged that pankha doesn't answer
	poke   chan struct{}
	client http.Client
}

// shower follows the bathroom's humidity.
type shower struct {
	since time.Time // zero: none
	spent bool      // took showerMax: wait until it's dry
}

// demand returns the speed the bathroom asks for, given how many points more
// humid it is than the reference.
func (s *shower) demand(excess float64, now time.Time) (int, string) {
	switch {
	case excess <= showerEnd:
		*s = shower{}
	case s.spent:
	case s.since.IsZero():
		if excess >= showerStart {
			s.since = now
		}
	case now.Sub(s.since) >= showerMax:
		*s = shower{spent: true}
	}
	if s.since.IsZero() {
		return fanLow, ""
	}
	reason := fmt.Sprintf("bathroom %.0f points more humid", excess)
	if excess >= showerHigh {
		return fanHigh, reason
	}
	return fanMid, reason
}

// observe takes in what the fan does now.
func (f *fan) observe(percent int, timer bool, now time.Time) {
	st := &f.st
	ended := st.Timer && !timer
	st.Percent, st.Timer, st.Seen = percent, timer, now
	// Low when we start needn't be a choice; anything else may be someone's.
	ours := percent == f.set || percent == f.asked || f.set == 0 && percent <= fanLow
	f.set, f.asked = percent, 0
	switch {
	case ended:
		// The fan went back by itself: that choice is over.
		st.Chosen, st.Until = 0, time.Time{}
	case !ours:
		f.choose(percent, now, "the remote or pankha's page")
	}
}

// choose notes someone's choice. Choosing what automatic does anyway means
// automatic: after "3" for cooking, "1" doesn't keep the fan low in a shower.
func (f *fan) choose(percent int, now time.Time, source string) {
	if percent == f.st.Auto {
		f.st.Chosen, f.st.Until = 0, time.Time{}
		log.Printf("fan: %d%%, as automatic (%s)", percent, source)
		return
	}
	f.st.Chosen, f.st.Until = percent, now.Add(fanHold)
	log.Printf("fan: %d%% until %s (%s)", percent, f.st.Until.Format("15:04"), source)
}

// want returns the speed the fan should have now.
func (f *fan) want(now time.Time) int {
	st := &f.st
	if st.Chosen != 0 && !now.Before(st.Until) {
		log.Printf("fan: %d%% was chosen %s ago: automatic again", st.Chosen, fanHold)
		st.Chosen, st.Until = 0, time.Time{}
	}
	if st.Chosen != 0 {
		return st.Chosen
	}
	return st.Auto
}

// excess is how much more humid (in points) the bathroom is than the
// reference; false if either sensor is silent.
func (d *Daemon) excess(c FanConfig) (float64, bool) {
	hum := func(name string) (float64, bool) {
		for _, dev := range d.devices.list() {
			short := uint16(dev.Short)
			if dev.Name != name || name == "" || !d.live.heardWithin(short, heardMax) {
				continue
			}
			if v, ok := d.live.get(short, 0x0405, 0x0000); ok && v.Int() <= 10000 {
				return float64(v.Int()) / 100, true
			}
		}
		return 0, false
	}
	a, ok1 := hum(c.Humidity)
	b, ok2 := hum(c.Reference)
	return a - b, ok1 && ok2
}

// setAuto works out what automatic asks: the most any demand does.
func (d *Daemon) setAuto(c FanConfig, now time.Time) {
	f := &d.fan
	auto, reason := fanLow, "nothing asks for more"
	if e, ok := d.excess(c); ok {
		if p, r := f.shower.demand(e, now); p > auto {
			auto, reason = p, r
		}
	} else {
		f.shower = shower{}
	}
	if auto != f.st.Auto && f.st.Auto != 0 {
		log.Printf("fan: automatic %d%% -> %d%%: %s", f.st.Auto, auto, reason)
	}
	f.st.Auto, f.st.Reason = auto, reason
}

type pankhaStatus struct {
	Percent int  `json:"percent"`
	Timer   bool `json:"timer"`
	Age     int  `json:"age"` // s since pankha heard the fan; -1: never
}

// pankha asks pankha something; every answer is its status.
func (f *fan) pankha(method, host, path string) (pankhaStatus, error) {
	var s pankhaStatus
	req, err := http.NewRequest(method, "http://"+host+path, nil)
	if err != nil {
		return s, err
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return s, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return s, err
	}
	if resp.StatusCode != http.StatusOK {
		return s, fmt.Errorf("pankha: %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, err
	}
	if s.Age < 0 || time.Duration(s.Age)*time.Second > fanSilence {
		return s, fmt.Errorf("pankha hasn't heard the fan")
	}
	return s, nil
}

// fanPath is the request for a speed: the fan's own speeds by number, so
// that its remote and pankha's page show them as such.
func fanPath(percent int) string {
	switch percent {
	case fanLow:
		return "/speed?speed=1"
	case fanMid:
		return "/speed?speed=2"
	case fanHigh:
		return "/speed?speed=3"
	case 100:
		return "/speed?speed=4"
	}
	return fmt.Sprintf("/speed?percent=%d", percent)
}

// stepFan looks at the fan once, and sets it if it should do something else.
// Only runFan calls it.
func (d *Daemon) stepFan(c FanConfig, now time.Time) error {
	f := &d.fan
	// "serf" tells pankha that we're watching: without us it puts the fan back
	// on low itself, after two hours.
	s, err := f.pankha(http.MethodGet, c.Host, "/status?serf")
	f.mu.Lock()
	f.st.Host = c.Host
	d.setAuto(c, now)
	if err != nil {
		f.mu.Unlock()
		return err
	}
	f.observe(s.Percent, s.Timer, now)
	want := f.want(now)
	if want == s.Percent {
		f.mu.Unlock()
		return nil
	}
	f.asked = want
	f.mu.Unlock()
	s, err = f.pankha(http.MethodPost, c.Host, fanPath(want))
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.set, f.asked = s.Percent, 0
	f.st.Percent, f.st.Timer = s.Percent, s.Timer
	f.mu.Unlock()
	return nil
}

func (d *Daemon) fanConfig() FanConfig {
	d.devices.mu.Lock()
	defer d.devices.mu.Unlock()
	if d.devices.cfg == nil {
		return FanConfig{}
	}
	return d.devices.cfg.Fan
}

// runFan keeps the fan at the right speed while the stick is up.
func (d *Daemon) runFan() {
	f := &d.fan
	t := time.NewTicker(fanPoll)
	defer t.Stop()
	started := time.Now()
	for {
		if c := d.fanConfig(); c.Host != "" {
			err := d.stepFan(c, time.Now())
			f.mu.Lock()
			seen := f.st.Seen
			if seen.IsZero() {
				seen = started
			}
			switch {
			case err == nil && f.failed:
				f.failed = false
				log.Print("fan: back")
			case err != nil && !f.failed && time.Since(seen) > fanSilence:
				f.failed = true
				log.Printf("fan: %v", err)
			}
			f.mu.Unlock()
		}
		select {
		case <-t.C:
		case <-f.poke:
		case <-d.conn.Done():
			return
		}
	}
}

// Fan returns what we know about the fan.
func (d *Daemon) Fan() FanStatus {
	d.fan.mu.Lock()
	defer d.fan.mu.Unlock()
	return d.fan.st
}

// SetFan sets the fan's speed for fanHold, or puts it back on automatic.
func (d *Daemon) SetFan(req FanRequest) error {
	if d.fanConfig().Host == "" {
		return fmt.Errorf("no fan")
	}
	if !req.Auto && (req.Percent < fanMin || req.Percent > 100) {
		return fmt.Errorf("fan: %d%%: want %d to 100", req.Percent, fanMin)
	}
	f := &d.fan
	f.mu.Lock()
	if req.Auto {
		if f.st.Chosen != 0 {
			log.Printf("fan: automatic (%s)", req.Source)
		}
		f.st.Chosen, f.st.Until = 0, time.Time{}
	} else {
		f.choose(req.Percent, time.Now(), req.Source)
	}
	f.mu.Unlock()
	select {
	case f.poke <- struct{}{}:
	default:
	}
	return nil
}
