// Package serialport opens a serial port (a USB CDC-ACM device, a USB-UART
// bridge, a COM port) in raw 8N1 mode with no flow control, and reads and
// writes it with deadlines, as a net.Conn is read and written. It drives the
// DTR and RTS lines, which many boards wire to reset and boot-mode pins.
//
// It is written for the ESP-SDR boards (internal/sdr/espsdr), which talk a
// line protocol over USB Serial/JTAG, USB-OTG CDC or a UART bridge, and it
// needs nothing beyond the operating system: termios on Linux and macOS, the
// comm API on Windows. Other systems get ErrUnsupported from Open.
package serialport

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"time"
)

// ErrUnsupported is returned by Open on a system the package has no serial
// implementation for.
var ErrUnsupported = errors.New("serialport: serial ports are not supported on this system")

// ErrGone is returned by Read and Write once the device has gone away: the
// operating system reported a hang-up or an I/O error (a USB board unplugged
// or reset so that its port re-enumerated).
var ErrGone = errors.New("serialport: device went away")

// pollSlice bounds one wait inside Read and Write, so that Close never waits
// long for an I/O call to notice it, and the descriptor is only closed once
// no call is using it.
const pollSlice = 50 * time.Millisecond

// Port is an open serial port. Read and Write may run in different
// goroutines; each of them, and the setters, is safe to call while the other
// runs. Close may be called from any goroutine and ends a Read or Write in
// progress within pollSlice.
type Port struct {
	name string

	mu     sync.RWMutex // read-locked by I/O, write-locked by Close
	sys    *sysPort
	closed chan struct{}
	once   sync.Once

	dlMu          sync.Mutex
	readDeadline  time.Time
	writeDeadline time.Time
}

// Open opens the serial port name (/dev/ttyACM0, /dev/cu.usbmodem1101,
// COM5) at baud, 8 data bits, no parity, one stop bit, no flow control. It
// takes the port for this process alone where the system allows it (TIOCEXCL
// on Linux and macOS; Windows does not share a COM port anyway). DTR and RTS
// are left as the system sets them when a port opens: both asserted.
func Open(name string, baud int) (*Port, error) {
	if baud <= 0 {
		return nil, fmt.Errorf("serialport: %s: baud rate %d", name, baud)
	}
	s, err := openSys(name, baud)
	if err != nil {
		return nil, fmt.Errorf("serialport: open %s: %w", name, err)
	}
	return &Port{name: name, sys: s, closed: make(chan struct{})}, nil
}

// Name is the port's name as given to Open.
func (p *Port) Name() string { return p.name }

// SetReadDeadline sets when a Read waiting for data gives up with
// os.ErrDeadlineExceeded. The zero time waits for ever.
func (p *Port) SetReadDeadline(t time.Time) error {
	p.dlMu.Lock()
	p.readDeadline = t
	p.dlMu.Unlock()
	return nil
}

// SetWriteDeadline sets when a Write still waiting to hand bytes to the
// device gives up with os.ErrDeadlineExceeded. The zero time waits for ever.
func (p *Port) SetWriteDeadline(t time.Time) error {
	p.dlMu.Lock()
	p.writeDeadline = t
	p.dlMu.Unlock()
	return nil
}

// SetDeadline sets both deadlines.
func (p *Port) SetDeadline(t time.Time) error {
	_ = p.SetReadDeadline(t)
	return p.SetWriteDeadline(t)
}

func (p *Port) deadlines() (read, write time.Time) {
	p.dlMu.Lock()
	defer p.dlMu.Unlock()
	return p.readDeadline, p.writeDeadline
}

func (p *Port) isClosed() bool {
	select {
	case <-p.closed:
		return true
	default:
		return false
	}
}

// waitSlice is how long one wait may last before the deadline and Close are
// looked at again; ok is false once the deadline has passed.
func waitSlice(deadline time.Time) (d time.Duration, ok bool) {
	if deadline.IsZero() {
		return pollSlice, true
	}
	left := time.Until(deadline)
	if left <= 0 {
		return 0, false
	}
	return min(left, pollSlice), true
}

// Read reads what the device has sent, waiting for at least one byte until
// the read deadline. It returns os.ErrDeadlineExceeded when the deadline
// passes with nothing read, os.ErrClosed after Close, and ErrGone when the
// device went away.
func (p *Port) Read(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	for {
		if p.isClosed() {
			return 0, os.ErrClosed
		}
		dl, _ := p.deadlines()
		slice, ok := waitSlice(dl)
		if !ok {
			return 0, os.ErrDeadlineExceeded
		}
		n, err := p.sys.read(b, slice)
		if n > 0 || err != nil {
			return n, err
		}
	}
}

// Write writes all of b, waiting while the device is not taking bytes until
// the write deadline. It returns how much was written with
// os.ErrDeadlineExceeded when the deadline passes first.
func (p *Port) Write(b []byte) (int, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	done := 0
	for done < len(b) {
		if p.isClosed() {
			return done, os.ErrClosed
		}
		_, dl := p.deadlines()
		slice, ok := waitSlice(dl)
		if !ok {
			return done, os.ErrDeadlineExceeded
		}
		n, err := p.sys.write(b[done:], slice)
		done += n
		if err != nil {
			return done, err
		}
	}
	return done, nil
}

// SetBaud changes the port's baud rate. A USB CDC device that is not a UART
// bridge accepts any rate and ignores it.
func (p *Port) SetBaud(baud int) error {
	if baud <= 0 {
		return fmt.Errorf("serialport: %s: baud rate %d", p.name, baud)
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.isClosed() {
		return os.ErrClosed
	}
	return p.sys.setBaud(baud)
}

// SetDTR asserts (true) or clears the DTR line.
func (p *Port) SetDTR(on bool) error { return p.setLines(&on, nil) }

// SetRTS asserts (true) or clears the RTS line.
func (p *Port) SetRTS(on bool) error { return p.setLines(nil, &on) }

func (p *Port) setLines(dtr, rts *bool) error {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.isClosed() {
		return os.ErrClosed
	}
	return p.sys.setLines(dtr, rts)
}

// DiscardInput throws away what the system has received and not yet read.
func (p *Port) DiscardInput() error {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.isClosed() {
		return os.ErrClosed
	}
	return p.sys.discardInput()
}

// Close closes the port. A Read or Write in progress returns os.ErrClosed.
func (p *Port) Close() error {
	var err error
	p.once.Do(func() {
		close(p.closed)
		p.mu.Lock() // waits for I/O calls to leave (each within pollSlice)
		defer p.mu.Unlock()
		err = p.sys.close()
	})
	return err
}

// Info describes a serial port found by List or Identify.
type Info struct {
	// Name is what Open takes: /dev/ttyACM0, /dev/cu.usbmodem1101, COM5.
	Name string
	// VID and PID are the USB vendor and product IDs of the device behind
	// the port, when the system says (USB is false otherwise).
	USB      bool
	VID, PID uint16
	// Kind is what the port is, as far as can be told without talking to
	// it: from the USB IDs where they are known, from the name otherwise.
	Kind Kind
}

// Kind is what sits behind a serial port.
type Kind int

const (
	// KindUnknown: nothing to go by.
	KindUnknown Kind = iota
	// KindUARTBridge is a USB-UART bridge chip (Silicon Labs CP210x, WCH
	// CH34x, FTDI, Prolific) wired to a board's UART. On ESP32 boards it
	// usually drives the reset (EN) and boot (GPIO0) pins from RTS and DTR.
	KindUARTBridge
	// KindUSBSerialJTAG is the Espressif USB Serial/JTAG peripheral
	// (303a:1001) built into the ESP32-C3, -C5, -C6, -C61, -H2, -S3 and -S31.
	KindUSBSerialJTAG
	// KindUSBOTGCDC is an ESP32-S2's native USB-OTG port in CDC mode
	// (303a:0002).
	KindUSBOTGCDC
	// KindNativeUSB is a USB CDC device whose IDs are not known here, which
	// on macOS is every cu.usbmodem port (USB Serial/JTAG or USB-OTG).
	KindNativeUSB
)

func (k Kind) String() string {
	switch k {
	case KindUARTBridge:
		return "USB-UART bridge"
	case KindUSBSerialJTAG:
		return "USB Serial/JTAG"
	case KindUSBOTGCDC:
		return "USB-OTG CDC"
	case KindNativeUSB:
		return "native USB CDC"
	default:
		return "unknown"
	}
}

// Espressif's USB vendor ID, and the product IDs of its two native USB
// serial functions.
const (
	VIDEspressif         = 0x303a
	PIDUSBSerialJTAG     = 0x1001
	PIDUSBOTGCDC         = 0x0002
	vidSiliconLabs       = 0x10c4
	vidWCH               = 0x1a86
	vidFTDI              = 0x0403
	vidProlific          = 0x067b
	vidSiliconLabsLegacy = 0x10c5
)

// KindFromUSB names the port kind for USB IDs.
func KindFromUSB(vid, pid uint16) Kind {
	switch vid {
	case VIDEspressif:
		switch pid {
		case PIDUSBSerialJTAG:
			return KindUSBSerialJTAG
		case PIDUSBOTGCDC:
			return KindUSBOTGCDC
		}
		return KindNativeUSB
	case vidSiliconLabs, vidSiliconLabsLegacy, vidWCH, vidFTDI, vidProlific:
		return KindUARTBridge
	}
	return KindUnknown
}

// Identify says what it can about the port name without opening it.
func Identify(name string) Info {
	return identify(name)
}

// List returns the serial ports that could be a USB board: USB CDC devices
// and USB-UART bridges. It does not open them.
func List() ([]Info, error) {
	return list()
}
