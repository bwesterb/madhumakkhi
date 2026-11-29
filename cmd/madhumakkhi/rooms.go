package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/bwesterb/madhumakkhi"
)

func listRooms(ctx context.Context, socket string) error {
	l, err := madhumakkhi.NewClient(socket).Rooms(ctx)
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
		rows = append(rows, []cell{{r.Name, p.bold + p.cyan}, num(r.Temperature, 2), target, state,
			num(r.Humidity, 0), sensor, {strings.Join(r.Knobs, " "), ""}})
	}
	p.printTable([]string{"ROOM", "°C", "TARGET °C", "STATE", "HUMIDITY %", "SENSOR", "KNOBS"}, rows)
	return nil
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
