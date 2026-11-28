package znp

import (
	"fmt"
	"io"

	"go.bug.st/serial"
)

// OpenPort opens a serial device at 115200 baud, 8N1.
//
// DTR and RTS are both held high, as the kernel sets them on open anyway.
// On sticks with automatic bootloader entry, such as the Sonoff ZBDongle-P,
// that is the "run normally" state: other combinations reset the chip or
// start its bootloader, so they are never touched afterwards.
func OpenPort(path string) (io.ReadWriteCloser, error) {
	p, err := serial.Open(path, &serial.Mode{
		BaudRate:          115200,
		DataBits:          8,
		Parity:            serial.NoParity,
		StopBits:          serial.OneStopBit,
		InitialStatusBits: &serial.ModemOutputBits{DTR: true, RTS: true},
	})
	if err != nil {
		return nil, fmt.Errorf("znp: open %s: %w", path, err)
	}
	if err := p.ResetInputBuffer(); err != nil {
		p.Close()
		return nil, fmt.Errorf("znp: %s: flush: %w", path, err)
	}
	return p, nil
}
