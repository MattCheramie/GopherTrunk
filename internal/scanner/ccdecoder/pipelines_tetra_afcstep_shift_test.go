package ccdecoder

import (
	"math"
	"testing"
)

// shiftTETRAIQ mixes iq up by hz.
func shiftTETRAIQ(iq []complex64, rate, hz float64) []complex64 {
	out := make([]complex64, len(iq))
	for i, x := range iq {
		s, c := math.Sincos(2 * math.Pi * hz * float64(i) / rate)
		out[i] = x * complex64(complex(c, s))
	}
	return out
}

// TestTETRAPipelineStepsAFCWhenTheCarrierIsABucketOff: the wrong-bucket state
// with no interferer at all. The real marginal capture is mixed up 6 kHz, so
// its carrier sits about 5.6 kHz from the tuned frequency (a control channel
// typed one raster step off, or a tuner with a large uncorrected error). The
// AFC's first estimate then lands a whole f_sym/4 bucket low and stays there:
// the sync burst decodes at a non-zero rotation and no SCH block decodes at
// all. Two such sync bursts step the estimate into the carrier's bucket and
// SCH decodes from then on.
//
// The unstepped twin is asserted too: if it ever decodes, this shift is no
// longer the wrong-bucket scene and the test proves nothing.
func TestTETRAPipelineStepsAFCWhenTheCarrierIsABucketOff(t *testing.T) {
	const (
		rate    = 144_000.0
		shiftHz = 6000.0
	)
	clean := loopTETRAIQ(loadCS16(t, marginalCCFixture), 3) // ~6 s
	shifted := shiftTETRAIQ(clean, rate, shiftHz)

	onTune := replayUnstepped(t, clean, rate)
	latched := replayUnstepped(t, shifted, rate)
	got := replayTETRAPipeline(t, shifted, rate, 1)
	first := got.firstSCHAfter(0)
	t.Logf("on tune (unstepped): bsch %d/%d sch %d | +%.0f Hz, unstepped: bsch %d/%d sch %d | +%.0f Hz, production: bsch %d/%d sch %d, first SCH at %.2f s, steps %d",
		onTune.bschOK, onTune.bschFail, onTune.sch,
		shiftHz, latched.bschOK, latched.bschFail, latched.sch,
		shiftHz, got.bschOK, got.bschFail, got.sch, first, got.steps)

	if latched.bschOK < 20 || latched.sch > 5 {
		t.Fatalf("unstepped receiver on the shifted capture: bsch ok %d, sch %d; want sync bursts decoding and no SCH (the locked-but-deaf scene)",
			latched.bschOK, latched.sch)
	}
	if got.steps < 1 || got.steps > 2 {
		t.Errorf("AFC bucket steps = %d, want 1 (2 at most)", got.steps)
	}
	if first < 0 || first > 1.0 {
		t.Errorf("first SCH payload at %.2f s, want within 1 s of the stream start (unstepped: never)", first)
	}
	if float64(got.sch) < 0.5*float64(onTune.sch) {
		t.Errorf("SCH payloads %d, want at least half of the on-tune run's %d", got.sch, onTune.sch)
	}
}
