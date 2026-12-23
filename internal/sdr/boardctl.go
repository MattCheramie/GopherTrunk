package sdr

import "context"

// GPIOPin is one spare output a radio offers and how it is driven. State is
// "Z" (off: high impedance), "0" (driven low) or "1" (driven high).
type GPIOPin struct {
	Pin   int    `json:"pin"`
	State string `json:"state"`
}

// GPIOController is an optional Device extension for a radio with spare
// outputs the host can drive, such as an ESP-SDR board's GPIO pins (used
// for antenna switches). GPIOPins lists them as last set or read, in pin
// order (nil when the radio has none); SetGPIO drives one.
type GPIOController interface {
	GPIOPins() []GPIOPin
	SetGPIO(pin int, state string) error
}

// StatusReporter is an optional Device extension for a radio that can
// describe its own state beyond what the pool knows: its firmware, its
// link, its drop counters. The value is served as JSON
// (GET /api/v1/devices/{serial}/status).
type StatusReporter interface {
	DeviceStatus(ctx context.Context) (any, error)
}

// innerDevice is a Device that wraps another (the input pre-decimator).
type innerDevice interface {
	Inner() Device
}

// Extension finds the optional extension T on d, or on the device a
// wrapper around it carries (a wrapper exposes it with Inner).
func Extension[T any](d Device) (T, bool) {
	for i := 0; d != nil && i < 8; i++ {
		if x, ok := d.(T); ok {
			return x, true
		}
		w, ok := d.(innerDevice)
		if !ok {
			break
		}
		d = w.Inner()
	}
	var zero T
	return zero, false
}
