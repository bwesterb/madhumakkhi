package madhumakkhi

import (
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"

	"github.com/bwesterb/madhumakkhi/zcl"
	"github.com/bwesterb/madhumakkhi/znp"
)

// Message is a frame decoded, for the frames we understand. Exactly one
// field is set. Its String method renders it for people; programs use
// the fields. Message is part of the events on GET /events.
type Message struct {
	ZCL        *ZCLMessage `json:"zcl,omitempty"`
	Joined     *Joined     `json:"joined,omitempty"`   // ZDO_TC_DEV_IND
	Announce   *Announce   `json:"announce,omitempty"` // ZDO_END_DEVICE_ANNCE_IND
	Left       *Left       `json:"left,omitempty"`     // ZDO_LEAVE_IND
	State      *byte       `json:"state,omitempty"`    // ZDO_STATE_CHANGE_IND
	Delivery   *Delivery   `json:"delivery,omitempty"` // AF_DATA_CONFIRM
	PermitJoin *byte       `json:"permit_join,omitempty"`
	Reset      *Reset      `json:"reset,omitempty"` // SYS_RESET_IND
	EnergyScan *EnergyScan `json:"energy_scan,omitempty"`
	// The stick's answer (SRSP) to one of our requests, where it is just a
	// status: for AF_DATA_REQUEST, whether it accepted the message for
	// sending (delivery is confirmed later, by AF_DATA_CONFIRM).
	Accepted   *Accepted   `json:"accepted,omitempty"`
	DeviceInfo *DeviceInfo `json:"device_info,omitempty"` // UTIL_GET_DEVICE_INFO response
	Version    *Version    `json:"version,omitempty"`     // SYS_VERSION response

	// Names are the names of the devices in this message, by short
	// address, from our device list (not from the frame).
	Names map[uint16]string `json:"names,omitempty"`
}

// shorts returns the short addresses of devices in the message.
func (m *Message) shorts() []uint16 {
	switch {
	case m.ZCL != nil:
		return []uint16{m.ZCL.Peer}
	case m.Joined != nil:
		return []uint16{m.Joined.Short}
	case m.Announce != nil:
		return []uint16{m.Announce.Short}
	case m.Left != nil:
		return []uint16{m.Left.Short}
	case m.DeviceInfo != nil:
		return m.DeviceInfo.Children
	}
	return nil
}

// dev renders a device: its name if known, else its short address.
func (m *Message) dev(short uint16) string {
	if n, ok := m.Names[short]; ok {
		return n
	}
	return fmt.Sprintf("0x%04x", short)
}

// IEEE is a device's 64-bit address, shown most significant byte first.
type IEEE uint64

func (a IEEE) String() string {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(a))
	parts := make([]string, 8)
	for i, x := range b {
		parts[i] = fmt.Sprintf("%02x", x)
	}
	return strings.Join(parts, ":")
}

func (a IEEE) MarshalText() ([]byte, error) { return []byte(a.String()), nil }

func (a *IEEE) UnmarshalText(t []byte) error {
	parts := strings.Split(string(t), ":")
	if len(parts) != 8 {
		return fmt.Errorf("IEEE address %q: want eight bytes, like 00:12:4b:00:01:02:03:04", t)
	}
	var v uint64
	for _, p := range parts {
		x, err := strconv.ParseUint(p, 16, 8)
		if err != nil || len(p) != 2 {
			return fmt.Errorf("IEEE address %q: %q is not a byte in hex", t, p)
		}
		v = v<<8 | x
	}
	*a = IEEE(v)
	return nil
}

// ZCLMessage is a ZCL frame between us and a device.
type ZCLMessage struct {
	Outgoing    bool       `json:"outgoing,omitempty"` // to the device
	Peer        uint16     `json:"peer"`               // the device's short address
	Endpoint    byte       `json:"endpoint"`           // the device's endpoint
	Cluster     uint16     `json:"cluster"`
	LinkQuality byte       `json:"lqi,omitempty"`      // incoming only
	TransID     byte       `json:"trans_id,omitempty"` // outgoing: AF transaction ID
	Header      zcl.Header `json:"header"`

	Attrs   []zcl.Attr        `json:"attrs,omitempty"`   // report, write
	Read    []zcl.ReadResult  `json:"read,omitempty"`    // read response
	IDs     []uint16          `json:"ids,omitempty"`     // read request
	Written []zcl.WriteResult `json:"written,omitempty"` // write response
	// Default response: the command it answers, and the status.
	ForCommand *byte  `json:"for_command,omitempty"`
	Status     *byte  `json:"status,omitempty"`
	Payload    []byte `json:"payload,omitempty"` // whatever we didn't decode
}

type Joined struct {
	Short  uint16 `json:"short"`
	IEEE   IEEE   `json:"ieee"`
	Parent uint16 `json:"parent"`
}

type Announce struct {
	Short        uint16 `json:"short"`
	IEEE         IEEE   `json:"ieee"`
	Capabilities byte   `json:"capabilities"`
}

type Left struct {
	Short   uint16 `json:"short"`
	IEEE    IEEE   `json:"ieee"`
	Request bool   `json:"request,omitempty"`
	Remove  bool   `json:"remove,omitempty"`
	Rejoin  bool   `json:"rejoin,omitempty"`
}

type Delivery struct {
	Status   byte `json:"status"`
	Endpoint byte `json:"endpoint"`
	TransID  byte `json:"trans_id"`
}

type Reset struct {
	Reason  byte   `json:"reason"`
	Release string `json:"release"`
}

type EnergyScan struct {
	From     uint16 `json:"from"`
	Channels uint32 `json:"channels"`
	Energy   []byte `json:"energy"` // per scanned channel, lowest first
}

type Accepted struct {
	Cmd0   byte `json:"cmd0"` // the response's CMD0 and CMD1
	Cmd1   byte `json:"cmd1"`
	Status byte `json:"status"`
}

type DeviceInfo struct {
	IEEE     IEEE     `json:"ieee"`
	Short    uint16   `json:"short"`
	State    byte     `json:"state"`
	Children []uint16 `json:"children"` // devices that joined through the stick
}

// statusResponses are the SRSPs that consist of a status byte.
var statusResponses = map[[2]byte]bool{
	{0x64, 0x00}: true, // AF_REGISTER
	{0x64, 0x01}: true, // AF_DATA_REQUEST
	{0x65, 0x36}: true, // ZDO_MGMT_PERMIT_JOIN_REQ
	{0x65, 0x37}: true, // ZDO_MGMT_NWK_UPDATE_REQ
	{0x65, 0x3e}: true, // ZDO_MSG_CB_REGISTER
	{0x65, 0x40}: true, // ZDO_STARTUP_FROM_APP
	{0x6f, 0x05}: true, // APP_CNF_BDB_START_COMMISSIONING
	{0x6f, 0x08}: true, // APP_CNF_BDB_SET_CHANNEL
}

// Decode decodes the frames we understand; for others it returns nil.
func Decode(dir znp.Direction, f znp.Frame) *Message {
	d := f.Data
	key := [2]byte{f.Cmd0, f.Cmd1}
	switch {
	case statusResponses[key] && len(d) == 1:
		return &Message{Accepted: &Accepted{Cmd0: f.Cmd0, Cmd1: f.Cmd1, Status: d[0]}}
	case key == [2]byte{0x67, 0x00} && len(d) >= 14 && d[0] == 0: // UTIL_GET_DEVICE_INFO
		n := int(d[13])
		if len(d) < 14+2*n {
			return nil
		}
		di := &DeviceInfo{IEEE: ieee(d[1:]), Short: le16(d[9:]), State: d[12], Children: []uint16{}}
		for i := 0; i < n; i++ {
			di.Children = append(di.Children, le16(d[14+2*i:]))
		}
		return &Message{DeviceInfo: di}
	case key == [2]byte{0x61, 0x02}: // SYS_VERSION
		v, err := parseVersion(d)
		if err != nil {
			return nil
		}
		return &Message{Version: &v}
	case dir == znp.In && key == [2]byte{0x44, 0x81}: // AF_INCOMING_MSG
		m, err := parseIncomingMsg(d)
		if err != nil {
			return nil
		}
		z := &ZCLMessage{Peer: m.Src, Endpoint: m.SrcEndpoint, Cluster: m.Cluster, LinkQuality: m.LinkQuality}
		if !z.decode(m.Data) {
			return nil
		}
		return &Message{ZCL: z}
	case dir == znp.Out && key == [2]byte{0x24, 0x01} && len(d) >= 10: // AF_DATA_REQUEST
		n := int(d[9])
		if len(d) < 10+n {
			return nil
		}
		z := &ZCLMessage{Outgoing: true, Peer: binary.LittleEndian.Uint16(d), Endpoint: d[2],
			Cluster: binary.LittleEndian.Uint16(d[4:]), TransID: d[6]}
		if !z.decode(d[10 : 10+n]) {
			return nil
		}
		return &Message{ZCL: z}
	case key == [2]byte{0x44, 0x80} && len(d) >= 3: // AF_DATA_CONFIRM
		return &Message{Delivery: &Delivery{Status: d[0], Endpoint: d[1], TransID: d[2]}}
	case key == [2]byte{0x45, 0xca} && len(d) >= 12: // ZDO_TC_DEV_IND
		return &Message{Joined: &Joined{Short: le16(d), IEEE: ieee(d[2:]), Parent: le16(d[10:])}}
	case key == [2]byte{0x45, 0xc1} && len(d) >= 13: // ZDO_END_DEVICE_ANNCE_IND
		return &Message{Announce: &Announce{Short: le16(d[2:]), IEEE: ieee(d[4:]), Capabilities: d[12]}}
	case key == [2]byte{0x45, 0xc9} && len(d) >= 13: // ZDO_LEAVE_IND
		return &Message{Left: &Left{Short: le16(d), IEEE: ieee(d[2:]), Request: d[10] != 0, Remove: d[11] != 0, Rejoin: d[12] != 0}}
	case key == [2]byte{0x45, 0xc0} && len(d) >= 1: // ZDO_STATE_CHANGE_IND
		s := d[0]
		return &Message{State: &s}
	case dir == znp.Out && key == [2]byte{0x25, 0x36} && len(d) >= 4: // ZDO_MGMT_PERMIT_JOIN_REQ
		s := d[3]
		return &Message{PermitJoin: &s}
	case key == [2]byte{0x41, 0x80} && len(d) >= 6: // SYS_RESET_IND
		return &Message{Reset: &Reset{Reason: d[0], Release: fmt.Sprintf("%d.%d.%d", d[3], d[4], d[5])}}
	case key == [2]byte{0x45, 0xb8} && len(d) >= 12: // ZDO_MGMT_NWK_UPDATE_NOTIFY
		n := int(d[11])
		if len(d) < 12+n {
			return nil
		}
		return &Message{EnergyScan: &EnergyScan{From: le16(d), Channels: binary.LittleEndian.Uint32(d[3:]),
			Energy: append([]byte(nil), d[12:12+n]...)}}
	}
	return nil
}

func le16(b []byte) uint16 { return binary.LittleEndian.Uint16(b) }
func ieee(b []byte) IEEE   { return IEEE(binary.LittleEndian.Uint64(b)) }

// decode fills in the ZCL part; it returns false if p isn't ZCL.
func (z *ZCLMessage) decode(p []byte) bool {
	h, payload, err := zcl.Parse(p)
	if err != nil {
		return false
	}
	z.Header = h
	if h.FrameType != zcl.Global || h.ManufacturerSpecific {
		z.Payload = payload
		return true
	}
	var perr error
	switch h.Command {
	case zcl.ReportAttributes, zcl.WriteAttributes:
		z.Attrs, perr = zcl.ParseAttrs(payload)
	case zcl.ReadAttributesResponse:
		z.Read, perr = zcl.ParseReadResponse(payload)
	case zcl.ReadAttributes:
		z.IDs, perr = zcl.ParseAttributeIDs(payload)
	case zcl.WriteAttributesResponse:
		z.Written, perr = zcl.ParseWriteResponse(payload)
	case zcl.DefaultResponse:
		if len(payload) >= 2 {
			c, s := payload[0], payload[1]
			z.ForCommand, z.Status = &c, &s
		}
	default:
		z.Payload = payload
	}
	if perr != nil {
		z.Attrs, z.Read, z.IDs, z.Written = nil, nil, nil, nil
		z.Payload = payload
	}
	return true
}

func (m *Message) String() string {
	switch {
	case m.ZCL != nil:
		return m.ZCL.format(m.dev(m.ZCL.Peer))
	case m.Joined != nil:
		return fmt.Sprintf("device joined: %s (%s), parent 0x%04x", m.dev(m.Joined.Short), m.Joined.IEEE, m.Joined.Parent)
	case m.Announce != nil:
		kind := "sleepy"
		if m.Announce.Capabilities&0x08 != 0 {
			kind = "receiver always on"
		}
		return fmt.Sprintf("device announced: %s (%s), %s", m.dev(m.Announce.Short), m.Announce.IEEE, kind)
	case m.Left != nil:
		return fmt.Sprintf("device left: %s (%s)%s", m.dev(m.Left.Short), m.Left.IEEE,
			map[bool]string{true: ", will rejoin"}[m.Left.Rejoin])
	case m.State != nil:
		if s, ok := deviceStates[*m.State]; ok {
			return "stick state: " + s
		}
		return fmt.Sprintf("stick state: 0x%02x", *m.State)
	case m.Delivery != nil:
		if m.Delivery.Status == 0 {
			return fmt.Sprintf("delivered (transaction 0x%02x)", m.Delivery.TransID)
		}
		return fmt.Sprintf("NOT delivered (transaction 0x%02x): %s", m.Delivery.TransID, znpStatusName(m.Delivery.Status))
	case m.PermitJoin != nil:
		switch *m.PermitJoin {
		case 0:
			return "close the network for joining"
		case 0xff:
			return "open the network for joining, indefinitely"
		}
		return fmt.Sprintf("open the network for joining for %d s", *m.PermitJoin)
	case m.Reset != nil:
		return fmt.Sprintf("stick reset (reason %d), Z-Stack %s", m.Reset.Reason, m.Reset.Release)
	case m.Accepted != nil:
		a := m.Accepted
		if a.Cmd0 == 0x64 && a.Cmd1 == 0x01 {
			if a.Status == 0 {
				return "stick accepted the message for sending"
			}
			return "stick REFUSED to send the message: " + znpStatusName(a.Status)
		}
		name := znp.Frame{Cmd0: a.Cmd0, Cmd1: a.Cmd1}.Name()
		switch {
		case a.Status == 0:
			return "stick: " + name + " ok"
		case a.Cmd0 == 0x64 && a.Cmd1 == 0x00 && a.Status == statusDupEntry:
			return "stick: AF_REGISTER ok (endpoint was already registered)"
		case a.Cmd0 == 0x65 && a.Cmd1 == 0x40:
			// ZDO_STARTUP_FROM_APP: 0 restored, 1 new network, 2 left, not started.
			return fmt.Sprintf("stick: %s, state %d", name, a.Status)
		}
		return "stick: " + name + " FAILED: " + znpStatusName(a.Status)
	case m.DeviceInfo != nil:
		di := m.DeviceInfo
		state, ok := deviceStates[di.State]
		if !ok {
			state = fmt.Sprintf("state 0x%02x", di.State)
		}
		ch := make([]string, len(di.Children))
		for i, c := range di.Children {
			ch[i] = m.dev(c)
		}
		return fmt.Sprintf("stick %s, short 0x%04x, %s, %d devices: %s", di.IEEE, di.Short, state, len(ch), strings.Join(ch, " "))
	case m.Version != nil:
		return fmt.Sprintf("stick firmware: Z-Stack %s, build %d", m.Version.Release, m.Version.Build)
	case m.EnergyScan != nil:
		var parts []string
		i := 0
		for ch := 11; ch <= 26 && i < len(m.EnergyScan.Energy); ch++ {
			if m.EnergyScan.Channels&(1<<ch) != 0 {
				parts = append(parts, fmt.Sprintf("%d:%d", ch, m.EnergyScan.Energy[i]))
				i++
			}
		}
		return "energy scan (0-255, higher is noisier): " + strings.Join(parts, " ")
	}
	return "?"
}

func (z *ZCLMessage) String() string { return z.format(fmt.Sprintf("0x%04x", z.Peer)) }

// format renders the message, calling the device peer.
func (z *ZCLMessage) format(peer string) string {
	var b strings.Builder
	if z.Outgoing {
		fmt.Fprintf(&b, "to %s %s: ", peer, clusterName(z.Cluster))
	} else {
		fmt.Fprintf(&b, "from %s %s: ", peer, clusterName(z.Cluster))
	}
	h := z.Header
	switch {
	case h.FrameType != zcl.Global:
		b.WriteString(clusterCommand(z.Cluster, h))
		if len(z.Payload) > 0 {
			fmt.Fprintf(&b, " [% x]", z.Payload)
		}
	case h.ManufacturerSpecific:
		fmt.Fprintf(&b, "%s (manufacturer 0x%04x) [% x]", globalName(h.Command), h.ManufacturerCode, z.Payload)
	default:
		b.WriteString(globalName(h.Command))
		switch {
		case z.Attrs != nil:
			parts := make([]string, len(z.Attrs))
			for i, a := range z.Attrs {
				parts[i] = formatAttr(z.Cluster, a)
			}
			b.WriteString(" " + joinNames(parts))
		case z.Read != nil:
			parts := make([]string, len(z.Read))
			for i, r := range z.Read {
				if r.Status != zcl.StatusSuccess {
					parts[i] = attrName(z.Cluster, r.ID) + ": " + zclStatus(r.Status)
				} else {
					parts[i] = formatAttr(z.Cluster, r.Attr)
				}
			}
			b.WriteString(" " + joinNames(parts))
		case z.IDs != nil:
			parts := make([]string, len(z.IDs))
			for i, id := range z.IDs {
				parts[i] = attrName(z.Cluster, id)
			}
			b.WriteString(" " + joinNames(parts))
		case z.Written != nil:
			parts := make([]string, len(z.Written))
			for i, w := range z.Written {
				if len(z.Written) == 1 && w.ID == 0 {
					parts[i] = zclStatus(w.Status)
				} else {
					parts[i] = attrName(z.Cluster, w.ID) + ": " + zclStatus(w.Status)
				}
			}
			b.WriteString(": " + joinNames(parts))
		case z.ForCommand != nil:
			fmt.Fprintf(&b, " to %s: %s", globalName(*z.ForCommand), zclStatus(*z.Status))
		case len(z.Payload) > 0:
			fmt.Fprintf(&b, " [% x]", z.Payload)
		}
	}
	if !z.Outgoing && !h.DisableDefaultResponse && h.Command != zcl.DefaultResponse {
		b.WriteString(" (wants a default response)")
	}
	if z.LinkQuality != 0 {
		fmt.Fprintf(&b, " (LQI %d)", z.LinkQuality)
	}
	return b.String()
}

func globalName(c byte) string {
	if n, ok := globalCommands[c]; ok {
		return n
	}
	return fmt.Sprintf("global command 0x%02x", c)
}

func clusterCommand(cluster uint16, h zcl.Header) string {
	if cluster == ClusterPollControl && h.Command == 0x00 {
		if h.ServerToClient {
			return "check-in"
		}
		return "check-in response"
	}
	return fmt.Sprintf("command 0x%02x", h.Command)
}
