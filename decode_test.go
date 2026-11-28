package madhumakkhi

import (
	"encoding/json"
	"testing"

	"github.com/bwesterb/madhumakkhi/znp"
)

// Frames from our network on 2026-11-28, and how we render them.
var decodeCases = []struct {
	dir  znp.Direction
	cmd  string
	data string
	want string
}{
	{znp.In, "44 81", "00 00 01 02 7f b7 01 01 00 41 00 3e 0e 3d 00 00 08 18 4c 0a 00 00 29 e8 08 7f b7 1d",
		"from 0xb77f thermostat: report local temperature = 22.80 °C (LQI 65)"},
	{znp.In, "44 81", "00 00 05 04 af 03 01 01 00 53 00 18 4d 59 00 00 08 08 2e 0a 00 00 21 24 0e af 03 1d",
		"from 0x03af humidity: report humidity = 36.20 % (wants a default response) (LQI 83)"},
	{znp.Out, "24 01", "af 03 01 01 05 04 01 00 1e 05 10 2e 0b 0a 00",
		"to 0x03af humidity: default response to report: success"},
	{znp.In, "44 80", "00 01 01", "delivered (transaction 0x01)"},
	{znp.In, "44 80", "f0 01 26", "NOT delivered (transaction 0x26): MAC: transaction expired"},
	{znp.In, "44 81", "00 00 01 02 e8 94 01 01 00 2b 00 d4 22 0f 00 00 16 18 27 0a 1c 00 30 04 00 00 29 4c 09 12 00 29 dc 05 29 00 19 00 00 e8 94 1d",
		"from 0x94e8 thermostat: report mode = heat, local temperature = 23.80 °C, setpoint = 15.00 °C, running = idle (LQI 43)"},
	{znp.In, "44 81", "00 00 00 00 0f 45 01 01 00 33 00 00 69 ef 00 00 39 18 40 01 04 00 00 42 06 53 4f 4e 4f 46 46 05 00 00 42 05 54 52 56 5a 42 00 40 00 42 05 31 2e 34 2e 34 01 00 00 20 00 06 00 00 42 08 32 30 32 35 31 32 32 39 07 00 00 30 03 0f 45 1d",
		`from 0x450f basic: read response manufacturer = "SONOFF", model = "TRVZB", software build = "1.4.4", application version = 0, date code = "20251229", power source = battery (LQI 51)`},
	{znp.In, "44 81", "00 00 01 00 0f 45 01 01 00 36 00 28 48 00 00 00 0b 18 41 01 20 00 86 21 00 00 20 c8 0f 45 1d",
		"from 0x450f power: read response battery voltage: unsupported attribute, battery = 100.0 % (LQI 54)"},
	{znp.Out, "24 01", "0f 45 01 01 11 fc 66 00 1e 07 00 46 02 0c 60 20 00",
		"to 0x450f sonoff: write closing degree = 0 %"},
	{znp.In, "44 81", "00 00 11 fc 0f 45 01 01 00 19 00 da 1b 79 00 00 04 18 46 04 00 0f 45 1d",
		"from 0x450f sonoff: write response: success (LQI 25)"},
	{znp.In, "44 81", "00 00 0a 00 7f b7 01 01 00 45 00 05 f0 33 00 00 07 10 03 00 00 00 07 00 7f b7 1d",
		"from 0xb77f time: read time, local time (LQI 69)"},
	{znp.In, "45 ca", "7f b7 8e a4 df fe ff bb 36 cc 00 00",
		"device joined: 0xb77f (cc:36:bb:ff:fe:df:a4:8e), parent 0x0000"},
	{znp.In, "45 c1", "7f b7 7f b7 8e a4 df fe ff bb 36 cc 80",
		"device announced: 0xb77f (cc:36:bb:ff:fe:df:a4:8e), sleepy"},
	{znp.In, "45 c0", "09", "stick state: coordinator"},
	{znp.Out, "25 36", "02 00 00 fe 00", "open the network for joining for 254 s"},
	{znp.In, "41 80", "00 02 01 02 07 01", "stick reset (reason 0), Z-Stack 2.7.1"},
	{znp.In, "45 b8", "00 00 00 00 f8 ff 07 00 00 00 00 10 00 2b 2b 0a 6d 66 a0 86 66 20 91 7b 70 20 0a a0",
		"energy scan (0-255, higher is noisier): 11:0 12:43 13:43 14:10 15:109 16:102 17:160 18:134 19:102 20:32 21:145 22:123 23:112 24:32 25:10 26:160"},
	{znp.In, "64 01", "00", "stick accepted the message for sending"},
	{znp.In, "64 01", "11", "stick REFUSED to send the message: buffer full"},
	{znp.In, "64 00", "b8", "stick: AF_REGISTER ok (endpoint was already registered)"},
	{znp.In, "65 36", "00", "stick: ZDO_MGMT_PERMIT_JOIN_REQ ok"},
	{znp.In, "61 02", "02 01 02 07 01 d1 fe 34 01 00", "stick firmware: Z-Stack 2.7.1, build 20250321"},
	{znp.In, "67 00", "00 f4 e0 04 3a 00 4b 12 00 00 00 07 09 02 0f 45 9f 9d",
		"stick 00:12:4b:00:3a:04:e0:f4, short 0x0000, coordinator, 2 devices: 0x450f 0x9d9f"},
	{znp.In, "44 81", "00 00 20 00 9f 9d 01 01 00 50 00 00 00 00 00 00 03 19 09 00 9f 9d 1d",
		"from 0x9d9f poll control: check-in (LQI 80)"},
}

func TestDecode(t *testing.T) {
	for _, c := range decodeCases {
		cmd, _ := parseHex(c.cmd)
		data, _ := parseHex(c.data)
		f := znp.Frame{Cmd0: cmd[0], Cmd1: cmd[1], Data: data}
		e := newEvent(c.dir, f)
		if e.Decoded == nil {
			t.Errorf("%s [%s]: not decoded", c.cmd, c.data)
			continue
		}
		if got := e.Decoded.String(); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.cmd, got, c.want)
		}
		// What watch renders after the API's JSON must be the same.
		js, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		var back Event
		if err := json.Unmarshal(js, &back); err != nil {
			t.Fatalf("%s: %v", js, err)
		}
		if got := back.Decoded.String(); got != c.want {
			t.Errorf("%s after JSON:\n got %s\nwant %s\n%s", c.cmd, got, c.want, js)
		}
	}
}

func TestDecodeUnknown(t *testing.T) {
	if m := Decode(znp.In, znp.Frame{Cmd0: 0x61, Cmd1: 0x01, Data: []byte{0x59, 0x06}}); m != nil {
		t.Fatalf("decoded SYS_PING response: %v", m)
	}
}
