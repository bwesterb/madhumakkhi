package znp

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

// fakeStick answers frames written to it, like the real stick would.
type fakeStick struct {
	t      *testing.T
	conn   net.Conn
	answer func(Frame) []Frame
}

func (s *fakeStick) run() {
	var p parser
	buf := make([]byte, 256)
	for {
		n, err := s.conn.Read(buf)
		if err != nil {
			return
		}
		frames, _ := p.feed(buf[:n])
		for _, f := range frames {
			for _, a := range s.answer(f) {
				pkt, _ := a.Marshal()
				if _, err := s.conn.Write(pkt); err != nil {
					return
				}
			}
		}
	}
}

func newTestConn(t *testing.T, answer func(Frame) []Frame, h Handler) *Conn {
	a, b := net.Pipe()
	s := &fakeStick{t: t, conn: b, answer: answer}
	go s.run()
	c := NewConn(a, h)
	t.Cleanup(func() { c.Close(); b.Close() })
	return c
}

func TestRequest(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	h := func(d Direction, f Frame) {
		mu.Lock()
		seen = append(seen, d.String()+" "+f.Name()+" "+f.Type().String())
		mu.Unlock()
	}
	c := newTestConn(t, func(f Frame) []Frame {
		if f.Name() == "SYS_VERSION" {
			// A notification before the response must not confuse matching.
			return []Frame{
				NewFrame(AREQ, ZDO, 0xc0, []byte{0x09}),
				NewFrame(SRSP, SYS, 0x02, []byte{2, 1, 2, 7, 1}),
			}
		}
		return nil
	}, h)

	rsp, err := c.Request(context.Background(), NewFrame(SREQ, SYS, 0x02, nil))
	if err != nil {
		t.Fatal(err)
	}
	if rsp.Name() != "SYS_VERSION" || len(rsp.Data) != 5 {
		t.Fatalf("got %v", rsp)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"out SYS_VERSION SREQ", "in ZDO_STATE_CHANGE_IND AREQ", "in SYS_VERSION SRSP"}
	if len(seen) != len(want) {
		t.Fatalf("handler saw %v", seen)
	}
	for i := range want {
		if seen[i] != want[i] {
			t.Fatalf("handler saw %v, want %v", seen, want)
		}
	}
}

func TestRPCError(t *testing.T) {
	c := newTestConn(t, func(f Frame) []Frame {
		return []Frame{{Cmd0: 0x60, Cmd1: 0x00, Data: []byte{0x02, f.Cmd0, f.Cmd1}}}
	}, nil)
	_, err := c.Request(context.Background(), NewFrame(SREQ, MAC, 0x01, nil))
	var rpc *RPCError
	if !errors.As(err, &rpc) || rpc.Code != 2 {
		t.Fatalf("got %v", err)
	}
}

func TestTimeout(t *testing.T) {
	c := newTestConn(t, func(Frame) []Frame { return nil }, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.Request(ctx, NewFrame(SREQ, SYS, 0x01, nil)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
}

func TestClose(t *testing.T) {
	c := newTestConn(t, func(Frame) []Frame { return nil }, nil)
	go func() {
		time.Sleep(20 * time.Millisecond)
		c.Close()
	}()
	if _, err := c.Request(context.Background(), NewFrame(SREQ, SYS, 0x01, nil)); !errors.Is(err, ErrClosed) {
		t.Fatalf("got %v", err)
	}
	if !errors.Is(c.Err(), ErrClosed) {
		t.Fatalf("Err() = %v", c.Err())
	}
	var _ io.Closer = c
}
