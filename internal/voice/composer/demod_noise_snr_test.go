package composer

import (
	"context"
	"math"
	"math/rand"
	"testing"
	"time"
)

// noiseOnlySymbols returns demodWarmupSkip+demodMaxSymbols points of complex
// Gaussian noise whose measured window (the points after the warm-up skip)
// lies where the SNR estimator has no answer, 2·M2² − M4 ≤ 0. About half of
// all noise windows do; the first seed that gives one is used, so the fixture
// is fixed and its precondition checked rather than assumed.
func noiseOnlySymbols(t *testing.T) []complex64 {
	t.Helper()
	n := demodWarmupSkip + demodMaxSymbols
	for seed := int64(1); seed <= 50; seed++ {
		rnd := rand.New(rand.NewSource(seed))
		pts := make([]complex64, n)
		for i := range pts {
			pts[i] = complex(float32(rnd.NormFloat64()*0.3), float32(rnd.NormFloat64()*0.3))
		}
		var m2, m4 float64
		for _, p := range pts[demodWarmupSkip:] {
			pw := float64(real(p))*float64(real(p)) + float64(imag(p))*float64(imag(p))
			m2 += pw
			m4 += pw * pw
		}
		m := float64(len(pts) - demodWarmupSkip)
		m2, m4 = m2/m, m4/m
		if 2*m2*m2-m4 <= 0 {
			return pts
		}
	}
	t.Fatal("no seed in 1..50 gave a noise window in the estimator's no-answer region")
	return nil
}

// feedBetweenVoiceFrames hands the tracker pts the way a call does: one
// LDU's worth of symbols (864) at a time, each followed by a decoded voice
// frame, so the points also count as the call's on a tracker that measures
// only between decoded voice frames.
func feedBetweenVoiceFrames(bt *boundaryTracker, pts []complex64) {
	const lduSymbols = 864
	bt.onVoice(0)
	for i := 0; i < len(pts); i += lduSymbols {
		bt.observeSymbols(pts[i:min(i+lduSymbols, len(pts))])
		bt.onVoice(0)
	}
}

// TestBoundaryDemodMetricsOnNoiseKeepEVMWithoutSNR: a P25 CQPSK call whose
// symbols are noise (the chain heard an empty channel) has no SNR to report.
// The moment estimator returned its noise-free MAXIMUM there, so such a call
// was stored in History with 99 dB beside an EVM that said the opposite
// (#1496). Now the call keeps its EVM, a fair reading of points that sit on
// no constellation, and reports the SNR as NaN, which the engine does not
// stamp: the call log stores it as NULL.
func TestBoundaryDemodMetricsOnNoiseKeepEVMWithoutSNR(t *testing.T) {
	c, _, _ := mkBoundaryComposer(t, false, 150*time.Millisecond)
	bt := c.newBoundaryTracker("VOICE-1", 0, nil)
	// The call has heard voice: the measurement is about the points, not
	// about whether the call ever decoded anything.
	feedBetweenVoiceFrames(bt, noiseOnlySymbols(t))
	evm, snr, ok := bt.demodMetrics()
	if !ok {
		t.Fatal("demodMetrics reported no measurement at all; the EVM of the points is one")
	}
	if math.IsNaN(evm) || math.IsInf(evm, 0) || evm <= 0 {
		t.Errorf("EVM = %v, want a finite, positive figure", evm)
	}
	if !math.IsNaN(snr) {
		t.Errorf("SNR = %v dB on noise, want NaN (no measurement)", snr)
	}
}

// TestBoundaryCallOnNoiseEndsWithNoSNR is the same through the end of a call:
// what the tracker hands the engine for a call whose symbols are noise holds
// no SNR figure, where it used to hold the estimator's maximum (#1496).
func TestBoundaryCallOnNoiseEndsWithNoSNR(t *testing.T) {
	c, _, eng := mkBoundaryComposer(t, false, 150*time.Millisecond)
	bt := c.newBoundaryTracker("VOICE-1", 0, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go bt.run(ctx)

	// Voice frames with the points between them, then silence: hangtime ends
	// the call.
	feedBetweenVoiceFrames(bt, noiseOnlySymbols(t))
	waitFor(t, 2*time.Second, func() bool { return eng.endedCount() > 0 })
	m, ok := eng.demod("VOICE-1")
	if !ok {
		t.Fatal("the call ended with no EVM/SNR reaching the engine; the EVM of the points is a measurement")
	}
	if snr := m[1]; !math.IsNaN(snr) && !math.IsInf(snr, 0) {
		t.Errorf("call on noise ended with SNR %.1f dB, want no SNR", snr)
	}
}
