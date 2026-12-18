package receiver

import (
	"math"
	"math/rand"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	dsync "github.com/MattCheramie/GopherTrunk/internal/dsp/sync"
)

// symbolRateOf runs iq through a receiver in the voice chain's configuration
// and returns the tracker's symbol-rate reading, with every block counted as
// on the carrier.
func symbolRateOf(iq []complex64, chunk int) (dsync.ClockReading, bool) {
	rx := New(Options{SampleRateHz: 48_000, ClockMode: ClockGardner, GardnerGain: 0.005, DibitSink: func([]uint8, int) {}})
	rx.ArmTimingAcquisition()
	tr := dsync.NewClockRateTracker(48_000, rx.SamplesPerSymbol(), 0)
	seeds := rx.TimingSeeds()
	for i := 0; i < len(iq); i += chunk {
		rx.Process(iq[i:min(i+chunk, len(iq))])
		if s := rx.TimingSeeds(); s != seeds {
			seeds = s
			tr.Break()
		}
		n, pos, clockOK := rx.SymbolClock()
		if !clockOK {
			return dsync.ClockReading{}, false
		}
		tr.Observe(n, pos, true)
	}
	return tr.Reading()
}

// TestSymbolClockReadsTheSampleClockError pins the receiver's timing-loop
// bookkeeping as a measurement (issue #1438): a Phase 2 stream whose symbols
// arrive a few ppm off the nominal 6000 a second (an SDR whose sample clock
// is off) reads back within 1 ppm from eight seconds, sign included, whatever
// the chunk size. A voice chain or a control channel reports this beside the
// carrier offset: an SDR's one reference moves both by the same ppm.
func TestSymbolClockReadsTheSampleClockError(t *testing.T) {
	rng := rand.New(rand.NewSource(1438))
	dibits := make([]uint8, 6000*8)
	for i := range dibits {
		dibits[i] = uint8(rng.Intn(4))
	}
	clean := demod.ModulateHDQPSKSpec(dibits, 8, 8, 0.20)
	for _, want := range []float64{-30, -4.4, 0, 4.4, 30} {
		iq := clean
		if want != 0 {
			iq = demod.OffRate(clean, want)
		}
		noisy := make([]complex64, len(iq))
		nr := rand.New(rand.NewSource(7))
		for i, s := range iq {
			noisy[i] = s + complex(float32(nr.NormFloat64()*0.05), float32(nr.NormFloat64()*0.05))
		}
		for _, chunk := range []int{367, 4096} {
			r, ok := symbolRateOf(noisy, chunk)
			if !ok {
				t.Fatalf("%+.1f ppm, chunk %d: no reading from 8 s", want, chunk)
			}
			got, span := r.PPM, r.SpanSeconds
			if tol := 0.5 + 0.02*math.Abs(want); math.Abs(got-want) > tol {
				t.Errorf("%+.1f ppm, chunk %d: read %+.2f over %.1f s, want within %.2f", want, chunk, got, span, tol)
			}
			// On a clean carrier the reading's own error estimate is
			// small enough to judge a 4.4 ppm clock error by (1.5 ppm).
			if r.ErrPPM > 1 {
				t.Errorf("%+.1f ppm, chunk %d: error estimate %.2f ppm on a clean carrier, want under 1", want, chunk, r.ErrPPM)
			}
		}
	}
}

// TestSymbolClockOnTheRealCarrierIsNotAReading: the committed real Phase 2
// carrier (MMR, 420.650 MHz) is 1.09 s long. That is under the settling time
// plus the shortest stretch the tracker reports, so it must report nothing.
// Fitted from the first block, a second of this loop read a true 30 ppm as
// about 24 through the 0.20 receive filter (the standing lag a first-order
// loop needs was still building). Through the roll-off 1.0 filter it reads
// 29.8: the Gardner detector's gain rises with the excess bandwidth the
// filter passes, so the same loop gain pulls in sooner. The tracker's
// settling time was set for the slower loop and still holds.
func TestSymbolClockOnTheRealCarrierIsNotAReading(t *testing.T) {
	iq, err := readSliceIQ(mmrPhase2Fixture)
	if err != nil {
		t.Skipf("fixture: %v", err)
	}
	if r, ok := symbolRateOf(iq, 655); ok {
		t.Fatalf("a %.2f s capture read %+.2f ppm over %.2f s, want no reading", float64(len(iq))/48_000, r.PPM, r.SpanSeconds)
	}

	// What a naive fit of the same second says, on the capture as it is and
	// resampled 30 ppm fast: the direction is right, and the size is within
	// a few ppm at best.
	naive := func(x []complex64) float64 {
		rx := New(Options{SampleRateHz: 48_000, ClockMode: ClockGardner, GardnerGain: 0.005, DibitSink: func([]uint8, int) {}})
		rx.ArmTimingAcquisition()
		m := dsync.NewClockRate(rx.SamplesPerSymbol())
		seeds := -1
		for i := 0; i < len(x); i += 655 {
			rx.Process(x[i:min(i+655, len(x))])
			if s := rx.TimingSeeds(); s != seeds {
				seeds = s
				m.Reset()
			}
			if i < 9600 {
				continue // the first 200 ms: timing acquisition
			}
			n, pos, _ := rx.SymbolClock()
			m.Add(n, pos)
		}
		ppm, _ := m.PPM()
		return ppm
	}
	asIs, fast := naive(iq), naive(demod.OffRate(iq, 30))
	t.Logf("naive fit of the 1.09 s capture: %+.2f ppm as captured, %+.2f ppm resampled +30", asIs, fast)
	if math.Abs(asIs) > 3 {
		t.Errorf("the capture as it is read %+.2f ppm; an RTL-SDR that decodes this carrier is within a few ppm", asIs)
	}
	if d := fast - asIs; d < 15 || d > 31 {
		t.Errorf("resampling +30 ppm moved the naive reading by %+.2f; want it near 30 or short of it (the loop's lag may still be building), and well over half", d)
	}
}

// TestSymbolClockHoldsOnAWeakCarrier: the Gardner loop on the linear
// H-DQPSK signal keeps its phase on a weak carrier, where the C4FM loop
// wanders (see the Phase 1 receiver's test of the same name). Noise six
// times the level of the test above, a true 4.4 ppm: every 8 s reading is
// within 1 ppm and says so (an error estimate under the 1.5 ppm a verdict
// needs).
func TestSymbolClockHoldsOnAWeakCarrier(t *testing.T) {
	rng := rand.New(rand.NewSource(77))
	dibits := make([]uint8, 6000*8)
	for i := range dibits {
		dibits[i] = uint8(rng.Intn(4))
	}
	iq := demod.OffRate(demod.ModulateHDQPSKSpec(dibits, 8, 8, 0.20), 4.4)
	for seed := int64(0); seed < 4; seed++ {
		noisy := make([]complex64, len(iq))
		nr := rand.New(rand.NewSource(100 + seed))
		for i, s := range iq {
			noisy[i] = s + complex(float32(nr.NormFloat64()*0.3), float32(nr.NormFloat64()*0.3))
		}
		r, ok := symbolRateOf(noisy, 655)
		if !ok {
			t.Fatalf("seed %d: no reading", seed)
		}
		t.Logf("seed %d: %+.2f ± %.2f ppm over %.1f s", seed, r.PPM, r.ErrPPM, r.SpanSeconds)
		if math.Abs(r.PPM-4.4) > 1 {
			t.Errorf("seed %d: read %+.2f ppm, want +4.4 within 1", seed, r.PPM)
		}
		if r.ErrPPM > 1.5 {
			t.Errorf("seed %d: error estimate %.2f ppm, want under 1.5", seed, r.ErrPPM)
		}
	}
}

// TestSymbolClockRestartsOnReset: a reset restarts the symbol count, which
// is how a caller's tracker knows the line it was fitting has ended.
func TestSymbolClockRestartsOnReset(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	dibits := make([]uint8, 6000)
	for i := range dibits {
		dibits[i] = uint8(rng.Intn(4))
	}
	rx := New(Options{SampleRateHz: 48_000, ClockMode: ClockGardner, GardnerGain: 0.005, DibitSink: func([]uint8, int) {}})
	rx.Process(demod.ModulateHDQPSKSpec(dibits, 8, 8, 0.20))
	n, pos, ok := rx.SymbolClock()
	if !ok || n < 5900 || pos < 47_000 {
		t.Fatalf("after 1 s: symbols %d, pos %.0f, ok %v", n, pos, ok)
	}
	if sps := rx.SamplesPerSymbol(); sps != 8 {
		t.Errorf("SamplesPerSymbol = %v, want 8", sps)
	}
	rx.Reset()
	if n, _, _ := rx.SymbolClock(); n != 0 {
		t.Errorf("symbols = %d after Reset, want 0", n)
	}
	// The naive clock has no loop to read.
	if _, _, ok := New(Options{SampleRateHz: 48_000, ClockMode: ClockNaive, DibitSink: func([]uint8, int) {}}).SymbolClock(); ok {
		t.Error("ClockNaive reports a symbol clock")
	}
}

// TestSymbolClockOnAResampledStream: a voice SDR at 3 MS/s hands the receiver
// 48387.1 Hz, which it resamples to 48 kHz before the timing loop (issue
// #1438). SymbolClock() counts that resampled stream's samples, so the
// period it is measured against, and the rate the tracker is built on, must
// be the resampled stream's: 8 samples per symbol at DemodRateHz(), not
// 8.065 at the rate handed in. Read against the input's period the same
// stretch is 8000 ppm out. An SDR clock error passes through the resampling
// unchanged (the ratio is exact), so it reads back as it does at 48 kHz.
func TestSymbolClockOnAResampledStream(t *testing.T) {
	const chainHz = 3_000_000.0 / 62
	rng := rand.New(rand.NewSource(1474))
	dibits := make([]uint8, 6000*8)
	for i := range dibits {
		dibits[i] = uint8(rng.Intn(4))
	}
	clean := demod.ModulateHDQPSKSpec(dibits, 8, 8, 0.20)
	for _, want := range []float64{-4.4, 0, 30} {
		iq := clean
		if want != 0 {
			iq = demod.OffRate(clean, want)
		}
		iq = atRate(iq, chainHz)
		nr := rand.New(rand.NewSource(7))
		for i, s := range iq {
			iq[i] = s + complex(float32(nr.NormFloat64()*0.05), float32(nr.NormFloat64()*0.05))
		}
		rx := New(Options{SampleRateHz: chainHz, ClockMode: ClockGardner, GardnerGain: 0.005, DibitSink: func([]uint8, int) {}})
		if d := rx.DemodRateHz(); d != 48_000 {
			t.Fatalf("DemodRateHz = %v for a %.1f Hz stream, want 48000", d, chainHz)
		}
		if sps := rx.SamplesPerSymbol(); sps != 8 {
			t.Fatalf("SamplesPerSymbol = %v for a %.1f Hz stream, want 8 (the demodulated stream's period)", sps, chainHz)
		}
		rx.ArmTimingAcquisition()
		tr := dsync.NewClockRateTracker(rx.DemodRateHz(), rx.SamplesPerSymbol(), 0)
		seeds := rx.TimingSeeds()
		for i := 0; i < len(iq); i += 655 {
			rx.Process(iq[i:min(i+655, len(iq))])
			if s := rx.TimingSeeds(); s != seeds {
				seeds = s
				tr.Break()
			}
			n, pos, _ := rx.SymbolClock()
			tr.Observe(n, pos, true)
		}
		r, ok := tr.Reading()
		if !ok {
			t.Fatalf("%+.1f ppm at %.1f Hz: no reading from 8 s", want, chainHz)
		}
		if tol := 0.5 + 0.02*math.Abs(want); math.Abs(r.PPM-want) > tol {
			t.Errorf("%+.1f ppm at %.1f Hz: read %+.2f over %.1f s, want within %.2f", want, chainHz, r.PPM, r.SpanSeconds, tol)
		}
	}
}
