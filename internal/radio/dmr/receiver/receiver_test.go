package receiver

import (
	"math"
	"math/rand"
	"testing"
)

// dibitToSymbol is the inverse of SymbolToDibit — used by the test
// modulator to turn a dibit stream back into C4FM symbol deviations.
func dibitToSymbol(d uint8) int {
	switch d {
	case 0:
		return +1
	case 1:
		return +3
	case 2:
		return -1
	case 3:
		return -3
	}
	return 0
}

// makeC4FMIQWithOffset modulates a dibit stream to 48 kHz / 10 sps C4FM
// IQ (unfiltered NRFM, same shape as makePhaseRampIQ) and rotates the
// whole buffer by a constant carrier offset in Hz — the exact impairment
// an uncorrected tuner ppm error imposes (issue #836).
func makeC4FMIQWithOffset(dibits []uint8, offsetHz float64) []complex64 {
	const sampleRate = 48_000.0
	const sps = 10
	const deviation = 1944.0
	iq := make([]complex64, len(dibits)*sps)
	phase := 0.0
	for i, d := range dibits {
		dphi := 2 * math.Pi * float64(dibitToSymbol(d)) * deviation / 3.0 / sampleRate
		base := i * sps
		for k := 0; k < sps; k++ {
			iq[base+k] = complex(float32(math.Cos(phase)), float32(math.Sin(phase)))
			phase += dphi
		}
	}
	if offsetHz != 0 {
		for n := range iq {
			th := 2 * math.Pi * offsetHz * float64(n) / sampleRate
			iq[n] *= complex(float32(math.Cos(th)), float32(math.Sin(th)))
		}
	}
	return iq
}

// balancedStream builds a deterministic, zero-mean dibit stream long
// enough for the CoarseAFC to converge and be measured over a steady-state
// tail.
func balancedStream(n int) []uint8 {
	// A period-4 walk visits every symbol equally (mean 0) and a
	// period-7 twist breaks the trivial repetition so the comparison
	// exercises all four decision regions rather than one steady rail.
	out := make([]uint8, n)
	for i := range out {
		out[i] = uint8((i%4 + i/7) % 4)
	}
	return out
}

// decodeDibits runs one IQ buffer through a DeviationHz-calibrated DMR
// receiver and returns the recovered dibit stream.
func decodeDibits(iq []complex64) []uint8 {
	var got []uint8
	r := New(Options{
		SampleRateHz: 48_000,
		DeviationHz:  1944.0,
		DibitSink:    func(dibits []uint8, baseIdx int) { got = append(got, dibits...) },
	})
	r.Process(iq)
	return got
}

// TestReceiverEmitsSoftAndEyeTaps pins the diagnostic taps the symbol scope
// relies on: the soft track is emitted one sample per dibit (index-aligned
// with the DibitSink batch), the oversampled eye is emitted at 10 sps (48 kHz
// / 4800 baud), and the SymbolSink is never fired on the pure-C4FM DMR path.
func TestReceiverEmitsSoftAndEyeTaps(t *testing.T) {
	iq := makeC4FMIQWithOffset(balancedStream(600), 0)

	var softN, dibitN, eyeN, eyeSPS int
	symbolFired := false
	r := New(Options{
		SampleRateHz: 48_000,
		DeviationHz:  1944.0,
		DibitSink:    func(d []uint8, _ int) { dibitN += len(d) },
		SoftSink:     func(s []float32) { softN += len(s) },
		EyeSink:      func(e []float32, sps int) { eyeN += len(e); eyeSPS = sps },
		SymbolSink:   func(_ []complex64) { symbolFired = true },
	})
	r.Process(iq)

	if dibitN == 0 {
		t.Fatal("no dibits decoded")
	}
	if softN != dibitN {
		t.Errorf("soft samples %d != dibit count %d (soft must be index-aligned with dibits)", softN, dibitN)
	}
	if eyeN == 0 {
		t.Error("no eye samples emitted")
	}
	if eyeSPS != 10 {
		t.Errorf("eye sps = %d, want 10 (48 kHz / 4800 baud)", eyeSPS)
	}
	if symbolFired {
		t.Error("SymbolSink fired on the pure-C4FM DMR path (it should never fire)")
	}
}

// TestReceiverTapsDoNotAlterDecode confirms the taps are opt-in and
// side-effect-free: enabling SoftSink/EyeSink must not change the decoded
// dibit stream versus a receiver with only a DibitSink.
func TestReceiverTapsDoNotAlterDecode(t *testing.T) {
	iq := makeC4FMIQWithOffset(balancedStream(400), 37)
	plain := decodeDibits(iq)

	var withTaps []uint8
	r := New(Options{
		SampleRateHz: 48_000,
		DeviationHz:  1944.0,
		DibitSink:    func(d []uint8, _ int) { withTaps = append(withTaps, d...) },
		SoftSink:     func(_ []float32) {},
		EyeSink:      func(_ []float32, _ int) {},
	})
	r.Process(iq)

	if len(withTaps) != len(plain) {
		t.Fatalf("taps changed dibit count: %d with taps vs %d without", len(withTaps), len(plain))
	}
	for i := range plain {
		if withTaps[i] != plain[i] {
			t.Fatalf("dibit %d differs with taps enabled: %d vs %d", i, withTaps[i], plain[i])
		}
	}
}

// TestReceiverIsCarrierOffsetInvariant pins issue #836: a narrowband DMR
// C4FM signal carrying an uncorrected tuner carrier offset far beyond the
// slicer's ~±75 Hz tolerance must decode to the SAME dibit stream as the
// zero-offset signal, because the receiver's CoarseAFC removes the
// offset's constant DC bias from the symbols before the slicer sees them.
// The offset is the only difference between the two inputs, so after the
// AFC converges the two recovered streams must agree. Without the AFC the
// shifted 4-level eye mis-slices and the streams diverge (verified
// failing-first by disabling the AFC stage: agreement collapses ~0.99 →
// ~0.79 at this offset).
func TestReceiverIsCarrierOffsetInvariant(t *testing.T) {
	const offsetHz = 400.0 // >5× the ~±75 Hz decode cliff
	stream := balancedStream(600)

	ref := decodeDibits(makeC4FMIQWithOffset(stream, 0))
	off := decodeDibits(makeC4FMIQWithOffset(stream, offsetHz))

	n := len(ref)
	if len(off) < n {
		n = len(off)
	}
	// Skip a warm-up region so the measurement is over the AFC's
	// steady state, not its convergence transient.
	const warmup = 250
	if n <= warmup {
		t.Fatalf("recovered only %d dibits, need > %d", n, warmup)
	}
	agree := 0
	for i := warmup; i < n; i++ {
		if ref[i] == off[i] {
			agree++
		}
	}
	frac := float64(agree) / float64(n-warmup)
	// With the AFC on this sits ~0.99; disabling it drops it to ~0.79
	// (the shifted eye mis-slices). 0.95 cleanly separates the two while
	// leaving margin for the coarse AFC's small steady-state residual.
	if frac < 0.95 {
		t.Fatalf("offset-vs-baseline dibit agreement = %.3f over %d symbols, want >=0.95 — CoarseAFC should make decode invariant to a %.0f Hz carrier offset (issue #836)", frac, n-warmup, offsetHz)
	}
}

// decodeDibitsChunked runs one IQ buffer through a DeviationHz-calibrated DMR
// receiver in fixed-size chunks (mirroring how the daemon feeds live IQ) and
// returns the recovered dibit stream. The pre-clock coarse acquirer only
// applies its one-shot correction on the chunk AFTER it locks, so exercising it
// requires chunked delivery — a single Process call mixes the whole buffer with
// the identity NCO before the lock ever fires.
func decodeDibitsChunked(iq []complex64, chunk int) []uint8 {
	var got []uint8
	r := New(Options{
		SampleRateHz: 48_000,
		DeviationHz:  1944.0,
		DibitSink:    func(dibits []uint8, baseIdx int) { got = append(got, dibits...) },
	})
	for i := 0; i < len(iq); i += chunk {
		end := i + chunk
		if end > len(iq) {
			end = len(iq)
		}
		r.Process(iq[i:end])
	}
	return got
}

// bestLagAgreement returns the fraction of dibits (over ref[warmup:]) that match
// got at the single best constant lag in [-40, +40]. When the coarse acquirer
// engages it re-acquires symbol timing on the corrected signal, which shifts the
// recovered stream by a constant, decode-neutral number of symbols relative to a
// stream that never engaged — so the streams are compared under their best
// constant alignment, exactly as a downstream sync-word correlator finds a burst
// wherever it lands. A true mis-decode stays at the ~0.25 chance / ~0.71
// mis-slice floor at every lag; only a correct decode aligns.
func bestLagAgreement(ref, got []uint8, warmup int) float64 {
	best := 0.0
	for lag := -40; lag <= 40; lag++ {
		ok, tot := 0, 0
		for i := warmup; i < len(ref); i++ {
			j := i + lag
			if j < 0 || j >= len(got) {
				continue
			}
			tot++
			if ref[i] == got[j] {
				ok++
			}
		}
		if tot > 500 {
			if f := float64(ok) / float64(tot); f > best {
				best = f
			}
		}
	}
	return best
}

// TestReceiverDecodesGrosslyMistunedDongle pins the issue #836 follow-up: the
// pre-clock coarse carrier acquisition. The receiver's post-clock CoarseAFC
// alone pulls in only a few hundred Hz, so a real RTL-SDR off by tens of ppm
// (several kHz at 446 MHz — the reporter's case, with kalibrate-rtl unavailable
// to hand-set sdr.ppm) sat past the decode cliff and never synced. The coarse
// stage estimates the offset from the discriminator mean and de-rotates the IQ
// once, before the discriminator, so the recovered stream matches the
// zero-offset decode.
//
// Metric: decode each offset stream and the (never-engaging) zero-offset
// reference, then take the best-constant-lag agreement over a post-acquisition
// tail. Verified failing-first by disabling the stage (deadband → ∞): agreement
// collapses to the ~0.71 mis-slice floor at 3–18 kHz and to the ~0.29 chance
// floor in the ~1.2–1.5 kHz notch, versus ≥0.93 with the stage on.
func TestReceiverDecodesGrosslyMistunedDongle(t *testing.T) {
	const chunk = 4096 // RTL-realistic delivery; single Process can't exercise the stage
	stream := balancedStream(4500)
	// The reference never engages the acquirer (0 Hz < deadband), so it is
	// identical to the pre-#836 decode and a stable ground truth.
	ref := decodeDibitsChunked(makeC4FMIQWithOffset(stream, 0), chunk)

	cases := []struct {
		name     string
		offsetHz float64
	}{
		// ≈2.7 ppm at 446 MHz — the ~1.2–1.5 kHz notch where the old code
		// mis-locked to the wrong symbol instant (chance floor ~0.29).
		{"mid-band notch 1500 Hz", 1500},
		// ≈6.7 ppm — a typical RTL-SDR tuner error; old code floors at ~0.71.
		{"grossly mistuned 3000 Hz", 3000},
		// ≈13 ppm — a badly-mistuned dongle; old code floors at ~0.71.
		{"grossly mistuned 6000 Hz", 6000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			off := decodeDibitsChunked(makeC4FMIQWithOffset(stream, tc.offsetHz), chunk)
			// Skip past the two-window coarse acquisition. Observe accumulates whole
			// chunks, so each window rounds up to ~one chunk beyond the 512-symbol
			// minimum and the confirmed lock lands near ~1650 symbols; skip well past
			// it so the measurement is over the frozen, centred steady state.
			const warmup = 2400
			if len(ref) <= warmup || len(off) <= warmup {
				t.Fatalf("recovered too few dibits: ref=%d off=%d, need > %d", len(ref), len(off), warmup)
			}
			frac := bestLagAgreement(ref, off, warmup)
			if frac < 0.95 {
				t.Fatalf("dibit agreement with the zero-offset decode = %.3f at %.0f Hz, want >=0.95 — the coarse pre-clock acquirer should make decode invariant to a grossly-mistuned tuner (issue #836); the stage disabled floors at ~0.71 (mis-slice) / ~0.29 (notch)", frac, tc.offsetHz)
			}
		})
	}
}

// prependNoise puts nNoise samples of complex Gaussian noise (amplitude amp)
// ahead of sig — a stand-in for the idle noise a conventional / simplex channel
// carries before its first transmission.
func prependNoise(sig []complex64, nNoise int, amp float32, seed int64) []complex64 {
	rng := rand.New(rand.NewSource(seed))
	out := make([]complex64, nNoise+len(sig))
	for i := 0; i < nNoise; i++ {
		out[i] = complex(amp*float32(rng.NormFloat64()), amp*float32(rng.NormFloat64()))
	}
	copy(out[nNoise:], sig)
	return out
}

// TestCoarseAcquirerEngagesAfterIdleNoise pins the idle-channel fix found while
// replaying a real DMR simplex capture (issue #836): a conventional / simplex
// channel is silent before the first transmission, and an earlier single-window
// design locked on that leading noise (mean below the deadband → frozen at 0)
// and never corrected the transmission. The two-window-agreement design instead
// re-arms through idle noise and engages on the first ~two windows of the actual
// (offset) signal. Verified failing-first against the single-window design:
// there CoarseCarrierOffsetHz stays 0 (locked on silence); here it recovers the
// tuner offset.
func TestCoarseAcquirerEngagesAfterIdleNoise(t *testing.T) {
	const chunk = 4096
	const offsetHz = 4000.0 // ≈9 ppm at 446 MHz — well past the decode cliff
	// ~1.4 windows of idle noise so a full pure-noise window is evaluated (and
	// must be re-armed) before the signal starts.
	noise := int(1.4 * coarseAcqSymbols * 10)
	iq := prependNoise(makeC4FMIQWithOffset(balancedStream(3000), offsetHz), noise, 0.15, 1)

	r := New(Options{
		SampleRateHz: 48_000,
		DeviationHz:  1944.0,
		DibitSink:    func([]uint8, int) {},
	})
	for i := 0; i < len(iq); i += chunk {
		end := i + chunk
		if end > len(iq) {
			end = len(iq)
		}
		r.Process(iq[i:end])
	}
	got := r.CoarseCarrierOffsetHz()
	if got == 0 {
		t.Fatalf("coarse stage never engaged after idle noise — it locked on the silence (issue #836 idle-channel bug); want a correction near %.0f Hz", offsetHz)
	}
	if math.Abs(got-offsetHz) > 500 {
		t.Errorf("coarse offset after idle noise = %.1f Hz, want within 500 Hz of %.0f", got, offsetHz)
	}
}

// TestCoarseAcquirerIgnoresPureNoise pins the other half of the idle-channel
// design: a channel that is only ever noise (no transmission) must NOT engage
// the stage — two independent noise windows do not agree above the deadband, so
// a spurious per-window mean can't latch a bogus correction onto the stream.
func TestCoarseAcquirerIgnoresPureNoise(t *testing.T) {
	const chunk = 4096
	rng := rand.New(rand.NewSource(7))
	iq := make([]complex64, 60*coarseAcqSymbols*10) // ~60 windows of pure noise
	for i := range iq {
		iq[i] = complex(0.15*float32(rng.NormFloat64()), 0.15*float32(rng.NormFloat64()))
	}
	r := New(Options{
		SampleRateHz: 48_000,
		DeviationHz:  1944.0,
		DibitSink:    func([]uint8, int) {},
	})
	for i := 0; i < len(iq); i += chunk {
		end := i + chunk
		if end > len(iq) {
			end = len(iq)
		}
		r.Process(iq[i:end])
	}
	if got := r.CoarseCarrierOffsetHz(); got != 0 {
		t.Errorf("coarse stage engaged on pure noise: reported %.1f Hz, want 0 (two noise windows must not agree above the deadband)", got)
	}
}

// TestCoarseCarrierAcquirerReportsOffset pins the diagnostic getter and the
// deadband: a grossly-mistuned signal reports a frozen coarse offset close to
// the true tuner error (so the daemon can log it), while a well-tuned signal
// leaves the stage dormant at 0 (the post-clock CoarseAFC handles small offsets
// and the pre-clock stage must not perturb an already-decoding dongle).
func TestCoarseCarrierAcquirerReportsOffset(t *testing.T) {
	const chunk = 4096
	stream := balancedStream(3000)

	runOffset := func(offsetHz float64) float64 {
		r := New(Options{
			SampleRateHz: 48_000,
			DeviationHz:  1944.0,
			DibitSink:    func([]uint8, int) {},
		})
		iq := makeC4FMIQWithOffset(stream, offsetHz)
		for i := 0; i < len(iq); i += chunk {
			end := i + chunk
			if end > len(iq) {
				end = len(iq)
			}
			r.Process(iq[i:end])
		}
		return r.CoarseCarrierOffsetHz()
	}

	// Below the deadband: the stage stays dormant and reports exactly 0.
	if got := runOffset(120); got != 0 {
		t.Errorf("small (120 Hz) offset engaged the coarse stage: reported %.1f Hz, want 0", got)
	}
	// Grossly mistuned: the stage engages and its frozen estimate is within a
	// few hundred Hz of the true offset (a small bias is expected from the
	// finite acquisition window's residual symbol DC).
	if got := runOffset(6000); math.Abs(got-6000) > 400 {
		t.Errorf("6000 Hz offset: reported coarse offset %.1f Hz, want within 400 Hz of 6000", got)
	}
}

func TestReceiverConstructsAndProcessesSilence(t *testing.T) {
	r := New(Options{
		SampleRateHz: 48_000,
		DibitSink:    func(dibits []uint8, baseIdx int) {},
	})
	silence := make([]complex64, 4800)
	for range 4 {
		r.Process(silence)
	}
}

func TestReceiverConstructorPanicsOnBadParams(t *testing.T) {
	cases := []struct {
		name string
		opts Options
	}{
		{"missing sample rate", Options{DibitSink: func([]uint8, int) {}}},
		{"missing sink", Options{SampleRateHz: 48_000}},
		{"sample rate below 2x symbol rate", Options{SampleRateHz: 8_000, DibitSink: func([]uint8, int) {}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r == nil {
					t.Errorf("expected panic, got nil")
				}
			}()
			_ = New(tc.opts)
		})
	}
}

// makePhaseRampIQ synthesises a 48 kHz / 10 sps IQ buffer whose
// instantaneous frequency cycles through the four C4FM symbols.
// Same fixture shape as the YSF / P25 P1 receiver tests; DMR shares
// the modulation so the signal works without modification.
func makePhaseRampIQ(symbols int) []complex64 {
	const sampleRate = 48_000.0
	const sps = 10
	const deviation = 1944.0 // DMR nominal outer-deviation (per ETSI)
	radPerSample := func(symbolValue int) float64 {
		return 2 * math.Pi * float64(symbolValue) * deviation / 3.0 / sampleRate
	}
	iq := make([]complex64, symbols*sps)
	phase := 0.0
	for s := 0; s < symbols; s++ {
		val := []int{-3, -1, +1, +3}[s%4]
		dphi := radPerSample(val)
		base := s * sps
		for k := 0; k < sps; k++ {
			iq[base+k] = complex(float32(math.Cos(phase)), float32(math.Sin(phase)))
			phase += dphi
		}
	}
	return iq
}

func TestReceiverEmitsDibitsFromPhaseRamp(t *testing.T) {
	var batches int
	r := New(Options{
		SampleRateHz: 48_000,
		DibitSink:    func(dibits []uint8, baseIdx int) { batches++ },
	})
	iq := makePhaseRampIQ(1024)
	chunk := 4096
	for i := 0; i < len(iq); i += chunk {
		end := i + chunk
		if end > len(iq) {
			end = len(iq)
		}
		r.Process(iq[i:end])
	}
	if batches == 0 {
		t.Errorf("DibitSink received zero batches; Mueller-Müller loop produced no symbols")
	}
}

func TestReceiverDibitSinkBaseIdxMonotonic(t *testing.T) {
	var baseIdxs []int
	var batchLens []int
	r := New(Options{
		SampleRateHz: 48_000,
		DibitSink: func(dibits []uint8, baseIdx int) {
			baseIdxs = append(baseIdxs, baseIdx)
			batchLens = append(batchLens, len(dibits))
		},
	})

	iq := makePhaseRampIQ(1024)
	chunk := 4096
	for i := 0; i < len(iq); i += chunk {
		end := i + chunk
		if end > len(iq) {
			end = len(iq)
		}
		r.Process(iq[i:end])
	}

	if len(baseIdxs) == 0 {
		t.Fatalf("expected DibitSink to receive at least one batch")
	}
	if baseIdxs[0] != 0 {
		t.Errorf("first baseIdx = %d, want 0", baseIdxs[0])
	}
	cumulative := 0
	for i := range baseIdxs {
		if baseIdxs[i] != cumulative {
			t.Errorf("baseIdx[%d]=%d, want %d", i, baseIdxs[i], cumulative)
		}
		cumulative += batchLens[i]
	}

	r.Reset()
	baseIdxs = baseIdxs[:0]
	batchLens = batchLens[:0]
	r.Process(iq)
	if len(baseIdxs) == 0 {
		t.Fatalf("post-Reset: expected DibitSink to receive at least one batch")
	}
	if baseIdxs[0] != 0 {
		t.Errorf("post-Reset: first baseIdx = %d, want 0", baseIdxs[0])
	}
}

func TestReceiverEmittedDibitsAreValid(t *testing.T) {
	var bad int
	r := New(Options{
		SampleRateHz: 48_000,
		DibitSink: func(dibits []uint8, baseIdx int) {
			for _, d := range dibits {
				if d > 3 {
					bad++
				}
			}
		},
	})
	r.Process(makePhaseRampIQ(1024))
	if bad > 0 {
		t.Errorf("%d dibit(s) out of 0..3 range", bad)
	}
}

// TestSymbolToDibitMatchesP25Phase1Convention pins the slicer-to-
// dibit mapping so a future change here doesn't silently desync
// from the AllSyncs / SyncDetector patterns in the parent dmr
// package. ETSI TS 102 361-1's symbol-to-dibit table matches
// the Gray-coded P25 Phase 1 convention; DSDcc + OP25 confirm.
func TestSymbolToDibitMatchesP25Phase1Convention(t *testing.T) {
	cases := []struct {
		sym  int8
		want uint8
	}{
		{1, 0}, {3, 1}, {-1, 2}, {-3, 3},
	}
	for _, tc := range cases {
		if got := SymbolToDibit(tc.sym); got != tc.want {
			t.Errorf("SymbolToDibit(%d) = %d, want %d", tc.sym, got, tc.want)
		}
	}
}

// TestCarrierOffsetHzReadsTheWholeOffset pins the total carrier offset the
// receiver reports for diagnostics (issue #1438): the coarse stage's frozen
// correction plus what the post-clock AFC holds, in hertz and with its
// sign, both where the coarse stage engages and where it stays dormant.
//
// One reading is not the carrier: the AFC's 64-symbol average follows the
// data's own mean too, which moves it by about 180 Hz (one sigma) on random
// symbols. The mean of the readings over a transmission is what a caller
// should report, and what is pinned here.
func TestCarrierOffsetHzReadsTheWholeOffset(t *testing.T) {
	const chunk = 960 // 20 ms
	// Random dibits: balancedStream's mean is +0.43 of a symbol step
	// (about 280 Hz), which the AFC reads as carrier.
	rng := rand.New(rand.NewSource(1438))
	stream := make([]uint8, 12000)
	for i := range stream {
		stream[i] = uint8(rng.Intn(4))
	}
	run := func(offsetHz float64) (mean, spread, coarse float64) {
		r := New(Options{
			SampleRateHz: 48_000,
			DeviationHz:  1944.0,
			DibitSink:    func([]uint8, int) {},
		})
		iq := makeC4FMIQWithOffset(stream, offsetHz)
		var sum, sumSq float64
		n := 0
		for i := 0; i < len(iq); i += chunk {
			r.Process(iq[i:min(i+chunk, len(iq))])
			if i < len(iq)/4 { // the acquisition and the AFC's settling
				continue
			}
			hz := r.CarrierOffsetHz()
			sum += hz
			sumSq += hz * hz
			n++
		}
		mean = sum / float64(n)
		return mean, math.Sqrt(sumSq/float64(n) - mean*mean), r.CoarseCarrierOffsetHz()
	}
	for _, want := range []float64{-3400, -1700, -300, 0, 120, 300, 1700, 3400} {
		mean, spread, coarse := run(want)
		if math.Abs(mean-want) > 40 {
			t.Errorf("carrier %+.0f Hz: mean CarrierOffsetHz = %+.1f (coarse stage %+.1f), want within 40 Hz", want, mean, coarse)
		}
		if spread > 300 {
			t.Errorf("carrier %+.0f Hz: readings spread %.0f Hz (one sigma), want under 300", want, spread)
		}
		t.Logf("carrier %+5.0f Hz: mean %+7.1f, spread %.0f Hz, coarse stage %+7.1f", want, mean, spread, coarse)
	}
}
