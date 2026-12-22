package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/bwesterb/madhumakkhi"
)

// cell is table text with an optional colour.
type cell struct {
	text, color string
}

// width is how many terminal columns s takes: emoji take two.
func width(s string) int {
	n := 0
	for _, r := range s {
		switch {
		case r >= 0x1f300 && r <= 0x1faff, r >= 0x2600 && r <= 0x27bf:
			n += 2
		case r == 0xfe0f: // emoji presentation selector: no width of its own
		default:
			n++
		}
	}
	return n
}

// printTable prints rows under a header, columns aligned on the visible
// text (colours don't count).
func (p palette) printTable(header []string, rows [][]cell) {
	widths := make([]int, len(header))
	for i, h := range header {
		widths[i] = width(h)
	}
	for _, r := range rows {
		for i, c := range r {
			widths[i] = max(widths[i], width(c.text))
		}
	}
	line := func(cells []cell) {
		var b strings.Builder
		for i, c := range cells {
			if i > 0 {
				b.WriteString("  ")
			}
			pad := strings.Repeat(" ", widths[i]-width(c.text))
			b.WriteString(p.c(c.color, c.text) + pad)
		}
		fmt.Println(strings.TrimRight(b.String(), " "))
	}
	hc := make([]cell, len(header))
	for i, h := range header {
		hc[i] = cell{h, p.bold}
	}
	line(hc)
	for _, r := range rows {
		line(r)
	}
}

// devicesTables shows knobs and sensors as tables, and anything else as
// a full listing.
func devicesTables(p palette, l []madhumakkhi.DeviceStatus, now time.Time) {
	var knobs, sensors, switches [][]cell
	var other []madhumakkhi.DeviceStatus
	val := func(d madhumakkhi.DeviceStatus, cluster, id uint16) cell {
		if v, ok := d.Get(cluster, id); ok {
			return cell{v.Plain(), ""}
		}
		return cell{"-", p.gray}
	}
	seen := func(d madhumakkhi.DeviceStatus) []cell {
		lqi := cell{"-", p.gray}
		if d.LinkQuality != 0 {
			lqi = cell{fmt.Sprint(d.LinkQuality), p.lqiColor(d.LinkQuality)}
		}
		return []cell{{madhumakkhi.Ago(d.LastSeen, now), p.ageColor(d.LastSeen, now)}, lqi}
	}
	for _, d := range l {
		name := cell{d.Name, p.bold + p.cyan}
		switch {
		case d.Name != "" && strings.HasPrefix(d.Model, "TRV"):
			state := val(d, 0x0201, 0x0029)
			if v, ok := d.Get(0x0201, 0x0029); ok && v.N&1 != 0 {
				state = cell{"🔥 " + v.Plain(), p.red + p.bold}
			}
			if d.FailedNudges > 0 {
				state = cell{fmt.Sprintf("won't open (%d×)", d.FailedNudges), p.yellow}
			}
			valve := cell{"-", p.gray}
			o, ok1 := d.Get(0xfc11, 0x600b)
			c, ok2 := d.Get(0xfc11, 0x600c)
			if ok1 && ok2 {
				valve = cell{o.Plain() + "/" + c.Plain(), ""}
			}
			// Using the room sensor, the knob's temperature is just a copy
			// of it: shown pale.
			temp := val(d, 0x0201, 0x0000)
			if v, ok := d.Get(0xfc11, 0x600e); ok && v.N == 1 && temp.color == "" {
				temp.color = p.dim + p.yellow
			}
			row := []cell{name, temp, val(d, 0x0201, 0x0012), val(d, 0x0201, 0x001c),
				state, valve, val(d, 0xfc11, 0x600e), battery(p, d)}
			knobs = append(knobs, append(row, seen(d)...))
		case d.Name != "" && strings.HasPrefix(d.Model, "SNZB"):
			row := []cell{name, val(d, 0x0402, 0x0000), val(d, 0x0405, 0x0000), battery(p, d)}
			sensors = append(sensors, append(row, seen(d)...))
		case d.Name != "" && isSwitch(d):
			switches = append(switches, append(switchRow(p, d, val), seen(d)...))
		default:
			other = append(other, d)
		}
	}
	if len(knobs) > 0 {
		p.printTable([]string{"KNOB", "°C", "SET °C", "MODE", "STATE", "OPEN/CLOSE %", "SENSOR", "BATT %", "SEEN", "LQI"}, knobs)
	}
	if len(sensors) > 0 {
		if len(knobs) > 0 {
			fmt.Println()
		}
		p.printTable([]string{"SENSOR", "°C", "HUMIDITY %", "BATT %", "SEEN", "LQI"}, sensors)
	}
	if len(switches) > 0 {
		if len(knobs)+len(sensors) > 0 {
			fmt.Println()
		}
		p.printTable(switchHeader, switches)
	}
	if len(other) > 0 {
		fmt.Println()
		devicesFull(p, other, now)
	}
}

func battery(p palette, d madhumakkhi.DeviceStatus) cell {
	v, ok := d.Get(0x0001, 0x0021)
	if !ok {
		return cell{"-", p.gray}
	}
	if v.N < 40 { // below 20 %
		return cell{v.Plain(), p.red + p.bold}
	}
	return cell{v.Plain(), ""}
}

var switchHeader = []string{"SWITCH", "STATE", "W", "kWh", "V", "SEEN", "LQI"}

func switchRow(p palette, d madhumakkhi.DeviceStatus, val func(madhumakkhi.DeviceStatus, uint16, uint16) cell) []cell {
	state := val(d, 0x0006, 0x0000)
	if v, ok := d.Get(0x0006, 0x0000); ok && v.N != 0 {
		state.color = p.yellow + p.bold
	}
	return []cell{{d.Name, p.bold + p.cyan}, state, val(d, 0x0b04, 0x050b), val(d, 0x0702, 0x0000), val(d, 0x0b04, 0x0505)}
}
