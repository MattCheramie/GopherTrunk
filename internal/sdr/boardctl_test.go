package sdr

import (
	"context"
	"testing"
)

// gpioDevice is a device with the GPIOController and StatusReporter
// extensions.
type gpioDevice struct {
	*MockDevice
}

func (gpioDevice) GPIOPins() []GPIOPin                       { return []GPIOPin{{Pin: 4, State: "Z"}} }
func (gpioDevice) SetGPIO(int, string) error                 { return nil }
func (gpioDevice) DeviceStatus(context.Context) (any, error) { return "status", nil }

// wrapper wraps a device the way the input pre-decimator does: it embeds
// it, so the method set it shows is sdr.Device's only, and names it with
// Inner.
type wrapper struct {
	Device
}

func (w wrapper) Inner() Device { return w.Device }

// TestExtensionLooksThroughWrappers: a board behind the pre-decimator still
// offers its GPIO outputs and its status.
func TestExtensionLooksThroughWrappers(t *testing.T) {
	dev := gpioDevice{&MockDevice{}}
	var wrapped Device = wrapper{wrapper{dev}}
	if _, ok := wrapped.(GPIOController); ok {
		t.Fatal("the test wrapper shows the extension itself; it proves nothing")
	}
	g, ok := Extension[GPIOController](wrapped)
	if !ok || len(g.GPIOPins()) != 1 {
		t.Fatalf("GPIOController through two wrappers: %v", ok)
	}
	if _, ok := Extension[StatusReporter](wrapped); !ok {
		t.Error("StatusReporter through two wrappers not found")
	}
	if _, ok := Extension[GPIOController](&MockDevice{}); ok {
		t.Error("a device without the extension offered it")
	}
	if _, ok := Extension[GPIOController](nil); ok {
		t.Error("nil offered the extension")
	}
}
