package receiver

import (
	"fmt"
	"math"
	"math/rand"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/filter"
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

// rotateStream applies a carrier offset of hz to iq sampled at fs.
func rotateStream(iq []complex64, hz, fs float64) []complex64 {
	out := make([]complex64, len(iq))
	for n, s := range iq {
		ph := 2 * math.Pi * hz * float64(n) / fs
		c, sn := float32(math.Cos(ph)), float32(math.Sin(ph))
		out[n] = complex(real(s)*c-imag(s)*sn, real(s)*sn+imag(s)*c)
	}
	return out
}

// TestCQPSKSeedsACarrierThatKeysUpAfterTheGrant: a voice chain starts at the
// grant, before the transmitter keys up, so the CQPSK path's coarse carrier
// seed used to be measured once, on the channel's noise, rejected, and left at
// 0 Hz for the life of the call. A tuner more than the fine loop's ±600 Hz off
// then decoded nothing however strong the carrier became (measured on the old
// receiver: 26 % of dibits right, chance, at 900 Hz and beyond, 99.8 % with no
// noise ahead). The seed is now measured window by window until one holds a
// carrier: every 1024 samples for 3 s, then every 0.25 s (the 4 s cases).
func TestCQPSKSeedsACarrierThatKeysUpAfterTheGrant(t *testing.T) {
	for _, tc := range []struct {
		leadSeconds, offsetHz float64
	}{
		{0.3, 1500}, {0.3, -1500}, {0.3, 2500}, {0.3, -2500},
		{4, 1500}, {4, -2500}, // past the 3 s of every window
	} {
		t.Run(fmt.Sprintf("lead_%gs_offset_%+.0fHz", tc.leadSeconds, tc.offsetHz), func(t *testing.T) {
			const nSym = 4800 * 2
			lead := int(tc.leadSeconds * 48000)
			iq, in := keyUpStream(t, lead, 1e-2, 0.3, nSym, 1438)
			iq = rotateStream(iq, tc.offsetHz, 48000)
			var got []uint8
			r := New(Options{
				SampleRateHz: 48000,
				DemodMode:    DemodCQPSK,
				DibitSink:    func(d []uint8, _ int) { got = append(got, d...) },
			})
			for i := 0; i < len(iq); i += 200 {
				r.Process(iq[i:min(i+200, len(iq))])
			}
			if share := tailMatch(in, got, nSym/2); share < 0.99 {
				t.Errorf("recovered %.1f%% of the transmission's second half; want >= 99%%", 100*share)
			}
			hz, measured, decided, at := r.CQPSKCarrierSeed()
			if !measured || !decided {
				t.Fatalf("carrier seed measured=%v decided=%v, want both", measured, decided)
			}
			if math.Abs(hz-tc.offsetHz) > 100 {
				t.Errorf("carrier seed %.0f Hz, want within 100 Hz of %.0f", hz, tc.offsetHz)
			}
			if at < int64(lead) {
				t.Errorf("seed applied at sample %d, before the key-up at %d: it was measured on noise", at, lead)
			}
		})
	}
}

// TestCQPSKSeedNeverMeasuresNoise: with no transmission at all, no window may
// pass for a carrier, whatever the channel filter ahead of the receiver (a
// band-limited noise has a strong lag-1 correlation, so it is the
// estimator's coherence gate that it tests less than the modulus gate). After
// 3 s the seed reads decided but unmeasured, the NCO at 0 Hz.
func TestCQPSKSeedNeverMeasuresNoise(t *testing.T) {
	rnd := rand.New(rand.NewSource(3))
	for _, cutHz := range []float64{0, 6250, 12500} {
		t.Run(fmt.Sprintf("cutoff_%.0fHz", cutHz), func(t *testing.T) {
			iq := make([]complex64, 48000*8)
			for i := range iq {
				iq[i] = complex(float32(rnd.NormFloat64()*0.1), float32(rnd.NormFloat64()*0.1))
			}
			if cutHz > 0 {
				taps := filter.LowpassKaiser(81, cutHz/48000, 8.6)
				out := make([]complex64, len(iq))
				for i := range iq {
					var acc complex64
					for k := 0; k < len(taps) && k <= i; k++ {
						acc += iq[i-k] * complex(taps[k], 0)
					}
					out[i] = acc
				}
				iq = out
			}
			r := New(Options{SampleRateHz: 48000, DemodMode: DemodCQPSK, DibitSink: func([]uint8, int) {}})
			for i := 0; i < len(iq); i += 200 {
				r.Process(iq[i:min(i+200, len(iq))])
			}
			hz, measured, decided, at := r.CQPSKCarrierSeed()
			if measured || hz != 0 {
				t.Errorf("carrier seed measured on noise: %.0f Hz", hz)
			}
			if !decided || at < 3*48000 || at > 3*48000+cqpskSeedMinSamples {
				t.Errorf("seed decided=%v at sample %d; want decided after 3 s (sample 144000)", decided, at)
			}
		})
	}
}

// TestCQPSKLateSeedIgnoresMultipathBias: the seed is gated against simulcast
// multipath, whose tilted spectrum reads as a carrier offset (issue #492), but
// the gate only ever saw the channel's first window. Measured every window for
// the life of the stream, a moderate echo (a half-symbol echo at 0.4-0.5 of
// the main path, 70° turned) passes it on most windows, 580-700 Hz high,
// and applying that loses a call the fine loop alone decodes. A later window
// must therefore also agree with the symbols' own reading of the carrier, and
// these never do: the receiver keeps the NCO at 0 Hz, as the one-shot seed
// did, and decodes.
func TestCQPSKLateSeedIgnoresMultipathBias(t *testing.T) {
	for _, tc := range []struct{ echo, offsetHz float64 }{
		{0.4, 0}, {0.4, -300}, {0.5, 100}, {0.95, 0},
	} {
		t.Run(fmt.Sprintf("echo_%g_offset_%+.0fHz", tc.echo, tc.offsetHz), func(t *testing.T) {
			rnd := rand.New(rand.NewSource(5))
			in := make([]uint8, 4800*4)
			for i := range in {
				in[i] = uint8(rnd.Intn(4))
			}
			clean := dibitsToLSMIQ(t, in, 10, PulseSpanSymbols, RolloffAlpha)
			echo := complex(float32(tc.echo*math.Cos(70*math.Pi/180)), float32(tc.echo*math.Sin(70*math.Pi/180)))
			sig := demod.ApplyImpairments(clean, 48000, demod.Impairments{
				Multipath:    []complex64{1, 0, 0, 0, 0, echo},
				FreqOffsetHz: tc.offsetHz,
				SNRdB:        20,
				Seed:         1,
			})
			// The empty channel ahead of the key-up, so the first window is
			// noise and every later one is measured.
			iq := make([]complex64, 0, 14400+len(sig))
			for i := 0; i < 14400; i++ {
				iq = append(iq, complex(float32(rnd.NormFloat64()*0.02), float32(rnd.NormFloat64()*0.02)))
			}
			iq = append(iq, sig...)
			var got []uint8
			r := New(Options{
				SampleRateHz: 48000,
				DemodMode:    DemodCQPSK,
				DibitSink:    func(d []uint8, _ int) { got = append(got, d...) },
			})
			for i := 0; i < len(iq); i += 200 {
				r.Process(iq[i:min(i+200, len(iq))])
			}
			if hz, measured, _, _ := r.CQPSKCarrierSeed(); measured {
				t.Errorf("seed %.0f Hz applied from a multipath window (true offset %.0f Hz)", hz, tc.offsetHz)
			}
			if share := tailMatch(in, got, len(in)/2); share < 0.99 {
				t.Errorf("recovered %.1f%% of the transmission's second half; want >= 99%%", 100*share)
			}
		})
	}
}
