package receiver

import (
	"fmt"
	"math"
	"math/rand"
	"testing"
)

// keyUpStream is what a voice chain is handed: the channel's noise from the
// grant until the transmitter keys up, then an LSM transmission. The noise is
// white, noiseAmp per rail; the transmission is nSym random dibits at sigAmp.
// It returns the IQ and the dibits modulated.
func keyUpStream(t *testing.T, noiseSamples int, noiseAmp, sigAmp float64, nSym int, seed int64) ([]complex64, []uint8) {
	t.Helper()
	const sps = 10
	rnd := rand.New(rand.NewSource(seed))
	iq := make([]complex64, 0, noiseSamples+nSym*sps+200)
	for i := 0; i < noiseSamples; i++ {
		iq = append(iq, complex(float32(rnd.NormFloat64()*noiseAmp), float32(rnd.NormFloat64()*noiseAmp)))
	}
	in := make([]uint8, nSym)
	for i := range in {
		in[i] = uint8(rnd.Intn(4))
	}
	for _, s := range dibitsToLSMIQ(t, in, sps, PulseSpanSymbols, RolloffAlpha) {
		// The channel's noise does not stop when the transmitter keys up.
		iq = append(iq, complex(
			real(s)*float32(sigAmp)+float32(rnd.NormFloat64()*noiseAmp),
			imag(s)*float32(sigAmp)+float32(rnd.NormFloat64()*noiseAmp)))
	}
	return iq, in
}

// tailMatch slides the modulated dibits over the tail of the recovered stream
// and reports the best share of the last `tail` modulated dibits recovered.
func tailMatch(in, got []uint8, tail int) float64 {
	if len(in) < tail || len(got) < tail {
		return 0
	}
	want := in[len(in)-tail:]
	best := 0
	// The recovered stream ends a filter delay short of the modulated one, so
	// the tail of `in` sits within a few tens of dibits of the end of `got`.
	for back := 0; back < 64; back++ {
		end := len(got) - back
		if end-tail < 0 {
			break
		}
		for cut := 0; cut < 64 && cut < tail; cut++ {
			// Compare want[:tail-cut] against the got window that ends `back`
			// dibits before the end: the last `cut` modulated dibits never
			// left the receiver's filters.
			n := tail - cut
			w := got[end-n : end]
			m := 0
			for i := 0; i < n; i++ {
				if w[i] == want[i] {
					m++
				}
			}
			if m > best {
				best = m
			}
		}
	}
	return float64(best) / float64(tail)
}

func nonFinite(s complex64) bool {
	re, im := float64(real(s)), float64(imag(s))
	return math.IsNaN(re) || math.IsInf(re, 0) || math.IsNaN(im) || math.IsInf(im, 0)
}

// TestCQPSKDecodesTransmissionThatKeysUpOnNoise is the regression for the
// receiver side of issue #1492. A voice chain starts at the grant, before the
// transmitter keys up, so the CQPSK path's AGC first settles on the channel's
// noise. The key-up is then a level step of tens of dB, the CMA update of the
// blind equalizer is cubic in the amplitude, and its taps overflowed to NaN
// within a few symbols. A NaN tap stays NaN, and so did the carrier loop's
// integrators after the first NaN symbol: the receiver put out NaN symbols for
// the rest of the call (0 dibits recovered, and the +Inf per-call EVM that
// broke the History page). The equalizer now re-seeds itself when it diverges.
func TestCQPSKDecodesTransmissionThatKeysUpOnNoise(t *testing.T) {
	for _, tc := range []struct {
		noiseAmp, sigAmp float64
	}{
		{1e-3, 0.3},  // 50 dB over the noise: a strong site
		{1e-2, 0.3},  // 30 dB
		{3e-2, 0.3},  // 20 dB
		{1e-4, 0.05}, // a quiet tuner, low gain
	} {
		for _, chunk := range []int{200, 4096} {
			name := fmt.Sprintf("noise_%g_signal_%g_chunk_%d", tc.noiseAmp, tc.sigAmp, chunk)
			t.Run(name, func(t *testing.T) {
				const nSym = 4800 // one second
				iq, in := keyUpStream(t, 48000, tc.noiseAmp, tc.sigAmp, nSym, 1492)

				var got []uint8
				var syms, bad int
				r := New(Options{
					SampleRateHz: 48000,
					DemodMode:    DemodCQPSK,
					DibitSink:    func(d []uint8, _ int) { got = append(got, d...) },
					SymbolSink: func(s []complex64) {
						for _, v := range s {
							syms++
							if nonFinite(v) {
								bad++
							}
						}
					},
				})
				for i := 0; i < len(iq); i += chunk {
					end := min(i+chunk, len(iq))
					r.Process(iq[i:end])
				}
				if bad != 0 {
					t.Errorf("%d of %d constellation points are NaN or Inf", bad, syms)
				}
				// The second half of the transmission: half a second after
				// key-up every loop has had time to settle.
				if share := tailMatch(in, got, nSym/2); share < 0.99 {
					t.Errorf("recovered %.1f%% of the transmission's second half; want >= 99%%", 100*share)
				}
			})
		}
	}
}

// TestCQPSKNeverEmitsNonFiniteSymbolsOnNoise covers the other way the
// equalizer was lost: an empty channel. With its AGC holding the noise at the
// working level, the blind equalizer diverged on the noise alone within
// seconds (0.4 s to 6 s in measurements), long before any transmitter keyed up.
func TestCQPSKNeverEmitsNonFiniteSymbolsOnNoise(t *testing.T) {
	rnd := rand.New(rand.NewSource(7))
	for _, amp := range []float64{1e-3, 0.1, 0.7} {
		iq := make([]complex64, 48000*20)
		for i := range iq {
			iq[i] = complex(float32(rnd.NormFloat64()*amp), float32(rnd.NormFloat64()*amp))
		}
		var syms, bad int
		r := New(Options{
			SampleRateHz: 48000,
			DemodMode:    DemodCQPSK,
			DibitSink:    func([]uint8, int) {},
			SymbolSink: func(s []complex64) {
				for _, v := range s {
					syms++
					if nonFinite(v) {
						bad++
					}
				}
			},
		})
		for i := 0; i < len(iq); i += 4096 {
			r.Process(iq[i:min(i+4096, len(iq))])
		}
		if bad != 0 {
			t.Errorf("noise at %g: %d of %d constellation points are NaN or Inf", amp, bad, syms)
		}
	}
}
