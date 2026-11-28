package zcl

import (
	"encoding/binary"
	"fmt"
)

// More data types (ZCL specification, table 2-10).
const (
	TypeData8       = 0x08
	TypeData16      = 0x09
	TypeData24      = 0x0a
	TypeData32      = 0x0b
	TypeBitmap24    = 0x1a
	TypeBitmap32    = 0x1b
	TypeUint24      = 0x22
	TypeUint48      = 0x25
	TypeInt24       = 0x2a
	TypeEnum16      = 0x31
	TypeOctetString = 0x41
	TypeClusterID   = 0xe8
	TypeAttributeID = 0xe9
	TypeIEEEAddress = 0xf0
)

// Attr is an attribute value read from a frame. Numeric types have N
// (signed types sign-extended, so int64(N) is the value); strings and
// octet strings have B.
type Attr struct {
	ID   uint16 `json:"id"`
	Type byte   `json:"type"`
	N    uint64 `json:"n,omitempty"`
	B    []byte `json:"b,omitempty"`
}

// Signed reports whether t is a signed integer type.
func Signed(t byte) bool { return t >= 0x28 && t <= 0x2f }

// Int returns a numeric value as a signed integer, honouring the type.
func (a Attr) Int() int64 { return int64(a.N) }

func numSize(t byte) int {
	switch t {
	case TypeData8, TypeBool, TypeBitmap8, TypeUint8, TypeInt8, TypeEnum8:
		return 1
	case TypeData16, TypeBitmap16, TypeUint16, TypeInt16, TypeEnum16, TypeClusterID, TypeAttributeID:
		return 2
	case TypeData24, TypeBitmap24, TypeUint24, TypeInt24:
		return 3
	case TypeData32, TypeBitmap32, TypeUint32, TypeInt32, TypeUTCTime:
		return 4
	case TypeUint48:
		return 6
	case TypeIEEEAddress:
		return 8
	}
	return 0
}

// ParseValue decodes one value of type t at the start of b and returns it
// with the number of bytes used.
func ParseValue(t byte, b []byte) (Attr, int, error) {
	a := Attr{Type: t}
	switch t {
	case TypeString, TypeOctetString:
		if len(b) < 1 {
			return a, 0, ErrShort
		}
		n := int(b[0])
		if n == 0xff { // invalid/absent string
			return a, 1, nil
		}
		if len(b) < 1+n {
			return a, 0, ErrShort
		}
		a.B = append([]byte(nil), b[1:1+n]...)
		return a, 1 + n, nil
	}
	n := numSize(t)
	if n == 0 {
		return a, 0, fmt.Errorf("zcl: can't decode type 0x%02x", t)
	}
	if len(b) < n {
		return a, 0, ErrShort
	}
	for i := n - 1; i >= 0; i-- {
		a.N = a.N<<8 | uint64(b[i])
	}
	if Signed(t) && a.N&(1<<(8*n-1)) != 0 {
		a.N |= ^uint64(0) << (8 * n) // sign-extend
	}
	return a, n, nil
}

// ParseAttrs decodes a list of (ID, type, value) records: the payload of
// Report Attributes and of Write Attributes.
func ParseAttrs(p []byte) ([]Attr, error) {
	var out []Attr
	for len(p) > 0 {
		if len(p) < 3 {
			return out, ErrShort
		}
		id, t := binary.LittleEndian.Uint16(p), p[2]
		a, n, err := ParseValue(t, p[3:])
		if err != nil {
			return out, err
		}
		a.ID = id
		out = append(out, a)
		p = p[3+n:]
	}
	return out, nil
}

// ReadResult is one record of a Read Attributes Response.
type ReadResult struct {
	Attr
	Status byte `json:"status,omitempty"`
}

// ParseReadResponse decodes the payload of a Read Attributes Response.
func ParseReadResponse(p []byte) ([]ReadResult, error) {
	var out []ReadResult
	for len(p) > 0 {
		if len(p) < 3 {
			return out, ErrShort
		}
		r := ReadResult{Status: p[2]}
		r.ID = binary.LittleEndian.Uint16(p)
		p = p[3:]
		if r.Status == StatusSuccess {
			if len(p) < 1 {
				return out, ErrShort
			}
			a, n, err := ParseValue(p[0], p[1:])
			if err != nil {
				return out, err
			}
			a.ID = r.ID
			r.Attr = a
			p = p[1+n:]
		}
		out = append(out, r)
	}
	return out, nil
}

// WriteResult is one record of a Write Attributes Response. A response
// with only a success status has a single record without ID.
type WriteResult struct {
	Status byte   `json:"status"`
	ID     uint16 `json:"id,omitempty"`
}

// ParseWriteResponse decodes the payload of a Write Attributes Response.
func ParseWriteResponse(p []byte) ([]WriteResult, error) {
	if len(p) == 1 {
		return []WriteResult{{Status: p[0]}}, nil
	}
	var out []WriteResult
	for len(p) > 0 {
		if len(p) < 3 {
			return out, ErrShort
		}
		out = append(out, WriteResult{Status: p[0], ID: binary.LittleEndian.Uint16(p[1:])})
		p = p[3:]
	}
	return out, nil
}
