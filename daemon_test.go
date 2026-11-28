package madhumakkhi

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bwesterb/madhumakkhi/znp"
)

// fakeStick answers like our ZBDongle-P with Z-Stack 20250321.
func fakeStick(t *testing.T, conn net.Conn) {
	write := func(cmd0, cmd1 byte, data ...byte) {
		pkt, _ := znp.Frame{Cmd0: cmd0, Cmd1: cmd1, Data: data}.Marshal()
		conn.Write(pkt)
	}
	buf := make([]byte, 256)
	for {
		n, err := conn.Read(buf)
		if err != nil {
			return
		}
		// Requests in these tests arrive one frame per write.
		switch string(buf[2:4]) {
		case "\x21\x01": // SYS_PING
			write(0x61, 0x01, 0x59, 0x06)
		case "\x21\x02": // SYS_VERSION
			write(0x61, 0x02, 0x02, 0x01, 0x02, 0x07, 0x01, 0xd1, 0xfe, 0x34, 0x01, 0x00)
		case "\x41\x00": // SYS_RESET_REQ: no SRSP, a SYS_RESET_IND later
			write(0x41, 0x80, 0x00, 0x02, 0x01, 0x02, 0x07, 0x01)
		default:
			t.Logf("fake stick ignores % x", buf[:n])
		}
	}
}

func TestDaemon(t *testing.T) {
	a, b := net.Pipe()
	go fakeStick(t, b)
	defer b.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	d := &Daemon{Device: "fake"}
	if err := d.open(ctx, a); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if d.version.Build != 20250321 || d.version.Release != "2.7.1" {
		t.Fatalf("version %+v", d.version)
	}

	dir, err := os.MkdirTemp("", "mm") // short path: Unix socket paths are limited
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "sock")
	serveCtx, stopServing := context.WithCancel(ctx)
	served := make(chan error, 1)
	go func() { served <- d.Serve(serveCtx, socket) }()
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	c := NewClient(socket)
	st, err := c.Status(ctx)
	if err != nil || st.Version.Build != 20250321 {
		t.Fatalf("status %+v, %v", st, err)
	}

	// Watch while sending a request and an asynchronous command.
	events := make(chan Event, 16)
	watchCtx, stopWatching := context.WithCancel(ctx)
	go c.Events(watchCtx, func(e Event) { events <- e })
	time.Sleep(50 * time.Millisecond) // let the subscription start

	rsp, err := c.ZNP(ctx, ZNPRequest{Cmd: "2101"})
	if err != nil || rsp.Name != "SYS_PING" || rsp.Data != "59 06" {
		t.Fatalf("znp ping: %+v, %v", rsp, err)
	}
	if _, err := c.ZNP(ctx, ZNPRequest{Cmd: "41 00", Data: "00"}); err != nil {
		t.Fatalf("znp reset: %v", err)
	}
	if _, err := c.ZNP(ctx, ZNPRequest{Cmd: "61 01"}); err == nil || !strings.Contains(err.Error(), "only SREQ") {
		t.Fatalf("sending an SRSP: %v", err)
	}

	var got []string
	for len(got) < 4 {
		select {
		case e := <-events:
			got = append(got, e.Dir+" "+e.Type+" "+e.Name)
		case <-ctx.Done():
			t.Fatalf("events so far: %v", got)
		}
	}
	want := []string{
		"out SREQ SYS_PING", "in SRSP SYS_PING",
		"out AREQ SYS_RESET_REQ", "in AREQ SYS_RESET_IND",
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("events %v, want %v", got, want)
		}
	}
	stopWatching()
	stopServing()
	if err := <-served; err != nil {
		t.Fatal(err)
	}
}

func TestParseHex(t *testing.T) {
	for _, s := range []string{"21 02", "2102", "21:02", "0x2102"} {
		b, err := parseHex(s)
		if err != nil || len(b) != 2 || b[0] != 0x21 || b[1] != 0x02 {
			t.Errorf("%q: % x, %v", s, b, err)
		}
	}
	if b, err := parseHex(""); err != nil || len(b) != 0 {
		t.Errorf("empty: % x, %v", b, err)
	}
}

func TestLogStringRedactsNV(t *testing.T) {
	key := "21 09 62 00 00 10 01 02 03 04 05 06 07 08 09 0a 0b 0c 0d 0e 0f 10"
	b, _ := parseHex(key)
	s := logString(znp.Frame{Cmd0: b[0], Cmd1: b[1], Data: b[2:]})
	if strings.Contains(s, "0f") || !strings.Contains(s, "[62 00]") || !strings.Contains(s, "+18 bytes") {
		t.Fatalf("not redacted: %s", s)
	}
	rsp := logString(znp.Frame{Cmd0: 0x61, Cmd1: 0x08, Data: []byte{0, 16, 0xaa, 0xbb}})
	if strings.Contains(rsp, "aa") {
		t.Fatalf("NV read response not redacted: %s", rsp)
	}
	if s := logString(znp.Frame{Cmd0: 0x21, Cmd1: 0x02}); !strings.Contains(s, "SYS_VERSION") {
		t.Fatalf("other frames changed: %s", s)
	}
}
