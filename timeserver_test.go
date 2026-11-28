package madhumakkhi

import (
	"testing"
	"time"

	"github.com/bwesterb/madhumakkhi/zcl"
)

func TestTimeAttributesAmsterdam(t *testing.T) {
	ams, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		t.Skip("no tz database:", err)
	}
	// Winter: CET (UTC+1); the next DST runs from 2027-03-28 01:00 UTC to
	// 2027-10-31 01:00 UTC.
	winter := time.Date(2026, 11, 28, 18, 0, 0, 0, time.UTC).In(ams)
	a := timeAttributes(winter, EpochZigbee)
	z := func(tt time.Time) uint64 { return uint64(tt.Unix() - zigbeeEpoch.Unix()) }
	if got, want := a[attrTime].N, z(winter); got != want {
		t.Errorf("time %d, want %d", got, want)
	}
	if got := int32(uint32(a[attrTimeZone].N)); got != 3600 {
		t.Errorf("time zone %d, want 3600", got)
	}
	if got, want := a[attrDstStart].N, z(time.Date(2027, 3, 28, 1, 0, 0, 0, time.UTC)); got != want {
		t.Errorf("DST start %d, want %d", got, want)
	}
	if got, want := a[attrDstEnd].N, z(time.Date(2027, 10, 31, 1, 0, 0, 0, time.UTC))-1; got != want {
		t.Errorf("DST end %d, want %d", got, want)
	}
	if a[attrDstShift].N != 3600 {
		t.Errorf("DST shift %d", a[attrDstShift].N)
	}
	if got, want := a[attrLocalTime].N, a[attrTime].N+3600; got != want {
		t.Errorf("local time %d, want %d (no DST in winter)", got, want)
	}

	// Summer: CEST, local time is UTC+2.
	summer := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC).In(ams)
	a = timeAttributes(summer, EpochZigbee)
	if int32(uint32(a[attrTimeZone].N)) != 3600 || a[attrLocalTime].N != a[attrTime].N+7200 {
		t.Errorf("summer: zone %d, local-utc %d", int32(uint32(a[attrTimeZone].N)), a[attrLocalTime].N-a[attrTime].N)
	}

	// Sonoff counts from 1970.
	a = timeAttributes(winter, EpochUnix)
	if a[attrTime].N != uint64(winter.Unix()) || a[attrLocalTime].N != uint64(winter.Unix()+3600) {
		t.Errorf("unix epoch: time %d, local %d", a[attrTime].N, a[attrLocalTime].N)
	}
}

func TestTimeAttributesNoDST(t *testing.T) {
	a := timeAttributes(time.Date(2026, 11, 28, 18, 0, 0, 0, time.UTC), EpochZigbee)
	if a[attrDstStart].N != noTime || a[attrDstEnd].N != noTime || a[attrDstShift].N != 0 {
		t.Errorf("UTC has DST? start %x end %x shift %d", a[attrDstStart].N, a[attrDstEnd].N, a[attrDstShift].N)
	}
}

func TestTimeReadResponse(t *testing.T) {
	now := time.Unix(1764352800, 0).UTC() // 2025-11-28 18:00 UTC
	p, err := timeReadResponse([]uint16{attrTime, 0x0042}, now, EpochUnix)
	if err != nil {
		t.Fatal(err)
	}
	want := []byte{
		0x00, 0x00, zcl.StatusSuccess, zcl.TypeUTCTime, 0x20, 0xe3, 0x29, 0x69,
		0x42, 0x00, zcl.StatusUnsupportedAttribute,
	}
	if string(p) != string(want) {
		t.Fatalf("got % x, want % x", p, want)
	}
}
