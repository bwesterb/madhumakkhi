package madhumakkhi

import (
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/bwesterb/madhumakkhi/znp"
)

// Event is one frame sent to or received from the stick, as streamed on
// GET /events.
type Event struct {
	Time time.Time `json:"time"`
	Dir  string    `json:"dir"`            // "in" (from the stick) or "out"
	Type string    `json:"type"`           // SREQ, SRSP, AREQ
	Cmd  string    `json:"cmd"`            // CMD0 and CMD1, e.g. "21 02"
	Name string    `json:"name,omitempty"` // from the specification
	Data string    `json:"data"`           // hex, space separated
	// Decoded is the frame decoded, if we understand it.
	Decoded *Message `json:"decoded,omitempty"`
}

func newEvent(dir znp.Direction, f znp.Frame) Event {
	return Event{
		Time:    time.Now(),
		Dir:     dir.String(),
		Type:    f.Type().String(),
		Cmd:     fmt.Sprintf("%02x %02x", f.Cmd0, f.Cmd1),
		Name:    f.Name(),
		Data:    hexString(f.Data),
		Decoded: Decode(dir, f),
	}
}

func hexString(b []byte) string {
	return strings.TrimSpace(fmt.Sprintf("% x", b))
}

// parseHex accepts hex with or without separators: "21 02", "2102", "21:02".
func parseHex(s string) ([]byte, error) {
	s = strings.NewReplacer(" ", "", ":", "", "-", "", "\t", "").Replace(s)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "0x"), "0X")
	return hex.DecodeString(s)
}

// hub fans events out to subscribers. A subscriber that doesn't keep up
// loses events rather than holding up the stick.
type hub struct {
	mu   sync.Mutex
	subs map[chan Event]struct{}
}

const subscriberBuffer = 256

func (h *hub) subscribe() chan Event {
	ch := make(chan Event, subscriberBuffer)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.subs == nil {
		h.subs = make(map[chan Event]struct{})
	}
	h.subs[ch] = struct{}{}
	return ch
}

func (h *hub) unsubscribe(ch chan Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.subs, ch)
}

func (h *hub) publish(e Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- e:
		default:
		}
	}
}
