package znp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// Direction says whether a frame was sent to or received from the stick.
type Direction int

const (
	In  Direction = iota // from the stick
	Out                  // to the stick
)

func (d Direction) String() string {
	if d == In {
		return "in"
	}
	return "out"
}

// Handler is called for every frame sent or received, in order. Calls come
// from the connection's goroutines and must not block.
type Handler func(dir Direction, f Frame)

// DefaultTimeout applies to a request whose context has no deadline.
const DefaultTimeout = 5 * time.Second

// ErrClosed is returned once the connection is closed or its port failed.
var ErrClosed = errors.New("znp: connection closed")

// RPCError is the stick's answer to a request it doesn't support: an SRSP
// in subsystem 0 with ID 0 (SWRA198 section 2.1.2, "RPC error").
type RPCError struct {
	Code       byte
	Cmd0, Cmd1 byte
}

func (e *RPCError) Error() string {
	return fmt.Sprintf("znp: stick rejected %02x %02x (RPC error %d)", e.Cmd0, e.Cmd1, e.Code)
}

// Conn is a connection to a stick. It is safe for concurrent use;
// synchronous requests are sent one at a time, as the protocol requires.
type Conn struct {
	rw      io.ReadWriteCloser
	handler Handler

	reqMu sync.Mutex // held for the duration of a synchronous request
	wmu   sync.Mutex // serialises writes to the port

	mu      sync.Mutex
	waitFor [2]byte    // CMD0/CMD1 of the expected SRSP
	waitCh  chan Frame // nil when no request is outstanding
	closed  bool
	err     error // why the reader stopped

	done chan struct{}
}

// NewConn starts reading frames from rw. handler may be nil.
func NewConn(rw io.ReadWriteCloser, handler Handler) *Conn {
	if handler == nil {
		handler = func(Direction, Frame) {}
	}
	c := &Conn{rw: rw, handler: handler, done: make(chan struct{})}
	go c.readLoop()
	return c
}

// Done is closed when the connection stops; Err then says why.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Err returns the error that stopped the connection, if any.
func (c *Conn) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Close closes the port and stops the reader.
func (c *Conn) Close() error {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	err := c.rw.Close()
	<-c.done
	return err
}

func (c *Conn) readLoop() {
	defer close(c.done)
	var p parser
	buf := make([]byte, 256)
	for {
		n, err := c.rw.Read(buf)
		frames, _ := p.feed(buf[:n])
		for _, f := range frames {
			c.handler(In, f)
			if f.Type() == SRSP {
				c.deliver(f)
			}
		}
		if err != nil {
			c.mu.Lock()
			if c.closed {
				c.err = ErrClosed
			} else {
				c.err = fmt.Errorf("znp: read: %w", err)
			}
			c.mu.Unlock()
			return
		}
	}
}

// deliver hands an SRSP to the outstanding request, if it is the expected
// one or an RPC error.
func (c *Conn) deliver(f Frame) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.waitCh == nil {
		return
	}
	rpcErr := f.Subsystem() == 0 && f.ID() == 0
	if [2]byte{f.Cmd0, f.Cmd1} != c.waitFor && !rpcErr {
		return
	}
	c.waitCh <- f // buffered; at most one delivery per request
	c.waitCh = nil
}

func (c *Conn) write(f Frame) error {
	pkt, err := f.Marshal()
	if err != nil {
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	select {
	case <-c.done:
		return ErrClosed
	default:
	}
	c.handler(Out, f)
	if _, err := c.rw.Write(pkt); err != nil {
		return fmt.Errorf("znp: write: %w", err)
	}
	return nil
}

// Request sends a synchronous request (SREQ) and returns the stick's
// synchronous response (SRSP).
func (c *Conn) Request(ctx context.Context, f Frame) (Frame, error) {
	if f.Type() != SREQ {
		return Frame{}, fmt.Errorf("znp: %s is not a synchronous request", f)
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultTimeout)
		defer cancel()
	}

	c.reqMu.Lock()
	defer c.reqMu.Unlock()

	ch := make(chan Frame, 1)
	c.mu.Lock()
	c.waitFor = [2]byte{byte(SRSP)<<5 | f.Subsystem(), f.ID()}
	c.waitCh = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.waitCh = nil
		c.mu.Unlock()
	}()

	if err := c.write(f); err != nil {
		return Frame{}, err
	}
	select {
	case rsp := <-ch:
		if rsp.Subsystem() == 0 && rsp.ID() == 0 {
			e := &RPCError{Cmd0: f.Cmd0, Cmd1: f.Cmd1}
			if len(rsp.Data) > 0 {
				e.Code = rsp.Data[0]
			}
			return rsp, e
		}
		return rsp, nil
	case <-ctx.Done():
		return Frame{}, fmt.Errorf("znp: %s: no response: %w", f, ctx.Err())
	case <-c.done:
		return Frame{}, ErrClosed
	}
}

// Send sends an asynchronous request (AREQ), which has no response.
func (c *Conn) Send(f Frame) error {
	if f.Type() != AREQ {
		return fmt.Errorf("znp: %s is not an asynchronous request", f)
	}
	return c.write(f)
}
