package receiver

import (
	"math"
	"math/rand"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	dsync "github.com/MattCheramie/GopherTrunk/internal/dsp/sync"
)

// TestSymbolClockReadsTheSampleClockError pins the C4FM receiver's
// Mueller-Müller bookkeeping as a measurement (issue #1438): a stream whose
// symbols arrive a few ppm off the nominal 4800 a second reads back within
// 1.5 ppm from ten seconds, sign included.
func TestSymbolClockReadsTheSampleClockError(t *testing.T) {
	rng := rand.New(rand.NewSource(1438))
	dibits := make([]uint8, 4800*10)
	for i := range dibits {
		dibits[i] = uint8(rng.Intn(4))
	}
	clean := demod.ModulateP25C4FM(dibits, 48_000, 1800)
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
		rx := New(Options{SampleRateHz: 48_000, DeviationHz: 1800, DemodMode: DemodC4FM, EnableDCBlock: true, Sink: func([]byte) {}})
		if sps := rx.SamplesPerSymbol(); sps != 10 {
			t.Fatalf("SamplesPerSymbol = %v, want 10", sps)
		}
		tr := dsync.NewClockRateTracker(48_000, rx.SamplesPerSymbol(), 0)
		for i := 0; i < len(noisy); i += 2400 {
			rx.Process(noisy[i:min(i+2400, len(noisy))])
			n, pos, ok := rx.SymbolClock()
			if !ok {
				t.Fatal("the C4FM path reports no symbol clock")
			}
			tr.Observe(n, pos, true)
		}
		r, ok := tr.Reading()
		if !ok {
			t.Fatalf("%+.1f ppm: no reading from 10 s", want)
		}
		got, span := r.PPM, r.SpanSeconds
		if r.ErrPPM > 1.5 {
			t.Errorf("%+.1f ppm: error estimate %.2f ppm on a strong carrier, want under 1.5", want, r.ErrPPM)
		}
		if tol := 1.0 + 0.02*math.Abs(want); math.Abs(got-want) > tol {
			t.Errorf("%+.1f ppm: read %+.2f over %.1f s, want within %.2f", want, got, span, tol)
		}
		rx.Reset()
		if n, _, _ := rx.SymbolClock(); n != 0 {
			t.Errorf("symbols = %d after Reset, want 0", n)
		}
	}
}

// TestSymbolClockSaysWhenItCannotBeTrusted: the C4FM path's timing loop
// runs on the FM discriminator's output, and on a weaker carrier its phase
// wanders slowly. A line fits a wander as well as it fits a clock error, so
// short readings go wrong without looking wrong: at about 17 dB C/N (in
// 12.5 kHz) a true 0 ppm reads up to several ppm either way from 5 s. The
// reading's error estimate has to cover that, and has to be too large for a
// verdict that needs 1.5 ppm; over 30 s the same carrier measures well.
func TestSymbolClockSaysWhenItCannotBeTrusted(t *testing.T) {
	rng := rand.New(rand.NewSource(815))
	dibits := make([]uint8, 4800*62)
	for i := range dibits {
		dibits[i] = uint8(rng.Intn(4))
	}
	clean := demod.ModulateP25C4FM(dibits, 48_000, 1800)
	noisy := make([]complex64, len(clean))
	nr := rand.New(rand.NewSource(9))
	for i, s := range clean {
		noisy[i] = s + complex(float32(nr.NormFloat64()*0.2), float32(nr.NormFloat64()*0.2))
	}
	// One receiver over the whole stream; a fresh tracker for every stretch
	// of stretchS seconds (settling and holdback included).
	run := func(stretchS float64) (readings []dsync.ClockReading) {
		rx := New(Options{SampleRateHz: 48_000, DeviationHz: 1800, DemodMode: DemodC4FM, EnableDCBlock: true, Sink: func([]byte) {}})
		per := int(stretchS * 48_000)
		var tr *dsync.ClockRateTracker
		for i := 0; i < len(noisy); i += 2400 {
			if i%per == 0 {
				if tr != nil {
					if r, ok := tr.Reading(); ok {
						readings = append(readings, r)
					}
				}
				tr = dsync.NewClockRateTracker(48_000, rx.SamplesPerSymbol(), 0)
			}
			rx.Process(noisy[i:min(i+2400, len(noisy))])
			n, pos, _ := rx.SymbolClock()
			tr.Observe(n, pos, true)
		}
		return readings
	}

	short := run(7.5) // about 5 s fitted
	if len(short) < 6 {
		t.Fatalf("%d short readings, want at least 6", len(short))
	}
	var worst, loose float64
	usable := 0
	for _, r := range short {
		worst = math.Max(worst, math.Abs(r.PPM))
		loose = math.Max(loose, math.Abs(r.PPM)/r.ErrPPM)
		if r.ErrPPM <= 1.5 {
			usable++
		}
	}
	t.Logf("5 s stretches at 17 dB C/N: %d readings, worst %+.2f ppm off, worst reading / error estimate %.2f, %d with an estimate under 1.5 ppm",
		len(short), worst, loose, usable)
	if worst < 1 {
		t.Errorf("the 5 s readings are all within %.2f ppm: the wander this test is about no longer shows", worst)
	}
	if loose > 1 {
		t.Errorf("a 5 s reading sat %.2f error estimates from the truth, want every one within its estimate", loose)
	}
	if usable > 1 {
		t.Errorf("%d of %d wandering 5 s readings claim an error under 1.5 ppm", usable, len(short))
	}

	long := run(32)
	if len(long) == 0 {
		t.Fatal("no 30 s reading")
	}
	for _, r := range long {
		t.Logf("30 s stretch at 17 dB C/N: %+.2f ± %.2f ppm over %.1f s", r.PPM, r.ErrPPM, r.SpanSeconds)
		if math.Abs(r.PPM) > 0.75 || r.ErrPPM > 1.5 {
			t.Errorf("30 s reading %+.2f ± %.2f ppm, want 0 within 0.75 and an estimate under 1.5", r.PPM, r.ErrPPM)
		}
	}
}

// TestSymbolClockIsNotReportedOnTheCQPSKPath: the CQPSK path's timing loop
// feeds a fractionally spaced equalizer that takes up timing drift in its
// taps, so its bookkeeping need not follow the symbol rate (a C4FM stream
// 30 ppm off rate read 0 through it). It reports no symbol clock, so no
// caller prints a number that is not a measurement.
func TestSymbolClockIsNotReportedOnTheCQPSKPath(t *testing.T) {
	rx := New(Options{SampleRateHz: 48_000, DeviationHz: 1800, DemodMode: DemodCQPSK, Sink: func([]byte) {}})
	rx.Process(make([]complex64, 4800))
	if _, _, ok := rx.SymbolClock(); ok {
		t.Fatal("the CQPSK path reports a symbol clock")
	}
}
