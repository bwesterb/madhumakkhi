package madhumakkhi

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bwesterb/madhumakkhi/znp"
)

func TestLive(t *testing.T) {
	var l live
	at := time.Date(2026, 11, 28, 22, 0, 0, 0, time.UTC)
	feed := func(cmd, data string) {
		c, _ := parseHex(cmd)
		d, _ := parseHex(data)
		m := Decode(znp.In, znp.Frame{Cmd0: c[0], Cmd1: c[1], Data: d})
		l.update(m.ZCL, at)
		at = at.Add(time.Minute)
	}
	// Hall knob: a thermostat report; office knob: a read response.
	feed("44 81", "00 00 01 02 e8 94 01 01 00 2b 00 d4 22 0f 00 00 16 18 27 0a 1c 00 30 04 00 00 29 4c 09 12 00 29 dc 05 29 00 19 00 00 e8 94 1d")
	feed("44 81", "00 00 01 00 0f 45 01 01 00 36 00 28 48 00 00 00 0b 18 41 01 20 00 86 21 00 00 20 c8 0f 45 1d")
	// A later hall report updates only the temperature.
	feed("44 81", "00 00 01 02 e8 94 01 01 00 30 00 3e 0e 3d 00 00 08 18 4c 0a 00 00 29 e8 08 e8 94 1d")
	// An unknown device.
	feed("44 81", "00 00 02 04 ff 00 01 01 00 10 00 00 00 00 00 00 08 18 03 0a 00 00 29 6a 09 ff 00 1d")

	l.moved(0x450f, 0x1111) // the office knob rejoined
	st := l.status([]Device{{Name: "hall", Short: 0x94e8}, {Name: "office", Short: 0x1111}, {Name: "kitchen", Short: 0xb77f}})
	if len(st) != 4 {
		t.Fatalf("%d entries", len(st))
	}
	hall, office, kitchen, unknown := st[0], st[1], st[2], st[3]
	if len(hall.Values) != 4 || hall.LinkQuality != 0x30 || hall.Values[0].String() != "local temperature = 22.80 °C" ||
		hall.Values[1].String() != "setpoint = 15.00 °C" || hall.Values[2].String() != "mode = heat" {
		t.Fatalf("hall %+v", hall)
	}
	if len(office.Values) != 1 || office.Values[0].String() != "battery = 100.0 %" {
		t.Fatalf("office %+v", office)
	}
	if !kitchen.LastSeen.IsZero() || len(kitchen.Values) != 0 {
		t.Fatalf("kitchen %+v", kitchen)
	}
	if unknown.Short != 0x00ff || unknown.Values[0].String() != "temperature = 24.10 °C" {
		t.Fatalf("unknown %+v", unknown)
	}
}

func TestAgo(t *testing.T) {
	now := time.Now()
	for d, want := range map[time.Duration]string{
		5 * time.Second: "5s ago", 3 * time.Minute: "3m ago", 90 * time.Minute: "1h30m ago", 72 * time.Hour: "3d ago",
	} {
		if got := Ago(now.Add(-d), now); got != want {
			t.Errorf("%v: %s, want %s", d, got, want)
		}
	}
	if Ago(time.Time{}, now) != "never" {
		t.Error("zero time")
	}
}

func TestLiveSaveLoad(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state.json")
	var l live
	at := time.Date(2026, 11, 28, 22, 0, 0, 0, time.UTC)
	d, _ := parseHex("00 00 01 02 e8 94 01 01 00 2b 00 d4 22 0f 00 00 16 18 27 0a 1c 00 30 04 00 00 29 4c 09 12 00 29 dc 05 29 00 19 00 00 e8 94 1d")
	l.update(Decode(znp.In, znp.Frame{Cmd0: 0x44, Cmd1: 0x81, Data: d}).ZCL, at)
	list := []Device{{IEEE: 0x6083dafffe23a766, Short: 0x94e8, Name: "hall"}}
	if err := l.save(p, list); err != nil {
		t.Fatal(err)
	}
	// Nothing changed: no write.
	os.Remove(p)
	if err := l.save(p, list); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err == nil {
		t.Fatal("saved without changes")
	}
	l.dirty = true
	l.save(p, list)

	// After a restart the hall knob has a new short address.
	var l2 live
	list[0].Short = 0x1234
	if err := l2.load(p, list); err != nil {
		t.Fatal(err)
	}
	st := l2.status(list)
	if len(st) != 1 || !st[0].LastSeen.Equal(at) || len(st[0].Values) != 4 || st[0].Values[0].String() != "local temperature = 23.80 °C" {
		t.Fatalf("%+v", st)
	}
	// A missing file is no error.
	if err := l2.load(filepath.Join(t.TempDir(), "none.json"), nil); err != nil {
		t.Fatal(err)
	}
}
