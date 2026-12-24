package madhumakkhi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bwesterb/madhumakkhi/zcl"
)

// fakeFan is pankha with a fan.
type fakeFan struct {
	percent int
	timer   bool
	deaf    bool // obeys, but its answer is lost
	posts   int
}

func (f *fakeFan) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		f.posts++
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
	fmt.Fprintf(w, `{"speed":0,"percent":%d,"timer":%v,"age":1}`, f.percent, f.timer)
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

// after lets time pass, looks once, and checks the fan's speed.
func (ft *fanTest) after(d time.Duration, want int) {
	ft.t.Helper()
	ft.now = ft.now.Add(d)
	if err := ft.d.stepFan(ft.c, ft.now); err != nil && !ft.f.deaf {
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

func TestFanShowerAtNight(t *testing.T) {
	ft := newFanTest(t)
	ft.now = time.Date(2026, 12, 24, 23, 0, 0, 0, time.Local)
	ft.humidity(60, 43)
	ft.after(0, 50)
	ft.after(2*time.Hour, 50)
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

func TestFanChoiceBeatsAutomatic(t *testing.T) {
	ft := newFanTest(t)
	ft.after(0, 30)
	ft.humidity(58, 43)
	ft.after(time.Minute, 90)
	ft.f.percent = 30 // too loud
	ft.after(time.Minute, 30)
	ft.after(59*time.Minute, 30)
	ft.after(2*time.Minute, 90)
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
