package ccdecoder

import (
	"math"
	"testing"
)

// complexTone synthesises n samples of a complex exponential at
// freqHz given a sample rate of rateHz.
func complexTone(freqHz, rateHz float64, n int, amp float64) []complex64 {
	out := make([]complex64, n)
	w := 2 * math.Pi * freqHz / rateHz
	for i := range out {
		out[i] = complex(
			float32(amp*math.Cos(w*float64(i))),
			float32(amp*math.Sin(w*float64(i))),
		)
	}
	return out
}

func rms(s []complex64) float64 {
	if len(s) == 0 {
		return 0
	}
	var sum float64
	for _, c := range s {
		r, i := float64(real(c)), float64(imag(c))
		sum += r*r + i*i
	}
	return math.Sqrt(sum / float64(len(s)))
}

// TestDownconverterPassthrough: when the SDR already streams at the
// narrowband target the down-converter builds no resampler and
// forwards the chunk unchanged.
func TestDownconverterPassthrough(t *testing.T) {
	d := NewDownconverter(48_000, 48_000)
	if d.resampler != nil {
		t.Errorf("expected pass-through (nil resampler) for rate == target")
	}
	if d.outRateHz != 48_000 {
		t.Errorf("outRateHz = %v, want 48000", d.outRateHz)
	}
	in := make([]complex64, 256)
	out := d.Process(nil, in)
	if len(out) != 256 {
		t.Errorf("pass-through len(out) = %d, want 256", len(out))
	}
}

// TestDownconverterTuningOffset: with a tuning offset and no decimation
// (rate == target), a tone at +offsetHz is shifted to DC — it becomes a
// constant phasor — and the caller's input slice is never mutated.
func TestDownconverterTuningOffset(t *testing.T) {
	const fs, offset = 48_000.0, 750.0
	d := NewDownconverterWithOffset(fs, fs, offset)
	if d.nco == nil {
		t.Fatalf("expected an NCO for a non-zero offset")
	}
	in := complexTone(offset, fs, 4096, 0.8)
	cpy := append([]complex64(nil), in...)
	out := d.Process(nil, in)

	// raw must be untouched.
	for i := range in {
		if in[i] != cpy[i] {
			t.Fatalf("Process mutated raw at %d: %v != %v", i, in[i], cpy[i])
		}
	}
	// The shifted tone is DC: imaginary energy collapses relative to a
	// reference real axis. Measure residual frequency via mean phase step.
	if len(out) != len(in) {
		t.Fatalf("len(out) = %d, want %d", len(out), len(in))
	}
	var sumStep float64
	for i := 1; i < len(out); i++ {
		a := math.Atan2(float64(imag(out[i])), float64(real(out[i])))
		b := math.Atan2(float64(imag(out[i-1])), float64(real(out[i-1])))
		d := a - b
		if d > math.Pi {
			d -= 2 * math.Pi
		} else if d < -math.Pi {
			d += 2 * math.Pi
		}
		sumStep += d
	}
	meanStep := sumStep / float64(len(out)-1) // rad/sample residual
	if math.Abs(meanStep) > 1e-3 {
		t.Errorf("residual phase step %.2e rad/sample after tuning, want ~0", meanStep)
	}
}

// TestDownconverterDecimationRate: a 2.048 MHz SDR rate must land
// exactly on the 48 kHz target, and the output chunk length must
// follow the L/M ratio.
func TestDownconverterDecimationRate(t *testing.T) {
	d := NewDownconverter(2_048_000, 48_000)
	if d.resampler == nil {
		t.Fatalf("expected a resampler for 2.048 MHz → 48 kHz")
	}
	if math.Abs(d.outRateHz-48_000) > 1e-6 {
		t.Errorf("outRateHz = %v, want 48000 exactly", d.outRateHz)
	}
	in := make([]complex64, 204_800) // 0.1 s at 2.048 MHz
	out := d.Process(nil, in)
	want := int(int64(len(in)) * 48_000 / 2_048_000) // int64: the product overflows a 32-bit int
	if diff := len(out) - want; diff < -8 || diff > 8 {
		t.Errorf("len(out) = %d, want %d ± 8", len(out), want)
	}
}

// TestDownconverterCapFallbackRate: a wideband SDR rate whose exact
// reduction to the channel target exceeds the L/M caps must fall back to
// the closest representable ratio (issue #550 bounded search), not the
// old integer decimator that shifted the achieved rate by up to a few
// percent. A 3.019 MS/s capture landed the 144 kHz TETRA channel at
// 143762 Hz (17970 baud, −0.165%) under the old fallback; the bounded
// search must keep it within 0.1% of target, and standard rates that
// never trip the caps must still land exactly.
func TestDownconverterCapFallbackRate(t *testing.T) {
	const tetra = 144_000.0
	// Rates whose exact target/in reduction trips the L>64 / M>8192 caps.
	for _, in := range []float64{3_019_000, 2_999_999, 1_500_001} {
		got := NewDownconverter(in, tetra).OutRateHz()
		if rel := math.Abs(got-tetra) / tetra; rel > 0.001 {
			t.Errorf("in=%.0f: OutRateHz = %.1f, want within 0.1%% of %.0f (got %.3f%%)",
				in, got, tetra, rel*100)
		}
	}
	// Standard rates reduce cleanly and must remain exact for both the
	// 48 kHz C4FM target and the 144 kHz TETRA target — the fallback must
	// not perturb rates that never trip the caps.
	for _, tc := range []struct{ in, target float64 }{
		{2_048_000, 48_000}, {2_400_000, 48_000},
		{2_400_000, 144_000}, {2_500_000, 144_000}, {10_000_000, 144_000},
	} {
		if got := NewDownconverter(tc.in, tc.target).OutRateHz(); math.Abs(got-tc.target) > 1e-6 {
			t.Errorf("in=%.0f→%.0f: OutRateHz = %.3f, want exact", tc.in, tc.target, got)
		}
	}
}

// TestDownconverterUpsampleRate: a narrowband capture recorded BELOW the
// channel target must be interpolated UP to the target so the receiver runs
// at its designed samples-per-symbol, not fed raw. The motivating case is a
// TETRA channel recorded at 50 kHz (or the natural 48 kHz SDR++/SDRTrunk
// narrowband rate): the receiver rounds 50000/18000 = 2.78 → 3 sps and the
// Gardner loop, told a 3.0 nominal against a 2.78 true rate, never locks —
// emitting 50000/3 ≈ 16667 baud (−7.4%). Normalising the input to 144 kHz
// restores 8 sps. Equality with the target must still short-circuit to the
// byte-exact pass-through (no resampler).
func TestDownconverterUpsampleRate(t *testing.T) {
	const tetra = 144_000.0
	// The narrowband rates SDR++/SDRTrunk actually record a TETRA slice at
	// must land within 0.1% of the channel target.
	for _, in := range []float64{50_000, 48_000} {
		d := NewDownconverter(in, tetra)
		if d.resampler == nil {
			t.Errorf("in=%.0f→%.0f: expected an interpolating resampler, got pass-through", in, tetra)
			continue
		}
		if rel := math.Abs(d.OutRateHz()-tetra) / tetra; rel > 0.001 {
			t.Errorf("in=%.0f: OutRateHz = %.1f, want within 0.1%% of %.0f (got %.3f%%)",
				in, d.OutRateHz(), tetra, rel*100)
		}
		// Output must grow by ~L/M (interpolation lengthens the stream).
		out := d.Process(nil, make([]complex64, 5_000))
		want := int(5_000 * d.OutRateHz() / in)
		if diff := len(out) - want; diff < -16 || diff > 16 {
			t.Errorf("in=%.0f: len(out) = %d, want %d ± 16", in, len(out), want)
		}
	}
	// Equality with the target must remain a pass-through (nil resampler),
	// guarding the in==target predicate against regressing to in<target.
	if d := NewDownconverter(tetra, tetra); d.resampler != nil {
		t.Errorf("rate == target must pass through (nil resampler), got a resampler")
	}
}

// TestDownconverterUpsampleIsolatesChannel: interpolating a sub-target capture
// up to the channel rate must preserve the in-band signal at ~unity gain and
// not raise spectral images into the band. A +8 kHz tone (well inside a 25 kHz
// TETRA channel) recorded at 50 kHz survives the upsample to 144 kHz.
func TestDownconverterUpsampleIsolatesChannel(t *testing.T) {
	const inRate, target = 50_000.0, 144_000.0
	const n = 131_072
	up := NewDownconverter(inRate, target).
		Process(nil, complexTone(8_000, inRate, n, 1.0))
	got := rms(up[200:]) // skip the interpolation start-up transient
	if got < 0.7 || got > 1.3 {
		t.Errorf("in-band tone after upsample: rms = %v, want ~1.0", got)
	}
}

// TestDownconverterIsolatesChannel: an in-channel tone survives the
// decimation at ~unity gain while an out-of-band interferer (which
// would otherwise alias straight into the passband) is rejected by
// well over 40 dB. This is the core anti-alias guarantee the fix
// depends on — and a check that dsp.Resampler's stopband is adequate.
func TestDownconverterIsolatesChannel(t *testing.T) {
	const sdrRate = 2_048_000.0
	const n = 262_144

	// In-channel: +5 kHz, comfortably inside the 48 kHz output band.
	inband := NewDownconverter(sdrRate, 48_000).
		Process(nil, complexTone(5_000, sdrRate, n, 1.0))
	gotIn := rms(inband[100:]) // skip filter start-up transient

	// Out of band: +400 kHz. Without filtering this folds to
	// 400000 mod 48000 = 16 kHz — right in the passband — so the
	// anti-alias filter is the only thing that can reject it.
	interf := NewDownconverter(sdrRate, 48_000).
		Process(nil, complexTone(400_000, sdrRate, n, 1.0))
	gotInterf := rms(interf[100:])

	if gotIn < 0.7 {
		t.Errorf("in-channel tone attenuated: rms = %v, want ~1.0", gotIn)
	}
	if gotInterf >= 0.01 {
		t.Errorf("interferer not rejected: rms = %v, want < 0.01 (≥ 40 dB)", gotInterf)
	}
}

// TestDownconverterReset: after Reset the decimation filter history
// is cleared, so re-processing the same input reproduces the first
// run bit-for-bit.
func TestDownconverterReset(t *testing.T) {
	d := NewDownconverter(2_048_000, 48_000)
	in := complexTone(5_000, 2_048_000, 200_000, 1.0)

	first := append([]complex64(nil), d.Process(nil, in)...)
	d.Reset()
	second := d.Process(nil, in)

	if len(first) != len(second) {
		t.Fatalf("len after reset = %d, want %d", len(second), len(first))
	}
	for i := range first {
		if first[i] != second[i] {
			t.Fatalf("sample %d after reset = %v, want %v", i, second[i], first[i])
		}
	}
}
