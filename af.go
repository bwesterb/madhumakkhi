package madhumakkhi

import (
	"context"
	"encoding/binary"
	"fmt"
	"log"
	"sync/atomic"
	"time"

	"github.com/bwesterb/madhumakkhi/zcl"
	"github.com/bwesterb/madhumakkhi/znp"
)

// Our application endpoint on the coordinator. Devices send ZCL to it.
const (
	ourEndpoint   = 1
	profileHA     = 0x0104 // Home Automation
	ourDeviceID   = 0x0005 // Configuration Tool, as Zigbee2MQTT registers
	defaultRadius = 30
)

// AF commands (TI SWRA198 section 3.2).
const (
	afRegister     = 0x00
	afDataRequest  = 0x01
	afDataConfirm  = 0x80
	afIncomingMsg  = 0x81
	statusDupEntry = 0xb8 // ZApsDuplicateEntry: endpoint already registered
)

// registerEndpoint registers our endpoint with the stick, listing the
// clusters we serve so that devices looking for them (with a Match
// Descriptor request, which the stick answers) find us. Registration is
// lost when the stick resets.
func (d *Daemon) registerEndpoint(ctx context.Context) error {
	in := []uint16{ClusterTime}
	data := []byte{ourEndpoint}
	data = binary.LittleEndian.AppendUint16(data, profileHA)
	data = binary.LittleEndian.AppendUint16(data, ourDeviceID)
	data = append(data, 0, 0) // device version, latency: none
	data = append(data, byte(len(in)))
	for _, c := range in {
		data = binary.LittleEndian.AppendUint16(data, c)
	}
	data = append(data, 0) // no output clusters
	rsp, err := d.conn.Request(ctx, znp.NewFrame(znp.SREQ, znp.AF, afRegister, data))
	if err != nil {
		return fmt.Errorf("AF_REGISTER: %w", err)
	}
	if len(rsp.Data) < 1 || (rsp.Data[0] != 0 && rsp.Data[0] != statusDupEntry) {
		return fmt.Errorf("AF_REGISTER: status % x", rsp.Data)
	}
	return nil
}

// incomingMsg is AF_INCOMING_MSG: a message from a device to one of our
// endpoints.
type incomingMsg struct {
	Group        uint16
	Cluster      uint16
	Src          uint16 // short network address of the sender
	SrcEndpoint  byte
	DstEndpoint  byte
	WasBroadcast bool
	LinkQuality  byte
	Seq          byte // APS transaction sequence number
	Data         []byte
}

func parseIncomingMsg(b []byte) (incomingMsg, error) {
	// GroupId(2) ClusterId(2) SrcAddr(2) SrcEndpoint DstEndpoint
	// WasBroadcast LinkQuality SecurityUse Timestamp(4) TransSeqNumber Len
	// Data; Z-Stack 3 appends MacSrcAddr(2) and MsgResultRadius.
	const hdr = 17
	if len(b) < hdr {
		return incomingMsg{}, fmt.Errorf("AF_INCOMING_MSG: %d bytes", len(b))
	}
	n := int(b[16])
	if len(b) < hdr+n {
		return incomingMsg{}, fmt.Errorf("AF_INCOMING_MSG: %d data bytes announced, %d present", n, len(b)-hdr)
	}
	return incomingMsg{
		Group:        binary.LittleEndian.Uint16(b[0:]),
		Cluster:      binary.LittleEndian.Uint16(b[2:]),
		Src:          binary.LittleEndian.Uint16(b[4:]),
		SrcEndpoint:  b[6],
		DstEndpoint:  b[7],
		WasBroadcast: b[8] != 0,
		LinkQuality:  b[9],
		Seq:          b[15],
		Data:         b[hdr : hdr+n],
	}, nil
}

var afTransID atomic.Uint32

// sendData sends a message to a device's endpoint with AF_DATA_REQUEST.
// It returns when the stick has accepted it; delivery is confirmed later
// by AF_DATA_CONFIRM.
func (d *Daemon) sendData(ctx context.Context, dst uint16, dstEP, srcEP byte, cluster uint16, payload []byte) error {
	data := binary.LittleEndian.AppendUint16(nil, dst)
	data = append(data, dstEP, srcEP)
	data = binary.LittleEndian.AppendUint16(data, cluster)
	data = append(data, byte(afTransID.Add(1)), 0, defaultRadius, byte(len(payload)))
	data = append(data, payload...)
	rsp, err := d.conn.Request(ctx, znp.NewFrame(znp.SREQ, znp.AF, afDataRequest, data))
	if err != nil {
		return fmt.Errorf("AF_DATA_REQUEST: %w", err)
	}
	if len(rsp.Data) < 1 || rsp.Data[0] != 0 {
		return fmt.Errorf("AF_DATA_REQUEST: status % x", rsp.Data)
	}
	return nil
}

// handleIncoming answers what a device asks the coordinator. It runs in
// its own goroutine.
func (d *Daemon) handleIncoming(m incomingMsg) {
	h, payload, err := zcl.Parse(m.Data)
	if err != nil {
		return // not ZCL, or garbled: nothing to answer
	}
	if m.Cluster == ClusterTime && h.FrameType == zcl.Global &&
		h.Command == zcl.ReadAttributes && !h.ServerToClient && !h.ManufacturerSpecific {
		d.answerTimeRead(m, h, payload)
	}
}

func (d *Daemon) answerTimeRead(m incomingMsg, h zcl.Header, payload []byte) {
	ids, err := zcl.ParseAttributeIDs(payload)
	if err != nil {
		log.Printf("time: from 0x%04x: %v", m.Src, err)
		return
	}
	body, err := timeReadResponse(ids, time.Now(), d.TimeEpoch)
	if err != nil {
		log.Printf("time: %v", err)
		return
	}
	rsp := zcl.Header{
		FrameType:              zcl.Global,
		ServerToClient:         true,
		DisableDefaultResponse: true,
		Seq:                    h.Seq,
		Command:                zcl.ReadAttributesResponse,
	}.Append(nil)
	rsp = append(rsp, body...)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := d.sendData(ctx, m.Src, m.SrcEndpoint, m.DstEndpoint, ClusterTime, rsp); err != nil {
		log.Printf("time: answering 0x%04x: %v", m.Src, err)
		return
	}
	log.Printf("time: answered 0x%04x endpoint %d, attributes %04x", m.Src, m.SrcEndpoint, ids)
}
