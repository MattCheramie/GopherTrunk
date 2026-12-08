package receiver

import (
	"math"
	"math/bits"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2"
)

// atRate returns the 48 kHz stream iq as it would have been sampled at
// rateHz, by windowed-sinc interpolation worked out here. It shares nothing
// with the dsp.Resampler the receiver uses, so a rate error in that cannot
// cancel between the fixture and the receiver.
func atRate(iq []complex64, rateHz float64) []complex64 {
	const a = 12 // sinc lobes each side
	step := 48_000 / rateHz
	out := make([]complex64, 0, int(float64(len(iq))/step))
	for n := 0; ; n++ {
		t := float64(n) * step
		k0 := int(math.Floor(t))
		if k0+a >= len(iq) {
			return out
		}
		var re, im float64
		for k := max(k0-a+1, 0); k <= k0+a; k++ {
			d := t - float64(k)
			w := 1.0
			if d != 0 {
				// sinc(d) under a Lanczos window.
				w = math.Sin(math.Pi*d) / (math.Pi * d) * math.Sin(math.Pi*d/a) / (math.Pi * d / a)
			}
			re += w * float64(real(iq[k]))
			im += w * float64(imag(iq[k]))
		}
		out = append(out, complex(float32(re), float32(im)))
	}
}

// framedAtRate runs the voice chain's receiver, built for rateHz, over iq
// and reports the S-ISCH sync words in its dibits (at most 4 bit errors),
// the bursts the air framer cut, and the receiver.
func framedAtRate(iq []complex64, rateHz float64) (sisch, bursts int, rx *Receiver) {
	fr := phase2.NewAirFramer()
	var w uint64
	n := 0
	rx = New(Options{
		SampleRateHz: rateHz,
		ClockMode:    ClockGardner,
		GardnerGain:  0.005,
		DibitSink: func(d []uint8, base int) {
			for _, x := range d {
				w = (w<<2 | uint64(x&3)) & (1<<40 - 1)
				if n >= phase2.AirISCHDibits-1 && bits.OnesCount64(w^phase2.SISCHSync) <= 4 {
					sisch++
				}
				n++
			}
			bursts += len(fr.Process(d, base))
		},
	})
	rx.ArmTimingAcquisition()
	for i := 0; i < len(iq); i += 655 {
		rx.Process(iq[i:min(i+655, len(iq))])
	}
	return sisch, bursts, rx
}

// offRates are channel rates the receiver is handed in production that are
// not a whole number of samples per symbol.
var offRates = []struct {
	name   string
	rateHz float64
}{
	// A dedicated voice SDR: the voice front end divides the SDR rate by a
	// whole number, so the channel rate is 48 kHz only when 48 kHz divides it.
	{"2.5 or 10 MS/s voice SDR", 2_500_000.0 / 52},
	{"3 MS/s voice SDR", 3_000_000.0 / 62},
	{"2.048 MS/s voice SDR", 2_048_000.0 / 42},
	{"1 MS/s or 250 kS/s voice SDR", 250_000.0 / 5},
	// A wideband tap whose resampling ratio had to be approximated: 7/57 of
	// a 6.25 MS/s polyphase bin (#550), 594 ppm low.
	{"approximated wideband tap", 390_625.0 * 7 / 57},
	// Just over, and just under, the offset the receiver resamples at. Under
	// it the timing loop takes the exact period instead.
	{"48 kHz + 208 ppm", 48_010},
	{"48 kHz + 104 ppm", 48_005},
}

// TestReceiverDecodesAtAnyChannelRate is the issue #1438 regression on the
// real MMR Phase 2 carrier. The receiver rounded its samples per symbol to a
// whole number and built the timing loop, the timing acquisition and the
// carrier seed's gate on that, so it decoded only a stream at a multiple of
// 6 kHz. The Phase 2 voice chain of a dedicated voice SDR at 2.048, 2.5, 3
// or 10 MS/s hands it 48762, 48077, 48387 or 48077 Hz, and every Phase 2 call
// on such an SDR recorded little or nothing while the control channel (its
// own down-converter resamples to 48 kHz exactly) stayed locked.
func TestReceiverDecodesAtAnyChannelRate(t *testing.T) {
	iq := loadCS16(t, mmrPhase2Fixture)
	refSync, refBursts, ref := framedAtRate(iq, 48_000)
	if refSync < 10 || refBursts < 20 {
		t.Fatalf("fixture gives %d S-ISCH and %d bursts at 48 kHz; the test needs a decodable carrier", refSync, refBursts)
	}
	if ref.DemodRateHz() != 48_000 {
		t.Fatalf("a 48 kHz stream is demodulated at %v Hz; it must not be resampled", ref.DemodRateHz())
	}
	refSeedAt := float64(ref.CarrierSeedAtSample()) / 48_000
	for _, tc := range offRates {
		sync, bursts, rx := framedAtRate(atRate(iq, tc.rateHz), tc.rateHz)
		t.Logf("%-29s %8.1f Hz, demodulated at %7.1f: %d of %d S-ISCH, %d of %d bursts, carrier %.0f Hz",
			tc.name+":", tc.rateHz, rx.DemodRateHz(), sync, refSync, bursts, refBursts, rx.CarrierOffsetHz())
		if sync < refSync-2 || bursts < refBursts-4 {
			t.Errorf("%s: %d of %d S-ISCH and %d of %d bursts, want what 48 kHz gives",
				tc.name, sync, refSync, bursts, refBursts)
		}
		// The carrier is where it was: the rate must not move the reading.
		if _, measured, _ := rx.CarrierSeed(); !measured {
			t.Errorf("%s: the carrier seed found no carrier", tc.name)
		}
		if got := rx.CarrierOffsetHz(); math.Abs(got-43.9) > 50 {
			t.Errorf("%s: CarrierOffsetHz = %.1f, want the fixture's 43.9 ± 50", tc.name, got)
		}
		// CarrierSeedAtSample counts the samples the caller fed, at the
		// caller's rate, whatever rate the receiver demodulates at.
		if at := float64(rx.CarrierSeedAtSample()) / tc.rateHz; math.Abs(at-refSeedAt) > 0.005 {
			t.Errorf("%s: carrier seed decided %.3f s in, want the 48 kHz stream's %.3f s", tc.name, at, refSeedAt)
		}
	}
}

// TestNearRatio: the resampling ratio is exact for a whole-number SDR rate
// divided by a whole number, and within a fraction of a ppm for any offset
// the receiver resamples at.
func TestNearRatio(t *testing.T) {
	for _, tc := range []struct {
		x    float64
		l, m int
	}{
		{48_000 / (3_000_000.0 / 62), 124, 125},
		{48_000 / (2_048_000.0 / 42), 63, 64},
		{48_000 / (2_500_000.0 / 52), 624, 625},
		{48_000 / (10_000_000.0 / 208), 624, 625},
		{48_000 / (250_000.0 / 5), 24, 25},
		{48_000 / (2_000_000.0 / 41), 123, 125},
		{18_000 / 15_000.0, 6, 5},
		{1, 1, 1},
	} {
		if l, m := nearRatio(tc.x, resampleMaxTerm); l != tc.l || m != tc.m {
			t.Errorf("nearRatio(%v) = %d/%d, want %d/%d", tc.x, l, m, tc.l, tc.m)
		}
	}
	// Every offset from the threshold up to 10 %, either way: the ratio is
	// within the limit and leaves under 1 ppm.
	for off := resampleMinOffset; off < 0.1; off *= 1.07 {
		for _, x := range []float64{1 + off, 1 - off} {
			l, m := nearRatio(x, resampleMaxTerm)
			if l < 1 || m < 1 || l > resampleMaxTerm || m > resampleMaxTerm {
				t.Fatalf("nearRatio(%v) = %d/%d, outside 1..%d", x, l, m, resampleMaxTerm)
			}
			if ppm := math.Abs(float64(l)/float64(m)/x-1) * 1e6; ppm > 1 {
				t.Errorf("nearRatio(%v) = %d/%d, %.2f ppm off", x, l, m, ppm)
			}
		}
	}
}
