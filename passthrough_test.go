package madhumakkhi

import (
	"bytes"
	"net"
	"strings"
	"testing"
	"time"
)

func TestPassThrough(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	z := newZstack(t, b, true)
	z.sent = make(chan []byte, 8)
	state := strings.TrimSuffix(strings.TrimSpace(testState), "}") + `, "devices": [
	  {"ieee": "60:83:da:ff:fe:23:b4:6a", "short": "0x450f", "model": "TRVZB"},
	  {"ieee": "f0:44:d3:ff:fe:bb:77:25", "short": "0x9d9f", "model": "SNZB-02P"},
	  {"ieee": "cc:36:bb:ff:fe:df:a4:8e", "short": "0xb77f", "model": "TRVZB"}]}`
	d, err := openWithConfig(t, z, a, state, testConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	report := func(src uint16, cluster uint16, zcl ...byte) {
		msg := []byte{0, 0, byte(cluster), byte(cluster >> 8), byte(src), byte(src >> 8), 1, 1, 0, 0x50, 0, 0, 0, 0, 0, 0, byte(len(zcl))}
		msg = append(msg, zcl...)
		z.write(0x44, 0x81, append(msg, byte(src), byte(src>>8), 0x1d)...)
	}
	// expect checks the next send: to the office knob, Sonoff cluster, a
	// Write Attributes with the given records.
	// next returns the next send, skipping room-target writes (cluster
	// 0x0201), which are tested elsewhere.
	next := func(wait time.Duration) []byte {
		for {
			select {
			case s := <-z.sent:
				if s[4] == 0x01 && s[5] == 0x02 {
					continue
				}
				return s
			case <-time.After(wait):
				return nil
			}
		}
	}
	expect := func(records ...byte) {
		t.Helper()
		switch s := next(2 * time.Second); {
		case s != nil:
			if s[0] != 0x0f || s[1] != 0x45 || s[4] != 0x11 || s[5] != 0xfc {
				t.Fatalf("sent to the wrong place: % x", s)
			}
			zcl := s[10:]
			if zcl[0] != 0x10 || zcl[2] != 0x02 || !bytes.Equal(zcl[3:], records) {
				t.Fatalf("ZCL % x, want records % x", zcl, records)
			}
		default:
			t.Fatal("nothing sent")
		}
	}
	none := func() {
		t.Helper()
		if s := next(200 * time.Millisecond); s != nil {
			t.Fatalf("unexpected send % x", s)
		}
	}

	// The office sensor reports 22.70 °C: the office knob gets it, and is
	// switched to the external value. The kitchen knob (other room) not.
	report(0x9d9f, 0x0402, 0x18, 0x01, 0x0a, 0x00, 0x00, 0x29, 0xde, 0x08)
	expect(0x0e, 0x60, 0x20, 0x01, 0x0d, 0x60, 0x29, 0xde, 0x08)
	none()
	// Next report: only the value.
	report(0x9d9f, 0x0402, 0x18, 0x02, 0x0a, 0x00, 0x00, 0x29, 0xf2, 0x08)
	expect(0x0d, 0x60, 0x29, 0xf2, 0x08)
	// The knob reports "external lost": switched again with the next value.
	report(0x450f, 0xfc11, 0x18, 0x03, 0x0a, 0x0e, 0x60, 0x20, 0x02)
	report(0x9d9f, 0x0402, 0x18, 0x04, 0x0a, 0x00, 0x00, 0x29, 0x06, 0x09)
	expect(0x0e, 0x60, 0x20, 0x01, 0x0d, 0x60, 0x29, 0x06, 0x09)
	// A failed delivery also means switching again next time.
	z.mu.Lock()
	z.confirm = 0xf0
	z.mu.Unlock()
	report(0x9d9f, 0x0402, 0x18, 0x05, 0x0a, 0x00, 0x00, 0x29, 0x10, 0x09)
	expect(0x0d, 0x60, 0x29, 0x10, 0x09)
	z.mu.Lock()
	z.confirm = 0
	z.mu.Unlock()
	time.Sleep(50 * time.Millisecond)
	report(0x9d9f, 0x0402, 0x18, 0x06, 0x0a, 0x00, 0x00, 0x29, 0x1a, 0x09)
	expect(0x0e, 0x60, 0x20, 0x01, 0x0d, 0x60, 0x29, 0x1a, 0x09)
	// The knob's own temperature isn't passed anywhere.
	report(0x450f, 0x0201, 0x18, 0x07, 0x0a, 0x00, 0x00, 0x29, 0x1a, 0x09)
	none()
}
