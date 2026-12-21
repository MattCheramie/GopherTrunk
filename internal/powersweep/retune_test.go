package powersweep

import (
	"context"
	"errors"
	"math"
	"math/rand"
	"testing"
	"time"
)

// sharedBoard is a radio another program can retune, as an AD9361 board
// served by iiod over the network is (#1230: two `power` runs on one
// PlutoSky filed each other's frequencies, so the 91.6 MHz hop of one
// matched the 88.0 MHz hop of the other). After this program's tune number
// k (1-based) in otherAfter, or after every tune when always is set, the
// other program's own tune lands before the next sample is taken.
type sharedBoard struct {
	inner      Source
	otherHz    uint64
	otherAfter map[int]bool
	always     bool

	tunes   []uint64 // this program's tunes, in order
	boardHz float64  // where the board is tuned now
	reads   int      // tuning read-backs
}

func (b *sharedBoard) Tune(c uint64) error {
	b.tunes = append(b.tunes, c)
	if err := b.inner.Tune(c); err != nil {
		return err
	}
	b.boardHz = float64(c)
	if b.always || b.otherAfter[len(b.tunes)] {
		b.boardHz = float64(b.otherHz)
		return b.inner.Tune(b.otherHz)
	}
	return nil
}

func (b *sharedBoard) Capture(ctx context.Context, n int) ([]complex64, error) {
	return b.inner.Capture(ctx, n)
}

func (b *sharedBoard) TunedFrequency() (float64, error) {
	b.reads++
	return b.boardHz, nil
}

// blindBoard is the same board read the way every sweep read it before:
// with no way to ask where it is tuned.
type blindBoard struct{ b *sharedBoard }

func (s blindBoard) Tune(c uint64) error { return s.b.Tune(c) }
func (s blindBoard) Capture(ctx context.Context, n int) ([]complex64, error) {
	return s.b.Capture(ctx, n)
}

// loudestHz is the frequency of the loudest bin in rows.
func loudestHz(rows []Row) (hz float64, db float32) {
	db = -999
	for _, row := range rows {
		for j, v := range row.DB {
			if v > db {
				db, hz = v, row.LowHz+float64(j)*row.StepHz
			}
		}
	}
	return hz, db
}

// TestSweepMeasuresAgainWhenAnotherProgramRetunes: another program retunes
// the board right after the sweep tunes it for the hop that holds the only
// carrier. Read the old way, the hop measures the other program's frequency
// and the carrier is not in the sweep at all. Reading the tuning back, the
// sweep sees the board moved, throws the measurement away and measures the
// hop again, and says so through Integration.Retuned.
func TestSweepMeasuresAgainWhenAnotherProgramRetunes(t *testing.T) {
	const rate = 2_400_000.0
	p, err := NewPlan(Range{LowHz: 100e6, HighHz: 106e6, BinHz: 10e3}, rate, 0.25)
	if err != nil {
		t.Fatal(err)
	}
	const toneHz = 101_003_000.0 // in the first hop, 100.0-101.8 MHz
	board := func() *sharedBoard {
		return &sharedBoard{
			inner:      &toneSource{rate: rate, toneHz: toneHz, amp: 0.1, noise: 1e-4, rng: rand.New(rand.NewSource(1230))},
			otherHz:    150_000_000,
			otherAfter: map[int]bool{1: true},
		}
	}
	in := Integration{Samples: 20 * p.FFTSize}

	before, err := Sweep(context.Background(), blindBoard{board()}, p, in, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if hz, _ := loudestHz(before); math.Abs(hz-toneHz) <= p.BinHz {
		t.Fatalf("read the old way the sweep found the carrier at %.0f Hz; the fixture should lose it to the other program's tune", hz)
	}

	b := board()
	var retuned [][2]float64
	in.Retuned = func(want, got float64) { retuned = append(retuned, [2]float64{want, got}) }
	rows, err := Sweep(context.Background(), b, p, in, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != len(p.Hops) {
		t.Fatalf("%d rows, want %d", len(rows), len(p.Hops))
	}
	if hz, db := loudestHz(rows); math.Abs(hz-toneHz) > p.BinHz || db < -23.3 {
		t.Fatalf("loudest bin %.1f dBFS at %.0f Hz, want the -20 dBFS carrier within a bin of %.0f", db, hz, toneHz)
	}
	first := float64(p.Hops[0].CenterHz)
	if len(retuned) != 1 || retuned[0] != [2]float64{first, 150e6} {
		t.Fatalf("Retuned told %v, want one call for the first hop (%.0f Hz) found at 150 MHz", retuned, first)
	}
	want := []uint64{p.Hops[0].CenterHz, p.Hops[0].CenterHz}
	for _, h := range p.Hops[1:] {
		want = append(want, h.CenterHz)
	}
	if !equalTunes(b.tunes, want) {
		t.Fatalf("tunes %v, want %v (the first hop twice)", b.tunes, want)
	}
	if b.reads != len(want) {
		t.Fatalf("%d read-backs, want one after each measurement (%d)", b.reads, len(want))
	}
}

// TestSweepEndsWhenTheRadioKeepsBeingRetuned: a program that retunes the
// board after every tune (another sweep, a daemon) leaves nothing a sweep
// can measure. Each hop is measured three times, then the sweep ends with
// ErrRetuned and an error that says what to do, rather than writing a CSV
// of the other program's frequencies.
func TestSweepEndsWhenTheRadioKeepsBeingRetuned(t *testing.T) {
	const rate = 2_400_000.0
	p, err := NewPlan(Range{LowHz: 100e6, HighHz: 106e6, BinHz: 10e3}, rate, 0.25)
	if err != nil {
		t.Fatal(err)
	}
	b := &sharedBoard{
		inner:   &toneSource{rate: rate, toneHz: 101e6, amp: 0.1, noise: 1e-4, rng: rand.New(rand.NewSource(1))},
		otherHz: 150_000_000,
		always:  true,
	}
	calls := 0
	rows, err := Sweep(context.Background(), b, p, Integration{Samples: 4 * p.FFTSize, Retuned: func(float64, float64) { calls++ }}, time.Time{})
	if !errors.Is(err, ErrRetuned) {
		t.Fatalf("err = %v, want ErrRetuned", err)
	}
	if len(rows) != 0 {
		t.Fatalf("%d rows came back with the error, want none", len(rows))
	}
	h := p.Hops[0].CenterHz
	if !equalTunes(b.tunes, []uint64{h, h, h}) || calls != 3 {
		t.Fatalf("tunes %v and %d Retuned calls, want the first hop measured %d times", b.tunes, calls, retuneAttempts)
	}
}

// TestSweepChecksTheSecondLooksTuningToo: -dc-check measures a hop again a
// quarter of a hop away, and another program can retune the board under
// that measurement as well. The whole hop is then measured again.
func TestSweepChecksTheSecondLooksTuningToo(t *testing.T) {
	p := oneHopPlan(t)
	const noise = 0.003
	centre := p.Hops[0].CenterHz
	shift := uint64(float64(p.HopBins/4) * p.BinHz)
	b := &sharedBoard{
		// The tuner's offset standing still: the first look removes it
		// and asks for a second look to say whose it was.
		inner:      &airSource{rate: p.SampleRateHz, noise: noise, dc: complex(dcAmp(10, noise, p.FFTSize), 0), rng: rand.New(rand.NewSource(7))},
		otherHz:    150_000_000,
		otherAfter: map[int]bool{2: true}, // the second look's tune
	}
	calls := 0
	rows, err := Sweep(context.Background(), b, p, Integration{Samples: 400 * p.FFTSize, CheckDC: true,
		Retuned: func(want, got float64) {
			calls++
			if want != float64(centre+shift) || got != 150e6 {
				t.Errorf("Retuned(%.0f, %.0f), want the second look's %d found at 150 MHz", want, got, centre+shift)
			}
		}}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if !equalTunes(b.tunes, []uint64{centre, centre + shift, centre, centre + shift}) || calls != 1 {
		t.Fatalf("tunes %v and %d Retuned calls, want the hop and its second look measured twice", b.tunes, calls)
	}
	if rows[0].DC.Second != DCSecondTuner {
		t.Fatalf("second look found %q, want the tuner's line (the other program's frequency must not decide it)", rows[0].DC.Second)
	}
}

// noReadback is a board that answers every read-back with
// ErrNoTuneReadback.
type noReadback struct {
	*toneSource
	reads int
}

func (s *noReadback) TunedFrequency() (float64, error) {
	s.reads++
	return 0, ErrNoTuneReadback
}

// TestSweepStopsAskingASourceThatCannotReadBack: one ErrNoTuneReadback is
// enough; the sweep does not ask again for every hop.
func TestSweepStopsAskingASourceThatCannotReadBack(t *testing.T) {
	const rate = 2_400_000.0
	p, err := NewPlan(Range{LowHz: 100e6, HighHz: 106e6, BinHz: 10e3}, rate, 0.25)
	if err != nil {
		t.Fatal(err)
	}
	src := &noReadback{toneSource: &toneSource{rate: rate, toneHz: 101e6, amp: 0.1, noise: 1e-4, rng: rand.New(rand.NewSource(1))}}
	rows, err := Sweep(context.Background(), src, p, Integration{Samples: 4 * p.FFTSize}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != len(p.Hops) || src.reads != 1 {
		t.Fatalf("%d rows, %d read-backs; want %d rows and one read-back", len(rows), src.reads, len(p.Hops))
	}
}

func equalTunes(a, b []uint64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
