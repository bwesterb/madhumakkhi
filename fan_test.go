package madhumakkhi

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bwesterb/madhumakkhi/zcl"
	"github.com/bwesterb/madhumakkhi/znp"
)

// fakeFan is pankha with a fan.
type fakeFan struct {
	percent int
	timer   bool
	deaf    bool // obeys, but its answer is lost
	posts   int
	n       uint32
	lines   chan string // if set, what /events sends
}

func (f *fakeFan) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		f.posts++
		f.n++
		q := r.URL.Query()
		f.timer = false
		if p, ok := map[string]int{"1": 30, "2": 50, "3": 90, "4": 100}[q.Get("speed")]; ok {
			f.percent = p
		} else {
			fmt.Sscan(q.Get("percent"), &f.percent)
		}
		if f.deaf {
			http.Error(w, "no answer from the fan", http.StatusBadGateway)
			return
		}
	}
	if r.URL.Path == "/events" {
		for l := range f.lines {
			fmt.Fprintln(w, l)
			w.(http.Flusher).Flush()
		}
		return
	}
	fmt.Fprint(w, f.line())
}

func (f *fakeFan) line() string {
	return fmt.Sprintf(`{"n":%d,"speed":0,"percent":%d,"timer":%v,"age":1}`, f.n, f.percent, f.timer)
}

type fanTest struct {
	t   *testing.T
	d   *Daemon
	f   *fakeFan
	c   FanConfig
	now time.Time
}

func newFanTest(t *testing.T) *fanTest {
	d := &Daemon{}
	d.devices = devices{file: &NetworkFile{Devices: []*netDevice{
		{IEEE: 1, Short: 1, Model: "SNZB-02P"}, {IEEE: 2, Short: 2, Model: "SNZB-02P"}}}}
	f := &fakeFan{percent: 30}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	d.devices.setConfig(parseConfig(t, `
[fan]
host = "`+host+`"
humidity = "bathroom-sensor"
reference = "hall-sensor"
[devices.bathroom-sensor]
ieee = "00:00:00:00:00:00:00:01"
[devices.hall-sensor]
ieee = "00:00:00:00:00:00:00:02"
`))
	ft := &fanTest{t, d, f, d.fanConfig(), time.Date(2026, 12, 24, 12, 0, 0, 0, time.Local)}
	ft.humidity(40, 43)
	return ft
}

func (ft *fanTest) humidity(bath, hall int) {
	for i, h := range []int{bath, hall} {
		ft.d.live.update(&ZCLMessage{Peer: uint16(i + 1), Endpoint: 1, Cluster: 0x0405,
			Header: zcl.Header{Command: zcl.ReportAttributes},
			Attrs:  []zcl.Attr{{Type: zcl.TypeUint16, N: uint64(h * 100)}}}, time.Now())
	}
}

// after lets time pass, hears from pankha, and checks the fan's speed.
func (ft *fanTest) after(d time.Duration, want int) {
	ft.t.Helper()
	ft.now = ft.now.Add(d)
	e := &fanEvent{pankhaStatus: pankhaStatus{N: ft.f.n, Percent: ft.f.percent, Timer: ft.f.timer, Age: 1}}
	if err := ft.d.stepFan(ft.c, e, ft.now); err != nil && !ft.f.deaf {
		ft.t.Fatal(err)
	}
	if ft.f.percent != want {
		ft.t.Errorf("%s: fan %d%%, want %d%% (%+v)", ft.now.Format("15:04"), ft.f.percent, want, ft.d.Fan())
	}
}

func TestFanShower(t *testing.T) {
	ft := newFanTest(t)
	ft.after(0, 30)
	ft.humidity(48, 43) // not enough
	ft.after(time.Minute, 30)
	ft.humidity(50, 43)
	ft.after(time.Minute, 50)
	ft.humidity(58, 43)
	ft.after(time.Minute, 90)
	ft.humidity(47, 43) // still drying
	ft.after(time.Minute, 50)
	ft.humidity(45, 43)
	ft.after(time.Minute, 30)
	if ft.d.Fan().Chosen != 0 {
		t.Error("our own changes taken for a choice")
	}
	// Humid for ever: give up, until it has been dry.
	ft.humidity(58, 43)
	ft.after(time.Minute, 90)
	ft.after(showerMax, 30)
	ft.after(time.Hour, 30)
	ft.humidity(43, 43)
	ft.after(time.Minute, 30)
	ft.humidity(58, 43)
	ft.after(time.Minute, 90)
}

func TestFanChoiceEnds(t *testing.T) {
	ft := newFanTest(t)
	ft.after(0, 30)
	ft.f.percent = 90 // the remote
	ft.after(10*time.Second, 90)
	ft.after(59*time.Minute, 90)
	ft.after(2*time.Minute, 30)
	ft.after(10*time.Second, 30)
	if ft.d.Fan().Chosen != 0 {
		t.Error("falling back taken for a choice")
	}
	// Found on high when we start: also at most an hour.
	ft.d.fan = fan{}
	ft.f.percent = 90
	ft.after(0, 90)
	ft.after(61*time.Minute, 30)
}

// Less than automatic asks doesn't count, more does.
func TestFanLowerChoice(t *testing.T) {
	ft := newFanTest(t)
	ft.now = time.Now()
	ft.after(0, 30)
	ft.humidity(58, 43)
	ft.after(time.Minute, 90)
	ft.f.percent = 30
	ft.after(time.Second, 90)
	if err := ft.d.SetFan(FanRequest{Percent: 50}); err != nil {
		t.Fatal(err)
	}
	ft.after(time.Second, 90)
	if c := ft.d.Fan().Chosen; c != 0 {
		t.Errorf("%d%% kept as a choice", c)
	}
	ft.f.percent = 100
	ft.after(time.Second, 100)
	ft.after(59*time.Minute, 100)
	ft.after(2*time.Minute, 90)
	// A choice from before the shower returns after it, for what's left.
	ft.humidity(43, 43)
	ft.after(time.Minute, 30)
	ft.f.percent = 40
	ft.after(time.Minute, 40)
	ft.humidity(58, 43)
	ft.after(time.Minute, 90)
	hf := ft.d.homekitFan()
	hf.refresh(ft.d.Fan())
	if hf.speed.Value() != 90 {
		t.Errorf("HomeKit shows %v%%", hf.speed.Value())
	}
	ft.humidity(43, 43)
	ft.after(time.Minute, 40)
	ft.after(time.Hour, 30)
}

func TestFanBackToOneIsAutomatic(t *testing.T) {
	ft := newFanTest(t)
	ft.after(0, 30)
	ft.f.percent = 90
	ft.after(time.Minute, 90)
	ft.f.percent = 30
	ft.after(time.Minute, 30)
	ft.humidity(58, 43) // a shower right after
	ft.after(time.Minute, 90)
}

func TestFanOwnTimer(t *testing.T) {
	ft := newFanTest(t)
	ft.after(0, 30)
	ft.f.percent, ft.f.timer = 90, true
	ft.after(time.Minute, 90)
	ft.f.percent, ft.f.timer = 50, false // back to what it did before
	ft.after(15*time.Minute, 30)
}

func TestFanLostAnswer(t *testing.T) {
	ft := newFanTest(t)
	ft.after(0, 30)
	ft.humidity(58, 43)
	ft.f.deaf = true
	ft.after(time.Minute, 90)
	ft.f.deaf = false
	ft.after(10*time.Second, 90)
	if c := ft.d.Fan().Chosen; c != 0 {
		t.Errorf("our own change taken for a choice of %d%%", c)
	}
}

func TestFanSensorSilent(t *testing.T) {
	ft := newFanTest(t)
	ft.humidity(58, 43)
	ft.after(0, 90)
	ft.d.live.byShort[1].lastSeen = time.Now().Add(-4 * time.Hour)
	ft.after(time.Minute, 30)
}

func TestSetFan(t *testing.T) {
	ft := newFanTest(t)
	ft.now = time.Now() // SetFan uses the clock
	ft.after(0, 30)
	for _, p := range []int{0, 19, 101, -1} {
		if ft.d.SetFan(FanRequest{Percent: p}) == nil {
			t.Errorf("%d%% accepted", p)
		}
	}
	if err := ft.d.SetFan(FanRequest{Percent: 40}); err != nil {
		t.Fatal(err)
	}
	ft.after(time.Second, 40)
	posts := ft.f.posts
	ft.after(10*time.Second, 40)
	if ft.f.posts != posts {
		t.Error("set again without need")
	}
	if err := ft.d.SetFan(FanRequest{Auto: true}); err != nil {
		t.Fatal(err)
	}
	ft.after(time.Second, 30)
}

func TestHomeKitFan(t *testing.T) {
	ft := newFanTest(t)
	ft.now = time.Now()
	ft.after(0, 30)
	hf := ft.d.homekitFan()
	hf.refresh(ft.d.Fan())
	if hf.active.Value() != 0 || hf.speed.Value() != 30 {
		t.Errorf("low: active %d, %v%%", hf.active.Value(), hf.speed.Value())
	}
	phone := httptest.NewRequest(http.MethodPut, "/characteristics", nil)
	hf.active.SetValueRequest(1, phone) // just on
	ft.after(time.Second, 90)
	hf.refresh(ft.d.Fan())
	if hf.active.Value() != 1 || hf.speed.Value() != 90 || ft.d.Fan().Chosen != 90 {
		t.Errorf("on: active %d, %v%%, %+v", hf.active.Value(), hf.speed.Value(), ft.d.Fan())
	}
	hf.active.SetValueRequest(0, phone)
	ft.after(time.Second, 30)
	hf.refresh(ft.d.Fan())
	// The slider from low: on and a speed, in either order.
	hf.speed.SetValueRequest(50.0, phone)
	hf.active.SetValueRequest(1, phone)
	ft.after(time.Second, 50)
	hf.active.SetValueRequest(0, phone)
	ft.after(time.Second, 30)
	hf.refresh(ft.d.Fan())
	hf.active.SetValueRequest(1, phone)
	hf.speed.SetValueRequest(50.0, phone)
	ft.after(time.Second, 50)
}

// A line sent before we set the fan, but read after, isn't someone's choice.
func TestFanLateLine(t *testing.T) {
	ft := newFanTest(t)
	ft.after(0, 30)
	late := &fanEvent{pankhaStatus: pankhaStatus{N: ft.f.n, Percent: 30}}
	ft.humidity(58, 43)
	if err := ft.d.stepFan(ft.c, nil, ft.now); err != nil || ft.f.percent != 90 {
		t.Fatalf("poked: %d%%, %v", ft.f.percent, err)
	}
	if err := ft.d.stepFan(ft.c, late, ft.now); err != nil {
		t.Fatal(err)
	}
	if st := ft.d.Fan(); st.Chosen != 0 || st.Percent != 90 {
		t.Errorf("late line taken for a choice: %+v", st)
	}
	// After a restart pankha counts from 0 again.
	ft.f.percent, ft.f.n = 100, 0
	first := &fanEvent{first: true, pankhaStatus: pankhaStatus{Percent: 100}}
	if err := ft.d.stepFan(ft.c, first, ft.now); err != nil || ft.d.Fan().Chosen != 100 {
		t.Errorf("restarted: %+v, %v", ft.d.Fan(), err)
	}
}

// While pankha is away we don't set anything; a choice waits for it.
func TestFanAway(t *testing.T) {
	ft := newFanTest(t)
	ft.now = time.Now()
	ft.after(0, 30)
	if ft.d.stepFan(ft.c, &fanEvent{err: fmt.Errorf("gone")}, ft.now) == nil {
		t.Error("no error")
	}
	if err := ft.d.SetFan(FanRequest{Percent: 50}); err != nil {
		t.Fatal(err)
	}
	if err := ft.d.stepFan(ft.c, nil, ft.now); err != nil || ft.f.posts != 0 {
		t.Errorf("set while away: %v", err)
	}
	ft.after(time.Minute, 50)
}

func TestListenFan(t *testing.T) {
	ft := newFanTest(t)
	near, far := net.Pipe()
	defer far.Close()
	ft.d.conn = znp.NewConn(near, func(znp.Direction, znp.Frame) {})
	defer ft.d.conn.Close()
	ft.f.lines = make(chan string, 2)
	ft.f.lines <- `{"n":3,"percent":30,"age":1}`
	ft.f.lines <- `{"n":4,"percent":90,"timer":true,"age":0}`
	close(ft.f.lines)
	var got []fanEvent
	err := ft.d.listenFan(ft.c.Host, func(e fanEvent) { got = append(got, e) })
	want := []fanEvent{{first: true, pankhaStatus: pankhaStatus{N: 3, Percent: 30, Age: 1}},
		{pankhaStatus: pankhaStatus{N: 4, Percent: 90, Timer: true}}}
	if err != io.ErrUnexpectedEOF || !slices.Equal(got, want) {
		t.Errorf("%+v, %v", got, err)
	}
}
