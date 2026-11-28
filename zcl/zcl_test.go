package zcl

import (
	"bytes"
	"testing"
)

func TestHeaderRoundTrip(t *testing.T) {
	cases := []struct {
		h   Header
		enc []byte
	}{
		// Read Attributes of the setpoint (0x0012), client to server.
		{Header{FrameType: Global, Seq: 7, Command: ReadAttributes}, []byte{0x00, 0x07, 0x00}},
		// Read Attributes Response, server to client, no default response.
		{Header{FrameType: Global, ServerToClient: true, DisableDefaultResponse: true, Seq: 0x42, Command: ReadAttributesResponse},
			[]byte{0x18, 0x42, 0x01}},
		// Manufacturer-specific cluster command.
		{Header{FrameType: ClusterSpecific, ManufacturerSpecific: true, ManufacturerCode: 0x1286, Seq: 1, Command: 0x13},
			[]byte{0x05, 0x86, 0x12, 0x01, 0x13}},
	}
	for _, c := range cases {
		if got := c.h.Append(nil); !bytes.Equal(got, c.enc) {
			t.Errorf("%+v: encoded % x, want % x", c.h, got, c.enc)
		}
		h, p, err := Parse(append(c.enc, 0xaa))
		if err != nil || h != c.h || !bytes.Equal(p, []byte{0xaa}) {
			t.Errorf("% x: parsed %+v, payload % x, %v", c.enc, h, p, err)
		}
	}
	if _, _, err := Parse([]byte{0x00, 0x01}); err == nil {
		t.Error("short frame accepted")
	}
}

func TestReadRecords(t *testing.T) {
	ids, err := ParseAttributeIDs([]byte{0x00, 0x00, 0x07, 0x00})
	if err != nil || len(ids) != 2 || ids[0] != 0 || ids[1] != 7 {
		t.Fatalf("ids %v, %v", ids, err)
	}
	got, err := AppendReadRecords(nil, []ReadRecord{
		{ID: 0x0000, Value: Value{Type: TypeUTCTime, N: 0x11223344}},
		{ID: 0x0002, Value: Value{Type: TypeInt32, N: uint64(uint32(0xfffff1f0))}},
		{ID: 0x0010, Status: StatusUnsupportedAttribute},
	})
	want := []byte{
		0x00, 0x00, 0x00, 0xe2, 0x44, 0x33, 0x22, 0x11,
		0x02, 0x00, 0x00, 0x2b, 0xf0, 0xf1, 0xff, 0xff,
		0x10, 0x00, 0x86,
	}
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("got % x, %v\nwant % x", got, err, want)
	}
}
