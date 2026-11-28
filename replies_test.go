package madhumakkhi

import (
	"bytes"
	"context"
	"net"
	"testing"
	"time"

	"github.com/bwesterb/madhumakkhi/znp"
)

// device simulates a device talking to the daemon through a fake stick.
type device struct {
	t    *testing.T
	b    net.Conn
	sent chan []byte
}

func newDevice(t *testing.T) *device {
	a, b := net.Pipe()
	sent := make(chan []byte, 4)
	go fakeStick(t, b, sent)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	d := &Daemon{Device: "fake", TimeEpoch: EpochUnix}
	if err := d.open(ctx, a); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close(); b.Close() })
	return &device{t: t, b: b, sent: sent}
}

// send delivers a ZCL frame from device 0x9d9f endpoint 1 on cluster.
func (dv *device) send(cluster uint16, zclFrame []byte) {
	msg := []byte{0x00, 0x00, byte(cluster), byte(cluster >> 8), 0x9f, 0x9d, 0x01, 0x01, 0x00, 0x5b, 0x00,
		0, 0, 0, 0, 0x01, byte(len(zclFrame))}
	msg = append(msg, zclFrame...)
	msg = append(msg, 0x9f, 0x9d, 0x1d)
	pkt, _ := znp.NewFrame(znp.AREQ, znp.AF, afIncomingMsg, msg).Marshal()
	dv.b.Write(pkt)
}

// reply returns the cluster and ZCL frame of the daemon's answer, or
// fails if there is none (or, with want false, if there is one).
func (dv *device) reply(want bool) (uint16, []byte) {
	select {
	case req := <-dv.sent:
		if !want {
			dv.t.Fatalf("unexpected answer % x", req)
		}
		if req[0] != 0x9f || req[1] != 0x9d || req[2] != 1 || req[3] != 1 {
			dv.t.Fatalf("addressed wrong: % x", req)
		}
		return uint16(req[4]) | uint16(req[5])<<8, req[10:]
	case <-time.After(300 * time.Millisecond):
		if want {
			dv.t.Fatal("no answer")
		}
		return 0, nil
	}
}

func TestDefaultResponseToReport(t *testing.T) {
	dv := newDevice(t)
	// SNZB-02P humidity report asking for a default response (fc 0x08).
	dv.send(0x0405, []byte{0x08, 0x05, 0x0a, 0x00, 0x00, 0x21, 0x34, 0x12})
	cl, z := dv.reply(true)
	// Global, client to server, no default response; seq 5; Default
	// Response to command 0x0a with status success.
	if want := []byte{0x10, 0x05, 0x0b, 0x0a, 0x00}; cl != 0x0405 || !bytes.Equal(z, want) {
		t.Fatalf("cluster 0x%04x % x, want % x", cl, z, want)
	}
	// The same report without wanting a default response (fc 0x18).
	dv.send(0x0405, []byte{0x18, 0x06, 0x0a, 0x00, 0x00, 0x21, 0x34, 0x12})
	dv.reply(false)
	// A default response is never answered.
	dv.send(0x0405, []byte{0x08, 0x07, 0x0b, 0x02, 0x00})
	dv.reply(false)
}

func TestCheckInResponse(t *testing.T) {
	dv := newDevice(t)
	// Poll Control check-in: cluster-specific, server to client.
	dv.send(ClusterPollControl, []byte{0x19, 0x09, 0x00})
	cl, z := dv.reply(true)
	if want := []byte{0x11, 0x09, 0x00, 0x00, 0x00, 0x00}; cl != ClusterPollControl || !bytes.Equal(z, want) {
		t.Fatalf("cluster 0x%04x % x, want % x", cl, z, want)
	}
}

func TestUnsupportedRead(t *testing.T) {
	dv := newDevice(t)
	// Read of Basic model and manufacturer from the coordinator.
	dv.send(0x0000, []byte{0x00, 0x0c, 0x00, 0x05, 0x00, 0x04, 0x00})
	cl, z := dv.reply(true)
	if want := []byte{0x18, 0x0c, 0x01, 0x05, 0x00, 0x86, 0x04, 0x00, 0x86}; cl != 0x0000 || !bytes.Equal(z, want) {
		t.Fatalf("cluster 0x%04x % x, want % x", cl, z, want)
	}
}
