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
	if err != nil || b.Gateway == "" {
		return err
	}
	fmt.Println()
	if b.Seen.IsZero() {
		fmt.Printf("boiler: %s\n", p.c(p.red, b.Error))
		return nil
	}
	demand := "no room asks for heat"
	if len(b.Demand) > 0 {
		demand = "heat for " + strings.Join(b.Demand, ", ")
	}
	burner := "off"
	if b.Burning {
		burner = p.c(p.red+p.bold, "🔥 burning")
	}
	fmt.Printf("boiler: %s; thermostat %.1f °C at %.2f °C (we want %d); flow %.1f °C, %s, %.2f bar; %s\n",
		demand, b.Setpoint, b.RoomTemp, b.Want, b.FlowTemp, burner, b.Pressure, madhumakkhi.Ago(b.Seen, time.Now()))
	if b.Error != "" {
		fmt.Println(p.c(p.red, b.Error))
	}
	if o := b.OTGW; o != nil {
		fmt.Println(otgwLine(p, o))
	}
	return nil
}

func otgwLine(p palette, o *madhumakkhi.OTGWStatus) string {
	if o.Seen.IsZero() {
		return "otgw: " + p.c(p.red, "no messages from "+o.Host)
	}
	steer := p.c(p.gray, "not steering: the thermostat decides")
	switch {
	case o.Steering && o.Target == 0:
		steer = "heating off"
	case o.Steering && !o.CH:
		steer = fmt.Sprintf("water %.0f °C, pause until %s", o.Target, o.Pause.Local().Format("15:04"))
	case o.Steering:
		steer = fmt.Sprintf("water %.0f °C", o.Target)
	}
	if o.Steering && o.Reason != "" {
		steer += p.c(p.gray, " ("+o.Reason+")")
	}
	state := "off"
	switch {
	case o.Flame && o.HotWater:
		state = p.c(p.red+p.bold, "🔥 hot water")
	case o.Flame:
		state = p.c(p.red+p.bold, "🔥 burning") + fmt.Sprintf(" at %.0f %%", o.Modulation)
	}
	s := fmt.Sprintf("otgw: %s; boiler %.0f °C, flow %.1f °C, %s, %.2f bar, %d starts; thermostat asks %.0f °C; %s",
		steer, o.Setpoint, o.Water, state, o.Pressure, o.Starts, o.Thermostat, madhumakkhi.Ago(o.Seen, time.Now()))
	if o.Fault {
		s += p.c(p.red, "; FAULT")
	}
	return s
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
