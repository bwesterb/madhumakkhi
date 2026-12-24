package madhumakkhi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bwesterb/madhumakkhi/zcl"
)

func TestParseOT(t *testing.T) {
	ms := parseOT("T10015A00B50013700\r\n")
	if len(ms) != 2 || ms[0].src != 'T' || ms[0].typ != otWrite || ms[0].id != 1 || f88(ms[0].val) != 90 ||
		ms[1].src != 'B' || ms[1].typ != otWriteAck || f88(ms[1].val) != 55 {
		t.Fatalf("%+v", ms)
	}
	if len(parseOT("PR: A=OpenTherm Gateway 6.8")) != 0 {
		t.Fatal("a reply parsed as a message")
	}
	if f88(0xff80) != -0.5 {
		t.Fatal("negative f8.8")
	}
}

// fakeOTGW records the commands it gets.
type fakeOTGW struct {
	mu   sync.Mutex
	cmds []string
}

func (f *fakeOTGW) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var c struct{ Command string }
	json.NewDecoder(r.Body).Decode(&c)
	f.mu.Lock()
	f.cmds = append(f.cmds, c.Command)
	f.mu.Unlock()
	fmt.Fprint(w, `{"status":"queued"}`)
}

func (f *fakeOTGW) take() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := strings.Join(f.cmds, " ")
	f.cmds = nil
	return s
}

func TestSteerOTGW(t *testing.T) {
	gw := &fakeOTGW{}
	srv := httptest.NewServer(gw)
	defer srv.Close()

	d := &Daemon{}
	d.devices = devices{file: &NetworkFile{Devices: []*netDevice{
		{IEEE: 1, Short: 0x1001, Model: "TRVZB"},
		{IEEE: 2, Short: 0x1002, Model: "SNZB-02P"},
	}}}
	d.devices.setConfig(parseConfig(t, `
[boiler]
otgw = "`+strings.TrimPrefix(srv.URL, "http://")+`"
[devices.office]
ieee = "00:00:00:00:00:00:00:01"
room = "office"
[devices.office-sensor]
ieee = "00:00:00:00:00:00:00:02"
room = "office"
`))
	d.rooms.init()
	d.rooms.targets["office"] = &roomTarget{Target: 2200}
	statePath := filepath.Join(t.TempDir(), "otgw.json")
	d.ot.loadState(statePath)
	office := func(centi int64) {
		d.live.update(&ZCLMessage{Peer: 0x1002, Endpoint: 1, Cluster: clusterTemperature,
			Header: zcl.Header{Command: zcl.ReportAttributes},
			Attrs:  []zcl.Attr{{ID: 0, Type: zcl.TypeInt16, N: uint64(centi)}}}, time.Now())
	}
	demand := func(rooms ...string) {
		d.boiler.mu.Lock()
		d.boiler.status.Demand = rooms
		d.boiler.mu.Unlock()
	}
	now := time.Date(2026, 12, 4, 18, 0, 0, 0, time.UTC)
	ot := func(lines ...string) {
		d.ot.mu.Lock()
		for _, l := range lines {
			for _, m := range parseOT(l) {
				d.ot.handle(m, now)
			}
		}
		d.ot.mu.Unlock()
	}
	silent := false
	step := func(want string) {
		t.Helper()
		if !silent {
			ot("T00000300") // the thermostat polls all the time
		}
		d.steerOTGW(now)
		if got := gw.take(); got != want {
			t.Fatalf("%s: sent %q, want %q (%+v)", now.Format("15:04"), got, want, d.OTGW())
		}
	}
	status := func(flame bool, mod float64) {
		lo := 0x02 // CH active
		if flame {
			lo |= 0x08
		}
		ot(fmt.Sprintf("B4000%04X", 0x0300|lo), fmt.Sprintf("B4011%04X", int(mod*256)))
	}
	water := func(c float64) { ot(fmt.Sprintf("B4019%04X", int(c*256))) }
	setpoint := func(c float64) { ot(fmt.Sprintf("B5001%04X", int(c*256))) }

	// No messages from the gateway yet: nothing sent.
	office(2190)
	demand("office")
	silent = true
	step("")
	silent = false
	// Messages, office asks, 0.1 °C below: start at 55 (floor 46).
	status(false, 0)
	water(40)
	step("CS=55 CH=1")
	if o := d.OTGW(); !o.Steering || o.Target != 55 || !o.CH {
		t.Fatalf("%+v", o)
	}
	// It burns at minimum for 8 minutes and overshoots to 58: up to 58,
	// pause until 10 minutes after the burn.
	setpoint(55)
	status(true, 0)
	now = now.Add(8 * time.Minute)
	water(58)
	status(false, 0)
	step("CS=10 CH=0") // paused
	if o := d.OTGW(); o.Target != 58 || o.CH {
		t.Fatalf("%+v", o)
	}
	now = now.Add(5 * time.Minute)
	step("CS=10 CH=0")
	// A burn in the pause (hot water, or the boiler's own) neither extends
	// the pause nor raises the setpoint.
	status(true, 0)
	now = now.Add(time.Minute)
	setpoint(10)
	water(45)
	status(false, 0)
	step("CS=10 CH=0")
	if o := d.OTGW(); o.Target != 58 || !o.Pause.Equal(time.Date(2026, 12, 4, 18, 18, 0, 0, time.UTC)) {
		t.Fatalf("%+v", o)
	}
	now = now.Add(5 * time.Minute)
	step("CS=58 CH=1")
	// A steady burn modulating at 30 %: down by one after 5 minutes, and
	// not again within the next 5.
	setpoint(58)
	status(true, 30)
	now = now.Add(5 * time.Minute)
	step("CS=57 CH=1")
	now = now.Add(time.Minute)
	step("CS=57 CH=1")
	// No room asks: heating off; the next period starts at 57.
	demand()
	step("CS=10 CH=0")
	demand("office")
	step("CS=57 CH=1")
	// The office far below target: the comfort floor (45 + 10 × 2.2).
	office(1980)
	step("CS=67 CH=1")
	// Closer: the floor (53) is below the adaptive 57 again. The office
	// doesn't warm for 45 minutes: up by 2.
	office(2120)
	step("CS=57 CH=1")
	now = now.Add(46 * time.Minute)
	office(2125)
	step("CS=59 CH=1")
	// Again 45 minutes without warming, but the boiler burns at its
	// minimum with the water above the setpoint: no step up.
	status(true, 0)
	water(60)
	now = now.Add(46 * time.Minute)
	office(2128)
	step("CS=59 CH=1")
	// Modulating: down to 58. A burn ending right after that ended because
	// we lowered: it doesn't count. (The office isn't warming, but that
	// rule is tested above: keep it out.)
	d.ot.lastBump = now
	status(true, 30)
	now = now.Add(6 * time.Minute)
	step("CS=58 CH=1")
	now = now.Add(time.Minute)
	setpoint(58)
	water(59)
	status(false, 0)
	step("CS=58 CH=1")
	// Long burns ending at the setpoint raise it, but not above 62.
	burn := func() {
		d.ot.lastBump = now
		now = now.Add(3 * time.Minute)
		status(true, 0)
		now = now.Add(11 * time.Minute)
		setpoint(d.OTGW().Target)
		water(d.OTGW().Target + 1)
		status(false, 0)
	}
	burn()
	step("CS=61 CH=1")
	burn()
	step("CS=62 CH=1")
	burn()
	step("CS=62 CH=1")
	// Far below target, the comfort floor (65) goes above that.
	office(2000)
	d.ot.lastBump = now // keep the not-warming rule out of this
	step("CS=65 CH=1")
	// The last setpoint is kept for a restart...
	var o2 otgw
	o2.loadState(statePath)
	if o2.lastGood != 65 {
		t.Fatalf("kept %v", o2.lastGood)
	}
	// ... but a heating period starts at most at 60.
	demand()
	step("CS=10 CH=0")
	office(2180)
	demand("office")
	step("CS=60 CH=1")
	// The gateway goes silent: back to the thermostat, once.
	silent = true
	now = now.Add(3 * time.Minute)
	step("CS=0")
	step("")
}

// A burn going when we start has no known start: its end counts neither
// as short nor as overshoot.
func TestOTGWBurnBeforeStart(t *testing.T) {
	var o otgw
	now := time.Date(2026, 12, 4, 22, 7, 0, 0, time.UTC)
	feed := func(lines ...string) {
		for _, l := range lines {
			for _, m := range parseOT(l) {
				o.handle(m, now)
			}
		}
	}
	feed("B5001" + "3700") // setpoint 55
	feed("B4019" + "3F00") // water 63
	feed("B4000030A")      // flame on: the first status we see
	now = now.Add(30 * time.Second)
	feed("B40000302") // flame off
	if len(o.ends) != 0 {
		t.Fatalf("ends %+v", o.ends)
	}
	// The next burn counts.
	feed("B4000030A")
	now = now.Add(2 * time.Minute)
	feed("B40000302")
	if len(o.ends) != 1 || o.ends[0].dur != 2*time.Minute || !o.ends[0].heating {
		t.Fatalf("ends %+v", o.ends)
	}
}

// A heating burn that ends with a moment of hot water stays a heating burn;
// one that is mostly hot water is hot water.
func TestOTGWBurnKind(t *testing.T) {
	var o otgw
	now := time.Date(2026, 12, 5, 11, 18, 0, 0, time.UTC)
	feed := func(d time.Duration, l string) {
		now = now.Add(d)
		for _, m := range parseOT(l) {
			o.handle(m, now)
		}
	}
	feed(0, "B40000302") // first status: off
	feed(time.Second, "BC000030A")
	for i := 0; i < 6; i++ {
		feed(30*time.Second, "BC000030A")
	}
	feed(time.Second, "BC000030C") // hot water for a second
	feed(time.Second, "B40000304")
	feed(time.Second, "B40000302")
	feed(time.Second, "BC000030C") // a hot-water burn
	for i := 0; i < 4; i++ {
		feed(30*time.Second, "BC000030C")
	}
	feed(time.Second, "B40000302")
	if len(o.ends) != 2 || !o.ends[0].heating || o.ends[1].heating {
		t.Fatalf("ends %+v", o.ends)
	}
}

// A stream down for seconds isn't logged; one down for a minute is, once.
func TestOTGWDownQuiet(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	var o otgw
	o.down("gw", fmt.Errorf("EOF"), 5*time.Second)
	o.down("gw", fmt.Errorf("EOF"), 10*time.Second)
	if buf.Len() != 0 {
		t.Fatalf("logged %q", buf.String())
	}
	o.downSince = o.downSince.Add(-otgwQuiet)
	o.down("gw", fmt.Errorf("EOF"), 20*time.Second)
	o.down("gw", fmt.Errorf("EOF"), 40*time.Second)
	if n := strings.Count(buf.String(), "\n"); n != 1 {
		t.Fatalf("logged %q", buf.String())
	}
}

func TestWakeAfter(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	far, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	if err := wakeAfter(c.(*net.TCPConn), 80); err != nil {
		t.Fatal(err)
	}
	go func() {
		for range 20 {
			far.Write([]byte("T8000"))
			time.Sleep(2 * time.Millisecond)
		}
		far.Write([]byte("end")) // fewer than 80: the close delivers them
		far.Close()
	}()
	b := make([]byte, 4096)
	first, err := c.Read(b)
	if err != nil || first < 80 {
		t.Errorf("woken after %d bytes, %v", first, err)
	}
	rest, err := io.ReadAll(c)
	if err != nil || first+len(rest) != 103 {
		t.Errorf("got %d bytes, %v", first+len(rest), err)
	}
}
