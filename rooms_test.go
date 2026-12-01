package madhumakkhi

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRooms(t *testing.T) {
	defer func(g time.Duration) { handGrace = g }(handGrace)
	handGrace = 0

	a, b := net.Pipe()
	defer b.Close()
	z := newZstack(t, b, true)
	z.sent = make(chan []byte, 8)
	state := strings.TrimSuffix(strings.TrimSpace(testState), "}") + `, "devices": [
	  {"ieee": "60:83:da:ff:fe:23:b4:6a", "short": "0x450f", "model": "TRVZB"},
	  {"ieee": "cc:36:bb:ff:fe:df:a4:8e", "short": "0xb77f", "model": "TRVZB"}]}`
	config := `
[devices.stereo]
ieee = "60:83:da:ff:fe:23:b4:6a"
room = "living"

[devices.kitchen]
ieee = "cc:36:bb:ff:fe:df:a4:8e"
room = "living"
`
	dir := t.TempDir()
	roomsPath := filepath.Join(dir, "rooms.json")
	go z.run()
	np := filepath.Join(dir, "network.json")
	os.WriteFile(np, []byte(state), 0o600)
	cp := filepath.Join(dir, "config.toml")
	os.WriteFile(cp, []byte(config), 0o644)
	d := &Daemon{Device: "fake", NetworkPath: np, ConfigPath: cp, RoomsPath: roomsPath}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := d.open(ctx, a); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	// expect checks the next sends: thermostat writes with these records,
	// to these knobs (in any order).
	expect := func(records []byte, knobs ...uint16) {
		t.Helper()
		want := map[uint16]bool{}
		for _, k := range knobs {
			want[k] = true
		}
		for range knobs {
			select {
			case s := <-z.sent:
				dst := uint16(s[0]) | uint16(s[1])<<8
				if !want[dst] || s[4] != 0x01 || s[5] != 0x02 {
					t.Fatalf("sent to the wrong place: % x", s)
				}
				delete(want, dst)
				zcl := s[10:]
				if zcl[0] != 0x10 || zcl[2] != 0x02 || !bytes.Equal(zcl[3:], records) {
					t.Fatalf("ZCL % x, want records % x", zcl, records)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("not sent to %v", want)
			}
		}
		time.Sleep(50 * time.Millisecond) // for the confirms
	}
	none := func() {
		t.Helper()
		select {
		case s := <-z.sent:
			t.Fatalf("unexpected send % x", s)
		case <-time.After(200 * time.Millisecond):
		}
	}
	report := func(src uint16, records ...byte) {
		zcl := append([]byte{0x18, 0x01, 0x0a}, records...)
		msg := []byte{0, 0, 0x01, 0x02, byte(src), byte(src >> 8), 1, 1, 0, 0x50, 0, 0, 0, 0, 0, 0, byte(len(zcl))}
		msg = append(msg, zcl...)
		z.write(0x44, 0x81, append(msg, byte(src), byte(src>>8), 0x1d)...)
		time.Sleep(50 * time.Millisecond)
	}
	heat20 := []byte{0x1c, 0x00, 0x30, 0x04, 0x12, 0x00, 0x29, 0xd0, 0x07}

	// No targets yet and no setpoints heard: the room starts at 20 °C,
	// written with mode heat to both knobs.
	expect(heat20, 0x450f, 0xb77f)
	d.applyRooms()
	none()

	// Set to 21.3: 21.5 to both.
	f := 21.3
	if err := d.SetRoom("living", RoomRequest{Target: &f}); err != nil {
		t.Fatal(err)
	}
	expect([]byte{0x12, 0x00, 0x29, 0x66, 0x08}, 0x450f, 0xb77f)

	// The kitchen knob reports what we wrote: nothing happens.
	report(0xb77f, 0x12, 0x00, 0x29, 0x66, 0x08)
	none()
	// Turned to 22 by hand: the room follows, the other knob gets it.
	report(0xb77f, 0x12, 0x00, 0x29, 0x98, 0x08)
	expect([]byte{0x12, 0x00, 0x29, 0x98, 0x08}, 0x450f)
	if r := d.Rooms(); len(r) != 1 || r[0].Target != 22 || len(r[0].Knobs) != 2 {
		t.Fatalf("rooms %+v", r)
	}

	// The kitchen knob restarts: its first report has the calibration and
	// a setpoint of 15. Not a turned dial: it gets 22 back.
	report(0xb77f, 0x10, 0x00, 0x28, 0x00, 0x12, 0x00, 0x29, 0xdc, 0x05)
	if r := d.Rooms(); r[0].Target != 22 {
		t.Fatalf("restart counted as a turn: %+v", r)
	}
	d.applyRooms()
	expect([]byte{0x12, 0x00, 0x29, 0x98, 0x08}, 0xb77f)

	// Off: only the mode.
	off := true
	d.SetRoom("living", RoomRequest{Off: &off})
	expect([]byte{0x1c, 0x00, 0x30, 0x00}, 0x450f, 0xb77f)
	// The stereo knob turned back on by hand: the room heats again.
	report(0x450f, 0x1c, 0x00, 0x30, 0x04)
	expect([]byte{0x1c, 0x00, 0x30, 0x04}, 0xb77f)

	// A failed write is tried again at the next check.
	z.mu.Lock()
	z.confirm = 0xf0
	z.mu.Unlock()
	f = 19
	d.SetRoom("living", RoomRequest{Target: &f})
	expect([]byte{0x12, 0x00, 0x29, 0x6c, 0x07}, 0x450f, 0xb77f)
	z.mu.Lock()
	z.confirm = 0
	z.mu.Unlock()
	d.applyRooms()
	expect([]byte{0x12, 0x00, 0x29, 0x6c, 0x07}, 0x450f, 0xb77f)
	d.applyRooms()
	none()

	// Boosted (normally by the boiler loop, which isn't configured here):
	// both knobs get 19.5; their reports of it aren't a turned dial.
	d.rooms.setBoost([]string{"living"})
	d.applyRooms()
	expect([]byte{0x12, 0x00, 0x29, 0x9e, 0x07}, 0x450f, 0xb77f)
	report(0xb77f, 0x12, 0x00, 0x29, 0x9e, 0x07)
	none()
	if r := d.Rooms(); r[0].Target != 19 || r[0].Boost != 0.5 {
		t.Fatalf("boosted room %+v", r)
	}
	// Boost over: 19 again.
	d.rooms.setBoost(nil)
	d.applyRooms()
	expect([]byte{0x12, 0x00, 0x29, 0x6c, 0x07}, 0x450f, 0xb77f)

	// Unknown rooms and silly targets are refused.
	if d.SetRoom("attic", RoomRequest{Target: &f}) == nil {
		t.Error("unknown room accepted")
	}
	f = 80
	if d.SetRoom("living", RoomRequest{Target: &f}) == nil {
		t.Error("80 °C accepted")
	}

	// The targets are kept.
	var r rooms
	if err := r.load(roomsPath); err != nil || r.targets["living"] == nil || r.targets["living"].Target != 1900 || r.targets["living"].Off {
		t.Fatalf("rooms file: %v %+v", err, r.targets["living"])
	}
}
