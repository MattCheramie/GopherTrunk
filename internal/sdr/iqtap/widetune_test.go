package iqtap

import (
	"strings"
	"sync/atomic"
	"testing"
)

// wideFakeDevice is fakeDevice with sdr.WideTuner: it tunes above
// 4294.967295 MHz, as a HackRF or an ESP32-C5 does.
type wideFakeDevice struct {
	*fakeDevice
	wide atomic.Uint64
}

func (w *wideFakeDevice) SetCenterFreqHz(hz uint64) error { w.wide.Store(hz); return nil }

// TestBrokerTunesAbove32Bits: a frequency above 4294.967295 MHz reaches a
// device that tunes there and is kept as tuned; CenterHz, which 32-bit
// readers take, says "not known" (0) there, and a 32-bit device is refused
// by its driver's name without its cache moving.
func TestBrokerTunesAbove32Bits(t *testing.T) {
	dev := &wideFakeDevice{fakeDevice: newFakeDevice("wide")}
	b := New(dev, 0, nil)
	if err := b.SetCenterFreqHz(5_805_250_000); err != nil {
		t.Fatal(err)
	}
	if got := dev.wide.Load(); got != 5_805_250_000 {
		t.Fatalf("device tuned to %d", got)
	}
	if b.CenterFreqHz() != 5_805_250_000 || b.CenterHz() != 0 {
		t.Fatalf("CenterFreqHz %d, CenterHz %d; want 5805250000 and 0", b.CenterFreqHz(), b.CenterHz())
	}
	if err := b.SetCenterFreqHz(2_440_000_000); err != nil {
		t.Fatal(err)
	}
	if b.CenterHz() != 2_440_000_000 || b.CenterFreqHz() != 2_440_000_000 {
		t.Fatalf("below 4.29 GHz: CenterHz %d, CenterFreqHz %d", b.CenterHz(), b.CenterFreqHz())
	}

	narrow := New(newFakeDevice("narrow"), 0, nil)
	if err := narrow.SetCenterFreq(460_000_000); err != nil {
		t.Fatal(err)
	}
	err := narrow.SetCenterFreqHz(5_805_250_000)
	if err == nil || !strings.Contains(err.Error(), "fake driver") {
		t.Fatalf("err = %v, want the 32-bit driver named", err)
	}
	if narrow.CenterFreqHz() != 460_000_000 {
		t.Fatalf("a refused tune moved the cache to %d", narrow.CenterFreqHz())
	}
}
