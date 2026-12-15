package airspy

import (
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/sdr/rtlsdr/usb"
)

// The Airspy firmware remembers sample packing while it is powered, so a
// program that left it on would hand this driver 12-bit samples packed three
// bytes to two, which it reads as uint16 words: on an R2 here that streamed
// at +14.5 dBFS with 94 % of samples at the rail, and the wideband engine
// warned of front-end overload. Opening an R2 or Mini must turn packing off,
// as it already does on a HydraSDR.
func TestAirspyOpenTurnsPackingOff(t *testing.T) {
	var mt *usb.MockTransport
	enum := &usb.MockEnumerator{
		Devices: []usb.Descriptor{{Bus: 1, Address: 4, VID: vidAirspy, PID: pidAirspy, Serial: "AS1", Product: "Airspy R2", Path: "mock/1"}},
		OpenFunc: func(usb.Descriptor) (*usb.MockTransport, error) {
			mt = usb.NewMockTransport()
			mt.Script = []usb.CtrlExchange{
				{BRequest: reqReceiverMode, WValue: receiverModeOff},
				{In: true, BRequest: reqGetSamplerates, WValue: 0, WIndex: 0, Reply: u32le(2), N: 4},
				{In: true, BRequest: reqGetSamplerates, WValue: 0, WIndex: 2, Reply: u32le(10_000_000, 2_500_000), N: 8},
				{In: true, BRequest: reqSetPacking, WValue: 0, WIndex: 0, Reply: []byte{1}, N: 1},
			}
			return mt, nil
		},
	}
	dev, err := New(enum).Open(0)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer dev.Close()
	if mt.Err != nil {
		t.Fatalf("transport: %v", mt.Err)
	}
	if mt.Step != len(mt.Script) {
		t.Fatalf("open sent %d of %d scripted requests: packing was not turned off", mt.Step, len(mt.Script))
	}
}
