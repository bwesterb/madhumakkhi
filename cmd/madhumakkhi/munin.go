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
	{id: "madhumakkhi_room_temp", title: "Room temperature (sensors)", vlabel: "°C",
		which: isSensor, value: attrValue(0x0402, 0x0000)},
	{id: "madhumakkhi_knob_temp", title: "Radiator knob temperature (at the radiator)", vlabel: "°C",
		which: isKnob, value: attrValue(0x0201, 0x0000)},
	{id: "madhumakkhi_setpoint", title: "Radiator knob setpoints", vlabel: "°C",
		which: isKnob, value: attrValue(0x0201, 0x0012)},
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

func writeMunin(w io.Writer, l []madhumakkhi.DeviceStatus, config bool, now time.Time) {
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
