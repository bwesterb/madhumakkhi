package madhumakkhi

import (
	"fmt"

	"github.com/bwesterb/madhumakkhi/znp"
)

// logString formats a frame for the log. The stick's non-volatile memory
// holds the network key and link keys, so the values of NV reads and writes
// are left out: logs end up in places (logcheck mails, backups) that
// shouldn't see keys. GET /events still shows everything.
func logString(f znp.Frame) string {
	if f.Subsystem() != znp.SYS {
		return f.String()
	}
	t := f.Type()
	switch f.ID() {
	case 0x07, 0x09, 0x1d, 0x34, 0x35: // NV item init, writes
		if t == znp.SREQ {
			return redacted(f, 2)
		}
	case 0x08, 0x1c, 0x33: // NV reads
		if t == znp.SRSP {
			return redacted(f, 0)
		}
	}
	return f.String()
}

// redacted shows the first keep bytes (the NV item ID) and the length.
func redacted(f znp.Frame, keep int) string {
	keep = min(keep, len(f.Data))
	g := f
	g.Data = f.Data[:keep]
	return fmt.Sprintf("%s (+%d bytes not logged)", g, len(f.Data)-keep)
}
