package madhumakkhi

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/bwesterb/madhumakkhi/zcl"
)

// Names and units of the clusters and attributes we meet, for rendering
// messages to people. Programs should use the IDs.

var clusterNames = map[uint16]string{
	0x0000: "basic",
	0x0001: "power",
	0x0003: "identify",
	0x0006: "on/off",
	0x000a: "time",
	0x0019: "ota",
	0x0020: "poll control",
	0x0201: "thermostat",
	0x0702: "metering",
	0x0b04: "electrical",
	0x0402: "temperature",
	0x0405: "humidity",
	0xfc11: "sonoff",
}

func clusterName(c uint16) string {
	if n, ok := clusterNames[c]; ok {
		return n
	}
	return fmt.Sprintf("cluster 0x%04x", c)
}

// attrInfo describes how to show an attribute.
type attrInfo struct {
	name  string
	scale float64 // the value is N/scale (if non-zero)
	unit  string
	enum  map[uint64]string
}

var (
	celsius = func(name string) attrInfo { return attrInfo{name: name, scale: 100, unit: "°C"} }
	onOff   = map[uint64]string{0: "off", 1: "on"}
)

var attrInfos = map[uint16]map[uint16]attrInfo{
	0x0000: {
		0x0000: {name: "ZCL version"},
		0x0001: {name: "application version"},
		0x0002: {name: "stack version"},
		0x0003: {name: "hardware version"},
		0x0004: {name: "manufacturer"},
		0x0005: {name: "model"},
		0x0006: {name: "date code"},
		0x0007: {name: "power source", enum: map[uint64]string{1: "mains", 3: "battery"}},
		0x4000: {name: "software build"},
	},
	0x0001: {
		0x0020: {name: "battery voltage", scale: 10, unit: "V"},
		0x0021: {name: "battery", scale: 2, unit: "%"},
	},
	0x0006: {0x0000: {name: "on/off", enum: onOff}, 0x4003: {name: "power-on state", enum: map[uint64]string{0: "off", 1: "on", 2: "toggle", 0xff: "previous"}}},
	0x000a: {
		0x0000: {name: "time"},
		0x0001: {name: "time status"},
		0x0002: {name: "time zone", unit: "s"},
		0x0003: {name: "DST start"},
		0x0004: {name: "DST end"},
		0x0005: {name: "DST shift", unit: "s"},
		0x0006: {name: "standard time"},
		0x0007: {name: "local time"},
		0x0008: {name: "last set time"},
		0x0009: {name: "valid until"},
	},
	0x0020: {
		0x0000: {name: "check-in interval", scale: 4, unit: "s"},
		0x0001: {name: "long poll interval", scale: 4, unit: "s"},
		0x0002: {name: "short poll interval", scale: 4, unit: "s"},
		0x0003: {name: "fast poll timeout", scale: 4, unit: "s"},
	},
	0x0201: {
		0x0000: celsius("local temperature"),
		0x0010: {name: "calibration", scale: 10, unit: "°C"},
		0x0012: celsius("setpoint"),
		0x0014: celsius("unoccupied setpoint"),
		0x001c: {name: "mode", enum: map[uint64]string{0: "off", 1: "auto", 3: "cool", 4: "heat"}},
		0x0029: {name: "running", enum: map[uint64]string{0: "idle", 1: "heating"}},
	},
	0x0702: {
		0x0000: {name: "energy", scale: 1000, unit: "kWh"}, // as the S60ZBTPF scales it
		0x0300: {name: "unit"},
		0x0301: {name: "multiplier"},
		0x0302: {name: "divisor"},
	},
	0x0b04: { // scaled as the S60ZBTPF does
		0x0505: {name: "voltage", scale: 100, unit: "V"},
		0x0508: {name: "current", scale: 100, unit: "A"},
		0x050b: {name: "power", unit: "W"},
		0x0600: {name: "voltage multiplier"},
		0x0601: {name: "voltage divisor"},
		0x0602: {name: "current multiplier"},
		0x0603: {name: "current divisor"},
		0x0604: {name: "power multiplier"},
		0x0605: {name: "power divisor"},
	},
	0x0402: {0x0000: celsius("temperature")},
	0x0405: {0x0000: {name: "humidity", scale: 100, unit: "%"}},
	// Sonoff's own cluster, as zigbee-herdsman-converters defines it for the
	// TRVZB and the SNZB-02P (the two use different attributes).
	0xfc11: {
		0x0000: {name: "child lock"},
		0x0021: {name: "screen direction"},
		0x2003: celsius("temperature calibration"),
		0x2004: {name: "humidity calibration", scale: 100, unit: "%"},
		0x6000: {name: "open-window detection"},
		0x6002: celsius("frost protection"),
		0x6003: {name: "idle steps"},
		0x6004: {name: "closing steps"},
		0x6005: {name: "opening limit voltage", unit: "mV"},
		0x6006: {name: "closing limit voltage", unit: "mV"},
		0x6007: {name: "motor voltage", unit: "mV"},
		0x6009: celsius("setpoint by hand"), // our reading: follows the dial
		0x600b: {name: "opening degree", unit: "%"},
		0x600c: {name: "closing degree", unit: "%"},
		0x600d: celsius("external temperature"),
		0x600e: {name: "sensor", enum: map[uint64]string{0: "own", 1: "external", 2: "external lost"}},
		0x6011: celsius("control precision"),
		0x6014: {name: "temporary mode", enum: map[uint64]string{0: "boost", 1: "timer"}},
		0x6015: {name: "temporary mode time", unit: "s"},
		0x6016: celsius("temporary mode temperature"),
		0x6017: {name: "smart control"},
	},
}

func attrName(cluster, id uint16) string {
	if i, ok := attrInfos[cluster][id]; ok {
		return i.name
	}
	return fmt.Sprintf("0x%04x", id)
}

// formatAttr renders an attribute value with its name and unit.
func formatAttr(cluster uint16, a zcl.Attr) string {
	return attrName(cluster, a.ID) + " = " + formatValue(cluster, a)
}

func formatValue(cluster uint16, a zcl.Attr) string {
	info := attrInfos[cluster][a.ID]
	switch a.Type {
	case zcl.TypeString:
		return strconv.Quote(string(a.B))
	case zcl.TypeOctetString:
		return fmt.Sprintf("[% x]", a.B)
	case zcl.TypeBool:
		if info.enum == nil {
			return strconv.FormatBool(a.N != 0)
		}
	}
	if s, ok := info.enum[a.N]; ok {
		return s
	}
	switch a.Type {
	case zcl.TypeBitmap8, zcl.TypeBitmap16, zcl.TypeBitmap24, zcl.TypeBitmap32,
		zcl.TypeData8, zcl.TypeData16, zcl.TypeData24, zcl.TypeData32:
		return fmt.Sprintf("0x%x", a.N)
	}
	var s string
	switch {
	case info.scale != 0:
		v := float64(a.N) / info.scale
		if zcl.Signed(a.Type) {
			v = float64(a.Int()) / info.scale
		}
		s = strconv.FormatFloat(v, 'f', decimals(info.scale), 64)
	case zcl.Signed(a.Type):
		s = strconv.FormatInt(a.Int(), 10)
	default:
		s = strconv.FormatUint(a.N, 10)
	}
	if info.unit != "" {
		s += " " + info.unit
	}
	return s
}

// decimals is how many decimals a value divided by scale needs.
func decimals(scale float64) int {
	switch {
	case scale >= 100:
		return 2
	case scale > 1:
		return 1
	}
	return 0
}

var globalCommands = map[byte]string{
	zcl.ReadAttributes:          "read",
	zcl.ReadAttributesResponse:  "read response",
	zcl.WriteAttributes:         "write",
	zcl.WriteAttributesResponse: "write response",
	zcl.ConfigureReporting:      "configure reporting",
	zcl.ConfigureReportingRsp:   "configure reporting response",
	zcl.ReadReportingConfig:     "read reporting configuration",
	zcl.ReadReportingConfigRsp:  "read reporting configuration response",
	zcl.ReportAttributes:        "report",
	zcl.DefaultResponse:         "default response",
	zcl.DiscoverAttributes:      "discover attributes",
	zcl.DiscoverAttributesRsp:   "discover attributes response",
}

func zclStatus(s byte) string {
	switch s {
	case zcl.StatusSuccess:
		return "success"
	case zcl.StatusFailure:
		return "failure"
	case zcl.StatusUnsupportedAttribute:
		return "unsupported attribute"
	case 0x81:
		return "unsupported command"
	case 0x87:
		return "invalid value"
	case 0x88:
		return "read only"
	case 0x8d:
		return "invalid data type"
	}
	return fmt.Sprintf("status 0x%02x", s)
}

// Z-Stack status codes in AF_DATA_CONFIRM (names as in zigpy-znp).
var znpStatus = map[byte]string{
	0x00: "success",
	0x01: "failure",
	0x02: "invalid parameter",
	0x11: "buffer full",
	0xb7: "APS: no ACK",
	0xc7: "NWK: table full",
	0xcd: "NWK: no route",
	0xe1: "MAC: channel access failure",
	0xe9: "MAC: no ACK",
	0xf0: "MAC: transaction expired",
	0xf1: "MAC: transaction overflow",
}

func znpStatusName(s byte) string {
	if n, ok := znpStatus[s]; ok {
		return n
	}
	return fmt.Sprintf("status 0x%02x", s)
}

var deviceStates = map[byte]string{
	0x00: "initialised, not started",
	0x01: "initialised, not connected",
	0x02: "discovering networks",
	0x03: "joining",
	0x05: "joined, not authenticated",
	0x06: "end device",
	0x07: "router",
	0x08: "starting as coordinator",
	0x09: "coordinator",
	0x0a: "lost parent",
}

func joinNames(parts []string) string { return strings.Join(parts, ", ") }
