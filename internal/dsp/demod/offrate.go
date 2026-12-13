package demod

import "math"

// OffRate resamples iq so that its symbols arrive ppm faster than the sample
// clock says they should: what an SDR whose sample clock runs ppm slow hands
// a receiver (negative ppm: a fast clock, symbols arrive slow). It is a test
// fixture, like the modulators in this package: the symbol-rate measurements
// (sync.ClockRate, issue #1438) are pinned against streams it produced.
//
// The interpolation is a four-point cubic, good for a signal sampled at
// several times its bandwidth (the fixtures run at eight or ten samples per
// symbol); it is not a general-purpose resampler.
func OffRate(iq []complex64, ppm float64) []complex64 {
	if len(iq) < 5 {
		return nil
	}
	step := 1 + ppm*1e-6
	out := make([]complex64, int(float64(len(iq)-4)/step))
	cubic := func(a, b, c, d, f float32) float32 {
		return b + 0.5*f*(c-a+f*(2*a-5*b+4*c-d+f*(3*(b-c)+d-a)))
	}
	for k := range out {
		t := float64(k) * step
		i := int(t)
		f := float32(t - float64(i))
		if i < 1 {
			i, f = 1, 0
		}
		p0, p1, p2, p3 := iq[i-1], iq[i], iq[i+1], iq[i+2]
		out[k] = complex(cubic(real(p0), real(p1), real(p2), real(p3), f), cubic(imag(p0), imag(p1), imag(p2), imag(p3), f))
	}
	return out
}

// SampledAt returns the fromHz stream iq as it would have been sampled at
// toHz, by windowed-sinc interpolation (12 lobes each side). It is a test
// fixture: a receiver's handling of a channel rate that is not a whole number
// of samples per symbol (issue #1438) is pinned against streams it produced,
// and it shares nothing with dsp.Resampler, which those receivers run, so a
// rate error in that cannot cancel between the fixture and the receiver.
//
// Nothing is filtered: the signal must sit well inside both Nyquist bands,
// as a channelised stream does at every rate the fixtures use.
func SampledAt(iq []complex64, fromHz, toHz float64) []complex64 {
	const a = 12
	step := fromHz / toHz
	out := make([]complex64, 0, int(float64(len(iq))/step))
	for n := 0; ; n++ {
		t := float64(n) * step
		k0 := int(t)
		if k0+a >= len(iq) {
			return out
		}
		var re, im float64
		for k := max(k0-a+1, 0); k <= k0+a; k++ {
			d := math.Pi * (t - float64(k))
			w := 1.0
			if d != 0 {
				w = math.Sin(d) / d * math.Sin(d/a) / (d / a)
			}
			re += w * float64(real(iq[k]))
			im += w * float64(imag(iq[k]))
		}
		out = append(out, complex(float32(re), float32(im)))
	}
}
