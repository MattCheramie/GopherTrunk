package demod

import (
	"math"
	"testing"
)

// TestSampledAtKeepsATonesFrequencyAndLevel: a tone resampled to another
// rate is the same tone, at the same level, at the new rate. Both directions
// and a ratio that is not a simple fraction.
func TestSampledAtKeepsATonesFrequencyAndLevel(t *testing.T) {
	const toneHz = 9_000.0
	for _, tc := range []struct{ from, to float64 }{
		{144_000, 150_000}, {144_000, 48_000}, {48_000, 2_400_000}, {144_000, 143_914.5},
	} {
		in := make([]complex64, int(tc.from/4))
		for i := range in {
			s, c := math.Sincos(2 * math.Pi * toneHz * float64(i) / tc.from)
			in[i] = complex(float32(c), float32(s))
		}
		out := SampledAt(in, tc.from, tc.to)
		if want := float64(len(in)) * tc.to / tc.from; math.Abs(float64(len(out))-want) > 30*tc.to/tc.from+2 {
			t.Fatalf("%.0f -> %.1f Hz: %d samples out of %d in, want about %.0f", tc.from, tc.to, len(out), len(in), want)
		}
		// Correlate against the tone at the new rate: 1 for the same tone
		// at the same level.
		var re, im float64
		for i, s := range out {
			sn, cs := math.Sincos(-2 * math.Pi * toneHz * float64(i) / tc.to)
			re += float64(real(s))*cs - float64(imag(s))*sn
			im += float64(real(s))*sn + float64(imag(s))*cs
		}
		if g := math.Hypot(re, im) / float64(len(out)); math.Abs(g-1) > 0.002 {
			t.Errorf("%.0f -> %.1f Hz: a 9 kHz tone comes back at %.4f of its level at 9 kHz, want 1", tc.from, tc.to, g)
		}
	}
}
