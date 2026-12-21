package sdr

import (
	"fmt"
	"math"
)

// MaxNarrowTuneHz is the highest frequency Device.SetCenterFreq can carry:
// its argument is uint32 Hz, which ends at 4.294967295 GHz. A receiver that
// tunes higher (a HackRF to 6 GHz, an ESP32-C5 in its 5 GHz band) implements
// WideTuner as well.
const MaxNarrowTuneHz = math.MaxUint32

// WideTuner is an optional Device extension for a receiver that tunes above
// MaxNarrowTuneHz. SetCenterFreqHz takes the frequency as uint64 Hz; for a
// frequency SetCenterFreq can carry it does what SetCenterFreq does. Callers
// tune through TuneHz, which picks the method, rather than type-asserting
// for it themselves.
type WideTuner interface {
	SetCenterFreqHz(hz uint64) error
}

// WideFreqRanger is FreqRanger for a receiver whose range ends above
// MaxNarrowTuneHz. A device that implements it also implements FreqRanger,
// clamped to MaxNarrowTuneHz, for callers that only tune through
// SetCenterFreq.
type WideFreqRanger interface {
	FreqRangeHz() (minHz, maxHz uint64)
}

// TuneHz tunes dev to hz: through WideTuner when dev implements it, else
// through SetCenterFreq, refusing a frequency SetCenterFreq cannot carry
// with an error that says so (instead of letting the conversion wrap it).
func TuneHz(dev Device, hz uint64) error {
	if w, ok := dev.(WideTuner); ok {
		return w.SetCenterFreqHz(hz)
	}
	if hz > MaxNarrowTuneHz {
		return fmt.Errorf("%.6f MHz is above 4294.967295 MHz, the highest frequency the %s driver can be tuned to in GopherTrunk",
			float64(hz)/1e6, driverName(dev))
	}
	return dev.SetCenterFreq(uint32(hz))
}

// TuneRangeHz reports dev's inclusive tuning range in Hz from WideFreqRanger,
// else FreqRanger. ok is false when dev reports neither.
func TuneRangeHz(dev Device) (minHz, maxHz uint64, ok bool) {
	if w, isWide := dev.(WideFreqRanger); isWide {
		lo, hi := w.FreqRangeHz()
		return lo, hi, true
	}
	if r, isRanger := dev.(FreqRanger); isRanger {
		lo, hi := r.FreqRange()
		return uint64(lo), uint64(hi), true
	}
	return 0, 0, false
}

func driverName(dev Device) string {
	if n := dev.Info().Driver; n != "" {
		return n
	}
	return "SDR's"
}

// BurstDevice is a device whose StreamIQ chunks may be separate bursts with
// gaps of unrecorded time between them: an ESP32 board running the ESP-SDR
// burst firmware. Each chunk is one burst of BurstSamples() samples; 0 is a
// device set to stream continuously (an ESP32-S3 at a stream rate). Anything
// that needs continuous IQ (a decoder, a demodulator, a filter that runs
// across chunks) must not take a device delivering bursts; an FFT frame
// inside one burst is fine.
type BurstDevice interface {
	BurstSamples() int
}

// IsBurstDevice reports whether dev delivers bursts with gaps (BurstDevice
// with a burst length), and the burst length.
func IsBurstDevice(dev Device) (samples int, ok bool) {
	b, ok := dev.(BurstDevice)
	if !ok {
		return 0, false
	}
	n := b.BurstSamples()
	return n, n > 0
}
