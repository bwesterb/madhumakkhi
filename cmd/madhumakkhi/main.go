// Command madhumakkhi runs the Zigbee daemon, or talks to it.
//
//	madhumakkhi daemon [-device /dev/zigbee] [-state file] [-v]
//	madhumakkhi status
//	madhumakkhi znp 21 02 [data ...]
//	madhumakkhi watch
//	madhumakkhi devices
//	madhumakkhi name DEVICE NAME
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/bwesterb/madhumakkhi"
)

const defaultSocket = "/run/madhumakkhi/sock"

func usage() {
	fmt.Fprintf(os.Stderr, `usage: madhumakkhi [-socket path] <command> [args]

commands:
  daemon [-device path] [-state file] [-v] [-time-epoch unix|zigbee]
                               run the daemon (owns the stick)
  status                       show the daemon's status
  znp CMD0 CMD1 [data ...]     send an MT command, e.g. "znp 21 02"
  watch                        print every frame sent and received
  devices                      list the devices
  name DEVICE NAME             name a device (by name, short or IEEE address)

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
		err = listDevices(ctx, *socket)
	case "name":
		if len(args) != 2 {
			err = fmt.Errorf("usage: name DEVICE NAME (DEVICE: name, short or IEEE address; NAME \"\" removes it)")
			break
		}
		var dev madhumakkhi.Device
		dev, err = madhumakkhi.NewClient(*socket).Name(ctx, args[0], args[1])
		if err == nil {
			fmt.Printf("%s %s %s\n", dev.Short, dev.IEEE, dev.Name)
		}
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
	state := fs.String("state", "", "state file with our network; if set, the daemon checks that the stick runs it, and starts it after a reset")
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
	d := &madhumakkhi.Daemon{Device: *device, Verbose: *verbose, TimeEpoch: te, StatePath: *state}
	// Starting the network can take up to a minute.
	openCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if err := d.Open(openCtx); err != nil {
		return err
	}
	defer d.Close()

	// Stop serving when the stick goes away, and exit with an error then,
	// so that systemd restarts us.
	serveCtx, stopServing := context.WithCancelCause(ctx)
	defer stopServing(nil)
	errStick := fmt.Errorf("lost the stick")
	go func() {
		select {
		case <-d.Done():
			stopServing(fmt.Errorf("%w: %v", errStick, d.Err()))
		case <-serveCtx.Done():
		}
	}()
	log.Printf("listening on %s", socket)
	if err := d.Serve(serveCtx, socket); err != nil {
		return err
	}
	if cause := context.Cause(serveCtx); errors.Is(cause, errStick) {
		return cause
	}
	return nil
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
		fmt.Printf("network  not managed (no -state)\n")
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

func listDevices(ctx context.Context, socket string) error {
	l, err := madhumakkhi.NewClient(socket).Devices(ctx)
	if err != nil {
		return err
	}
	now := time.Now()
	for i, d := range l {
		if i > 0 {
			fmt.Println()
		}
		name := d.Name
		if name == "" {
			name = "(unnamed)"
		}
		fmt.Printf("%s  %s %s %s  seen %s", name, d.Model, d.Short, d.IEEE, madhumakkhi.Ago(d.LastSeen, now))
		if d.LinkQuality != 0 {
			fmt.Printf(", LQI %d", d.LinkQuality)
		}
		fmt.Println()
		// One line per cluster.
		for j := 0; j < len(d.Values); {
			v := d.Values[j]
			var parts []string
			for ; j < len(d.Values) && d.Values[j].Cluster == v.Cluster && d.Values[j].Endpoint == v.Endpoint; j++ {
				parts = append(parts, d.Values[j].String())
			}
			ep := ""
			if v.Endpoint != 1 {
				ep = fmt.Sprintf(" (endpoint %d)", v.Endpoint)
			}
			fmt.Printf("  %s%s: %s\n", madhumakkhi.ClusterName(v.Cluster), ep, strings.Join(parts, ", "))
		}
	}
	return nil
}

func watch(ctx context.Context, socket string) error {
	// The raw frame in gray, if we write to a terminal (https://no-color.org).
	gray, reset := "", ""
	if fi, err := os.Stdout.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 && os.Getenv("NO_COLOR") == "" {
		gray, reset = "\033[90m", "\033[0m"
	}
	return madhumakkhi.NewClient(socket).Events(ctx, func(e madhumakkhi.Event) {
		name := e.Name
		if name == "" {
			name = "?"
		}
		arrow := "<-"
		if e.Dir == "out" {
			arrow = "->"
		}
		t := e.Time.Format("15:04:05.000")
		raw := fmt.Sprintf("%s %s %s [%s]", e.Type, e.Cmd, name, e.Data)
		if e.Decoded != nil {
			fmt.Printf("%s %s %s\n%s             %s%s\n", t, arrow, e.Decoded, gray, raw, reset)
		} else {
			fmt.Printf("%s %s %s\n", t, arrow, raw)
		}
	})
}
