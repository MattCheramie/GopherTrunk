package espsdr

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/MattCheramie/GopherTrunk/internal/sdr"
)

// The burst firmware's spare GPIO outputs (docs/rx-controls.md, "GPIO
// outputs"). GPIO? lists the pins the firmware offers and how each is
// driven; GPIO <pin> <Z|0|1> drives one. Every pin starts at Z when the
// chip boots, a setting survives retuning and the client's leaving, and a
// reboot returns it to Z, so a board that resets when its port opens
// (behind a USB-UART bridge, an ESP32-S2) loses its settings on every open.

// GPIO states as the firmware writes them.
const (
	GPIOOff  = "Z" // high impedance: output and pull resistors off
	GPIOLow  = "0"
	GPIOHigh = "1"
)

// maxGPIOPin bounds a pin number: the firmware's GPIO? reply holds at most
// 64 entries, one per silicon GPIO.
const maxGPIOPin = 63

// ParseGPIO reads a GPIO? reply: "GPIO 0:Z 1:Z 3:0 14:1", or "GPIO" when
// the firmware offers no pin. The pins come back in the order given (the
// firmware sends them by pin number).
func ParseGPIO(line string) ([]sdr.GPIOPin, error) {
	f := strings.Fields(line)
	if len(f) == 0 || f[0] != "GPIO" {
		return nil, fmt.Errorf("espsdr: GPIO? replied %q", line)
	}
	out := make([]sdr.GPIOPin, 0, len(f)-1)
	for _, e := range f[1:] {
		p, s, ok := strings.Cut(e, ":")
		n, err := strconv.Atoi(p)
		if !ok || err != nil || n < 0 || n > maxGPIOPin || !validGPIOState(s) {
			return nil, fmt.Errorf("espsdr: GPIO? replied %q: %q is not a pin and its state", line, e)
		}
		out = append(out, sdr.GPIOPin{Pin: n, State: s})
	}
	return out, nil
}

func validGPIOState(s string) bool { return s == GPIOOff || s == GPIOLow || s == GPIOHigh }

// gpioCommand is the line that drives pin to state, in the one form the
// firmware takes: a decimal pin with no leading zero, an upper-case Z, one
// space between fields.
func gpioCommand(pin int, state string) string {
	return "GPIO " + strconv.Itoa(pin) + " " + state
}

// NormalizeGPIOState reads a state as an operator writes it: Z (or z, off),
// 0 (low) or 1 (high).
func NormalizeGPIOState(s string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "z", "off":
		return GPIOOff, nil
	case "0", "low":
		return GPIOLow, nil
	case "1", "high":
		return GPIOHigh, nil
	}
	return "", fmt.Errorf("GPIO state %q: give Z (off, high impedance), 0 (low) or 1 (high)", s)
}

// ParseGPIOSettings reads GPIO settings as an operator writes them: each
// "<pin>=<state>" (4=1, 14=z), in one comma-separated string or as
// separate items. A pin named twice is an error.
func ParseGPIOSettings(items ...string) ([]sdr.GPIOPin, error) {
	var out []sdr.GPIOPin
	for _, item := range items {
		for _, e := range strings.Split(item, ",") {
			e = strings.TrimSpace(e)
			if e == "" {
				continue
			}
			p, s, ok := strings.Cut(e, "=")
			n, err := strconv.Atoi(strings.TrimSpace(p))
			if !ok || err != nil || n < 0 || n > maxGPIOPin {
				return nil, fmt.Errorf("GPIO setting %q: write it as <pin>=<state>, a GPIO number 0 to %d and Z, 0 or 1 (4=1)", e, maxGPIOPin)
			}
			st, err := NormalizeGPIOState(s)
			if err != nil {
				return nil, fmt.Errorf("GPIO setting %q: %w", e, err)
			}
			if slices.ContainsFunc(out, func(g sdr.GPIOPin) bool { return g.Pin == n }) {
				return nil, fmt.Errorf("GPIO setting %q: pin %d is set twice", e, n)
			}
			out = append(out, sdr.GPIOPin{Pin: n, State: st})
		}
	}
	return out, nil
}

// readGPIOLocked asks the board which pins it offers and how they are
// driven. mu is held and nothing runs on the wire.
func (d *Device) readGPIOLocked() error {
	line, err := d.c.command("GPIO?")
	if err != nil {
		return fmt.Errorf("espsdr: read the GPIO pins: %w", err)
	}
	pins, err := ParseGPIO(line)
	if err != nil {
		return err
	}
	d.gpio = pins
	return nil
}

// setGPIOLocked drives one pin. mu is held and nothing runs on the wire.
func (d *Device) setGPIOLocked(pin int, state string) error {
	i := slices.IndexFunc(d.gpio, func(g sdr.GPIOPin) bool { return g.Pin == pin })
	if i < 0 {
		return fmt.Errorf("espsdr: %s offers no GPIO %d; its spare pins are %s", d.board.Identity.Chip(), pin, gpioPinList(d.gpio))
	}
	cmd := gpioCommand(pin, state)
	line, err := d.c.command(cmd)
	if err != nil {
		var re *ReplyError
		if errors.As(err, &re) && re.Code() == "gpio_io" {
			return fmt.Errorf("espsdr: GPIO %d: the board could not drive the pin: %w", pin, err)
		}
		return fmt.Errorf("espsdr: GPIO %d: %w", pin, err)
	}
	if want := "OK " + cmd; line != want {
		return fmt.Errorf("espsdr: GPIO replied %q, want %q", line, want)
	}
	d.gpio[i].State = state
	return nil
}

// applyGPIOLocked drives the pins spec names, at open. mu is held.
func (d *Device) applyGPIOLocked(want []sdr.GPIOPin) error {
	if len(want) == 0 {
		return nil
	}
	if !d.board.Caps.Has("GPIO") {
		return fmt.Errorf("espsdr: %s firmware has no GPIO outputs (no GPIO capability): update it, or leave gpio unset", d.board.Identity.Chip())
	}
	for _, g := range want {
		if err := d.setGPIOLocked(g.Pin, g.State); err != nil {
			return err
		}
	}
	return nil
}

func gpioPinList(pins []sdr.GPIOPin) string {
	if len(pins) == 0 {
		return "none"
	}
	s := make([]string, len(pins))
	for i, g := range pins {
		s[i] = strconv.Itoa(g.Pin)
	}
	return strings.Join(s, ", ")
}

// GPIOPins implements sdr.GPIOController: the board's spare outputs and
// how each is driven, as last read or set (nil when the firmware has no
// GPIO outputs). It does not ask the board.
func (d *Device) GPIOPins() []sdr.GPIOPin {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.gpio)
}

// SetGPIO implements sdr.GPIOController: it drives one pin to state (Z, 0
// or 1). A continuous stream or the on-chip spectra pause for the command
// (a short gap); a burst in flight finishes first.
func (d *Device) SetGPIO(pin int, state string) error {
	st, err := NormalizeGPIOState(state)
	if err != nil {
		return fmt.Errorf("espsdr: %w", err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.usable(); err != nil {
		return err
	}
	if !d.board.Caps.Has("GPIO") {
		return fmt.Errorf("espsdr: %s firmware has no GPIO outputs", d.board.Identity.Chip())
	}
	if err := d.haltWireLocked(); err != nil {
		return err
	}
	defer d.resumeWireLocked()
	return d.setGPIOLocked(pin, st)
}
