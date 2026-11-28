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

// fakeStick answers like our ZBDongle-P with Z-Stack 20250321. Data
// requests (AF_DATA_REQUEST) go to sent, if not nil.
func fakeStick(t *testing.T, conn net.Conn, sent chan<- []byte) {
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
		case "\x24\x00": // AF_REGISTER
			write(0x64, 0x00, 0x00)
		case "\x24\x01": // AF_DATA_REQUEST
			write(0x64, 0x01, 0x00)
			if sent != nil {
				select {
				case sent <- append([]byte(nil), buf[4:n-1]...):
				default:
				}
			}
		case "\x41\x00": // SYS_RESET_REQ: no SRSP, a SYS_RESET_IND later
			write(0x41, 0x80, 0x00, 0x02, 0x01, 0x02, 0x07, 0x01)
		default:
			t.Logf("fake stick ignores % x", buf[:n])
		}
	}
}

func TestDaemon(t *testing.T) {
	a, b := net.Pipe()
	go fakeStick(t, b, nil)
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

func TestAnswersTimeRead(t *testing.T) {
	a, b := net.Pipe()
	sent := make(chan []byte, 1)
	go fakeStick(t, b, sent)
	defer b.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	d := &Daemon{Device: "fake", TimeEpoch: EpochUnix}
	if err := d.open(ctx, a); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	// A knob (0x1234, endpoint 1) reads Time and LocalTime from our
	// endpoint 1, with ZCL sequence number 0x2a.
	zclRead := []byte{0x00, 0x2a, 0x00, 0x00, 0x00, 0x07, 0x00}
	msg := []byte{0x00, 0x00, 0x0a, 0x00, 0x34, 0x12, 0x01, 0x01, 0x00, 0xa0, 0x00,
		0, 0, 0, 0, 0x05, byte(len(zclRead))}
	msg = append(msg, zclRead...)
	msg = append(msg, 0x34, 0x12, 0x1e) // Z-Stack 3: MAC source, radius
	pkt, _ := znp.NewFrame(znp.AREQ, znp.AF, afIncomingMsg, msg).Marshal()
	before := time.Now().Unix()
	b.Write(pkt)

	var req []byte
	select {
	case req = <-sent:
	case <-ctx.Done():
		t.Fatal("no answer")
	}
	// DstAddr DstEndpoint SrcEndpoint ClusterId TransId Options Radius Len
	if req[0] != 0x34 || req[1] != 0x12 || req[2] != 1 || req[3] != 1 || req[4] != 0x0a || req[5] != 0 {
		t.Fatalf("addressed wrong: % x", req)
	}
	z := req[10:]
	if int(req[9]) != len(z) {
		t.Fatalf("length %d, data % x", req[9], z)
	}
	// Read Attributes Response, server to client, no default response, same seq.
	if z[0] != 0x18 || z[1] != 0x2a || z[2] != 0x01 {
		t.Fatalf("ZCL header % x", z[:3])
	}
	if z[3] != 0 || z[4] != 0 || z[5] != 0 || z[6] != 0xe2 {
		t.Fatalf("Time record % x", z[3:7])
	}
	got := int64(uint32(z[7]) | uint32(z[8])<<8 | uint32(z[9])<<16 | uint32(z[10])<<24)
	if got < before || got > time.Now().Unix() {
		t.Fatalf("time %d, now %d", got, before)
	}
	if z[11] != 0x07 || z[12] != 0 || z[13] != 0 || z[14] != 0x23 || len(z) != 19 {
		t.Fatalf("LocalTime record % x", z[11:])
	}
}
