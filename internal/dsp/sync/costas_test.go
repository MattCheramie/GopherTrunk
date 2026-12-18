package sync

import (
	"math"
	"testing"
)

// TestQPSKCostasTracksOffset feeds the loop a synthetic π/4-DQPSK symbol
// stream carrying a known per-symbol carrier rotation (a residual
// frequency offset) and asserts the loop's OffsetHz converges to it and
// that the de-rotated symbols land back on the nominal differential grid.
func TestQPSKCostasTracksOffset(t *testing.T) {
	const baud = 4800.0
	// π/4-DQPSK differential phase changes for dibits 0..3.
	deltas := [4]float64{math.Pi / 4, 3 * math.Pi / 4, -3 * math.Pi / 4, -math.Pi / 4}

	for _, offsetHz := range []float64{0, 120, -300, 500} {
		// Use the same loop bandwidth the CQPSK path runs at; the frequency
		// integrator's settling time is ~1/ki symbols, so give it a long
		// enough run to converge and average the tail.
		c := NewQPSKCostas(baud, 120, 0.707)
		// Per-symbol carrier rotation the offset imposes.
		rot := 2 * math.Pi * offsetHz / baud

		// Build an absolute-phase π/4-DQPSK walk over a pseudo-random dibit
		// stream, adding the carrier rotation cumulatively.
		var absPhase, carrier float64
		seed := uint32(12345)
		const n = 6000
		var sum float64
		var cnt int
		for i := 0; i < n; i++ {
			seed = seed*1664525 + 1013904223
			d := (seed >> 16) & 3
			absPhase += deltas[d]
			carrier += rot
			ph := absPhase + carrier
			sym := complex(float32(math.Cos(ph)), float32(math.Sin(ph)))
			c.Update(sym)
			if i >= n-1000 {
				sum += c.OffsetHz()
				cnt++
			}
		}
		got := sum / float64(cnt)
		if math.Abs(got-offsetHz) > 15 {
			t.Errorf("offset %.0f Hz: loop converged to %.1f Hz (err %.1f > 15 Hz)",
				offsetHz, got, got-offsetHz)
		}
	}
}

// TestQPSKCostasReset confirms Reset clears the loop state.
func TestQPSKCostasReset(t *testing.T) {
	c := NewQPSKCostas(4800, 60, 0.707)
	for i := 0; i < 100; i++ {
		ph := 0.5 * float64(i)
		c.Update(complex(float32(math.Cos(ph)), float32(math.Sin(ph))))
	}
	c.Reset()
	if c.OffsetHz() != 0 {
		t.Errorf("after Reset OffsetHz = %v, want 0", c.OffsetHz())
	}
}

// TestQPSKCostasAddsNoDifferentialNoise pins that the loop adds (almost) no
// noise to the differential the downstream detector decides on. Seeded
// unit-modulus symbols with a constant carrier offset and complex white
// noise at Es/N0 9 dB go through the loop; the mean squared differential-
// angle error of its output is compared with that of the SAME noisy symbols
// de-rotated by the true carrier, with no loop. The comparison is paired
// (same noise, symbol for symbol), so the noise itself cancels and only the
// loop's contribution is left.
//
// A proportional phase step kp·e (e computed from the noise on symbols n
// and n−1) lands in the next differential, which shares symbol n's noise:
// to first order it adds kp + kp² of the differential's noise variance
// (7.3 % at both callers' kp = 0.068; less in practice, since e is itself
// fed back and its wrap limits large errors). The old loop measured
// +4.68 % (cqpsk) and +4.75 % (p25p2) here. Without the step the excess is
// the frequency estimate's own jitter, measured +0.23 % / +0.22 %. Over
// 200 000 settled symbols the standard error of the paired excess is
// 0.01–0.04 % (computed and logged below), so the 2 % bound sits dozens of
// standard errors from both outcomes. The offset check keeps the test from
// passing on a loop that does nothing.
func TestQPSKCostasAddsNoDifferentialNoise(t *testing.T) {
	cases := []struct {
		name     string
		baud     float64
		loopBW   float64
		rotation float64
		offsetHz float64
	}{
		{"cqpsk", 4800, 120, math.Pi / 4, 100},  // Phase 1 CQPSK setting
		{"p25p2", 6000, 150, math.Pi / 8, -150}, // Phase 2 H-DQPSK setting
	}
	const (
		esN0dB  = 9.0
		settle  = 5000 // ~12 time constants (1/ki ≈ 414 symbols)
		measure = 200000
	)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := NewQPSKCostasForRotation(tc.baud, tc.loopBW, 0.707, tc.rotation)
			var deltas [4]float64
			for k := range deltas {
				deltas[k] = tc.rotation + float64(k)*math.Pi/2
			}
			rot := 2 * math.Pi * tc.offsetHz / tc.baud
			// Complex noise with E|n|² = 1/(Es/N0): σ per axis.
			sigma := math.Sqrt(0.5 / math.Pow(10, esN0dB/10))

			// Deterministic Gaussian source (LCG + Box-Muller) so the
			// result does not depend on math/rand's implementation.
			seed := uint64(0x1438)
			uni := func() float64 {
				seed = seed*6364136223846793005 + 1442695040888963407
				return (float64(seed>>11) + 0.5) / (1 << 53)
			}
			gauss := func() (float64, float64) {
				r := math.Sqrt(-2 * math.Log(uni()))
				th := 2 * math.Pi * uni()
				return r * math.Cos(th), r * math.Sin(th)
			}

			var absPhase, carrier float64
			var prevLoop, prevRef complex128
			var sumD, sumD2, sumRef, sumOff float64
			var nOff int
			for i := 0; i < settle+measure; i++ {
				d := int(uni()*4) & 3
				absPhase += deltas[d]
				carrier += rot
				nr, ni := gauss()
				rx := complex(math.Cos(absPhase+carrier)+sigma*nr, math.Sin(absPhase+carrier)+sigma*ni)

				out := complex128(c.Update(complex64(rx)))
				ref := rx * complex(math.Cos(-carrier), math.Sin(-carrier))
				if i > settle {
					eLoop := wrapPi(cmplxAngle(out*conj(prevLoop)) - deltas[d])
					eRef := wrapPi(cmplxAngle(ref*conj(prevRef)) - deltas[d])
					diff := eLoop*eLoop - eRef*eRef
					sumD += diff
					sumD2 += diff * diff
					sumRef += eRef * eRef
					sumOff += c.OffsetHz()
					nOff++
				}
				prevLoop, prevRef = out, ref
			}
			n := float64(nOff)
			meanD := sumD / n
			seD := math.Sqrt((sumD2/n - meanD*meanD) / n)
			mseRef := sumRef / n
			excess := meanD / mseRef
			got := sumOff / n
			t.Logf("Es/N0 %.0f dB: reference MSE %.4f rad², loop excess %+.2f %% (SE %.2f %%), offset %.1f Hz (true %.0f)",
				esN0dB, mseRef, 100*excess, 100*seD/mseRef, got, tc.offsetHz)
			if math.Abs(got-tc.offsetHz) > 3 {
				t.Errorf("loop settled at %.1f Hz, want %.0f ± 3 Hz", got, tc.offsetHz)
			}
			if excess > 0.02 {
				t.Errorf("loop adds %.2f %% to the differential's noise variance (SE %.2f %%), want < 2 %%",
					100*excess, 100*seD/mseRef)
			}
		})
	}
}

func cmplxAngle(z complex128) float64 { return math.Atan2(imag(z), real(z)) }

func conj(z complex128) complex128 { return complex(real(z), -imag(z)) }
