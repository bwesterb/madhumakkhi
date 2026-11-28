// Package zcl encodes and decodes Zigbee Cluster Library frames: the
// application payload of Zigbee messages (ZCL specification, chapter 2).
package zcl

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// Frame types, in bits 0-1 of the frame control field.
const (
	Global          = 0 // command acts across clusters (read, write, report, ...)
	ClusterSpecific = 1 // command specific to the cluster
)

const (
	fcManufacturerSpecific = 1 << 2
	fcServerToClient       = 1 << 3
	fcDisableDefaultRsp    = 1 << 4
)

// Global commands.
const (
	ReadAttributes          = 0x00
	ReadAttributesResponse  = 0x01
	WriteAttributes         = 0x02
	WriteAttributesResponse = 0x04
	ConfigureReporting      = 0x06
	ConfigureReportingRsp   = 0x07
	ReadReportingConfig     = 0x08
	ReadReportingConfigRsp  = 0x09
	ReportAttributes        = 0x0a
	DefaultResponse         = 0x0b
	DiscoverAttributes      = 0x0c
	DiscoverAttributesRsp   = 0x0d
)

// Status codes.
const (
	StatusSuccess              = 0x00
	StatusFailure              = 0x01
	StatusUnsupportedAttribute = 0x86
)

// Data types (ZCL specification, table 2-10), as far as we use them.
const (
	TypeNoData   = 0x00
	TypeBool     = 0x10
	TypeBitmap8  = 0x18
	TypeBitmap16 = 0x19
	TypeUint8    = 0x20
	TypeUint16   = 0x21
	TypeUint32   = 0x23
	TypeInt8     = 0x28
	TypeInt16    = 0x29
	TypeInt32    = 0x2b
	TypeEnum8    = 0x30
	TypeString   = 0x42
	TypeUTCTime  = 0xe2
)

// Header is the ZCL frame header.
type Header struct {
	FrameType              byte // Global or ClusterSpecific
	ManufacturerSpecific   bool
	ManufacturerCode       uint16 // only if ManufacturerSpecific
	ServerToClient         bool   // direction; false is client to server
	DisableDefaultResponse bool
	Seq                    byte // transaction sequence number
	Command                byte
}

var ErrShort = errors.New("zcl: frame too short")

// Parse splits a ZCL frame into its header and payload.
func Parse(b []byte) (Header, []byte, error) {
	if len(b) < 3 {
		return Header{}, nil, ErrShort
	}
	fc := b[0]
	h := Header{
		FrameType:              fc & 0x03,
		ManufacturerSpecific:   fc&fcManufacturerSpecific != 0,
		ServerToClient:         fc&fcServerToClient != 0,
		DisableDefaultResponse: fc&fcDisableDefaultRsp != 0,
	}
	b = b[1:]
	if h.ManufacturerSpecific {
		if len(b) < 4 {
			return Header{}, nil, ErrShort
		}
		h.ManufacturerCode = binary.LittleEndian.Uint16(b)
		b = b[2:]
	}
	h.Seq, h.Command = b[0], b[1]
	return h, b[2:], nil
}

// Append appends the encoded header to b.
func (h Header) Append(b []byte) []byte {
	fc := h.FrameType & 0x03
	if h.ManufacturerSpecific {
		fc |= fcManufacturerSpecific
	}
	if h.ServerToClient {
		fc |= fcServerToClient
	}
	if h.DisableDefaultResponse {
		fc |= fcDisableDefaultRsp
	}
	b = append(b, fc)
	if h.ManufacturerSpecific {
		b = binary.LittleEndian.AppendUint16(b, h.ManufacturerCode)
	}
	return append(b, h.Seq, h.Command)
}

// ParseAttributeIDs decodes the payload of Read Attributes: a list of
// 16-bit attribute IDs.
func ParseAttributeIDs(p []byte) ([]uint16, error) {
	if len(p)%2 != 0 {
		return nil, fmt.Errorf("zcl: attribute ID list of odd length %d", len(p))
	}
	ids := make([]uint16, len(p)/2)
	for i := range ids {
		ids[i] = binary.LittleEndian.Uint16(p[2*i:])
	}
	return ids, nil
}

// Value is an attribute value with its type, for fixed-size numeric types.
type Value struct {
	Type byte
	N    uint64 // the value; signed types in two's complement
}

// size returns the encoded size of fixed-size types, or 0 if unknown.
func size(t byte) int {
	switch t {
	case TypeBool, TypeBitmap8, TypeUint8, TypeInt8, TypeEnum8:
		return 1
	case TypeBitmap16, TypeUint16, TypeInt16:
		return 2
	case TypeUint32, TypeInt32, TypeUTCTime:
		return 4
	}
	return 0
}

// Append appends the value's encoding (little-endian) to b.
func (v Value) Append(b []byte) ([]byte, error) {
	n := size(v.Type)
	if n == 0 {
		return nil, fmt.Errorf("zcl: can't encode type 0x%02x", v.Type)
	}
	for i := 0; i < n; i++ {
		b = append(b, byte(v.N>>(8*i)))
	}
	return b, nil
}

// ReadRecord is one record of a Read Attributes Response: either a value,
// or a non-success status.
type ReadRecord struct {
	ID     uint16
	Status byte
	Value  Value // only if Status is StatusSuccess
}

// AppendReadRecords encodes the payload of a Read Attributes Response.
func AppendReadRecords(b []byte, recs []ReadRecord) ([]byte, error) {
	for _, r := range recs {
		b = binary.LittleEndian.AppendUint16(b, r.ID)
		b = append(b, r.Status)
		if r.Status != StatusSuccess {
			continue
		}
		b = append(b, r.Value.Type)
		var err error
		if b, err = r.Value.Append(b); err != nil {
			return nil, err
		}
	}
	return b, nil
}
