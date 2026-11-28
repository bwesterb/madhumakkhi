package zcl

import "testing"

func TestParseAttrsReport(t *testing.T) {
	// Kitchen knob, 2026-11-28: system mode heat, 21.30 °C, setpoint 15.00,
	// running state idle, calibration 0.
	p := []byte{0x1c, 0x00, 0x30, 0x04, 0x00, 0x00, 0x29, 0x52, 0x08,
		0x12, 0x00, 0x29, 0xdc, 0x05, 0x29, 0x00, 0x19, 0x00, 0x00, 0x10, 0x00, 0x28, 0xfe}
	as, err := ParseAttrs(p)
	if err != nil || len(as) != 5 {
		t.Fatalf("%v, %v", as, err)
	}
	if as[0].ID != 0x1c || as[0].N != 4 || as[1].Int() != 2130 || as[2].Int() != 1500 ||
		as[3].Type != TypeBitmap16 || as[4].Int() != -2 {
		t.Fatalf("%+v", as)
	}
}

func TestParseReadResponse(t *testing.T) {
	// Basic: manufacturer "SONOFF"; Power: voltage unsupported.
	p := []byte{0x04, 0x00, 0x00, 0x42, 0x06, 'S', 'O', 'N', 'O', 'F', 'F', 0x20, 0x00, 0x86}
	rs, err := ParseReadResponse(p)
	if err != nil || len(rs) != 2 || string(rs[0].B) != "SONOFF" || rs[1].Status != StatusUnsupportedAttribute || rs[1].ID != 0x20 {
		t.Fatalf("%+v, %v", rs, err)
	}
}

func TestParseWriteResponse(t *testing.T) {
	if ws, err := ParseWriteResponse([]byte{0}); err != nil || len(ws) != 1 || ws[0].Status != 0 {
		t.Fatalf("%v %v", ws, err)
	}
	ws, err := ParseWriteResponse([]byte{0x86, 0x0c, 0x60})
	if err != nil || len(ws) != 1 || ws[0].Status != 0x86 || ws[0].ID != 0x600c {
		t.Fatalf("%v %v", ws, err)
	}
}

func TestParseValueSigned(t *testing.T) {
	a, n, err := ParseValue(TypeInt16, []byte{0x9c, 0xff}) // -100
	if err != nil || n != 2 || a.Int() != -100 {
		t.Fatalf("%+v %d %v", a, n, err)
	}
	if _, _, err := ParseValue(0x39, []byte{0, 0, 0, 0}); err == nil {
		t.Fatal("float accepted")
	}
}
