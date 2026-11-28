package znp

import (
	"bytes"
	"testing"
)

func TestMarshalPing(t *testing.T) {
	// SWRA198 section 2.2.
	got, err := NewFrame(SREQ, SYS, 0x01, nil).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if want := []byte{0xfe, 0x00, 0x21, 0x01, 0x20}; !bytes.Equal(got, want) {
		t.Fatalf("got % x, want % x", got, want)
	}
}

func TestParseExamples(t *testing.T) {
	cases := []struct {
		raw  []byte
		want Frame
		name string
	}{
		// SWRA198 section 2.2.
		{[]byte{0xfe, 0x02, 0x61, 0x01, 0x11, 0x00, 0x73},
			Frame{0x61, 0x01, []byte{0x11, 0x00}}, "SYS_PING"},
		// Our ZBDongle-P on 2026-11-28 (Z-Stack 20210708).
		{[]byte{0xfe, 0x0a, 0x61, 0x02, 0x02, 0x01, 0x02, 0x07, 0x01, 0x14, 0x64, 0x34, 0x01, 0x00, 0x2b},
			Frame{0x61, 0x02, []byte{0x02, 0x01, 0x02, 0x07, 0x01, 0x14, 0x64, 0x34, 0x01, 0x00}}, "SYS_VERSION"},
	}
	for _, c := range cases {
		var p parser
		frames, dropped := p.feed(c.raw)
		if dropped != 0 || len(frames) != 1 {
			t.Fatalf("% x: %d frames, %d dropped", c.raw, len(frames), dropped)
		}
		f := frames[0]
		if f.Cmd0 != c.want.Cmd0 || f.Cmd1 != c.want.Cmd1 || !bytes.Equal(f.Data, c.want.Data) {
			t.Errorf("% x: got %v, want %v", c.raw, f, c.want)
		}
		if f.Type() != SRSP || f.Name() != c.name {
			t.Errorf("% x: type %v name %q", c.raw, f.Type(), f.Name())
		}
	}
}

func TestParseSplitAndGarbage(t *testing.T) {
	ping := []byte{0xfe, 0x00, 0x21, 0x01, 0x20}
	rsp := []byte{0xfe, 0x02, 0x61, 0x01, 0x11, 0x00, 0x73}
	corrupt := []byte{0xfe, 0x02, 0x61, 0x01, 0x11, 0x00, 0x74} // bad FCS
	var stream []byte
	stream = append(stream, 0x00, 0x13, 0x37) // garbage before a SOF
	stream = append(stream, ping...)
	stream = append(stream, corrupt...)
	stream = append(stream, rsp...)

	// Feed one byte at a time: frames may arrive in any split.
	var p parser
	var frames []Frame
	for _, b := range stream {
		fs, _ := p.feed([]byte{b})
		frames = append(frames, fs...)
	}
	if len(frames) != 2 || frames[0].Name() != "SYS_PING" || frames[0].Type() != SREQ ||
		frames[1].Type() != SRSP || !bytes.Equal(frames[1].Data, []byte{0x11, 0x00}) {
		t.Fatalf("got %v", frames)
	}
}

func TestMarshalTooLong(t *testing.T) {
	if _, err := NewFrame(AREQ, AF, 0x01, make([]byte, MaxData+1)).Marshal(); err == nil {
		t.Fatal("no error for an oversized frame")
	}
}

func TestRoundTrip(t *testing.T) {
	f := NewFrame(SREQ, ZDO, 0x36, []byte{0x02, 0xfc, 0xff, 0x3c, 0x00})
	pkt, err := f.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	var p parser
	frames, _ := p.feed(pkt)
	if len(frames) != 1 || frames[0].Name() != "ZDO_MGMT_PERMIT_JOIN_REQ" || !bytes.Equal(frames[0].Data, f.Data) {
		t.Fatalf("got %v", frames)
	}
}
