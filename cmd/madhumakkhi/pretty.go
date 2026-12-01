package main

import (
	"os"
	"time"

	"github.com/bwesterb/madhumakkhi"
)

// palette holds the terminal escapes; all empty when not on a terminal
// or with NO_COLOR set (https://no-color.org).
type palette struct {
	bold, dim, gray, red, green, yellow, blue, cyan, magenta, reset string
}

func newPalette() palette {
	fi, err := os.Stdout.Stat()
	if err != nil || fi.Mode()&os.ModeCharDevice == 0 || os.Getenv("NO_COLOR") != "" {
		return palette{}
	}
	return palette{
		bold: "\033[1m", dim: "\033[2m", gray: "\033[90m", red: "\033[31m", green: "\033[32m",
		yellow: "\033[33m", blue: "\033[34m", cyan: "\033[36m", magenta: "\033[35m", reset: "\033[0m",
	}
}

func (p palette) c(color, s string) string {
	if color == "" {
		return s
	}
	return color + s + p.reset
}

// ageColor: green within 15 minutes, yellow within 2 hours, else red.
func (p palette) ageColor(t, now time.Time) string {
	switch d := now.Sub(t); {
	case t.IsZero():
		return p.red
	case d < 15*time.Minute:
		return p.green
	case d < 2*time.Hour:
		return p.yellow
	}
	return p.red
}

func (p palette) lqiColor(lqi byte) string {
	switch {
	case lqi >= 80:
		return p.green
	case lqi >= 40:
		return p.yellow
	}
	return p.red
}

// value renders an attribute value, highlighting what deserves it.
func (p palette) value(v madhumakkhi.Value) string {
	name, val := v.Name(), v.Display()
	color := p.bold
	switch {
	case v.Cluster == 0x0201 && v.ID == 0x0029 && v.N&1 != 0: // running: heating
		return p.c(p.dim, name) + " " + p.c(p.red+p.bold, "🔥 "+val)
	case v.Cluster == 0x0001 && v.ID == 0x0021 && v.N < 40: // battery below 20 %
		color = p.red + p.bold
	}
	return p.c(p.dim, name) + " " + p.c(color, val)
}

// messageMark flags the messages worth noticing; most get none.
func messageMark(m *madhumakkhi.Message) string {
	switch {
	case m.Delivery != nil && m.Delivery.Status != 0:
		return "❌ "
	case m.Accepted != nil && m.Accepted.Status != 0:
		return "⛔ "
	case m.Joined != nil:
		return "🆕 "
	case m.Left != nil:
		return "👋 "
	}
	return ""
}

// messageColor colours failures red.
func (p palette) messageColor(m *madhumakkhi.Message) string {
	switch {
	case m.Delivery != nil && m.Delivery.Status != 0, m.Accepted != nil && m.Accepted.Status != 0:
		return p.red
	}
	return ""
}
