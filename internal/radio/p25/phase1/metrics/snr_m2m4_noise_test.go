package metrics

import (
	"math"
	"math/rand"
	"testing"
)

// complexNoise is n points of circular complex Gaussian noise, unit power.
func complexNoise(n int, seed int64) []complex64 {
	rng := rand.New(rand.NewSource(seed))
	out := make([]complex64, n)
	for i := range out {
		out[i] = complex(float32(rng.NormFloat64()*(1/math.Sqrt2)), float32(rng.NormFloat64()*(1/math.Sqrt2)))
	}
	return out
}

// m2m4Disc is 2·M2² − M4 for the points, the quantity whose sign the
// estimator turns on.
func m2m4Disc(pts []complex64) float64 {
	var m2, m4 float64
	for _, p := range pts {
		pw := float64(real(p))*float64(real(p)) + float64(imag(p))*float64(imag(p))
		m2 += pw
		m4 += pw * pw
	}
	m2 /= float64(len(pts))
	m4 /= float64(len(pts))
	return 2*m2*m2 - m4
}

// TestSNRM2M4NoiseIsNoMeasurement: points of noise hold no signal, and the
// estimator must not say otherwise. Complex Gaussian noise has M4 = 2·M2², so a
// window of it puts 2·M2² − M4 on either side of zero. On the near side the
// estimator returned its MAXIMUM, the figure of a noise-free signal, and a P25
// CQPSK call measured on an empty channel was stored in History with the best
// SNR there is (#1496). It now returns NaN there, "no measurement", as the web
// says "no signal" on the same points; on the far side noise reads well under
// 0 dB, as the web's text has it.
func TestSNRM2M4NoiseIsNoMeasurement(t *testing.T) {
	const window = 4000 // the web's rolling window
	none, measured := 0, 0
	worst := math.Inf(-1)
	for seed := int64(1); seed <= 200; seed++ {
		pts := complexNoise(window, seed)
		got := SNRM2M4Constellation(pts)
		if m2m4Disc(pts) <= 0 {
			none++
			if !math.IsNaN(got) {
				t.Errorf("seed %d: noise window reads %.1f dB, want NaN (no measurement)", seed, got)
			}
			continue
		}
		measured++
		if math.IsNaN(got) || math.IsInf(got, 0) {
			t.Errorf("seed %d: %v on the measurable side, want a number", seed, got)
			continue
		}
		worst = math.Max(worst, got)
		if got > 0 {
			t.Errorf("seed %d: noise window reads %.1f dB, want under 0 dB", seed, got)
		}
	}
	// Both sides must have been exercised, or the test says nothing.
	if none < 50 || measured < 50 {
		t.Fatalf("noise windows: %d without a measurement, %d with one; want both sides well represented", none, measured)
	}
	t.Logf("200 noise windows: %d no measurement, %d measured (highest %.1f dB)", none, measured, worst)
}

// TestSNRM2M4SignalReadingsUnchanged: on a signal the estimator reads what it
// read before (#1496 changed only the noise region): within 1 dB of the
// injected SNR from 6 to 25 dB, and a noise-free ring reads far above any
// real channel.
func TestSNRM2M4SignalReadingsUnchanged(t *testing.T) {
	for _, want := range []float64{6, 10, 15, 20, 25} {
		// Unit-modulus QPSK; noise power 2·σ² sets the SNR.
		sigma := math.Sqrt(math.Pow(10, -want/10) / 2)
		got := SNRM2M4Constellation(makeQPSK(40000, 1.0, sigma, int64(want)))
		if math.IsNaN(got) || math.Abs(got-want) > 1 {
			t.Errorf("injected %.0f dB: reading %.2f dB, want within 1 dB", want, got)
		}
	}
	if got := SNRM2M4Constellation(makeQPSK(4000, 1.0, 0, 3)); math.IsNaN(got) || got < 60 {
		t.Errorf("noise-free ring reads %v dB, want a large finite number", got)
	}
}

// TestSNRM2M4NoInputIsNoMeasurement: nothing to measure is NaN, never a
// figure that could be stored as a reading.
func TestSNRM2M4NoInputIsNoMeasurement(t *testing.T) {
	nan := float32(math.NaN())
	for name, pts := range map[string][]complex64{
		"empty":      nil,
		"zeros":      make([]complex64, 100),
		"not finite": {complex(nan, 0), complex(1, 0)},
	} {
		if got := SNRM2M4Constellation(pts); !math.IsNaN(got) {
			t.Errorf("%s: %v, want NaN", name, got)
		}
	}
}
