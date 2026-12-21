package espsdr

import (
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr/espsdrtest"
)

// surveyBoard is the fake board with a PLL that locks only at 1850–2750 MHz
// and tones at irregular spacing from 1800 to 2820 MHz, so every window holds
// something on the air and no two windows look alike.
func surveyBoard(t *testing.T) *espsdrtest.Board {
	b := espsdrtest.NewBoard(t)
	b.Lock = [][2]int{{1850, 2750}}
	b.ToneAmp = 0
	b.Noise = 0.01
	rng := rand.New(rand.NewPCG(7, 9))
	for f := 1800e6; f < 2820e6; f += 2.5e6 + rng.Float64()*2e6 {
		b.Tones = append(b.Tones, espsdrtest.Tone{Hz: f, Amp: 0.03 + 0.04*rng.Float64()})
	}
	return b
}

// TestSurveyFindsWhereThePLLLocks: where the board's PLL locks the spectrum
// moves with the tune; below the lock range and above it the LO stays where
// it last locked and the spectrum stays put. The step at the top edge reads
// stuck too, as documented: its second look is past the edge.
func TestSurveyFindsWhereThePLLLocks(t *testing.T) {
	b := surveyBoard(t)
	d := openFake(t, b, Spec{})
	if err := d.SetSampleRate(16_000_000); err != nil {
		t.Fatal(err)
	}
	var seen int
	steps, err := Survey(t.Context(), d, SurveyOptions{
		FromMHz: 1800, ToMHz: 2800, StepMHz: 50,
		Progress: func(SurveyStep) { seen++ },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 21 || seen != 21 {
		t.Fatalf("%d steps, %d reported, want 21", len(steps), seen)
	}
	for _, s := range steps {
		want := VerdictFollows
		if s.MHz < 1850 || s.MHz >= 2750 {
			want = VerdictStuck
		}
		if s.Verdict != want {
			t.Errorf("%d MHz: %v (best shift %.0f Hz, follow %.2f, still %.2f, peak %.1f dB), want %v",
				s.MHz, s.Verdict, s.BestShiftHz, s.FollowCorr, s.StillCorr, s.PeakDB, want)
		}
		if s.Verdict == VerdictFollows && math.Abs(s.BestShiftHz-2e6) > 2*16e6/surveyFFT {
			t.Errorf("%d MHz: best shift %.0f Hz, want the 2 MHz tune", s.MHz, s.BestShiftHz)
		}
		// 0.01 RMS of noise is −40 dBFS over the 1024 bins: −70 in each.
		if math.Abs(s.FloorDBFS+70.1) > 1.5 {
			t.Errorf("%d MHz: floor %.1f dBFS, want about −70", s.MHz, s.FloorDBFS)
		}
	}
	runs := SurveyRuns(steps)
	want := []SurveyRun{{VerdictStuck, 1800, 1800}, {VerdictFollows, 1850, 2700}, {VerdictStuck, 2750, 2800}}
	if len(runs) != len(want) {
		t.Fatalf("runs %v, want %v", runs, want)
	}
	for i := range want {
		if runs[i] != want[i] {
			t.Fatalf("runs %v, want %v", runs, want)
		}
	}
	sum := SurveySummary(d.Board().Identity.Chip(), d.Board().Identity.Family, steps, 50)
	for _, s := range []string{"followed the tune at 1850–2700 MHz", "1850–2750 MHz (one board", "21 steps: 18 follows, 3 stuck"} {
		if !strings.Contains(sum, s) {
			t.Errorf("summary lacks %q:\n%s", s, sum)
		}
	}
}

// TestSurveyLooksBelowAtTheTop: at the top of the firmware's range the
// second look goes below, and the step is judged the right way round.
func TestSurveyLooksBelowAtTheTop(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.ToneAmp = 0
	b.Noise = 0.01
	rng := rand.New(rand.NewPCG(3, 4))
	for f := 5970e6; f < 6010e6; f += 2.5e6 + rng.Float64()*2e6 {
		b.Tones = append(b.Tones, espsdrtest.Tone{Hz: f, Amp: 0.05})
	}
	d := openFake(t, b, Spec{})
	if err := d.SetSampleRate(16_000_000); err != nil {
		t.Fatal(err)
	}
	steps, err := Survey(t.Context(), d, SurveyOptions{FromMHz: 5990, ToMHz: 6000, StepMHz: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range steps {
		if s.Verdict != VerdictFollows {
			t.Errorf("%d MHz: %v (best shift %.0f Hz), want follows", s.MHz, s.Verdict, s.BestShiftHz)
		}
	}
	if !strings.Contains(strings.Join(b.Commands(), " "), "FREQ 5998") {
		t.Errorf("commands %q: the top step's second look should be 2 MHz below", b.Commands())
	}
}

// TestSurveyQuietAndRefused: noise alone is quiet, an ERR to a capture
// marks its step refused, and the survey goes on.
func TestSurveyQuietAndRefused(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.ToneAmp = 0
	b.Noise = 0.01
	b.DC = 0
	d := openFake(t, b, Spec{})
	if err := d.SetSampleRate(16_000_000); err != nil {
		t.Fatal(err)
	}
	b.SetErrReplies("ERR busy")
	steps, err := Survey(t.Context(), d, SurveyOptions{FromMHz: 2400, ToMHz: 2440, StepMHz: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 3 {
		t.Fatalf("%d steps, want 3", len(steps))
	}
	if steps[0].Verdict != VerdictRefused || !strings.Contains(steps[0].Err, "busy") {
		t.Errorf("first step %v %q, want refused for the ERR busy", steps[0].Verdict, steps[0].Err)
	}
	for _, s := range steps[1:] {
		if s.Verdict != VerdictQuiet {
			t.Errorf("%d MHz: %v (peak %.1f dB), want quiet", s.MHz, s.Verdict, s.PeakDB)
		}
	}
}

// TestSurveyStopsOnCancel: the steps measured before the cancel are kept.
func TestSurveyStopsOnCancel(t *testing.T) {
	b := surveyBoard(t)
	d := openFake(t, b, Spec{})
	if err := d.SetSampleRate(16_000_000); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	steps, err := Survey(ctx, d, SurveyOptions{
		FromMHz: 2400, ToMHz: 2500, StepMHz: 10,
		Progress: func(s SurveyStep) {
			if s.MHz == 2420 {
				cancel()
			}
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v, want canceled", err)
	}
	if len(steps) != 3 {
		t.Fatalf("%d steps kept, want the 3 measured", len(steps))
	}
}

func TestSurveyRefusesWhatTheFirmwareDoesNotTune(t *testing.T) {
	d := openFake(t, espsdrtest.NewBoard(t), Spec{})
	for _, o := range []SurveyOptions{
		{FromMHz: 50, ToMHz: 200},
		{FromMHz: 5000, ToMHz: 6100},
		{FromMHz: 3000, ToMHz: 2000},
	} {
		if _, err := Survey(t.Context(), d, o); err == nil {
			t.Errorf("%+v: no error", o)
		}
	}
}

// TestJudgeShift pins the verdicts on spectra built by hand.
func TestJudgeShift(t *testing.T) {
	const n, lag = 1024, 64
	floor := func() []float64 {
		s := make([]float64, n)
		for i := range s {
			s[i] = -60 + 0.5*math.Sin(float64(i)*1.3)
		}
		return s
	}
	peaks := func(bins ...int) []float64 {
		s := floor()
		for _, k := range bins {
			s[k] = -30
			s[k+1] = -36
			s[k-1] = -36
		}
		return s
	}
	hump := func(from, to int) []float64 {
		s := floor()
		for k := from; k < to; k++ {
			s[k] = -50
		}
		return s
	}
	// Signals at bin k+lag of a sit at bin k of b.
	for _, c := range []struct {
		name string
		a, b []float64
		want Verdict
	}{
		{"moved", peaks(200, 333, 700, 900), peaks(200-lag, 333-lag, 700-lag, 900-lag), VerdictFollows},
		{"stayed", peaks(200, 333, 700, 900), peaks(200, 333, 700, 900), VerdictStuck},
		{"noise", floor(), floor(), VerdictQuiet},
		{"other", peaks(200, 333, 700), peaks(150, 610, 800), VerdictUnclear},
		// A wide signal correlates with itself at many lags; the best
		// still says which way it went.
		{"wide moved", hump(100, 450), hump(100-lag, 450-lag), VerdictFollows},
		{"wide stayed", hump(100, 450), hump(100, 450), VerdictStuck},
		// Wider than half the window, it is the median: nothing stands
		// over it (a documented limit).
		{"wider than half", hump(100, 700), hump(100-lag, 700-lag), VerdictQuiet},
		{"DC only", peaks(n / 2), peaks(n / 2), VerdictQuiet},
	} {
		if j := JudgeShift(c.a, c.b, lag); j.Verdict != c.want {
			t.Errorf("%s: %v (best lag %d, follow %.2f, still %.2f, peak %.1f), want %v",
				c.name, j.Verdict, j.BestLag, j.FollowCorr, j.StillCorr, j.PeakDB, c.want)
		}
	}
}
