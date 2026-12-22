package madhumakkhi

import (
	"bytes"
	"testing"
	"time"

	"github.com/bwesterb/madhumakkhi/zcl"
)

// nudged is the office of heatedOffice, with what its knob reports, and a
// clock.
type nudged struct {
	*testing.T
	d   *Daemon
	z   *zstack
	now time.Time
}

func newNudged(t *testing.T) *nudged {
	d, z := heatedOffice(t)
	n := &nudged{t, d, z, time.Now().Add(2 * nudgeWait)}
	n.drain()
	return n
}

func (n *nudged) hear(cluster, id uint16, typ byte, v int64) {
	n.d.live.update(&ZCLMessage{Peer: 0x450f, Endpoint: 1, Cluster: cluster,
		Header: zcl.Header{Command: zcl.ReportAttributes},
		Attrs:  []zcl.Attr{{ID: id, Type: typ, N: uint64(v)}}}, n.now)
}
func (n *nudged) temp(centi int64) { n.hear(clusterThermostat, attrLocalTemp, zcl.TypeInt16, centi) }
func (n *nudged) state(v int64) {
	n.hear(clusterThermostat, attrRunningState, zcl.TypeBitmap16, v)
}

func (n *nudged) drain() {
	time.Sleep(30 * time.Millisecond)
	for len(n.z.sent) > 0 {
		<-n.z.sent
	}
}

// after advances the clock, looks at the knobs and returns the setpoint the
// knob has then.
func (n *nudged) after(dt time.Duration) int16 {
	n.Helper()
	n.now = n.now.Add(dt)
	n.d.nudgeKnobs(n.now)
	waitFor(n.T, "the write", noPending(n.d))
	n.d.rooms.mu.Lock()
	defer n.d.rooms.mu.Unlock()
	return n.d.rooms.setpoint[0x450f]
}

func (n *nudged) want(got, want int16) {
	n.Helper()
	if got != want {
		n.Fatalf("setpoint %d, want %d", got, want)
	}
}

func (n *nudged) asked() {
	n.Helper()
	select {
	case s := <-n.z.sent:
		if s[4] != 0x01 || s[5] != 0x02 || !bytes.Equal(s[12:], []byte{0x00, 0x29, 0x00}) {
			n.Fatalf("sent % x, want a read of the running state", s)
		}
	case <-time.After(2 * time.Second):
		n.Fatal("not asked")
	}
}

// nudgeOpen gets the (closed) knob to be nudged.
func (n *nudged) nudgeOpen(dt time.Duration) {
	n.Helper()
	n.temp(1980)
	n.want(n.after(dt), 2000)
	n.asked()
	n.state(0)
	n.want(n.after(nudgeCheck), 2150)
	n.drain()
}

func TestNudge(t *testing.T) {
	n := newNudged(t)
	n.state(0)
	// 0.1 below: nothing, not even a question.
	n.temp(1990)
	n.want(n.after(0), 2000)
	n.drain()
	if n.d.rooms.nudges[0x450f].asks != 0 {
		t.Fatal("asked at 0.1 below")
	}
	n.nudgeOpen(time.Second)
	officeTarget(t, n.d, 20)
	setpointReport(n.d, 2150)
	officeTarget(t, n.d, 20) // our own value isn't a turned dial
	n.want(n.after(nudgeAsk), 2150)
	n.asked()
	n.state(1)
	n.want(n.after(nudgeCheck), 2000)
	// It closes again at once: not nudged again before nudgePause.
	n.state(0)
	n.want(n.after(nudgePause/2), 2000)
	n.drain()
	n.nudgeOpen(nudgePause)
	// The room is warm enough meanwhile: put back.
	n.temp(2000)
	n.want(n.after(nudgeCheck), 2000)
	if f := n.d.rooms.failedNudges(0x450f); f != 0 {
		t.Fatalf("%d failed nudges", f)
	}
}

// The knob was open all along, but its report got lost.
func TestNudgeAlreadyOpen(t *testing.T) {
	n := newNudged(t)
	n.state(0)
	n.temp(1950)
	n.want(n.after(time.Second), 2000)
	n.asked()
	n.state(1)
	n.want(n.after(nudgeCheck), 2000)
	n.want(n.after(time.Hour), 2000)
}

func TestNudgeOff(t *testing.T) {
	n := newNudged(t)
	n.state(0)
	n.nudgeOpen(time.Second)
	off := true
	n.d.SetRoom("office", RoomRequest{Off: &off})
	n.after(nudgeCheck)
	if !n.d.rooms.nudges[0x450f].raised.IsZero() {
		t.Error("still nudging in a room that is off")
	}
}

// A knob that never answers is nudged anyway; one that never opens is
// reported as stuck, nudged less, and forgiven once it opens.
func TestNudgeStuck(t *testing.T) {
	n := newNudged(t)
	n.state(0)
	n.temp(1950)
	n.now = n.now.Add(time.Second) // the state is from before our question
	for range nudgeAsks {
		n.want(n.after(nudgeAsk), 2000)
		n.asked()
	}
	n.want(n.after(nudgeCheck), 2000)
	n.want(n.after(nudgeCheck), 2150)
	n.want(n.after(nudgeMax), 2000)
	for range nudgeStuck - 1 {
		n.drain()
		n.nudgeOpen(nudgePause)
		n.want(n.after(nudgeMax), 2000)
	}
	if f := n.d.rooms.failedNudges(0x450f); f != nudgeStuck {
		t.Fatalf("%d failed nudges, want %d", f, nudgeStuck)
	}
	n.drain()
	n.want(n.after(nudgePause), 2000)
	if len(n.z.sent) != 0 {
		t.Error("asked a stuck knob too soon")
	}
	n.nudgeOpen(stuckPause)
	n.state(1)
	n.want(n.after(nudgeCheck), 2000)
	if f := n.d.rooms.failedNudges(0x450f); f != 0 {
		t.Errorf("%d failed nudges after opening", f)
	}
}

// A knob that starts up has the default precision: it gets ours.
func TestPrecision(t *testing.T) {
	n := newNudged(t)
	n.temp(2000)
	expect := func(zcl ...byte) {
		t.Helper()
		select {
		case s := <-n.z.sent:
			if s[4] != 0x11 || s[5] != 0xfc || !bytes.Equal(s[12:], zcl) {
				t.Fatalf("sent % x, want % x", s[12:], zcl)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("nothing sent")
		}
	}
	step := func(dt time.Duration) {
		n.now = n.now.Add(dt)
		n.d.keepPrecision(n.now)
	}
	quiet := func() {
		t.Helper()
		time.Sleep(50 * time.Millisecond)
		if len(n.z.sent) != 0 {
			t.Fatalf("unexpected send % x", <-n.z.sent)
		}
	}
	read, write := []byte{0x00, 0x11, 0x60}, []byte{0x02, 0x11, 0x60, 0x29, 0xec, 0xff}
	step(0)
	expect(read...)
	n.hear(clusterSonoff, attrPrecision, zcl.TypeInt16, -100)
	step(nudgeCheck)
	expect(write...)
	step(nudgeCheck)
	quiet()
	step(precisionAsk)
	expect(read...)
	n.hear(clusterSonoff, attrPrecision, zcl.TypeInt16, -20)
	step(nudgeCheck)
	step(2 * precisionSlow)
	quiet()
	// New batteries: its first report has the calibration.
	n.d.watchKnob(&ZCLMessage{Peer: 0x450f, Endpoint: 1, Cluster: clusterThermostat,
		Header: zcl.Header{Command: zcl.ReportAttributes},
		Attrs:  []zcl.Attr{{ID: attrCalibration, Type: zcl.TypeInt8}}})
	waitFor(t, "the start", func() bool {
		n.d.rooms.mu.Lock()
		defer n.d.rooms.mu.Unlock()
		return n.d.rooms.precision[0x450f] == nil
	})
	step(nudgeCheck)
	expect(read...)
}
