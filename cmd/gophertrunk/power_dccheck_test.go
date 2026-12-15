package main

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"log/slog"
	"math"
	"math/cmplx"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/powersweep"
)

// fmBandSource is the #1230 scene: a zero-IF tuner whose DC offset keeps
// moving (so the removal leaves a line at the centre of every hop), on a
// band where some of the hop centres also hold a station. A station is a
// narrowband carrier at a fixed frequency, overDB over the noise in its
// bin; a retune moves it across the baseband, and leaves the tuner's
// offset at the centre.
type fmBandSource struct {
	rate     float64
	n        int // FFT size the levels are set for
	offsetDB float64
	stations map[float64]float64 // Hz → dB over the noise

	center float64
	cur    complex128
	ph     map[float64]float64
	t      int
	rng    *rand.Rand
	tunes  []uint32
}

func (s *fmBandSource) amp(overDB float64) float64 {
	return math.Sqrt(math.Pow(10, overDB/10) * 2 * movingOffsetNoise * movingOffsetNoise * 1.5 / float64(s.n))
}

func (s *fmBandSource) Tune(c uint32) error {
	s.center, s.cur = float64(c), 0
	s.tunes = append(s.tunes, c)
	return nil
}

func (s *fmBandSource) Capture(_ context.Context, n int) ([]complex64, error) {
	if s.ph == nil {
		s.ph = map[float64]float64{}
	}
	type tone struct{ hz, amp float64 }
	var on []tone
	for hz, db := range s.stations {
		if math.Abs(hz-s.center) < s.rate/2 {
			on = append(on, tone{hz, s.amp(db)})
		}
	}
	offset := s.amp(s.offsetDB)
	out := make([]complex64, n)
	for i := range out {
		if s.cur == 0 || s.rng.Float64() < 1/(4*float64(s.n)) {
			s.cur = complex(s.rng.NormFloat64(), s.rng.NormFloat64()) * complex(offset/math.Sqrt2, 0)
		}
		v := s.cur + complex(s.rng.NormFloat64()*movingOffsetNoise, s.rng.NormFloat64()*movingOffsetNoise)
		for _, tn := range on {
			// 3 kHz of wander at 1 kHz: modulated, and inside its bin.
			f := tn.hz - s.center + 3000*math.Sin(2*math.Pi*1000*float64(s.t)/s.rate)
			s.ph[tn.hz] += 2 * math.Pi * f / s.rate
			v += complex(tn.amp, 0) * cmplx.Exp(complex(0, s.ph[tn.hz]))
		}
		out[i] = complex64(v)
		s.t++
	}
	return out, nil
}

// TestRunPowerSweepsDCCheck is the #1230 follow-up of 4 Dec. `power` had
// told the reporter that four hops of his PlutoSky sweep held "a signal on
// the centre". He checked each by ear on another receiver, heard a station
// on one, and concluded the other verdicts were wrong; they were not (his
// own sweep at another rate shows the same stations away from any hop
// centre), but nothing `power` printed let him check. And for the one hop
// it reported as a line the tuner left, it offered -fill-dc, which would
// have erased the weak station that was there.
//
// With -dc-check the hops are measured a second time with the tuner moved
// and the note carries the result: which centres hold something on the
// air and how far it stands out, and which held only the tuner's line. The
// CSV keeps the stations and loses the lines.
func TestRunPowerSweepsDCCheck(t *testing.T) {
	plan := plutoFMPlan(t)
	newSrc := func() *fmBandSource {
		return &fmBandSource{rate: plan.SampleRateHz, n: plan.FFTSize, offsetDB: 10, rng: rand.New(rand.NewSource(17)),
			// A weak station and a strong one, each exactly on a hop centre.
			stations: map[float64]float64{97.0e6: 8, 100.6e6: 20}}
	}
	run := func(in powersweep.Integration, sched powerSchedule) (csv, notes string, src *fmBandSource) {
		src = newSrc()
		in.Samples = 1600 * plan.FFTSize
		clock := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
		var out, nb bytes.Buffer
		w := bufio.NewWriter(&out)
		err := runPowerSweeps(context.Background(), src, plan, in, sched, w, &nb,
			func() time.Time { return clock },
			func(_ context.Context, d time.Duration) error { clock = clock.Add(d); return nil }, nil)
		if err != nil {
			t.Fatal(err)
		}
		return out.String(), nb.String(), src
	}

	// As it was: a line on every hop, and the weak station's hop looks like
	// the empty ones.
	csv, notes, _ := run(powersweep.Integration{}, powerSchedule{every: time.Second, single: true})
	before := csvCentreOverMedian(t, csv, plan)
	for h, over := range before {
		if over < 5 {
			t.Fatalf("hop %d without -dc-check: the centre stands %.1f dB over the median; the fixture should leave a line on every hop", h, over)
		}
	}
	if !strings.Contains(notes, "-dc-check measures those hops a second time") {
		t.Errorf("the note about a line left does not offer -dc-check:\n%s", notes)
	}

	csv, notes, src := run(powersweep.Integration{CheckDC: true}, powerSchedule{every: time.Second, stopAfter: 2500 * time.Millisecond, dcReport: true})
	over := csvCentreOverMedian(t, csv, plan)
	if want := 3 * len(plan.Hops); len(over) != want {
		t.Fatalf("%d CSV lines, want %d (three sweeps)", len(over), want)
	}
	for i, o := range over {
		switch hop := i % len(plan.Hops); hop {
		case 2: // 97.0 MHz
			if math.Abs(o-8) > 1.5 {
				t.Errorf("CSV line %d (97.0 MHz): the weak station stands %.1f dB over the median, want its 8", i, o)
			}
		case 3: // 100.6 MHz
			if math.Abs(o-20) > 1.5 {
				t.Errorf("CSV line %d (100.6 MHz): the station stands %.1f dB over the median, want its 20", i, o)
			}
		default:
			if o > 1 {
				t.Errorf("CSV line %d: the centre stands %.1f dB over the median with nothing on the air there", i, o)
			}
		}
	}
	if got, want := len(src.tunes), 3*2*len(plan.Hops); got != want {
		t.Errorf("%d tunings, want %d (every hop and its second look)", got, want)
	}

	t.Logf("what a run prints:\n%s", strings.Join(strings.Split(notes, "\n")[:len(plan.Hops)+1], "\n"))
	if n := strings.Count(notes, "power: note"); n != 1 {
		t.Errorf("%d notes, want one for the run:\n%s", n, notes)
	}
	for _, want := range []string{
		"sweep 1: 6 of 6 hops had something at their centre and were measured a second time with the tuner 0.9000 MHz away (-dc-check)",
		"On the air (by how far it stands over the bins around it): 97.0000 MHz (+",
		"100.6000 MHz (+",
		"The tuner's own, not on the air: 89.8000 MHz, 93.4000 MHz, 104.2000 MHz, 107.8000 MHz.",
		"The centre bins of those hops are the second measurement's.",
	} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes lack %q:\n%s", want, notes)
		}
	}
	if strings.Contains(notes, "still at the centre") {
		t.Errorf("hops that were looked at twice are still reported as unexplained:\n%s", notes)
	}
	var report []string
	for _, l := range strings.Split(notes, "\n") {
		if strings.HasPrefix(l, "power: dc ") {
			report = append(report, l)
		}
	}
	if len(report) != 3*len(plan.Hops) {
		t.Fatalf("%d -dc-report lines, want %d:\n%s", len(report), 3*len(plan.Hops), notes)
	}
	for i, l := range report[:len(plan.Hops)] {
		want := "nothing stands there, so what the centre held was the tuner's"
		if i == 2 || i == 3 {
			want = "it stands there too, so it is on the air"
		}
		if !strings.Contains(l, "second look, tuned 0.9000 MHz higher: ") || !strings.HasSuffix(l, want) {
			t.Errorf("-dc-report line %d lacks the second look's result (%q):\n%s", i, want, l)
		}
	}
}

// TestPowerDCCheckNoteSaysWhenNothingIsOnTheAir: a run with -dc-check on a
// band with nothing at the hop centres says so once, and a run whose hops
// were all clean from the start says nothing.
func TestPowerDCCheckNoteSaysWhenNothingIsOnTheAir(t *testing.T) {
	plan := plutoFMPlan(t)
	rows := []powersweep.Row{
		{LowHz: 88e6, StepHz: plan.BinHz, DC: powersweep.DCLine{Measured: true, Second: powersweep.DCSecondTuner}},
		{LowHz: 91.6e6, StepHz: plan.BinHz, DC: powersweep.DCLine{Measured: true}},
	}
	note := powerDCCheckNote(2, rows, plan)
	if !strings.Contains(note, "sweep 2: 1 of 2 hops") || !strings.Contains(note, "Nothing on the air was found at any of them.") ||
		strings.Contains(note, "The tuner's own") || strings.Contains(note, "second measurement's") {
		t.Errorf("note for a removed line with nothing under it:\n%s", note)
	}
	if note := powerDCCheckNote(2, rows[1:], plan); note != "" {
		t.Errorf("a sweep with no second look got a note:\n%s", note)
	}
}

// TestPowerReserveSecondLookKeepsTheInterval: with -dc-check every hop may
// be measured twice. The hop's share of the interval must cover both
// retune settles, the hop's own integration and a second one a quarter as
// long, or a sweep of hops that all need the second look overruns -i.
func TestPowerReserveSecondLookKeepsTheInterval(t *testing.T) {
	const (
		rate   = 4_800_000
		hops   = 6
		settle = 50 * time.Millisecond
	)
	every := 6 * time.Second
	in := powerReserveSecondLook(powerIntegration(every, rate, hops, settle), rate, settle)
	if !in.CheckDC {
		t.Fatal("CheckDC not set")
	}
	if want := 720 * time.Millisecond; in.Budget != want {
		t.Errorf("hop budget %v, want %v", in.Budget, want)
	}
	if want := int(0.72 * rate); in.Samples != want {
		t.Errorf("hop asks for %d samples, want its budget's %d", in.Samples, want)
	}
	if whole := settle + in.Budget + settle + in.Budget/powerSecondLookShare; whole != every/hops {
		t.Errorf("a hop and its second look take %v of the hop's %v", whole, every/hops)
	}
	// A window too short for both keeps what it had.
	short := powerIntegration(120*time.Millisecond, rate, 2, settle)
	if got := powerReserveSecondLook(short, rate, settle); got.Budget != short.Budget || got.Samples != short.Samples || !got.CheckDC {
		t.Errorf("a 60 ms hop: budget %v / %d samples after reserving, want the %v / %d it had", got.Budget, got.Samples, short.Budget, short.Samples)
	}
}

// TestPowerDCCheckKeepsTheHeldGain: with -gain auto on a board whose AGC
// gain is held per hop, the second look must be measured at the hop's
// gain. Handing the gain back to the AGC for it (as an ordinary retune
// does) would start the offset moving again and measure the second look
// at another level.
func TestPowerDCCheckKeepsTheHeldGain(t *testing.T) {
	const rate = 600_000
	r, _ := powersweep.ParseRange("100.0M:100.9M:5k")
	plan, err := powersweep.NewPlan(r, rate, 0.25)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.CanCheckDC() {
		t.Fatalf("plan with %d bins a hop has no room for a second look", plan.HopBins)
	}
	const noise = 0.01
	srv := newFakeIIODBoard(t, 0)
	srv.noise = noise
	srv.dc = math.Sqrt(10 * 2 * noise * noise * 1.5 / float64(plan.FFTSize))
	srv.agcJumpFrames, srv.agcFFT, srv.agcGainDB = 4, plan.FFTSize, 41
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dev, _, err := openPowerDevice("", srv.ln.Addr().String(), "", log)
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	if err := dev.SetSampleRate(rate); err != nil {
		t.Fatal(err)
	}
	if err := dev.SetGain(-1); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	const settle = 60 * time.Millisecond
	src, err := newPowerIQSource(ctx, dev, rate, settle, log)
	if err != nil {
		t.Fatal(err)
	}
	var nb, out bytes.Buffer
	sweepSrc, hold := powerSweepSource(src, dev, -1, settle, &nb)
	if hold == nil {
		t.Fatal("no gain hold for an iio board at -gain auto")
	}
	if _, ok := sweepSrc.(powersweep.SameGainTuner); !ok {
		t.Fatal("the gain-holding source cannot retune without letting go of its gain")
	}
	sched := powerSchedule{every: time.Second, single: true, dcReport: true, fixedGain: true, heldGain: hold.gainAt}
	if err := runPowerSweeps(ctx, sweepSrc, plan, powersweep.Integration{Samples: 800 * plan.FFTSize, CheckDC: true}, sched,
		bufio.NewWriter(&out), &nb, time.Now, sleepCtx, nil); err != nil {
		t.Fatal(err)
	}
	notes := nb.String()
	if n := strings.Count(notes, "so what the centre held was the tuner's"); n != len(plan.Hops) {
		t.Errorf("%d of %d hops report a second look that found the tuner's line:\n%s", n, len(plan.Hops), notes)
	}
	srv.mu.Lock()
	modes, tunes := append([]string(nil), srv.modes...), len(srv.tunes)
	srv.mu.Unlock()
	// Start-up, then per hop: AGC before the retune, manual after it, and
	// nothing more for the second look.
	want := []string{"slow_attack"}
	for range plan.Hops {
		want = append(want, "slow_attack", "manual")
	}
	if strings.Join(modes, ",") != strings.Join(want, ",") {
		t.Errorf("gain_control_mode writes %v, want %v: the second look must not hand the gain back", modes, want)
	}
	if tunes < 2*len(plan.Hops) {
		t.Errorf("%d retunes for %d hops, want a second look on each", tunes, len(plan.Hops))
	}
}
