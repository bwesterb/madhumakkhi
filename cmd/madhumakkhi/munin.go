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
func isSwitch(d madhumakkhi.DeviceStatus) bool { return strings.HasPrefix(d.Model, "S60ZB") }
func anyDevice(madhumakkhi.DeviceStatus) bool  { return true }

// onBattery: knobs and sensors; mains devices have no battery (a field
// without a value would make munin's warning UNKNOWN).
func onBattery(d madhumakkhi.DeviceStatus) bool { return isKnob(d) || isSensor(d) }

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
	// A knob that doesn't open likely has weak batteries, whatever
	// percentage it reports.
	{id: "madhumakkhi_stuck", title: "Radiator knobs: failed attempts to open", vlabel: "in a row", args: "--lower-limit 0",
		which: isKnob, value: func(d madhumakkhi.DeviceStatus, _ time.Time) (string, bool) {
			return fmt.Sprint(d.FailedNudges), true
		}, limits: "%s.warning 2\n"},
	{id: "madhumakkhi_power", title: "Switches: power", vlabel: "W", args: "--lower-limit 0",
		which: isSwitch, value: attrValue(0x0b04, 0x050b)},
	{id: "madhumakkhi_humidity", title: "Humidity", vlabel: "%", args: "--lower-limit 0 --upper-limit 100",
		which: isSensor, value: attrValue(0x0405, 0x0000)},
	{id: "madhumakkhi_battery", title: "Zigbee device batteries", vlabel: "%", args: "--lower-limit 0 --upper-limit 100",
		which: onBattery, value: attrValue(0x0001, 0x0021), limits: "%s.warning 20:\n"},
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
	// A room with a sensor passes its temperature to the knobs, whose own
	// temperature is then just a copy: no knob line there.
	hasSensor := map[string]bool{}
	for _, d := range l {
		if d.Name != "" && isSensor(d) && d.Room != "" {
			hasSensor[d.Room] = true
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
				if !hasSensor[room] {
					lines = append(lines, line{f + "_knob", d.Name + ": knob", "LINE1", i, false,
						func() (string, bool) { return attrValue(0x0201, 0x0000)(d, time.Time{}) }})
				}
				lines = append(lines, line{f + "_set", d.Name + ": setpoint", "LINE1", i, true,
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
		fmt.Fprint(w, "graph_info Per room one colour: thick the room sensor, thin the knob's own sensor (at the radiator; only in rooms without a room sensor), light the knob's setpoint.\n")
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

// writeBoiler graphs the boiler: the share of time burning, pumping and
// heating hot water, and burner starts per hour, from the daemon's
// counters (DERIVE: munin computes the rates; a restart of the daemon
// resets them, which min 0 drops). With an OTGW the burner and hot water
// come from it; the pump only from a LAN2RF (OpenTherm has no pump bit).
func writeBoiler(w io.Writer, b madhumakkhi.BoilerStatus, config bool) {
	o := b.OTGW
	lan2rf := b.Gateway != ""
	if !lan2rf && o == nil {
		return
	}
	lanVal := func(f float64) string {
		if b.Seen.IsZero() {
			return "U"
		}
		return fmt.Sprintf("%.0f", f)
	}
	otVal := func(f float64) string { // DERIVE: an integer
		if otgwVal(o, 0, true) == "U" {
			return "U"
		}
		return fmt.Sprintf("%.0f", f)
	}
	burn, tap, pump := "", "", ""
	if lan2rf {
		burn, tap, pump = lanVal(b.BurnSeconds), lanVal(b.TapSeconds), lanVal(b.PumpSeconds)
	}
	if o != nil {
		burn, tap = otVal(o.FlameSeconds), otVal(o.HotWaterSeconds)
	}
	fmt.Fprintln(w, "multigraph madhumakkhi_boiler")
	if config {
		fmt.Fprint(w, "graph_title Boiler: share of time\ngraph_vlabel %\ngraph_category heating\ngraph_args --lower-limit 0 --upper-limit 100\n")
		src := "the InComfort gateway, read every 30 s"
		if o != nil {
			src = "the OpenTherm Gateway"
			if lan2rf {
				src += " (the pump from the InComfort gateway)"
			}
		}
		fmt.Fprintf(w, "graph_info From %s.\n", src)
		for _, f := range [][2]string{{"burning", "burner on"}, {"pumping", "pump on"}, {"tapping", "hot water"}} {
			if f[0] == "pumping" && !lan2rf {
				continue
			}
			fmt.Fprintf(w, "%s.label %s\n%s.type DERIVE\n%s.min 0\n%s.cdef %s,100,*\n", f[0], f[1], f[0], f[0], f[0], f[0])
		}
	} else {
		fmt.Fprintf(w, "burning.value %s\ntapping.value %s\n", burn, tap)
		if lan2rf {
			fmt.Fprintf(w, "pumping.value %s\n", pump)
		}
	}
	fmt.Fprintln(w, "multigraph madhumakkhi_boiler_starts")
	if config {
		fmt.Fprint(w, "graph_title Boiler: burner starts\ngraph_vlabel starts per hour\ngraph_category heating\ngraph_args --lower-limit 0\n")
		if lan2rf {
			fmt.Fprint(w, "starts.label starts\nstarts.type DERIVE\nstarts.min 0\nstarts.cdef starts,3600,*\n")
		}
		if o != nil {
			// The boiler's own counter: no reset when the daemon restarts.
			fmt.Fprint(w, "boiler.label starts (boiler's counter)\nboiler.type DERIVE\nboiler.min 0\nboiler.cdef boiler,3600,*\n")
			fmt.Fprint(w, "heating.label heating burns (OTGW)\nheating.type DERIVE\nheating.min 0\nheating.cdef heating,3600,*\n")
			fmt.Fprint(w, "hotwater.label hot-water burns (OTGW)\nhotwater.type DERIVE\nhotwater.min 0\nhotwater.cdef hotwater,3600,*\n")
		}
	} else {
		if lan2rf {
			fmt.Fprintf(w, "starts.value %s\n", lanVal(float64(b.Starts)))
		}
		if o != nil {
			v := "U" // not 0 before the first reading: that would look like 59000 starts
			if o.Starts != 0 {
				v = otVal(float64(o.Starts))
			}
			fmt.Fprintf(w, "boiler.value %s\nheating.value %s\nhotwater.value %s\n", v,
				otVal(float64(o.HeatingBurns)), otVal(float64(o.HotWaterBurns)))
		}
	}
	writeOTGW(w, o, pump, burn, config)
}

func otgwVal(o *madhumakkhi.OTGWStatus, f float64, ok bool) string {
	if !ok || o.Seen.IsZero() || time.Since(o.Seen) > 2*time.Minute {
		return "U"
	}
	return fmt.Sprintf("%.2f", f)
}

// writeOTGW graphs what the OpenTherm Gateway sees: temperatures and
// modulation and pressure.
//
// OpenTherm has no pump bit: the share of time pumping, in the modulation
// graph, comes from the LAN2RF's readings, if there is one (pump is "" if
// not); burn is the burner's seconds (DERIVE).
func writeOTGW(w io.Writer, o *madhumakkhi.OTGWStatus, pump, burn string, config bool) {
	if o == nil {
		return
	}
	fmt.Fprintln(w, "multigraph madhumakkhi_otgw_water")
	if config {
		fmt.Fprint(w, "graph_title Boiler: water temperatures\ngraph_vlabel °C\ngraph_category heating\n")
		fmt.Fprint(w, "graph_info From the OpenTherm Gateway.\n")
		for _, f := range [][2]string{{"flow", "flow"}, {"boiler", "setpoint the boiler got"},
			{"target", "our setpoint"}, {"thermostat", "thermostat asks"}, {"dhw", "hot water"}, {"outside", "outside (boiler)"}} {
			fmt.Fprintf(w, "%s.label %s\n", f[0], f[1])
		}
	} else {
		fmt.Fprintf(w, "flow.value %s\nboiler.value %s\ntarget.value %s\nthermostat.value %s\ndhw.value %s\noutside.value %s\n",
			otgwVal(o, o.Water, true), otgwVal(o, o.Setpoint, true), otgwVal(o, o.Target, o.Steering && o.CH),
			otgwVal(o, o.Thermostat, true), otgwVal(o, o.HotWaterT, o.HotWaterT != 0), otgwVal(o, o.Outside, true))
	}
	fmt.Fprintln(w, "multigraph madhumakkhi_otgw_modulation")
	if config {
		fmt.Fprint(w, "graph_title Boiler: modulation\ngraph_vlabel %\ngraph_category heating\ngraph_args --lower-limit 0 --upper-limit 100\n")
		fmt.Fprint(w, "graph_info Modulation as sampled every 5 minutes (0 also at the lowest flame); burning (and pumping, from the LAN2RF if there is one) as the share of time the burner and pump ran, hot water included.\n")
		if pump != "" {
			fmt.Fprint(w, "graph_order pumping burning modulation\n")
			fmt.Fprint(w, "pumping.label pumping (share of time)\npumping.type DERIVE\npumping.min 0\npumping.cdef pumping,100,*\npumping.draw AREA\npumping.colour c6dbef\n")
		} else {
			fmt.Fprint(w, "graph_order burning modulation\n")
		}
		fmt.Fprint(w, "burning.label burning (share of time)\nburning.type DERIVE\nburning.min 0\nburning.cdef burning,100,*\nburning.draw AREA\nburning.colour ffb366\n")
		fmt.Fprint(w, "modulation.label modulation\nmodulation.draw LINE2\nmodulation.colour cc0000\n")
	} else {
		if pump != "" {
			fmt.Fprintf(w, "pumping.value %s\n", pump)
		}
		fmt.Fprintf(w, "burning.value %s\n", burn)
		mod := o.Modulation
		if !o.Flame {
			mod = 0
		}
		fmt.Fprintf(w, "modulation.value %s\n", otgwVal(o, mod, true))
	}
	fmt.Fprintln(w, "multigraph madhumakkhi_otgw_pressure")
	if config {
		fmt.Fprint(w, "graph_title Boiler: water pressure\ngraph_vlabel bar\ngraph_category heating\n")
		fmt.Fprint(w, "pressure.label pressure\npressure.warning 1.0:2.5\npressure.critical 0.7:3\n")
	} else {
		fmt.Fprintf(w, "pressure.value %s\n", otgwVal(o, o.Pressure, o.Pressure != 0))
	}
}

func munin(ctx context.Context, socket string, args []string) error {
	c := madhumakkhi.NewClient(socket)
	l, err := c.Devices(ctx)
	if err != nil {
		return err
	}
	config := len(args) > 0 && args[0] == "config"
	writeMunin(os.Stdout, l, config, time.Now())
	if b, err := c.Boiler(ctx); err == nil {
		writeBoiler(os.Stdout, b, config)
	}
	if f, err := c.Fan(ctx); err == nil {
		writeFan(os.Stdout, f, config, time.Now())
	}
	return nil
}

// writeFan graphs the ventilation fan's speed, and what automatic asks: they
// differ while someone's choice holds.
func writeFan(w io.Writer, f madhumakkhi.FanStatus, config bool, now time.Time) {
	if f.Host == "" {
		return
	}
	fmt.Fprintln(w, "multigraph madhumakkhi_fan")
	if config {
		fmt.Fprint(w, "graph_title Ventilation\ngraph_vlabel % of full power\ngraph_category heating\ngraph_args --lower-limit 0 --upper-limit 100\n")
		fmt.Fprint(w, "speed.label fan\nspeed.draw AREA\nspeed.colour aec7e8\nauto.label automatic asks\nauto.draw LINE1\nauto.colour d62728\n")
		return
	}
	speed := "U"
	if now.Sub(f.Seen) < 5*time.Minute {
		speed = fmt.Sprint(f.Percent)
	}
	fmt.Fprintf(w, "speed.value %s\nauto.value %d\n", speed, f.Auto)
}
