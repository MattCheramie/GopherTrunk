package espsdr

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/serialport"
)

// Reset says what to do with a board's control lines when its port opens.
// Opening some ports resets the board, and a board left in reset or in the
// ROM downloader by a flasher has to be started; how depends on what is
// behind the port.
type Reset string

const (
	// ResetAuto picks from the port's USB IDs, or its name on macOS.
	ResetAuto Reset = "auto"
	// ResetNone leaves the lines as the system set them when the port
	// opened, and only synchronizes.
	ResetNone Reset = "none"
	// ResetBridge pulses the reset of a board behind a USB-UART bridge
	// (DTR low, RTS high for 100 ms, then both low): bridges wire RTS to
	// the chip's EN pin and DTR to GPIO0.
	ResetBridge Reset = "bridge"
	// ResetS2 starts an ESP32-S2 on its native USB-OTG port, which stays
	// silent while DTR is high: DTR low, then RTS low, which reboots it.
	ResetS2 Reset = "s2"
	// ResetJTAG talks first, and only if the board stays silent resets it
	// through the USB Serial/JTAG peripheral (DTR falling while RTS is
	// high), which leaves the USB connection up.
	ResetJTAG Reset = "jtag"
)

// ParseReset reads a Reset name; "" is ResetAuto.
func ParseReset(s string) (Reset, error) {
	switch r := Reset(strings.ToLower(strings.TrimSpace(s))); r {
	case "":
		return ResetAuto, nil
	case ResetAuto, ResetNone, ResetBridge, ResetS2, ResetJTAG:
		return r, nil
	}
	return "", fmt.Errorf("espsdr: reset %q: want auto, none, bridge, s2 or jtag", s)
}

// resetFor resolves ResetAuto for a port.
func resetFor(r Reset, kind serialport.Kind) Reset {
	if r != ResetAuto && r != "" {
		return r
	}
	switch kind {
	case serialport.KindUARTBridge:
		return ResetBridge
	case serialport.KindUSBOTGCDC:
		return ResetS2
	case serialport.KindUSBSerialJTAG:
		return ResetJTAG
	case serialport.KindNativeUSB:
		// macOS names every Espressif native port cu.usbmodem*, S2 and
		// USB Serial/JTAG alike: talk first, then reset the way that
		// restarts both (see startNative).
		return ResetJTAG
	}
	return ResetNone
}

// DefaultBaud is the firmware's UART rate; 1,000,000 is its fallback for
// bridges that cannot hold 2 Mbaud. A native USB port ignores the rate.
const (
	DefaultBaud  = 2_000_000
	fallbackBaud = 1_000_000
)

// Board is what a board reports about itself when it is connected.
type Board struct {
	Port      string
	PortKind  serialport.Kind
	Reset     Reset
	Identity  Identity
	Caps      Caps
	Transport Transport
	// HasTransport is false for firmware without the UARTBAUD capability,
	// which does not answer TRANSPORT?.
	HasTransport bool
	// RangeLoMHz and RangeHiMHz are the frequencies FREQ accepts (RANGE?).
	RangeLoMHz, RangeHiMHz int
	Limits                 Limits
	Gain                   GainState
	// Version is VERSION?'s record; HasVersion is false for firmware
	// without it.
	Version    Version
	HasVersion bool
	// Baud is the host baud rate the board answered at.
	Baud int
}

// FirmwareCurrent reports whether the firmware is at least MinimumBuild, and
// why not when it is not.
func (b Board) FirmwareCurrent() (bool, string) {
	if !b.HasVersion {
		return false, "the firmware does not report its version (it predates VERSION?)"
	}
	built, ok := b.Version.Built()
	if !ok {
		return false, fmt.Sprintf("the firmware's build time %q cannot be read", b.Version.BuildTimestamp)
	}
	if built.Before(MinimumBuild) {
		return false, fmt.Sprintf("the firmware was built %s, before %s", built.Format(time.DateOnly), MinimumBuild.Format(time.DateOnly))
	}
	return true, ""
}

// timing is how long the connection steps wait; tests shorten it.
type timing struct {
	bridgePulse  time.Duration // EN held low on a bridge board
	s2Restart    time.Duration // ESP32-S2 restart after DTR/RTS fall
	jtagRestart  time.Duration // a chip reset through USB Serial/JTAG
	syncWait     time.Duration // one SYNC attempt
	syncAttempts int
}

var defaultTiming = timing{
	bridgePulse:  100 * time.Millisecond,
	s2Restart:    200 * time.Millisecond,
	jtagRestart:  1500 * time.Millisecond,
	syncWait:     syncTimeout,
	syncAttempts: 3,
}

// openPort opens a serial port; tests replace it with a fake board.
var openPort = func(name string, baud int) (Port, error) {
	return serialport.Open(name, baud)
}

// identifyPort says what is behind a port; tests replace it.
var identifyPort = serialport.Identify

// connect opens the board on name, starts it, synchronizes and reads what
// it reports. It tries baud, then the firmware's other UART rates on a port
// that may be a bridge.
func connect(name string, baud int, reset Reset, tm timing, logf func(string, ...any)) (Port, *client, Board, error) {
	info := identifyPort(name)
	reset = resetFor(reset, info.Kind)
	if baud <= 0 {
		baud = DefaultBaud
	}
	bauds := []int{baud}
	if reset != ResetJTAG && reset != ResetS2 {
		for _, b := range []int{DefaultBaud, fallbackBaud} {
			if b != baud {
				bauds = append(bauds, b)
			}
		}
	}
	var errs []error
	for _, b := range bauds {
		p, err := openPort(name, b)
		if err != nil {
			return nil, nil, Board{}, err
		}
		c := newClient(p)
		if err := start(p, c, reset, tm, logf); err != nil {
			_ = p.Close()
			errs = append(errs, fmt.Errorf("at %d baud: %w", b, err))
			continue
		}
		board, err := negotiate(c)
		if err != nil {
			_ = p.Close()
			return nil, nil, Board{}, err
		}
		board.Port, board.PortKind, board.Reset, board.Baud = name, info.Kind, reset, b
		if board.HasTransport && board.Transport.UART && board.Transport.Baud != b {
			// The bridge lets a mismatched rate through only by luck.
			logf("espsdr: %s: board reports UART at %d baud, host opened %d", name, board.Transport.Baud, b)
		}
		return p, c, board, nil
	}
	return nil, nil, Board{}, fmt.Errorf("espsdr: %s (%s, reset %s): the board did not answer: %w — check that it runs the ESP-SDR burst firmware, that no other program has the port open, and unplug it and plug it back in",
		name, info.Kind, reset, errors.Join(errs...))
}

// start brings the board to the point where it answers SYNC.
func start(p Port, c *client, reset Reset, tm timing, logf func(string, ...any)) error {
	switch reset {
	case ResetBridge:
		// EN low through RTS, GPIO0 high (DTR low): a normal boot.
		if err := setLines(p, false, true); err != nil {
			logf("espsdr: cannot drive DTR/RTS (%v); the board is not reset", err)
		} else {
			time.Sleep(tm.bridgePulse)
			_ = setLines(p, false, false)
		}
	case ResetS2:
		startS2(p, tm, logf)
	}
	var err error
	for attempt := range tm.syncAttempts + boolInt(reset == ResetJTAG) {
		if reset == ResetJTAG && attempt == 1 {
			// A healthy board answers the first SYNC; a silent one is
			// restarted once, the way that works on both of Espressif's
			// native ports (see startNative).
			startNative(p, tm, logf)
		}
		if err = c.sync(nonce(), tm.syncWait); err == nil {
			return nil
		}
		if errors.Is(err, serialport.ErrGone) {
			return err
		}
	}
	return err
}

// startS2 restarts an ESP32-S2 on its USB-OTG port: the firmware stays
// silent while DTR is high, and a falling RTS reboots it (into the ROM
// loader if DTR is still high). DTR goes first.
func startS2(p Port, tm timing, logf func(string, ...any)) {
	if err := p.SetDTR(false); err != nil {
		logf("espsdr: cannot drive DTR (%v)", err)
		return
	}
	_ = p.SetRTS(false)
	time.Sleep(tm.s2Restart)
}

// startNative restarts a board on an Espressif native USB port that did not
// answer. USB Serial/JTAG resets the chip when DTR falls while RTS is high
// (as both are when a port opens); an S2's USB-OTG port reboots when RTS
// falls after DTR. DTR low then RTS low does both.
func startNative(p Port, tm timing, logf func(string, ...any)) {
	if err := p.SetDTR(false); err != nil {
		logf("espsdr: cannot drive DTR (%v); the board is not reset", err)
		return
	}
	_ = p.SetRTS(false)
	time.Sleep(tm.jtagRestart)
	_ = p.DiscardInput()
}

func setLines(p Port, dtr, rts bool) error {
	if err := p.SetDTR(dtr); err != nil {
		return err
	}
	return p.SetRTS(rts)
}

// nonce is a SYNC marker number: random, so an echo left over from an
// earlier attempt or another program is never taken for this one's.
func nonce() uint64 { return rand.Uint64N(1 << 53) }

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// negotiate reads what the board reports and checks it is the stock
// firmware at protocol 6.
func negotiate(c *client) (Board, error) {
	var b Board
	line, err := c.command("INFO")
	if err != nil {
		return b, err
	}
	if b.Identity, err = ParseInfo(line); err != nil {
		return b, err
	}
	if line, err = c.command("CAPS"); err != nil {
		return b, err
	}
	if b.Caps, err = ParseCaps(line); err != nil {
		return b, err
	}
	if b.Caps.Has("UARTBAUD") {
		if line, err = c.command("TRANSPORT?"); err != nil {
			return b, err
		}
		if b.Transport, err = ParseTransport(line); err != nil {
			return b, err
		}
		b.HasTransport = true
	}
	if !b.Caps.Has("RXLIMITS") || !b.Caps.Has("TUNEEXT") {
		return b, fmt.Errorf("espsdr: %s firmware lacks RXLIMITS / TUNEEXT: it predates the protocol this driver speaks; update it with the ESP-SDR browser installer", b.Identity.Chip())
	}
	if line, err = c.command("RANGE?"); err != nil {
		return b, err
	}
	if b.RangeLoMHz, b.RangeHiMHz, err = ParseRange(line); err != nil {
		return b, err
	}
	if line, err = c.command("LIMITS?"); err != nil {
		return b, err
	}
	if b.Limits, err = ParseLimits(line); err != nil {
		return b, err
	}
	if b.Caps.Has("GAIN") {
		if line, err = c.command("GAIN?"); err != nil {
			return b, err
		}
		if b.Gain, err = ParseGain(line); err != nil {
			return b, err
		}
	}
	if b.Caps.Has("VERSION") {
		line, err = c.command("VERSION?")
		var re *ReplyError
		switch {
		case errors.As(err, &re):
			// Treated as firmware too old to report one.
		case err != nil:
			return b, err
		default:
			if b.Version, err = ParseVersion(line); err != nil {
				return b, err
			}
			b.HasVersion = true
		}
	}
	return b, nil
}
