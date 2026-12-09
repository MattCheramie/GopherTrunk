package demod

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
