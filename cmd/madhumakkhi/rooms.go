package main

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/bwesterb/madhumakkhi"
)

func listRooms(ctx context.Context, socket string) error {
	c := madhumakkhi.NewClient(socket)
	l, err := c.Rooms(ctx)
	if err != nil {
		return err
	}
	p := newPalette()
	var rows [][]cell
	for _, r := range l {
		num := func(f *float64, prec int) cell {
			if f == nil {
				return cell{"-", p.gray}
			}
			return cell{strconv.FormatFloat(*f, 'f', prec, 64), ""}
		}
		target := cell{strconv.FormatFloat(r.Target, 'f', 1, 64), ""}
		if r.Boost != 0 {
			target.text += " +" + strconv.FormatFloat(r.Boost, 'f', -1, 64)
		}
		// The temperature, coloured by where it is against the target:
		// blue below (the knob opens 0.2 below), green at it (±0.2),
		// yellow above.
		temp := num(r.Temperature, 2)
		if r.Temperature != nil {
			d := math.Round((*r.Temperature-r.Target)*100) / 100
			switch {
			case r.Off:
				temp.color = p.gray
			case d < -0.2:
				temp.color = p.blue
			case d <= 0.2:
				temp.color = p.green
			default:
				temp.color = p.yellow
			}
		}
		state := cell{"idle", ""}
		switch {
		case r.Off:
			target, state = cell{"off", p.gray}, cell{"off", p.gray}
		case r.Heating:
			state = cell{"🔥 heating", p.red + p.bold}
		}
		sensor := cell{r.Sensor, ""}
		if r.Sensor == "" {
			sensor = cell{"knob", p.gray}
		}
		rows = append(rows, []cell{{r.Name, p.bold + p.cyan}, temp, target, state,
			num(r.Humidity, 0), sensor, {strings.Join(r.Knobs, " "), ""}})
	}
	p.printTable([]string{"ROOM", "°C", "TARGET °C", "STATE", "HUMIDITY %", "SENSOR", "KNOBS"}, rows)
	b, err := c.Boiler(ctx)
	if err != nil || (b.Gateway == "" && b.OTGW == nil) {
		return err
	}
	fmt.Println()
	printBoiler(p, b, time.Now())
	return nil
}

// printBoiler shows the boiler as labelled lines: its state, what we ask,
// the thermostat (the fallback), and the readings' ages.
func printBoiler(p palette, b madhumakkhi.BoilerStatus, now time.Time) {
	o := b.OTGW
	if o != nil && o.Seen.IsZero() {
		o = nil
	}
	line := func(label, text string) { fmt.Printf("%s %s\n", p.c(p.bold, fmt.Sprintf("%-10s", label)), text) }
	gray := func(s string) string { return p.c(p.gray, s) }

	// State: burner and pump, and what the boiler's display says.
	flame, hotWater := b.Burning, b.Tapping
	if o != nil {
		flame, hotWater = o.Flame, o.HotWater
	}
	var state []string
	switch {
	case flame && hotWater:
		state = append(state, p.c(p.red+p.bold, "🔥 hot water"))
	case flame && o != nil:
		state = append(state, p.c(p.red+p.bold, "🔥 burning")+fmt.Sprintf(" at %.0f %%", o.Modulation))
	case flame:
		state = append(state, p.c(p.red+p.bold, "🔥 burning"))
	default:
		state = append(state, "burner off")
	}
	if !b.Seen.IsZero() {
		if b.Pumping {
			state = append(state, p.c(p.cyan, "pump on"))
		} else {
			state = append(state, "pump off")
		}
	}
	if o != nil && o.Fault {
		state = append(state, p.c(p.red, "FAULT"))
	}
	st := strings.Join(state, ", ")
	if b.Display != "" && !b.Seen.IsZero() {
		st += gray(" (" + b.Display + ")")
	}
	line("boiler", st)

	// Water.
	if o != nil {
		w := fmt.Sprintf("flow %.1f °C", o.Water)
		switch {
		case !o.Steering:
			w += gray(fmt.Sprintf(", boiler got %.0f °C from the thermostat (we don't steer)", o.Setpoint))
		case o.Target == 0:
			w += ", heating off"
		case !o.CH:
			w += fmt.Sprintf(", paused until %s", o.Pause.Local().Format("15:04"))
		default:
			w += fmt.Sprintf(", we ask %.0f °C", o.Target)
		}
		if o.Steering && o.Reason != "" {
			w += gray(" (last change: " + o.Reason + ")")
		}
		line("water", w)
		if o.HotWaterT != 0 {
			line("hot water", fmt.Sprintf("%.1f °C", o.HotWaterT))
		}
	} else if !b.Seen.IsZero() {
		line("water", fmt.Sprintf("flow %.1f °C", b.FlowTemp))
	}
	pressure := b.Pressure
	if o != nil && o.Pressure != 0 {
		pressure = o.Pressure
	}
	if pressure != 0 {
		pr := fmt.Sprintf("%.2f bar", pressure)
		if o != nil && o.Starts != 0 {
			pr += gray(fmt.Sprintf(", %d burner starts", o.Starts))
		}
		line("pressure", pr)
	}

	// Rooms and the thermostat.
	demand := gray("no room asks")
	if len(b.Demand) > 0 {
		demand = strings.Join(b.Demand, ", ")
	}
	line("heat for", demand)
	switch {
	case !b.Seen.IsZero():
		t := fmt.Sprintf("%.1f °C at %.2f °C", b.Setpoint, b.RoomTemp)
		if o != nil && o.Steering {
			t += gray(fmt.Sprintf(" (fallback; we set %d)", b.Want))
		} else {
			t += gray(fmt.Sprintf(" (we set %d)", b.Want))
		}
		line("thermostat", t)
	case o != nil && o.RoomTemp != 0:
		line("thermostat", fmt.Sprintf("%.1f °C at %.2f °C", o.RoomSetpoint, o.RoomTemp)+gray(" (the fallback, by its own setting)"))
	}

	// Sources.
	var seen []string
	if !b.Seen.IsZero() {
		seen = append(seen, "LAN2RF "+madhumakkhi.Ago(b.Seen, now))
	} else if b.Gateway != "" {
		seen = append(seen, p.c(p.red, "LAN2RF: no reading"))
	}
	if b.OTGW != nil {
		if b.OTGW.Seen.IsZero() {
			seen = append(seen, p.c(p.red, "OTGW: no messages"))
		} else {
			seen = append(seen, "OTGW "+madhumakkhi.Ago(b.OTGW.Seen, now))
		}
	}
	line("read", gray(strings.Join(seen, ", ")))
	if b.Error != "" {
		line("error", p.c(p.red, b.Error))
	}
}

func setRoom(ctx context.Context, socket string, args []string) error {
	if len(args) != 2 {
		return fmt.Errorf("usage: set ROOM °C|off|on")
	}
	var req madhumakkhi.RoomRequest
	switch args[1] {
	case "off", "on":
		off := args[1] == "off"
		req.Off = &off
	default:
		t, err := strconv.ParseFloat(strings.TrimSuffix(args[1], "°C"), 64)
		if err != nil {
			return fmt.Errorf("%q: want a temperature, off or on", args[1])
		}
		on := false
		req.Target, req.Off = &t, &on
	}
	return madhumakkhi.NewClient(socket).SetRoom(ctx, args[0], req)
}
