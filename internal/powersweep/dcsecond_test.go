package powersweep

import (
	"context"
	"io"
	"math"
	"math/cmplx"
	"math/rand"
	"testing"
	"time"
)

// airSignal is one transmission at a fixed frequency on the air.
type airSignal struct {
	hz, amp float64
	// fmHz wanders the carrier that far either side at 1 kHz, staying
	// inside a bin for a narrowband signal. spreadHz frequency-modulates
	// it with noise of that rms deviation instead: a spectrum a few bins
	// wide with its peak at hz, as a quiet broadcast station has.
	fmHz, spreadHz float64
}

// airSource is a zero-IF tuner on a band with signals in it: receiver
// noise, the tuner's own DC offset (steady, or jumping as an AGC moves it)
// and transmissions at fixed frequencies. A retune moves the transmissions
// across the baseband. The offset is the tuner's and stays at the centre.
type airSource struct {
	rate, noise float64
	dc          complex128 // the tuner's steady offset
	// jumpAmp / jumpEvery: an offset that takes a new, unrelated value
	// every jumpEvery samples on average (see jumpSource).
	jumpAmp, jumpEvery float64
	signals            []airSignal
	// gainAt, when set, is the gain the tuner picks at a tuning, as an
	// amplitude factor on the noise and on everything from the air.
	gainAt func(centerHz float64) float64

	center, gain float64
	n            int
	cur          complex128
	ph, wander   []float64
	rng          *rand.Rand
	tunes        []uint64
}

func (s *airSource) Tune(c uint64) error {
	s.center, s.n, s.cur = float64(c), 0, 0
	s.gain = 1
	if s.gainAt != nil {
		s.gain = s.gainAt(s.center)
	}
	s.tunes = append(s.tunes, c)
	return nil
}

func (s *airSource) Capture(_ context.Context, n int) ([]complex64, error) {
	if s.ph == nil {
		s.ph, s.wander = make([]float64, len(s.signals)), make([]float64, len(s.signals))
	}
	// The noise that spreads a signal is low-passed at 5 kHz.
	const pole = 0.0065 // 2π·5 kHz / 4.8 MS/s
	out := make([]complex64, n)
	for i := range out {
		v := complex(s.rng.NormFloat64()*s.noise, s.rng.NormFloat64()*s.noise)
		for k, sig := range s.signals {
			f := sig.hz - s.center
			if math.Abs(f) >= s.rate/2 {
				continue
			}
			if sig.fmHz != 0 {
				f += sig.fmHz * math.Sin(2*math.Pi*1000*float64(s.n)/s.rate)
			}
			if sig.spreadHz != 0 {
				// A one-pole low-pass of unit white noise has variance
				// pole/(2−pole); scale it to the rms deviation.
				s.wander[k] += pole * (s.rng.NormFloat64() - s.wander[k])
				f += sig.spreadHz * s.wander[k] / math.Sqrt(pole/(2-pole))
			}
			s.ph[k] += 2 * math.Pi * f / s.rate
			v += complex(sig.amp, 0) * cmplx.Exp(complex(0, s.ph[k]))
		}
		v *= complex(s.gain, 0)
		if s.jumpAmp != 0 && (s.cur == 0 || s.rng.Float64() < 1/s.jumpEvery) {
			s.cur = complex(s.rng.NormFloat64(), s.rng.NormFloat64()) * complex(s.jumpAmp/math.Sqrt2, 0)
		}
		out[i] = complex64(v + s.dc + s.cur)
		s.n++
	}
	return out, nil
}

// heldGainSource is an airSource behind a gain hold: Tune lets the tuner
// pick a gain, TuneSameGain keeps it.
type heldGainSource struct {
	*airSource
	same []uint64
}

func (s *heldGainSource) TuneSameGain(c uint64) error {
	s.center, s.n, s.cur = float64(c), 0, 0
	s.same = append(s.same, c)
	return nil
}

// oneHopPlan is one hop of the #1230 layout: 4.8 MS/s, 512-point FFT, 384
// bins, centred on 89.8 MHz.
func oneHopPlan(t *testing.T) Plan {
	t.Helper()
	p, err := NewPlan(Range{LowHz: 88e6, HighHz: 91.6e6, BinHz: 10e3}, 4_800_000, 0.25)
	if err != nil || len(p.Hops) != 1 || p.FFTSize != 512 || p.HopBins != 384 {
		t.Fatalf("plan: %v (%d hops, %d-point FFT, %d bins)", err, len(p.Hops), p.FFTSize, p.HopBins)
	}
	return p
}

func sweepOne(t *testing.T, src Source, p Plan, in Integration) Row {
	t.Helper()
	if in.Samples == 0 {
		in.Samples = 2000 * p.FFTSize
	}
	rows, err := Sweep(context.Background(), src, p, in, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	return rows[0]
}

// trioDiff returns the largest difference between two rows' three centre
// bins, in dB.
func trioDiff(got, want Row) float64 {
	c := len(want.DB) / 2
	worst := 0.0
	for k := c - 1; k <= c+1; k++ {
		worst = math.Max(worst, math.Abs(float64(got.DB[k]-want.DB[k])))
	}
	return worst
}

// TestSecondLookTellsTheTunersLineFromASignal is the #1230 regression for
// the question the first look cannot answer.
//
// The reporter checked by ear the hops `power` had called "a signal on the
// centre" and heard no station on three of them, so the verdict looked
// wrong; and one hop it had called "a line like the tuner's" turned out,
// from his own second sweep at another rate, to hold a weak station that
// -fill-dc would have erased. Three bins at one tuning cannot tell the two
// apart. Measured again with the tuner a quarter of a hop away, they can:
// what is on the air is still at its frequency, what the tuner made is
// not.
//
// Each scene is run as the sweep ran before (where it is wrong, the test
// says how) and with the second look.
func TestSecondLookTellsTheTunersLineFromASignal(t *testing.T) {
	p := oneHopPlan(t)
	const noise = 0.003
	centre := float64(p.Hops[0].CenterHz)
	shift := float64(p.HopBins/4) * p.BinHz
	at := func(overDB float64) float64 { return dcAmp(overDB, noise, p.FFTSize) }
	// A narrowband transmission on the hop's centre, 8 dB over the noise.
	narrow := airSignal{hz: centre, amp: at(8), fmHz: 3000}

	t.Run("the tuner's line that moved, nothing on the air", func(t *testing.T) {
		src := func() *airSource {
			return &airSource{rate: p.SampleRateHz, noise: noise, jumpAmp: at(10), jumpEvery: 4 * float64(p.FFTSize), rng: rand.New(rand.NewSource(31))}
		}
		before := sweepOne(t, src(), p, Integration{})
		if peak, _ := centreOverFloor(before); peak < 6 || before.DC.Finding != DCLineLeft {
			t.Fatalf("without the second look: centre %.1f dB over the floor, finding %q; the fixture should leave the reported line", peak, before.DC.Finding)
		}
		s := src()
		got := sweepOne(t, s, p, Integration{CheckDC: true})
		if got.DC.Second != DCSecondTuner {
			t.Errorf("second look: %q (%.1f dB over the bins around it), want the tuner's", got.DC.Second, got.DC.SecondOverDB)
		}
		if peak, c := centreOverFloor(got); peak > 1 || c < -1 {
			t.Errorf("with the second look the centre bins stand %.1f dB over the floor (centre %+.1f dB), want the noise that is there", peak, c)
		}
		if len(s.tunes) != 2 || float64(s.tunes[1]) != centre+shift || got.DC.SecondShiftHz != shift {
			t.Errorf("tuned %v (shift reported %.0f Hz), want the hop and then %.0f Hz higher", s.tunes, got.DC.SecondShiftHz, shift)
		}
		if got.DC.SecondSamples == 0 || got.DC.SecondSamples > got.Samples/3 {
			t.Errorf("the second look integrated %d samples beside the hop's %d, want about a quarter", got.DC.SecondSamples, got.Samples)
		}
	})

	t.Run("a narrowband signal on the centre", func(t *testing.T) {
		src := func() *airSource {
			return &airSource{rate: p.SampleRateHz, noise: noise, signals: []airSignal{narrow}, rng: rand.New(rand.NewSource(32))}
		}
		truth := sweepOne(t, src(), p, Integration{KeepDC: true})
		filled := sweepOne(t, src(), p, Integration{FillDC: true})
		c := len(truth.DB) / 2
		if !filled.DC.Filled || truth.DB[c]-filled.DB[c] < 5 {
			t.Fatalf("FillDC alone: centre %.1f dBFS against %.1f on the air (filled %v); the fixture should be a signal fill erases",
				filled.DB[c], truth.DB[c], filled.DC.Filled)
		}
		// With both asked for, the second look decides and nothing is filled.
		got := sweepOne(t, src(), p, Integration{CheckDC: true, FillDC: true})
		if got.DC.Second != DCSecondOnAir || got.DC.Filled {
			t.Errorf("second look: %q (filled %v), want on the air and not filled in", got.DC.Second, got.DC.Filled)
		}
		if d := trioDiff(got, truth); d > 1 {
			t.Errorf("the signal's bins differ by %.1f dB from what is on the air", d)
		}
		if math.Abs(got.DC.SecondOverDB-8) > 1.5 {
			t.Errorf("the second look found it %.1f dB over the bins around it, want about 8", got.DC.SecondOverDB)
		}
	})

	t.Run("a signal under the tuner's line that moved", func(t *testing.T) {
		weak := narrow
		weak.amp = at(6)
		truth := sweepOne(t, &airSource{rate: p.SampleRateHz, noise: noise, signals: []airSignal{weak}, rng: rand.New(rand.NewSource(33))},
			p, Integration{KeepDC: true})
		src := func() *airSource {
			return &airSource{rate: p.SampleRateHz, noise: noise, signals: []airSignal{weak},
				jumpAmp: at(10), jumpEvery: 4 * float64(p.FFTSize), rng: rand.New(rand.NewSource(33))}
		}
		c := len(truth.DB) / 2
		before := sweepOne(t, src(), p, Integration{})
		if before.DB[c]-truth.DB[c] < 2 {
			t.Fatalf("without the second look the centre reads %.1f dBFS and the signal is %.1f: the fixture should have the line on top of it",
				before.DB[c], truth.DB[c])
		}
		got := sweepOne(t, src(), p, Integration{CheckDC: true})
		if got.DC.Second != DCSecondOnAir {
			t.Errorf("second look: %q, want on the air", got.DC.Second)
		}
		if d := trioDiff(got, truth); d > 1 {
			t.Errorf("the centre bins differ by %.1f dB from the signal alone (centre %.1f dBFS, want %.1f)", d, got.DB[c], truth.DB[c])
		}
	})

	t.Run("an unmodulated carrier exactly on the centre", func(t *testing.T) {
		carrier := airSignal{hz: centre, amp: at(9)}
		truth := sweepOne(t, &airSource{rate: p.SampleRateHz, noise: noise, signals: []airSignal{carrier}, rng: rand.New(rand.NewSource(34))},
			p, Integration{KeepDC: true})
		src := func() *airSource {
			return &airSource{rate: p.SampleRateHz, noise: noise, signals: []airSignal{carrier},
				dc: cmplx.Rect(at(11), 0.7), rng: rand.New(rand.NewSource(34))}
		}
		c := len(truth.DB) / 2
		// It stands as still as the tuner's line and goes with it: the
		// removal's stated blind spot.
		before := sweepOne(t, src(), p, Integration{})
		if truth.DB[c]-before.DB[c] < 5 {
			t.Fatalf("without the second look the carrier reads %.1f dBFS of its %.1f: the fixture should lose it with the line", before.DB[c], truth.DB[c])
		}
		got := sweepOne(t, src(), p, Integration{CheckDC: true})
		if got.DC.Second != DCSecondOnAir {
			t.Errorf("second look: %q, want on the air", got.DC.Second)
		}
		if d := trioDiff(got, truth); d > 1 {
			t.Errorf("the carrier's bins differ by %.1f dB from the carrier alone (centre %.1f dBFS, want %.1f)", d, got.DB[c], truth.DB[c])
		}
	})

	t.Run("a weak station a few bins wide", func(t *testing.T) {
		// As the reporter's stations were: a peak that falls off over three
		// or four bins, a few dB over the receiver's floor.
		// Its power is spread over about three bins.
		station := airSignal{hz: centre, amp: at(9), spreadHz: 12000}
		src := func(jump float64) *airSource {
			return &airSource{rate: p.SampleRateHz, noise: noise, signals: []airSignal{station},
				jumpAmp: jump, jumpEvery: 4 * float64(p.FFTSize), rng: rand.New(rand.NewSource(35))}
		}
		truth := sweepOne(t, src(0), p, Integration{KeepDC: true})
		_, over := centreOverFloor(truth)
		if over < 3 || over > 7 {
			t.Fatalf("the station stands %.1f dB over the floor; the fixture wants a weak one, 3 to 7 dB", over)
		}
		got := sweepOne(t, src(at(8)), p, Integration{CheckDC: true})
		if got.DC.Second != DCSecondOnAir {
			t.Errorf("second look: %q (%.1f dB over the bins around it), want on the air", got.DC.Second, got.DC.SecondOverDB)
		}
		if d := trioDiff(got, truth); d > 1 {
			t.Errorf("the station's centre bins differ by %.1f dB from the station alone", d)
		}
	})
}

// TestSecondLookLeavesACleanHopAsItWas: a steady offset is removed outright
// and the second look only confirms that nothing on the air went with it;
// the first look's longer measurement stays, bin for bin. A hop with
// nothing at its centre at all is not measured twice.
func TestSecondLookLeavesACleanHopAsItWas(t *testing.T) {
	p := oneHopPlan(t)
	const noise = 0.003
	steady := func() *airSource {
		return &airSource{rate: p.SampleRateHz, noise: noise, dc: cmplx.Rect(dcAmp(11, noise, p.FFTSize), 0.7), rng: rand.New(rand.NewSource(41))}
	}
	plain := sweepOne(t, steady(), p, Integration{})
	got := sweepOne(t, steady(), p, Integration{CheckDC: true})
	if got.DC.Finding != DCClean || got.DC.Second != DCSecondTuner {
		t.Errorf("a steady offset: finding %q, second look %q; want clean and the tuner's", got.DC.Finding, got.DC.Second)
	}
	for k := range plain.DB {
		if plain.DB[k] != got.DB[k] {
			t.Fatalf("bin %d reads %.2f dBFS with the second look and %.2f without: a clean hop with nothing on the air must keep its measurement",
				k, got.DB[k], plain.DB[k])
		}
	}

	quiet := &airSource{rate: p.SampleRateHz, noise: noise, rng: rand.New(rand.NewSource(42))}
	got = sweepOne(t, quiet, p, Integration{CheckDC: true})
	if got.DC.Second != DCSecondNone || len(quiet.tunes) != 1 {
		t.Errorf("nothing at the centre: second look %q after %d tunings, want none and one", got.DC.Second, len(quiet.tunes))
	}

	// KeepDC switches the second look off with the removal.
	kept := steady()
	got = sweepOne(t, kept, p, Integration{CheckDC: true, KeepDC: true})
	if got.DC.Second != DCSecondNone || len(kept.tunes) != 1 {
		t.Errorf("with the DC line kept: second look %q after %d tunings, want none and one", got.DC.Second, len(kept.tunes))
	}
}

// TestSecondLookIsLevelledAgainstTheFirst: an AGC handed back for a retune
// may settle on another gain, and the tuner's response is not the same a
// quarter of a hop away. The second look's bins are set to the first
// look's level by the bins the two share, so the row reads at one level. A
// source that can retune without letting go of its gain is asked to.
func TestSecondLookIsLevelledAgainstTheFirst(t *testing.T) {
	p := oneHopPlan(t)
	const noise = 0.003
	centre := float64(p.Hops[0].CenterHz)
	signal := airSignal{hz: centre, amp: dcAmp(8, noise, p.FFTSize), fmHz: 3000}
	src := func() *airSource {
		return &airSource{rate: p.SampleRateHz, noise: noise, signals: []airSignal{signal}, rng: rand.New(rand.NewSource(51)),
			// 6 dB more gain anywhere but on the hop's own tuning.
			gainAt: func(c float64) float64 {
				if c == centre {
					return 1
				}
				return 2
			}}
	}
	truth := sweepOne(t, src(), p, Integration{KeepDC: true})

	plain := src()
	got := sweepOne(t, plain, p, Integration{CheckDC: true})
	if got.DC.Second != DCSecondOnAir {
		t.Fatalf("second look: %q, want on the air", got.DC.Second)
	}
	if len(plain.tunes) != 2 {
		t.Fatalf("tuned %d times, want the hop and its second look", len(plain.tunes))
	}
	if d := trioDiff(got, truth); d > 1 {
		t.Errorf("with 6 dB more gain at the second tuning the centre bins are %.1f dB off the hop's own level", d)
	}

	held := &heldGainSource{airSource: src()}
	got = sweepOne(t, held, p, Integration{CheckDC: true})
	if len(held.tunes) != 1 || len(held.same) != 1 || float64(held.same[0]) != centre+float64(p.HopBins/4)*p.BinHz {
		t.Errorf("a source with a gain hold: Tune %v, TuneSameGain %v; want the second look through TuneSameGain", held.tunes, held.same)
	}
	if d := trioDiff(got, truth); d > 1 || got.DC.Second != DCSecondOnAir {
		t.Errorf("with the gain held: %q, centre bins %.1f dB off", got.DC.Second, d)
	}
}

// TestSecondLookNeedsRoom: a quarter of the hop has to clear the bins the
// two looks are levelled on. Below secondLookMinBins there is no second
// look and FillDC does what it did.
func TestSecondLookNeedsRoom(t *testing.T) {
	p, err := NewPlan(Range{LowHz: 88e6, HighHz: 88.048e6, BinHz: 2000}, 64000, 0.25)
	if err != nil {
		t.Fatal(err)
	}
	if p.CanCheckDC() || p.HopBins >= secondLookMinBins {
		t.Fatalf("plan with %d bins a hop: want one too narrow for a second look", p.HopBins)
	}
	const noise = 0.003
	src := &airSource{rate: p.SampleRateHz, noise: noise, jumpAmp: dcAmp(10, noise, p.FFTSize), jumpEvery: 4 * float64(p.FFTSize), rng: rand.New(rand.NewSource(61))}
	rows, err := Sweep(context.Background(), src, p, Integration{Samples: 4000 * p.FFTSize, CheckDC: true, FillDC: true}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(src.tunes) != len(p.Hops) {
		t.Errorf("tuned %d times for %d hops, want no second look", len(src.tunes), len(p.Hops))
	}
	for h, row := range rows {
		if row.DC.Second != DCSecondNone || !row.DC.Filled {
			t.Errorf("hop %d: second look %q, filled %v; want none and the line filled in", h, row.DC.Second, row.DC.Filled)
		}
	}
}

// TestSecondLookGoesDownAtTheTopOfTheRange: where a quarter of a hop higher
// is past the top of the source's tuning (a HackRF's 6 GHz; here
// MaxNarrowTuneHz, the top of a receiver tuned through a uint32), the second
// look is taken a quarter of a hop lower.
func TestSecondLookGoesDownAtTheTopOfTheRange(t *testing.T) {
	p, err := NewPlan(Range{LowHz: 4.2925e9, HighHz: 4.2961e9, BinHz: 10e3}, 4_800_000, 0.25)
	if err != nil || len(p.Hops) != 1 {
		t.Fatalf("plan: %v (%d hops)", err, len(p.Hops))
	}
	centre := float64(p.Hops[0].CenterHz)
	shift := float64(p.HopBins/4) * p.BinHz
	const top = math.MaxUint32
	if centre+shift <= top {
		t.Fatalf("hop centre %.0f Hz: want one whose second look does not fit above it", centre)
	}
	const noise = 0.003
	src := &airSource{rate: p.SampleRateHz, noise: noise, rng: rand.New(rand.NewSource(71)),
		signals: []airSignal{{hz: centre, amp: dcAmp(8, noise, p.FFTSize), fmHz: 3000}}}
	truth := sweepOne(t, &airSource{rate: p.SampleRateHz, noise: noise, rng: rand.New(rand.NewSource(71)), signals: src.signals},
		p, Integration{KeepDC: true})
	got := sweepOne(t, src, p, Integration{CheckDC: true, MaxTuneHz: top})
	if got.DC.SecondShiftHz != -shift || len(src.tunes) != 2 || float64(src.tunes[1]) != centre-shift {
		t.Errorf("tuned %v (shift %.0f Hz), want the second look %.0f Hz lower", src.tunes, got.DC.SecondShiftHz, shift)
	}
	if d := trioDiff(got, truth); d > 1 || got.DC.Second != DCSecondOnAir {
		t.Errorf("second look from below: %q, centre bins %.1f dB off", got.DC.Second, d)
	}
}

// TestSecondLookHasAQuarterOfTheBudget: on a CPU that cannot keep up, the
// hop stops at its budget and the second look at a quarter of it, so a
// sweep with second looks still ends on time.
func TestSecondLookHasAQuarterOfTheBudget(t *testing.T) {
	p := oneHopPlan(t)
	const noise = 0.003
	clock := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	air := &airSource{rate: p.SampleRateHz, noise: noise, jumpAmp: dcAmp(10, noise, p.FFTSize), jumpEvery: 4 * float64(p.FFTSize), rng: rand.New(rand.NewSource(81))}
	src := &pacedSource{Source: air, rate: p.SampleRateHz, speed: 0.5, clock: &clock}
	start := clock
	in := Integration{Samples: int(p.SampleRateHz), Budget: time.Second, CheckDC: true, Now: func() time.Time { return clock }}
	rows, err := Sweep(context.Background(), src, p, in, start)
	if err != nil {
		t.Fatal(err)
	}
	// Each of the two integrations may overshoot by one capture block.
	block := time.Duration(float64(captureBlock) / p.SampleRateHz / 0.5 * float64(time.Second))
	if elapsed, limit := clock.Sub(start), time.Second+time.Second/secondLookShare+2*block; elapsed > limit {
		t.Errorf("the hop and its second look took %v, want ≤ %v", elapsed, limit)
	}
	d := rows[0].DC
	if d.Second != DCSecondTuner || d.SecondSamples < rows[0].Samples/6 || d.SecondSamples > rows[0].Samples/3 {
		t.Errorf("second look %q on %d samples beside the hop's %d, want about a quarter", d.Second, d.SecondSamples, rows[0].Samples)
	}
}

// pacedSource delivers another source's samples at a fraction of real time
// on a fake clock (see slowSource).
type pacedSource struct {
	Source
	rate, speed float64
	clock       *time.Time
}

func (s *pacedSource) Capture(ctx context.Context, n int) ([]complex64, error) {
	*s.clock = s.clock.Add(time.Duration(float64(n) / s.rate / s.speed * float64(time.Second)))
	return s.Source.Capture(ctx, n)
}

// captureSource plays a capture as a tuner that can be retuned inside it:
// tuned away from the frequency the capture was made at, everything in it
// moves across the baseband by that much, as it does on the air. offset,
// when set, is this tuner's own DC offset, added after the retune.
type captureSource struct {
	iq         []complex64
	rate, home float64
	offset     func() complex128

	center float64
	pos    int
}

func (s *captureSource) Tune(c uint64) error { s.center = float64(c); return nil }

func (s *captureSource) Capture(_ context.Context, n int) ([]complex64, error) {
	if s.pos+n > len(s.iq) {
		return nil, io.ErrUnexpectedEOF
	}
	step := -2 * math.Pi * (s.center - s.home) / s.rate
	out := make([]complex64, n)
	for i := range out {
		v := complex128(s.iq[s.pos+i]) * cmplx.Rect(1, step*float64(s.pos+i))
		if s.offset != nil {
			v += s.offset()
		}
		out[i] = complex64(v)
	}
	s.pos += n
	return out, nil
}

// jumpingOffset returns an offset of rms amplitude amp that takes a new
// value every `every` samples on average.
func jumpingOffset(amp, every float64, seed int64) func() complex128 {
	rng := rand.New(rand.NewSource(seed))
	var cur complex128
	return func() complex128 {
		if cur == 0 || rng.Float64() < 1/every {
			cur = complex(rng.NormFloat64(), rng.NormFloat64()) * complex(amp/math.Sqrt2, 0)
		}
		return cur
	}
}

// TestRealAirSecondLook runs the second look on a real receiver's samples.
// The samples/mmr capture (RTL-SDR, 2.4 MS/s) has a narrowband channel on
// its centre that the first look cannot tell from a line the tuner left
// (TestRealAirChannelOnTheCentreIsWhyFillIsNotTheDefault): fill erases it.
// Retuned a quarter of a hop inside the capture, it is found again and
// kept, also with a moving tuner offset of the channel's own strength on
// top of it; and the same offset over a quiet stretch of the band is found
// to be nothing on the air.
func TestRealAirSecondLook(t *testing.T) {
	iq := loadCfile(t, "../../samples/mmr/mmr-s9-1.cfile")
	const (
		rate = 2_400_000.0
		home = 420_012_500.0
		n    = 1024
	)
	bin := rate / n
	plan := func(centreHz float64) Plan {
		low := centreHz - 384*bin
		p, err := NewPlan(Range{LowHz: low, HighHz: low + 768*bin, BinHz: bin}, rate, 0.25)
		if err != nil || len(p.Hops) != 1 || p.FFTSize != n || float64(p.Hops[0].CenterHz) != math.Round(centreHz) {
			t.Fatalf("plan at %.0f Hz: %v (%d hops, %d-point FFT, centre %d)", centreHz, err, len(p.Hops), p.FFTSize, p.Hops[0].CenterHz)
		}
		return p
	}
	run := func(p Plan, offset func() complex128, in Integration) Row {
		// 1600 frames for the hop and 400 for the second look, of the 2560.
		in.Samples = 1600 * n
		return sweepOne(t, &captureSource{iq: iq, rate: rate, home: home, offset: offset}, p, in)
	}

	t.Run("the channel on the centre", func(t *testing.T) {
		p := plan(home)
		truth := run(p, nil, Integration{KeepDC: true})
		c := len(truth.DB) / 2
		filled := run(p, nil, Integration{FillDC: true})
		if truth.DB[c]-filled.DB[c] < 10 {
			t.Fatalf("FillDC alone leaves the channel at %.1f dBFS of %.1f: it was expected to erase it", filled.DB[c], truth.DB[c])
		}
		got := run(p, nil, Integration{CheckDC: true, FillDC: true})
		if got.DC.Second != DCSecondOnAir {
			t.Errorf("second look: %q (%.1f dB over the bins around it), want on the air", got.DC.Second, got.DC.SecondOverDB)
		}
		if d := trioDiff(got, truth); d > 1 {
			t.Errorf("the channel's bins differ by %.1f dB from the capture's own (centre %.1f dBFS, want %.1f)", d, got.DB[c], truth.DB[c])
		}
		t.Logf("the channel: %.1f dBFS on the air, %.1f with fill, %.1f after the second look (%+.1f dB over the bins around it there)",
			truth.DB[c], filled.DB[c], got.DB[c], got.DC.SecondOverDB)

		// The same with this tuner's offset moving on top of it, three
		// times the channel's power (the removal still takes part of an
		// offset that jumps): a unit tone reads 0 dBFS, so an offset of
		// amplitude a reads a².
		amp := math.Sqrt(3 * math.Pow(10, float64(truth.DB[c])/10))
		before := run(p, jumpingOffset(amp, 4*n, 7), Integration{})
		if before.DB[c]-truth.DB[c] < 2 {
			t.Fatalf("with the offset on top the centre reads %.1f dBFS and the channel is %.1f: the fixture should read high", before.DB[c], truth.DB[c])
		}
		got = run(p, jumpingOffset(amp, 4*n, 7), Integration{CheckDC: true})
		if got.DC.Second != DCSecondOnAir {
			t.Errorf("under the offset, second look: %q, want on the air", got.DC.Second)
		}
		if d := trioDiff(got, truth); d > 1 {
			t.Errorf("under the offset the channel's bins differ by %.1f dB from the capture's own (centre %.1f dBFS, want %.1f)", d, got.DB[c], truth.DB[c])
		}
	})

	t.Run("a quiet stretch under a moving offset", func(t *testing.T) {
		// The quietest stretch of the band that leaves the hop inside it.
		a := newAccumulator(n)
		a.keepDC = true
		a.add(iq)
		db := a.dB(0, n)
		const quietBins = 20
		best, bestMax := -1, math.Inf(1)
		for c := n/2 + 3*quietBins; c < n/2+n/8; c++ {
			worst := math.Inf(-1)
			for _, v := range db[c-quietBins : c+quietBins+1] {
				worst = math.Max(worst, float64(v))
			}
			if worst < bestMax {
				best, bestMax = c, worst
			}
		}
		p := plan(home + float64(best-n/2)*bin)
		truth := run(p, nil, Integration{KeepDC: true})
		c := len(truth.DB) / 2
		if peak, _ := centreOverFloor(truth); peak > 3 {
			t.Skipf("no quiet stretch in this capture: the best stands %.1f dB over the floor", peak)
		}
		amp := math.Sqrt(10 * math.Pow(10, float64(truth.DB[c])/10))
		before := run(p, jumpingOffset(amp, 4*n, 9), Integration{})
		if before.DB[c]-truth.DB[c] < 5 || before.DC.Finding != DCLineLeft {
			t.Fatalf("the offset over the quiet stretch: centre %.1f dBFS over %.1f, finding %q; the fixture should leave a line",
				before.DB[c], truth.DB[c], before.DC.Finding)
		}
		got := run(p, jumpingOffset(amp, 4*n, 9), Integration{CheckDC: true})
		if got.DC.Second != DCSecondTuner {
			t.Errorf("second look: %q (%.1f dB over the bins around it), want the tuner's", got.DC.Second, got.DC.SecondOverDB)
		}
		if d := trioDiff(got, truth); d > 1.5 {
			t.Errorf("the centre bins are %.1f dB off the quiet stretch itself (centre %.1f dBFS, want %.1f)", d, got.DB[c], truth.DB[c])
		}
		t.Logf("the quiet stretch: %.1f dBFS on the air, %.1f under the offset, %.1f after the second look (%+.1f dB over the bins around it there)",
			truth.DB[c], before.DB[c], got.DB[c], got.DC.SecondOverDB)
	})
}
