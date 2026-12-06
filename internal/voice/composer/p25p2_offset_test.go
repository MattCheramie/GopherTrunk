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
