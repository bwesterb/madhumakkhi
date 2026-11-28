package madhumakkhi

import (
	"context"
	"encoding/binary"
	"log"
	"time"

	"github.com/bwesterb/madhumakkhi/zcl"
)

// The Poll Control cluster (ZCL specification 3.16): sleepy devices check
// in with the coordinator periodically, asking whether to stay awake.
const (
	ClusterPollControl = 0x0020
	pollCheckIn        = 0x00 // server to client
	pollCheckInRsp     = 0x00 // client to server
)

// handleIncoming answers what a device sends to our endpoint, as a ZCL
// device must. It runs in its own goroutine.
//
//   - Reads of the Time cluster get the time; reads of anything else get
//     "unsupported attribute" for every attribute.
//   - Poll Control check-ins get a check-in response.
//   - Anything else gets a Default Response, unless the sender disabled
//     it, the message was a broadcast, or it is a Default Response itself.
func (d *Daemon) handleIncoming(m incomingMsg) {
	h, payload, err := zcl.Parse(m.Data)
	if err != nil {
		return // not ZCL, or garbled: nothing to answer
	}
	toServer := !h.ServerToClient
	switch {
	case h.FrameType == zcl.Global && h.Command == zcl.ReadAttributes && toServer:
		d.answerRead(m, h, payload)
		return
	case h.FrameType == zcl.Global && h.Command == zcl.DefaultResponse:
		return
	case h.FrameType == zcl.ClusterSpecific && m.Cluster == ClusterPollControl &&
		h.Command == pollCheckIn && h.ServerToClient && !h.ManufacturerSpecific:
		d.answerCheckIn(m, h)
		return
	}
	if h.DisableDefaultResponse || m.WasBroadcast {
		return
	}
	d.reply(m, zcl.Header{
		FrameType:              zcl.Global,
		ManufacturerSpecific:   h.ManufacturerSpecific,
		ManufacturerCode:       h.ManufacturerCode,
		ServerToClient:         toServer,
		DisableDefaultResponse: true,
		Seq:                    h.Seq,
		Command:                zcl.DefaultResponse,
	}, []byte{h.Command, zcl.StatusSuccess}, "default response")
}

// reply sends a ZCL frame back to where m came from.
func (d *Daemon) reply(m incomingMsg, h zcl.Header, payload []byte, what string) {
	frame := append(h.Append(nil), payload...)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := d.sendData(ctx, m.Src, m.SrcEndpoint, m.DstEndpoint, m.Cluster, frame); err != nil {
		log.Printf("%s to 0x%04x cluster 0x%04x: %v", what, m.Src, m.Cluster, err)
		return
	}
	if d.Verbose {
		log.Printf("%s to 0x%04x cluster 0x%04x seq %d", what, m.Src, m.Cluster, h.Seq)
	}
}

func (d *Daemon) answerRead(m incomingMsg, h zcl.Header, payload []byte) {
	if h.ManufacturerSpecific {
		return // we have no manufacturer-specific attributes
	}
	ids, err := zcl.ParseAttributeIDs(payload)
	if err != nil {
		log.Printf("read from 0x%04x: %v", m.Src, err)
		return
	}
	var body []byte
	if m.Cluster == ClusterTime {
		body, err = timeReadResponse(ids, time.Now(), d.TimeEpoch)
		if err != nil {
			log.Printf("time: %v", err)
			return
		}
		log.Printf("time: answered 0x%04x endpoint %d, attributes %04x", m.Src, m.SrcEndpoint, ids)
	} else {
		recs := make([]zcl.ReadRecord, len(ids))
		for i, id := range ids {
			recs[i] = zcl.ReadRecord{ID: id, Status: zcl.StatusUnsupportedAttribute}
		}
		body, _ = zcl.AppendReadRecords(nil, recs)
		log.Printf("read of cluster 0x%04x attributes %04x from 0x%04x: unsupported", m.Cluster, ids, m.Src)
	}
	d.reply(m, zcl.Header{
		FrameType:              zcl.Global,
		ServerToClient:         true,
		DisableDefaultResponse: true,
		Seq:                    h.Seq,
		Command:                zcl.ReadAttributesResponse,
	}, body, "read response")
}

// answerCheckIn tells a checking-in device to go back to sleep: we never
// have messages queued for it yet.
func (d *Daemon) answerCheckIn(m incomingMsg, h zcl.Header) {
	body := []byte{0}                                // StartFastPolling: false
	body = binary.LittleEndian.AppendUint16(body, 0) // FastPollTimeout
	d.reply(m, zcl.Header{
		FrameType:              zcl.ClusterSpecific,
		DisableDefaultResponse: true,
		Seq:                    h.Seq,
		Command:                pollCheckInRsp,
	}, body, "check-in response")
}
