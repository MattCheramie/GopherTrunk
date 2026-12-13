package sync

import (
	"math"
	"math/rand"
	"testing"
)

// rcPulse is a raised-cosine pulse (what a root-raised-cosine pair leaves
// at the timing loop's input), t in symbol periods.
func rcPulse(t, alpha float64) float64 {
	if math.Abs(t) < 1e-9 {
		return 1
	}
	den := 1 - 4*alpha*alpha*t*t
	if math.Abs(den) < 1e-9 {
		return math.Pi / 4 * math.Sin(math.Pi*t) / (math.Pi * t)
	}
	return math.Sin(math.Pi*t) / (math.Pi * t) * math.Cos(math.Pi*alpha*t) / den
}

// offRateSymbols renders n random symbols at period sps/(1+ppm·1e-6)
// samples, so the symbol clock runs ppm fast against a loop built for sps.
// levels are the real symbol values; quad adds an independent quadrature
// stream (a QPSK-like signal for the Gardner loop).
func offRateSymbols(n int, sps, ppm float64, levels []float64, quad bool, noise float64, seed int64) []complex64 {
	rng := rand.New(rand.NewSource(seed))
	period := sps / (1 + ppm*1e-6)
	const span = 6 // pulse half-width in symbols
	re := make([]float64, n)
	im := make([]float64, n)
	for i := range re {
		re[i] = levels[rng.Intn(len(levels))]
		if quad {
			im[i] = levels[rng.Intn(len(levels))]
		}
	}
	total := int(float64(n) * period)
	out := make([]complex64, total)
	for s := range out {
		t := float64(s) / period // in symbols
		k0 := int(math.Floor(t))
		var a, b float64
		for k := k0 - span; k <= k0+span; k++ {
			if k < 0 || k >= n {
				continue
			}
			p := rcPulse(t-float64(k), 0.2)
			a += re[k] * p
			b += im[k] * p
		}
		a += rng.NormFloat64() * noise
		b += rng.NormFloat64() * noise
		out[s] = complex(float32(a), float32(b))
	}
	return out
}

// TestClockRateReadsTheSymbolRateOffGardner pins the measurement on the
// Gardner loop: a symbol clock a few ppm off the nominal one reads back to
// within half a ppm over 25 000 symbols, with its sign, whatever the chunk
// size the stream arrives in.
func TestClockRateReadsTheSymbolRateOffGardner(t *testing.T) {
	const sps = 8.0
	for _, want := range []float64{-50, -4.4, 0, 4.4, 50} {
		iq := offRateSymbols(25_000, sps, want, []float64{-1, 1}, true, 0.05, 7)
		for _, chunk := range []int{33, 4096} {
			g := NewGardner(sps, 0.02)
			meter := NewClockRate(sps)
			var syms []complex64
			var samples, symbols int64
			for i := 0; i < len(iq); i += chunk {
				part := iq[i:min(i+chunk, len(iq))]
				syms = g.Process(syms, part)
				samples += int64(len(part))
				symbols += int64(len(syms))
				if symbols > 2000 { // past the pull-in
					meter.Add(symbols, float64(samples)+g.Mu())
				}
			}
			got, ok := meter.PPM()
			if !ok || math.Abs(got-want) > 0.5 {
				t.Errorf("symbol clock %+.1f ppm, chunks of %d: read %+.2f ppm (ok=%v, %d points over %.0f samples), want within 0.5",
					want, chunk, got, ok, meter.Points(), meter.SpanSamples())
			}
		}
	}
}

// TestClockRateReadsTheSymbolRateOffMuellerMuller is the same pin on the
// Mueller-Müller loop with a four-level signal, the C4FM receivers' shape.
// That loop's phase moves more with the data (four levels), so the reading
// is looser: measured over eight random streams at +4.4 ppm, 25 000 symbols
// (5.2 s at 4800 baud) read 3.75 to 4.75 ppm, and 5000 symbols (1 s) read
// -2.2 to +10.7. The error falls with the stretch length to the power 1.5,
// which is why a caller must not report a short stretch.
func TestClockRateReadsTheSymbolRateOffMuellerMuller(t *testing.T) {
	const sps = 10.0
	for _, want := range []float64{-50, -4.4, 0, 4.4, 50} {
		iq := offRateSymbols(25_000, sps, want, []float64{-3, -1, 1, 3}, false, 0.05, 11)
		re := make([]float32, len(iq))
		for i, v := range iq {
			re[i] = real(v)
		}
		for _, chunk := range []int{33, 4096} {
			m := NewMuellerMuller(sps, 0.025)
			meter := NewClockRate(sps)
			var syms []float32
			var samples, symbols int64
			for i := 0; i < len(re); i += chunk {
				part := re[i:min(i+chunk, len(re))]
				syms = m.Process(syms, part)
				samples += int64(len(part))
				symbols += int64(len(syms))
				if symbols > 2000 {
					meter.Add(symbols, float64(samples)+m.Mu())
				}
			}
			got, ok := meter.PPM()
			if !ok || math.Abs(got-want) > 1 {
				t.Errorf("symbol clock %+.1f ppm, chunks of %d: read %+.2f ppm (ok=%v, %d points over %.0f samples), want within 1",
					want, chunk, got, ok, meter.Points(), meter.SpanSamples())
			}
		}
	}
}

// TestClockRateNeedsAStretch pins the guards: no verdict from fewer than
// three points, and a point that does not move forward is ignored.
func TestClockRateNeedsAStretch(t *testing.T) {
	m := NewClockRate(8)
	if _, ok := m.PPM(); ok {
		t.Fatal("verdict with no points")
	}
	m.Add(100, 800)
	m.Add(200, 1600)
	if _, ok := m.PPM(); ok {
		t.Fatal("verdict from two points")
	}
	m.Add(200, 1700) // no new symbol: ignored
	if got := m.Points(); got != 2 {
		t.Fatalf("points = %d after a repeated symbol count, want 2", got)
	}
	m.Add(300, 2400)
	if got, ok := m.PPM(); !ok || math.Abs(got) > 1e-6 {
		t.Fatalf("a loop on its nominal period read %.3g ppm (ok=%v), want 0", got, ok)
	}
	m.Reset()
	if _, ok := m.PPM(); ok || m.Points() != 0 {
		t.Fatal("Reset kept the stretch")
	}
}

// trackerLoopGain gives the Gardner loop, on these unit-amplitude fixtures,
// the half-second time constant the P25 Phase 2 receiver's loop has on its
// own input (measured on the real MMR carrier and on a modulated stream: a
// true 30 ppm reads 24 over the first second after lock).
const trackerLoopGain = 0.002

// runTracker feeds iq through a Gardner loop in 50 ms blocks, handing the
// tracker the loop's bookkeeping after each; locked(sample) says whether
// the caller believes the loop is on a carrier at that sample.
func runTracker(tr *ClockRateTracker, iq []complex64, sps float64, locked func(sample int) bool) {
	g := NewGardner(sps, trackerLoopGain)
	var syms []complex64
	var samples, symbols int64
	const chunk = 2400
	for i := 0; i < len(iq); i += chunk {
		part := iq[i:min(i+chunk, len(iq))]
		syms = g.Process(syms, part)
		samples += int64(len(part))
		symbols += int64(len(syms))
		tr.Observe(symbols, float64(samples)+g.Mu(), locked(i+len(part)))
	}
}

// TestClockRateTrackerLeavesOutTheSettling: a first-order loop follows a
// rate offset with a phase lag that takes about half a second to build, and
// a line fitted while it builds reads low. The tracker leaves the first
// 1.5 s of a stretch out and reads a true 30 ppm to within 2 % (what is
// left of the lag's build-up) plus the noise; the same number of seconds
// fitted from the first block reads it more than 1.5 ppm short.
func TestClockRateTrackerLeavesOutTheSettling(t *testing.T) {
	const sps, rate = 8.0, 48_000.0
	for _, want := range []float64{-30, 4.4, 30} {
		iq := offRateSymbols(6000*6, sps, want, []float64{-1, 1}, true, 0.05, 11)
		tr := NewClockRateTracker(rate, sps, 0)
		runTracker(tr, iq, sps, func(int) bool { return true })
		r, ok := tr.Reading()
		if !ok {
			t.Fatalf("%+.1f ppm: no reading from a 6 s stretch", want)
		}
		got, span := r.PPM, r.SpanSeconds
		if r.ErrPPM < clockErrFloorPPM || r.ErrPPM > 1.5 {
			t.Errorf("%+.1f ppm: error estimate %.2f ppm on a clean stretch, want between the floor (%.1f) and 1.5", want, r.ErrPPM, clockErrFloorPPM)
		}
		if tol := 0.3 + 0.02*math.Abs(want); math.Abs(got-want) > tol {
			t.Errorf("%+.1f ppm: tracker read %+.2f over %.1f s, want within %.2f", want, got, span, tol)
		}
		if span < ClockRateMinSpanSeconds || span > 6-clockSettleSeconds {
			t.Errorf("%+.1f ppm: span %.2f s, want between %.1f and %.1f", want, span, ClockRateMinSpanSeconds, 6-clockSettleSeconds)
		}

		// The counterfactual: as long a stretch of the same stream, fitted
		// from the first block.
		if want != 30 {
			continue
		}
		g := NewGardner(sps, trackerLoopGain)
		bare := NewClockRate(sps)
		var syms []complex64
		var samples, symbols int64
		for i := 0; i < len(iq) && float64(samples) < span*rate; i += 2400 {
			part := iq[i:min(i+2400, len(iq))]
			syms = g.Process(syms, part)
			samples += int64(len(part))
			symbols += int64(len(syms))
			bare.Add(symbols, float64(samples)+g.Mu())
		}
		if b, _ := bare.PPM(); math.Abs(b-want) < 1.5 {
			t.Errorf("fitting from the first block read %+.2f: the settling no longer shows, so this test pins nothing", b)
		}
	}
}

// TestClockRateTrackerShortStretchReportsNothing: three seconds on a
// carrier is not a reading (1.5 s to settle, 0.75 s held back).
func TestClockRateTrackerShortStretchReportsNothing(t *testing.T) {
	const sps, rate = 8.0, 48_000.0
	iq := offRateSymbols(6000*3, sps, 20, []float64{-1, 1}, true, 0.05, 5)
	tr := NewClockRateTracker(rate, sps, 0)
	runTracker(tr, iq, sps, func(int) bool { return true })
	if r, ok := tr.Reading(); ok {
		t.Fatalf("a 3 s stretch read %+.2f ppm over %.2f s, want no reading", r.PPM, r.SpanSeconds)
	}
}

// TestClockRateTrackerDropsTheTailAfterCarrierLoss: the transmitter unkeys
// at 7 s and the caller only learns half a second later, the loop running
// on noise in between. The points of that half second were held back and
// are dropped, so the reading is the carrier's.
func TestClockRateTrackerDropsTheTailAfterCarrierLoss(t *testing.T) {
	const sps, rate = 8.0, 48_000.0
	const want = 12.0
	iq := offRateSymbols(6000*7, sps, want, []float64{-1, 1}, true, 0.05, 21)
	rng := rand.New(rand.NewSource(9))
	keyed := len(iq)
	for i := 0; i < 3*48_000; i++ {
		iq = append(iq, complex(float32(rng.NormFloat64()*0.5), float32(rng.NormFloat64()*0.5)))
	}
	tr := NewClockRateTracker(rate, sps, 0)
	runTracker(tr, iq, sps, func(sample int) bool { return sample < keyed+24_000 })
	r, ok := tr.Reading()
	if !ok {
		t.Fatal("no reading from a 7 s transmission")
	}
	got, span := r.PPM, r.SpanSeconds
	if math.Abs(got-want) > 0.6 {
		t.Errorf("read %+.2f ppm over %.2f s, want %+.1f within 0.6", got, span, want)
	}
	if span > 7-clockSettleSeconds {
		t.Errorf("span %.2f s reaches past the transmission's own %.2f s", span, 7-clockSettleSeconds)
	}

}

// TestClockRateTrackerKeepsTheBestStretch: two transmissions with a gap
// between them are two stretches, and an unwindowed tracker reports the one
// with the smaller error estimate: here the longer one.
func TestClockRateTrackerKeepsTheBestStretch(t *testing.T) {
	const sps, rate = 8.0, 48_000.0
	first := offRateSymbols(6000*5, sps, 8, []float64{-1, 1}, true, 0.05, 31)
	second := offRateSymbols(6000*9, sps, 8, []float64{-1, 1}, true, 0.05, 32)
	rng := rand.New(rand.NewSource(4))
	iq := append([]complex64{}, first...)
	gapFrom := len(iq)
	for i := 0; i < 2*48_000; i++ {
		iq = append(iq, complex(float32(rng.NormFloat64()*0.5), float32(rng.NormFloat64()*0.5)))
	}
	gapTo := len(iq)
	iq = append(iq, second...)
	tr := NewClockRateTracker(rate, sps, 0)
	runTracker(tr, iq, sps, func(sample int) bool { return sample <= gapFrom || sample > gapTo+12_000 })
	r, ok := tr.Reading()
	if !ok {
		t.Fatal("no reading")
	}
	got, span := r.PPM, r.SpanSeconds
	if span < 5.5 || span > 9-clockSettleSeconds {
		t.Errorf("span %.2f s, want the second transmission's (about %.1f s)", span, 9-clockSettleSeconds-clockHoldbackSeconds)
	}
	if math.Abs(got-8) > 0.5 {
		t.Errorf("read %+.2f ppm, want +8 within 0.5", got)
	}
}

// TestClockRateTrackerWindowReportsTheLatestWindow: a windowed tracker (a
// control channel locked for hours) reports its latest full window, so a
// clock that moved shows.
func TestClockRateTrackerWindowReportsTheLatestWindow(t *testing.T) {
	const sps, rate = 8.0, 48_000.0
	a := offRateSymbols(6000*12, sps, 5, []float64{-1, 1}, true, 0.05, 41)
	tr := NewClockRateTracker(rate, sps, 4)
	runTracker(tr, a, sps, func(int) bool { return true })
	r, ok := tr.Reading()
	if !ok {
		t.Fatal("no reading from 12 s")
	}
	got, span := r.PPM, r.SpanSeconds
	if span < 4 || span > 4.2 {
		t.Errorf("span %.2f s, want one 4 s window", span)
	}
	if math.Abs(got-5) > 0.5 {
		t.Errorf("read %+.2f ppm, want +5 within 0.5", got)
	}
	tr.Reset()
	if _, ok := tr.Reading(); ok {
		t.Error("a reading survived Reset")
	}
}

// holeIn returns iq with n samples cut out at fraction at of its length: a
// chunk the SDR's driver, a queue or the USB bus lost.
func holeIn(iq []complex64, at float64, n int) []complex64 {
	cut := int(float64(len(iq)) * at)
	return append(append([]complex64{}, iq[:cut]...), iq[cut+n:]...)
}

// TestClockRateTrackerErrCoversLostSamples is the reason a reading carries
// an error estimate. Samples lost upstream shorten the stream by a length
// that is no whole number of symbols, so the loop comes back up to half a
// symbol from where the line says it should be, and a line fitted across
// that step is wrong by 1.5 x step / length: here 0 ppm reads several ppm
// off, on a stretch that looks as long and as locked as any. A caller that
// knows of the loss calls Break; when nobody counted it, the estimate has
// to say that the number cannot be trusted.
func TestClockRateTrackerErrCoversLostSamples(t *testing.T) {
	const sps, rate = 8.0, 48_000.0
	clean := offRateSymbols(6000*12, sps, 0, []float64{-1, 1}, true, 0.05, 51)

	tr := NewClockRateTracker(rate, sps, 0)
	runTracker(tr, clean, sps, func(int) bool { return true })
	whole, ok := tr.Reading()
	if !ok || math.Abs(whole.PPM) > 0.5 || whole.ErrPPM > 1 {
		t.Fatalf("the clean stream reads %+.2f ± %.2f ppm (ok=%v), want 0 within 0.5 and an error under 1", whole.PPM, whole.ErrPPM, ok)
	}

	for _, lost := range []int{16384 + 3, 16384 + 4, 4096 + 5, 360 + 2} {
		for _, at := range []float64{0.5, 0.65} {
			iq := holeIn(clean, at, lost)

			// Nobody says anything: the one stretch spans the hole.
			tr := NewClockRateTracker(rate, sps, 0)
			runTracker(tr, iq, sps, func(int) bool { return true })
			r, ok := tr.Reading()
			if ok && math.Abs(r.PPM) > 0.85*r.ErrPPM {
				t.Errorf("%d samples lost at %.2f, unreported: read %+.2f ppm with an error estimate of %.2f, which does not cover it with room to spare", lost, at, r.PPM, r.ErrPPM)
			}
			unreported := r

			// The caller knows (a drop counter moved) and breaks the
			// stretch: the reading is the clean side's again.
			cut := int(float64(len(clean)) * at)
			tr = NewClockRateTracker(rate, sps, 0)
			broke := false
			g := NewGardner(sps, trackerLoopGain)
			var syms []complex64
			var samples, symbols int64
			for i := 0; i < len(iq); i += 2400 {
				part := iq[i:min(i+2400, len(iq))]
				syms = g.Process(syms, part)
				samples += int64(len(part))
				symbols += int64(len(syms))
				if !broke && i+len(part) > cut {
					broke = true
					tr.Break()
				}
				tr.Observe(symbols, float64(samples)+g.Mu(), true)
			}
			r, ok = tr.Reading()
			if !ok {
				t.Errorf("%d samples lost at %.2f, reported: no reading from the clean stretches either side", lost, at)
				continue
			}
			if math.Abs(r.PPM) > 0.7 || r.ErrPPM > 1.5 {
				t.Errorf("%d samples lost at %.2f, reported: read %+.2f ± %.2f ppm, want 0 within 0.7 and an error under 1.5", lost, at, r.PPM, r.ErrPPM)
			}
			t.Logf("%5d samples lost at %.2f: unreported %+6.2f ± %5.2f ppm (ok=%v), reported %+.2f ± %.2f ppm over %.1f s",
				lost, at, unreported.PPM, unreported.ErrPPM, ok, r.PPM, r.ErrPPM, r.SpanSeconds)
		}
	}
}

// TestClockRateTrackerErrGrowsOnAWanderingLoop: a loop that wanders (a weak
// signal) fits a line as well as any, and the line is wrong. The estimate
// must grow with the wander, so that a consumer with a tolerance can leave
// such a reading alone.
func TestClockRateTrackerErrGrowsOnAWanderingLoop(t *testing.T) {
	const sps, rate = 8.0, 48_000.0
	var prev float64
	for i, noise := range []float64{0.05, 0.6, 1.2} {
		var worst, sumErr float64
		const runs = 6
		n := 0
		for seed := int64(0); seed < runs; seed++ {
			iq := offRateSymbols(6000*8, sps, 0, []float64{-1, 1}, true, noise, 60+seed)
			tr := NewClockRateTracker(rate, sps, 0)
			runTracker(tr, iq, sps, func(int) bool { return true })
			r, ok := tr.Reading()
			if !ok {
				continue
			}
			n++
			sumErr += r.ErrPPM
			worst = math.Max(worst, math.Abs(r.PPM)/r.ErrPPM)
		}
		if n == 0 {
			t.Fatalf("noise %.2f: no readings", noise)
		}
		mean := sumErr / float64(n)
		t.Logf("noise %.2f: mean error estimate %.2f ppm over %d runs, worst |reading| / estimate %.2f", noise, mean, n, worst)
		if worst > 1 {
			t.Errorf("noise %.2f: a reading sat %.2f error estimates from the truth", noise, worst)
		}
		if i > 0 && mean <= prev {
			t.Errorf("noise %.2f: mean error estimate %.2f ppm did not grow from %.2f", noise, mean, prev)
		}
		prev = mean
	}
}
