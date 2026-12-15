package composer

import (
	"math"
	"math/rand"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
)

// keyUpIQ models a voice chain started at the grant, before the
// transmitter keys up: leadMs of receiver noise, then iq shifted by offHz
// (a tuner whose clock is off), with the noise snrDB below iq's mean power
// throughout.
func keyUpIQ(iq []complex64, fs float64, leadMs int, offHz, snrDB float64) []complex64 {
	var p float64
	for _, s := range iq {
		p += float64(real(s))*float64(real(s)) + float64(imag(s))*float64(imag(s))
	}
	p /= float64(len(iq))
	sigma := math.Sqrt(p * math.Pow(10, -snrDB/10) / 2)
	rng := rand.New(rand.NewSource(1438))
	lead := int(fs) * leadMs / 1000
	out := make([]complex64, lead+len(iq))
	for i := range out {
		var re, im float64
		if i >= lead {
			n := i - lead
			s, c := math.Sincos(2 * math.Pi * offHz * float64(n) / fs)
			re = float64(real(iq[n]))*c - float64(imag(iq[n]))*s
			im = float64(real(iq[n]))*s + float64(imag(iq[n]))*c
		}
		out[i] = complex(float32(re+sigma*rng.NormFloat64()), float32(im+sigma*rng.NormFloat64()))
	}
	return out
}

// TestComposerP25Phase2DecodesOffsetCarrierAfterKeyUp is the issue #1438
// regression through the production voice chain. The reporter's Airspy Mini
// sat +4.4 ppm off (+3.4 kHz at 770 MHz): the control channel locked, the
// tap was full, and every Phase 2 call recorded nothing (0 of 10), while a
// calibrated SDR on the same antenna recorded them all. The chain starts at
// the grant, before the transmitter keys up, and the receiver measured its
// coarse carrier seed once, on that noise, settling on 0 Hz for good; the
// fine loop pulls in only ±750 Hz. A calibrated SDR stays inside that.
func TestComposerP25Phase2DecodesOffsetCarrierAfterKeyUp(t *testing.T) {
	const superframes = 8
	dibits, want := buildP25P2AirVoiceStream(superframes, [2]int{0, 900_000})
	clean := demod.ModulateHDQPSKSpec(dibits, 8, 8, 0.20)
	min := len(want[0]) - p25p2FramesPerSuperframe
	iq := keyUpIQ(clean, 48_000, 300, 3400, 20)
	got := runP25P2GrantIQ(t, iq, 1, min)
	if n := bestAlignmentMatches(got, want[0]); n < min {
		t.Errorf("key-up 300 ms after the grant, carrier +3.4 kHz: recovered %d of %d frames, want >= %d",
			n, len(want[0]), min)
	}
}

// TestComposerP25Phase2HoldsAOneReferenceClockError pins what the Phase 2
// timing loop has to hold, and why it was left as it is (issue #1438). The
// loop is first order (Gardner, gain 0.005) and slips when the symbol clock
// is too far off, so the question was whether an SDR's clock error can get
// there. An SDR has one reference, so its error reaches the receiver twice,
// as the same ppm in the carrier and in the symbol rate, and the carrier
// gives out first. Measured through this chain on a clean 10.8 s call
// (frames recovered in one run, of 660):
//
//	carrier      0 ppm   13 ppm   26 ppm   35 ppm
//	     0 Hz     658      658      658      658
//	 +2000 Hz     658      658      658      658
//	 +3000 Hz     658      658      658      650
//	 +3400 Hz     658      658      596      199
//	 +4000 Hz     617      241      144       75
//	 +4500 Hz       0
//
// On frequency the loop holds 35 ppm (and 40; it slips at 60). The carrier
// is found cleanly to about 3.4 kHz, although the coarse seed is clamped at
// 6 kHz, and 3.4 kHz is 4.4 ppm at 770 MHz, 7.5 ppm at 450 MHz and 22 ppm at
// 155 MHz. So on every band a one-reference SDR loses the carrier before its
// symbol clock is past the loop, and the two cases here are that bound on
// the bands where it is tightest: 19 ppm at 155 MHz (+2945 Hz) and 7.5 ppm
// at 450 MHz (+3375 Hz), each for long enough (7.2 s) that a loop which did
// not follow would be most of a symbol out by the end.
//
// (An SDR that corrects its tuning and not its sample rate from a ppm
// setting leaves the whole clock error in the symbol timing with the carrier
// on frequency: the first row. The RTL driver corrects both.)
func TestComposerP25Phase2HoldsAOneReferenceClockError(t *testing.T) {
	const superframes = 20
	dibits, want := buildP25P2AirVoiceStream(superframes, [2]int{0, 900_000})
	base := demod.ModulateHDQPSKSpec(dibits, 8, 8, 0.20)
	min := len(want[0]) - p25p2FramesPerSuperframe
	for _, tc := range []struct{ channelHz, clockPPM float64 }{
		{155_000_000, 19},
		{450_000_000, 7.5},
	} {
		offHz := tc.clockPPM * 1e-6 * tc.channelHz
		iq := keyUpIQ(demod.OffRate(base, tc.clockPPM), 48_000, 300, offHz, 20)
		got := runP25P2GrantIQ(t, iq, 1, min)
		n := bestAlignmentMatches(got, want[0])
		t.Logf("one reference %.1f ppm off at %.0f MHz (carrier %+.0f Hz): recovered %d of %d frames in one run",
			tc.clockPPM, tc.channelHz/1e6, offHz, n, len(want[0]))
		if n < min {
			t.Errorf("one reference %.1f ppm off at %.0f MHz (carrier %+.0f Hz, symbols %.1f ppm fast): recovered %d of %d frames in one run, want >= %d",
				tc.clockPPM, tc.channelHz/1e6, offHz, tc.clockPPM, n, len(want[0]), min)
		}
	}
}
