package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/bwesterb/madhumakkhi"
)

// A munin multigraph plugin: `madhumakkhi munin` prints values,
// `madhumakkhi munin config` the graph definitions. Values come from
// GET /devices; a value we haven't heard (yet) is U.

type muninField struct {
	dev  madhumakkhi.DeviceStatus
	name string // munin field name
}

type muninGraph struct {
	id, title, vlabel string
	args              string // graph_args
	which             func(madhumakkhi.DeviceStatus) bool
	value             func(madhumakkhi.DeviceStatus, time.Time) (string, bool)
	limits            string // extra field config, %s is the field name
}

func isKnob(d madhumakkhi.DeviceStatus) bool   { return strings.HasPrefix(d.Model, "TRV") }
func isSensor(d madhumakkhi.DeviceStatus) bool { return strings.HasPrefix(d.Model, "SNZB") }
func anyDevice(madhumakkhi.DeviceStatus) bool  { return true }

func attrValue(cluster, id uint16) func(madhumakkhi.DeviceStatus, time.Time) (string, bool) {
	return func(d madhumakkhi.DeviceStatus, _ time.Time) (string, bool) {
		v, ok := d.Get(cluster, id)
		if !ok {
			return "", false
		}
		return v.Plain(), true
	}
}

var muninGraphs = []muninGraph{
	{id: "madhumakkhi_heating", title: "Radiator knobs heating", vlabel: "heating", args: "--lower-limit 0 --upper-limit 1",
		which: isKnob, value: func(d madhumakkhi.DeviceStatus, _ time.Time) (string, bool) {
			v, ok := d.Get(0x0201, 0x0029)
			if !ok {
				return "", false
			}
			return fmt.Sprint(v.N & 1), true
		}},
	{id: "madhumakkhi_humidity", title: "Humidity", vlabel: "%", args: "--lower-limit 0 --upper-limit 100",
		which: isSensor, value: attrValue(0x0405, 0x0000)},
	{id: "madhumakkhi_battery", title: "Zigbee device batteries", vlabel: "%", args: "--lower-limit 0 --upper-limit 100",
		which: anyDevice, value: attrValue(0x0001, 0x0021), limits: "%s.warning 20:\n"},
	{id: "madhumakkhi_lqi", title: "Zigbee link quality at the stick", vlabel: "LQI", args: "--lower-limit 0 --upper-limit 255",
		which: anyDevice, value: func(d madhumakkhi.DeviceStatus, _ time.Time) (string, bool) {
			if d.LinkQuality == 0 {
				return "", false
			}
			return fmt.Sprint(d.LinkQuality), true
		}},
	{id: "madhumakkhi_seen", title: "Zigbee devices: minutes since last heard", vlabel: "minutes",
		which: anyDevice, value: func(d madhumakkhi.DeviceStatus, now time.Time) (string, bool) {
			if d.LastSeen.IsZero() {
				return "", false
			}
			return fmt.Sprintf("%.1f", now.Sub(d.LastSeen).Minutes()), true
		}, limits: "%s.warning 180\n%s.critical 720\n"},
}

var muninBad = regexp.MustCompile(`[^A-Za-z0-9_]`)

// muninName makes a field name: letters, digits and underscores, not
// starting with a digit.
func muninName(d madhumakkhi.DeviceStatus) string {
	n := d.Name
	if n == "" {
		n = "short_" + strings.TrimPrefix(d.Short.String(), "0x")
	}
	n = muninBad.ReplaceAllString(n, "_")
	if n[0] >= '0' && n[0] <= '9' {
		n = "d_" + n
	}
	return n
}

// roomOf is the room a device is in: from the config, else its name
// without "-sensor".
func roomOf(d madhumakkhi.DeviceStatus) string {
	if d.Room != "" {
		return d.Room
	}
	return strings.TrimSuffix(d.Name, "-sensor")
}

// Per room a colour: dark for the room sensor and the knob, light for the
// setpoint.
var roomColours = [][2]string{
	{"1f77b4", "aec7e8"}, {"ff7f0e", "ffbb78"}, {"2ca02c", "98df8a"}, {"d62728", "ff9896"},
	{"9467bd", "c5b0d5"}, {"8c564b", "c49c94"}, {"e377c2", "f7b6d2"}, {"7f7f7f", "c7c7c7"},
	{"bcbd22", "dbdb8d"}, {"17becf", "9edae5"},
}

// knobOwnTemperature is the knob's own temperature reading, unless the
// knob uses the external sensor (0xfc11/0x600e = 1): then its local
// temperature is just a copy of what we wrote, and we leave it out.
func knobOwnTemperature(d madhumakkhi.DeviceStatus) (string, bool) {
	if v, ok := d.Get(0xfc11, 0x600e); ok && v.N == 1 {
		return "", false
	}
	return attrValue(0x0201, 0x0000)(d, time.Time{})
}

// writeTemperatures is one graph with, per room, the room sensor (thick),
// the knob's own temperature (thin) and the setpoint (thin, light).
func writeTemperatures(w io.Writer, l []madhumakkhi.DeviceStatus, config bool) {
	type line struct {
		field, label, style string
		colour              int
		light               bool
		value               func() (string, bool)
	}
	var rooms []string
	seen := map[string]bool{}
	for _, d := range l {
		if d.Name != "" && (isKnob(d) || isSensor(d)) && !seen[roomOf(d)] {
			seen[roomOf(d)] = true
			rooms = append(rooms, roomOf(d))
		}
	}
	var lines []line
	for i, room := range rooms {
		for _, d := range l {
			d := d
			if d.Name == "" || roomOf(d) != room {
				continue
			}
			f := muninName(d)
			switch {
			case isSensor(d):
				lines = append(lines, line{f, room + ": room", "LINE2", i, false,
					func() (string, bool) { return attrValue(0x0402, 0x0000)(d, time.Time{}) }})
			case isKnob(d):
				lines = append(lines,
					line{f + "_knob", d.Name + ": knob", "LINE1", i, false,
						func() (string, bool) { return knobOwnTemperature(d) }},
					line{f + "_set", d.Name + ": setpoint", "LINE1", i, true,
						func() (string, bool) { return attrValue(0x0201, 0x0012)(d, time.Time{}) }})
			}
		}
	}
	if len(lines) == 0 {
		return
	}
	fmt.Fprintln(w, "multigraph madhumakkhi_temperature")
	if config {
		fmt.Fprint(w, "graph_title Temperatures: room sensors, knobs, setpoints\ngraph_vlabel °C\ngraph_category heating\n")
		fmt.Fprint(w, "graph_info Per room one colour: thick the room sensor, thin the knob's own sensor (at the radiator; gone while the knob uses the room sensor), light the knob's setpoint.\n")
		for _, ln := range lines {
			c := roomColours[ln.colour%len(roomColours)]
			colour := c[0]
			if ln.light {
				colour = c[1]
			}
			fmt.Fprintf(w, "%s.label %s\n%s.draw %s\n%s.colour %s\n", ln.field, ln.label, ln.field, ln.style, ln.field, colour)
		}
		return
	}
	for _, ln := range lines {
		v, ok := ln.value()
		if !ok {
			v = "U"
		}
		fmt.Fprintf(w, "%s.value %s\n", ln.field, v)
	}
}

func writeMunin(w io.Writer, l []madhumakkhi.DeviceStatus, config bool, now time.Time) {
	writeTemperatures(w, l, config)
	for _, g := range muninGraphs {
		var fields []muninField
		for _, d := range l {
			if g.which(d) && d.Name != "" {
				fields = append(fields, muninField{d, muninName(d)})
			}
		}
		if len(fields) == 0 {
			continue
		}
		fmt.Fprintf(w, "multigraph %s\n", g.id)
		if config {
			fmt.Fprintf(w, "graph_title %s\ngraph_vlabel %s\ngraph_category heating\n", g.title, g.vlabel)
			if g.args != "" {
				fmt.Fprintf(w, "graph_args %s\n", g.args)
			}
			for _, f := range fields {
				fmt.Fprintf(w, "%s.label %s\n", f.name, f.dev.Name)
				if g.limits != "" {
					fmt.Fprint(w, strings.ReplaceAll(g.limits, "%s", f.name))
				}
			}
			continue
		}
		for _, f := range fields {
			v, ok := g.value(f.dev, now)
			if !ok {
				v = "U"
			}
			fmt.Fprintf(w, "%s.value %s\n", f.name, v)
		}
	}
}

func munin(ctx context.Context, socket string, args []string) error {
	l, err := madhumakkhi.NewClient(socket).Devices(ctx)
	if err != nil {
		return err
	}
	writeMunin(os.Stdout, l, len(args) > 0 && args[0] == "config", time.Now())
	return nil
}
