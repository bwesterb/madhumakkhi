// Command madhumakkhi runs the Zigbee daemon, or talks to it.
//
//	madhumakkhi daemon [-device /dev/zigbee] [-network file] [-config file] [-v]
//	madhumakkhi status
//	madhumakkhi znp 21 02 [data ...]
//	madhumakkhi watch
//	madhumakkhi devices
//	madhumakkhi rooms
//	madhumakkhi set <room> <°C|off|on>
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/bwesterb/madhumakkhi"
)

const defaultSocket = "/run/madhumakkhi/sock"

func usage() {
	fmt.Fprintf(os.Stderr, `usage: madhumakkhi [-socket path] <command> [args]

commands:
  daemon [-device path] [-network file] [-state file] [-config file] [-v] [-time-epoch unix|zigbee]
                               run the daemon (owns the stick)
  status                       show the daemon's status
  znp CMD0 CMD1 [data ...]     send an MT command, e.g. "znp 21 02"
  watch                        print every frame sent and received
  devices [-all]               the devices and their latest values
  rooms                        the rooms: temperature, target, heating
  set ROOM °C|off|on           set a room's target, or turn it off or on
  switches                     the switches: state, power, energy
  mesh [-graph] [-png file]    neighbour and routing tables of the stick and every
                               router; -graph draws them inline (kitty protocol)
  on|off SWITCH                switch a switch on or off
  fan [1-4|20%%-100%%|auto]      the ventilation, or set its speed for an hour
  munin [config]               munin multigraph plugin output

The socket defaults to %s.
`, defaultSocket)
	os.Exit(2)
}

func main() {
	log.SetFlags(0)
	socket := flag.String("socket", defaultSocket, "the daemon's Unix socket")
	flag.Usage = usage
	flag.Parse()
	if flag.NArg() < 1 {
		usage()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	args := flag.Args()[1:]
	var err error
	switch flag.Arg(0) {
	case "daemon":
		err = runDaemon(ctx, *socket, args)
	case "status":
		err = status(ctx, *socket)
	case "znp":
		err = sendZNP(ctx, *socket, args)
	case "watch":
		err = watch(ctx, *socket)
	case "devices":
		err = listDevices(ctx, *socket, args)
	case "munin":
		err = munin(ctx, *socket, args)
	case "rooms":
		err = listRooms(ctx, *socket)
	case "set":
		err = setRoom(ctx, *socket, args)
	case "switches":
		err = listSwitches(ctx, *socket)
	case "fan":
		err = fan(ctx, *socket, args)
	case "mesh":
		err = mesh(ctx, *socket, args)
	case "on", "off":
		if len(args) != 1 {
			usage()
		}
		err = madhumakkhi.NewClient(*socket).SetSwitch(ctx, args[0], flag.Arg(0) == "on")
	default:
		usage()
	}
	if err != nil {
		log.Fatal(err)
	}
}

func runDaemon(ctx context.Context, socket string, args []string) error {
	fs := flag.NewFlagSet("daemon", flag.ExitOnError)
	device := fs.String("device", "/dev/zigbee", "the stick's serial device")
	verbose := fs.Bool("v", false, "log every frame")
	network := fs.String("network", "", "network file: our network and devices; if set, the daemon checks that the stick runs that network, and starts it after a reset")
	state := fs.String("state", "", "where to keep what devices last reported (default: state.json next to the network file)")
	homekitDB := fs.String("homekit-db", "", "where HomeKit keeps its keys and pairings (default: homekit/ next to the state file)")
	roomsFile := fs.String("rooms", "", "where to keep the rooms' targets (default: rooms.json next to the state file)")
	config := fs.String("config", "", "config file with device names and rooms (TOML); reloaded on SIGHUP")
	epoch := fs.String("time-epoch", "unix", `how to count time for devices reading the Time cluster: "zigbee" (seconds since 2000, the standard) or "unix" (since 1970, what Sonoff devices expect)`)
	fs.Parse(args)
	var te madhumakkhi.TimeEpoch
	switch *epoch {
	case "zigbee":
		te = madhumakkhi.EpochZigbee
	case "unix":
		te = madhumakkhi.EpochUnix
	default:
		return fmt.Errorf("-time-epoch %q: want zigbee or unix", *epoch)
	}

	// journald adds its own timestamps.
	if os.Getenv("JOURNAL_STREAM") == "" {
		log.SetFlags(log.LstdFlags)
	}
	if *state == "" && *network != "" {
		*state = filepath.Join(filepath.Dir(*network), "state.json")
	}
	if *homekitDB == "" && *state != "" {
		*homekitDB = filepath.Join(filepath.Dir(*state), "homekit")
	}
	if *roomsFile == "" && *state != "" {
		*roomsFile = filepath.Join(filepath.Dir(*state), "rooms.json")
	}
	d := &madhumakkhi.Daemon{Device: *device, Verbose: *verbose, TimeEpoch: te, NetworkPath: *network, StatePath: *state, RoomsPath: *roomsFile, ConfigPath: *config}
	// Starting the network can take up to a minute.
	openCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if err := d.Open(openCtx); err != nil {
		return err
	}
	defer d.Close()

	// Reload the config on SIGHUP (systemctl reload).
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	go func() {
		for range hup {
			if err := d.ReloadConfig(); err != nil {
				log.Printf("config not reloaded: %v", err)
			}
		}
	}()

	// Stop serving when the stick goes away or HomeKit or the LAN API fails,
	// and exit with that error, so that systemd restarts us.
	serveCtx, stopServing := context.WithCancelCause(ctx)
	defer stopServing(nil)
	go func() {
		select {
		case <-d.Done():
			stopServing(fmt.Errorf("lost the stick: %v", d.Err()))
		case <-serveCtx.Done():
		}
	}()
	if hk := d.HomeKit(); hk.Pin != "" {
		if *homekitDB == "" {
			return fmt.Errorf("homekit needs -homekit-db (or -state)")
		}
		go func() {
			if err := d.ServeHomeKit(serveCtx, hk, *homekitDB); err != nil {
				stopServing(fmt.Errorf("homekit: %w", err))
			}
		}()
	}
	if h := d.HTTP(); h.Listen != "" {
		go func() {
			if err := d.ServeLAN(serveCtx, h.Listen); err != nil {
				stopServing(fmt.Errorf("http: %w", err))
			}
		}()
	}
	log.Printf("listening on %s", socket)
	if err := d.Serve(serveCtx, socket); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return nil // told to stop
	}
	return context.Cause(serveCtx)
}

func status(ctx context.Context, socket string) error {
	s, err := madhumakkhi.NewClient(socket).Status(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("device   %s\nstarted  %s\nfirmware Z-Stack %s, build %d (transport rev %d, product %d)\n",
		s.Device, s.Started.Format(time.RFC3339), s.Version.Release, s.Version.Build,
		s.Version.TransportRev, s.Version.Product)
	if n := s.Network; n != nil {
		fmt.Printf("network  channel %d, PAN ID %s, extended PAN ID %s\n", n.Channel, n.PanID, n.ExtendedPanID)
	} else {
		fmt.Printf("network  not managed (no -network)\n")
	}
	return nil
}

func sendZNP(ctx context.Context, socket string, args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: znp CMD0 CMD1 [data ...]")
	}
	req := madhumakkhi.ZNPRequest{
		Cmd:  args[0] + " " + args[1],
		Data: strings.Join(args[2:], " "),
	}
	rsp, err := madhumakkhi.NewClient(socket).ZNP(ctx, req)
	if err != nil {
		return err
	}
	if rsp.Cmd != "" {
		fmt.Printf("%s %s [%s]\n", rsp.Cmd, rsp.Name, rsp.Data)
	}
	return nil
}

func listDevices(ctx context.Context, socket string, args []string) error {
	fs := flag.NewFlagSet("devices", flag.ExitOnError)
	all := fs.Bool("all", false, "list every device with all its values")
	fs.Parse(args)
	l, err := madhumakkhi.NewClient(socket).Devices(ctx)
	if err != nil {
		return err
	}
	p := newPalette()
	if *all {
		devicesFull(p, l, time.Now())
	} else {
		devicesTables(p, l, time.Now())
	}
	return nil
}

// devicesFull lists devices with all their values, one line per cluster.
func devicesFull(p palette, l []madhumakkhi.DeviceStatus, now time.Time) {
	for i, d := range l {
		if i > 0 {
			fmt.Println()
		}
		name := d.Name
		if name == "" {
			name = "(unnamed)"
		}
		fmt.Printf("%s  %s %s %s  %s",
			p.c(p.bold+p.cyan, name), p.c(p.magenta, d.Model),
			p.c(p.gray, d.Short.String()), p.c(p.gray, d.IEEE.String()),
			p.c(p.ageColor(d.LastSeen, now), "seen "+madhumakkhi.Ago(d.LastSeen, now)))
		if d.LinkQuality != 0 {
			fmt.Printf(", %s", p.c(p.lqiColor(d.LinkQuality), fmt.Sprintf("LQI %d", d.LinkQuality)))
		}
		fmt.Println()
		// One line per cluster.
		for j := 0; j < len(d.Values); {
			v := d.Values[j]
			var parts []string
			for ; j < len(d.Values) && d.Values[j].Cluster == v.Cluster && d.Values[j].Endpoint == v.Endpoint; j++ {
				parts = append(parts, p.value(d.Values[j]))
			}
			ep := ""
			if v.Endpoint != 1 {
				ep = fmt.Sprintf(" (endpoint %d)", v.Endpoint)
			}
			fmt.Printf("  %s%s: %s\n", p.c(p.bold, madhumakkhi.ClusterName(v.Cluster)), ep, strings.Join(parts, p.c(p.gray, " · ")))
		}
	}
}

func watch(ctx context.Context, socket string) error {
	p := newPalette()
	return madhumakkhi.NewClient(socket).Events(ctx, func(e madhumakkhi.Event) {
		name := e.Name
		if name == "" {
			name = "?"
		}
		arrow := p.c(p.cyan, "←")
		if e.Dir == "out" {
			arrow = p.c(p.yellow, "→")
		}
		t := p.c(p.gray, e.Time.Format("15:04:05.000"))
		raw := fmt.Sprintf("%s %s %s [%s]", e.Type, e.Cmd, name, e.Data)
		if m := e.Decoded; m != nil {
			fmt.Printf("%s %s %s%s\n", t, arrow, messageMark(m), p.c(p.messageColor(m), m.String()))
			fmt.Printf("%s%s\n", strings.Repeat(" ", 15), p.c(p.gray, raw))
		} else {
			fmt.Printf("%s %s %s\n", t, arrow, raw)
		}
	})
}

// listSwitches shows the switches' table from devices.
func listSwitches(ctx context.Context, socket string) error {
	l, err := madhumakkhi.NewClient(socket).Devices(ctx)
	if err != nil {
		return err
	}
	p := newPalette()
	now := time.Now()
	var rows [][]cell
	for _, d := range l {
		if d.Name == "" || !isSwitch(d) {
			continue
		}
		val := func(d madhumakkhi.DeviceStatus, cluster, id uint16) cell {
			if v, ok := d.Get(cluster, id); ok {
				return cell{v.Plain(), ""}
			}
			return cell{"-", p.gray}
		}
		lqi := cell{"-", p.gray}
		if d.LinkQuality != 0 {
			lqi = cell{fmt.Sprint(d.LinkQuality), p.lqiColor(d.LinkQuality)}
		}
		rows = append(rows, append(switchRow(p, d, val), cell{madhumakkhi.Ago(d.LastSeen, now), p.ageColor(d.LastSeen, now)}, lqi))
	}
	p.printTable(switchHeader, rows)
	return nil
}
