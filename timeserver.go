package madhumakkhi

import (
	"time"

	"github.com/bwesterb/madhumakkhi/zcl"
)

// The Time cluster (ZCL specification 3.12): devices read it from the
// coordinator to set their clocks.
const ClusterTime = 0x000a

// Time cluster attributes.
const (
	attrTime           = 0x0000 // UTCTime
	attrTimeStatus     = 0x0001 // bitmap8
	attrTimeZone       = 0x0002 // int32, seconds, standard offset from UTC
	attrDstStart       = 0x0003 // uint32 (UTCTime)
	attrDstEnd         = 0x0004 // uint32 (UTCTime), last second of DST
	attrDstShift       = 0x0005 // int32, seconds
	attrStandardTime   = 0x0006 // uint32
	attrLocalTime      = 0x0007 // uint32
	attrLastSetTime    = 0x0008 // UTCTime
	attrValidUntilTime = 0x0009 // UTCTime
)

// zigbeeEpoch is the start of Zigbee's UTCTime: 2000-01-01 00:00:00 UTC.
var zigbeeEpoch = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

// noTime is UTCTime's "invalid" value, used when there is no DST.
const noTime = 0xffffffff

// TimeEpoch says from when a device counts seconds in the Time cluster.
type TimeEpoch int

const (
	// EpochZigbee is the standard: seconds since 2000-01-01 UTC.
	EpochZigbee TimeEpoch = iota
	// EpochUnix is seconds since 1970-01-01 UTC, which Sonoff devices
	// (such as the TRVZB) expect; Zigbee2MQTT's "1970_UTC" time response.
	EpochUnix
)

// dst describes daylight saving time around a moment.
type dst struct {
	stdOffset  int       // seconds east of UTC, without DST
	start, end time.Time // the DST period now or next; zero if none
	shift      int       // seconds added during DST
}

// dstAround finds the current or next DST period of t's location.
func dstAround(t time.Time) dst {
	_, off := t.Zone()
	if t.IsDST() {
		start, end := t.ZoneBounds()
		_, std := end.Zone()
		return dst{stdOffset: std, start: start, end: end, shift: off - std}
	}
	_, next := t.ZoneBounds()
	if next.IsZero() || !next.IsDST() {
		return dst{stdOffset: off}
	}
	_, nextOff := next.Zone()
	_, nextEnd := next.ZoneBounds()
	if nextEnd.IsZero() {
		return dst{stdOffset: off}
	}
	return dst{stdOffset: off, start: next, end: nextEnd, shift: nextOff - off}
}

// timeAttributes returns the Time cluster's attribute values at now, in
// now's location, counting from epoch. The values follow Zigbee2MQTT's
// time service (zigbee-herdsman src/utils/timeService.ts).
func timeAttributes(now time.Time, epoch TimeEpoch) map[uint16]zcl.Value {
	base := zigbeeEpoch
	if epoch == EpochUnix {
		base = time.Unix(0, 0)
	}
	secs := func(t time.Time) uint64 { return uint64(uint32(t.Unix() - base.Unix())) }

	cur := secs(now)
	d := dstAround(now)
	dstStart, dstEnd := uint64(noTime), uint64(noTime)
	if !d.start.IsZero() {
		dstStart = secs(d.start)
		dstEnd = secs(d.end) - 1 // the last second of DST
	}
	standard := uint64(uint32(int64(cur) + int64(d.stdOffset)))
	local := standard
	if !d.start.IsZero() && cur >= dstStart && cur <= dstEnd {
		local = uint64(uint32(int64(standard) + int64(d.shift)))
	}
	return map[uint16]zcl.Value{
		attrTime: {Type: zcl.TypeUTCTime, N: cur},
		// Master clock, master for time zone and DST, superseding.
		attrTimeStatus:     {Type: zcl.TypeBitmap8, N: 0x0d},
		attrTimeZone:       {Type: zcl.TypeInt32, N: uint64(uint32(int32(d.stdOffset)))},
		attrDstStart:       {Type: zcl.TypeUint32, N: dstStart},
		attrDstEnd:         {Type: zcl.TypeUint32, N: dstEnd},
		attrDstShift:       {Type: zcl.TypeInt32, N: uint64(uint32(int32(d.shift)))},
		attrStandardTime:   {Type: zcl.TypeUint32, N: standard},
		attrLocalTime:      {Type: zcl.TypeUint32, N: local},
		attrLastSetTime:    {Type: zcl.TypeUTCTime, N: cur},
		attrValidUntilTime: {Type: zcl.TypeUTCTime, N: cur + 24*60*60},
	}
}

// timeReadResponse builds the Read Attributes Response payload for the
// requested Time attributes.
func timeReadResponse(ids []uint16, now time.Time, epoch TimeEpoch) ([]byte, error) {
	vals := timeAttributes(now, epoch)
	recs := make([]zcl.ReadRecord, 0, len(ids))
	for _, id := range ids {
		v, ok := vals[id]
		if !ok {
			recs = append(recs, zcl.ReadRecord{ID: id, Status: zcl.StatusUnsupportedAttribute})
			continue
		}
		recs = append(recs, zcl.ReadRecord{ID: id, Value: v})
	}
	return zcl.AppendReadRecords(nil, recs)
}
