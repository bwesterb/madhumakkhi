// Package znp talks to a TI Z-Stack coordinator over its serial "Monitor
// and Test" (MT) interface, as described in TI SWRA198.
package znp

import "fmt"

// Type is the command type in the top three bits of CMD0.
type Type byte

const (
	POLL Type = 0
	SREQ Type = 1 // synchronous request; answered by an SRSP
	AREQ Type = 2 // asynchronous request or notification
	SRSP Type = 3 // synchronous response
)

func (t Type) String() string {
	switch t {
	case POLL:
		return "POLL"
	case SREQ:
		return "SREQ"
	case AREQ:
		return "AREQ"
	case SRSP:
		return "SRSP"
	}
	return fmt.Sprintf("Type(%d)", byte(t))
}

// Subsystems in the bottom five bits of CMD0.
const (
	SYS     byte = 0x01
	MAC     byte = 0x02
	NWK     byte = 0x03
	AF      byte = 0x04
	ZDO     byte = 0x05
	SAPI    byte = 0x06
	UTIL    byte = 0x07
	DEBUG   byte = 0x08
	APP     byte = 0x09
	APP_CNF byte = 0x0f
	GP      byte = 0x15
)

// MaxData is the largest DATA field the MT protocol allows.
const MaxData = 250

const sof = 0xfe

// Frame is one MT command, without the SOF, LEN and FCS of the serial packet.
type Frame struct {
	Cmd0 byte
	Cmd1 byte
	Data []byte
}

// NewFrame builds a frame from its type, subsystem and command ID.
func NewFrame(t Type, subsystem, id byte, data []byte) Frame {
	return Frame{Cmd0: byte(t)<<5 | subsystem&0x1f, Cmd1: id, Data: data}
}

func (f Frame) Type() Type      { return Type(f.Cmd0 >> 5) }
func (f Frame) Subsystem() byte { return f.Cmd0 & 0x1f }
func (f Frame) ID() byte        { return f.Cmd1 }

// Name returns the command's name from the specification, or "" if unknown.
// A synchronous response has the name of its request.
func (f Frame) Name() string {
	c0 := f.Cmd0
	if f.Type() == SRSP {
		c0 = byte(SREQ)<<5 | f.Subsystem()
	}
	return names[[2]byte{c0, f.Cmd1}]
}

func (f Frame) String() string {
	name := f.Name()
	if name == "" {
		name = "?"
	}
	return fmt.Sprintf("%s %02x %02x %s [% x]", f.Type(), f.Cmd0, f.Cmd1, name, f.Data)
}

// Marshal returns the serial packet: SOF, LEN, CMD0, CMD1, DATA and FCS.
func (f Frame) Marshal() ([]byte, error) {
	if len(f.Data) > MaxData {
		return nil, fmt.Errorf("znp: %d data bytes, at most %d allowed", len(f.Data), MaxData)
	}
	buf := make([]byte, 0, len(f.Data)+5)
	buf = append(buf, sof, byte(len(f.Data)), f.Cmd0, f.Cmd1)
	buf = append(buf, f.Data...)
	return append(buf, fcs(buf[1:])), nil
}

// fcs is the XOR of LEN, CMD0, CMD1 and DATA.
func fcs(b []byte) byte {
	var x byte
	for _, c := range b {
		x ^= c
	}
	return x
}

// parser extracts frames from a byte stream, skipping bytes before a SOF
// and resynchronising after a corrupt frame.
type parser struct {
	buf []byte
}

// feed appends b and returns the complete frames in the buffer, and the
// number of bytes that were discarded as garbage or corrupt frames.
func (p *parser) feed(b []byte) (frames []Frame, dropped int) {
	p.buf = append(p.buf, b...)
	for {
		i := 0
		for i < len(p.buf) && p.buf[i] != sof {
			i++
		}
		dropped += i
		p.buf = p.buf[i:]
		if len(p.buf) < 2 {
			break
		}
		n := int(p.buf[1])
		if n > MaxData {
			// Not a real frame start: skip this SOF.
			p.buf = p.buf[1:]
			dropped++
			continue
		}
		if len(p.buf) < n+5 {
			break
		}
		pkt := p.buf[:n+5]
		if fcs(pkt[1:n+4]) != pkt[n+4] {
			p.buf = p.buf[1:]
			dropped++
			continue
		}
		data := make([]byte, n)
		copy(data, pkt[4:n+4])
		frames = append(frames, Frame{Cmd0: pkt[2], Cmd1: pkt[3], Data: data})
		p.buf = p.buf[n+5:]
	}
	// Don't let the buffer's backing array grow without bound.
	if len(p.buf) == 0 {
		p.buf = nil
	}
	return frames, dropped
}
