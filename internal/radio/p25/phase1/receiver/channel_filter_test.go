package receiver

import (
	"math"
	"math/rand"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase1"
)

// neighbourFrames builds nFrames of FrameSyncWord + 840 random dibits.
func neighbourFrames(nFrames int, seed int64) []uint8 {
	rng := rand.New(rand.NewSource(seed))
	var d []uint8
	for f := 0; f < nFrames; f++ {
		d = append(d, phase1.FrameSyncWord[:]...)
		for i := 0; i < 840; i++ {
			d = append(d, uint8(rng.Intn(4)))
		}
	}
	return d
}

// withNeighbour returns the wanted C4FM carrier plus a second, independent
// C4FM carrier offsetHz away at relDB, plus white noise of sigma per rail.
func withNeighbour(rate, offsetHz, relDB, sigma float64) []complex64 {
	want := demod.ModulateP25C4FM(neighbourFrames(40, 1), rate, 1800)
	other := demod.ModulateP25C4FM(neighbourFrames(40, 2), rate, 1800)
	g := math.Pow(10, relDB/20)
	rng := rand.New(rand.NewSource(3))
	out := make([]complex64, len(want))
	for i := range want {
		ph := 2 * math.Pi * offsetHz * float64(i) / rate
		n := complex(rng.NormFloat64()*sigma, rng.NormFloat64()*sigma)
		v := complex128(want[i]) + complex128(other[i%len(other)])*complex(g*math.Cos(ph), g*math.Sin(ph)) + n
		out[i] = complex64(v)
	}
	return out
}

// countSyncs runs the receiver over iq and counts frame sync words found
// with at most 2 of their 24 dibits wrong.
func countSyncs(iq []complex64, filtered bool) int {
	var got []uint8
	rx := New(Options{
		SampleRateHz: 48_000, DeviationHz: 1800, EnableChannelFilter: filtered,
		DibitSink: func(d []uint8, _ int) { got = append(got, d...) },
	})
	for i := 0; i < len(iq); i += 4096 {
		rx.Process(iq[i:min(i+4096, len(iq))])
	}
	syncs := 0
	fsw := phase1.FrameSyncWord
	for p := 0; p+len(fsw) <= len(got); p++ {
		errs := 0
		for k, w := range fsw {
			if got[p+k] != w {
				errs++
				if errs > 2 {
					break
				}
			}
		}
		if errs <= 2 {
			syncs++
			p += len(fsw) - 1
		}
	}
	return syncs
}

// TestChannelFilterRejectsEqualPowerNeighbour pins the reason the filter
// exists: a second C4FM carrier of equal power one 12.5 kHz channel away
// shares the FM discriminator with the wanted one when nothing selects the
// channel first, and the wanted carrier decodes nothing. Measured: 0 of 40
// syncs unfiltered, 39 of 40 filtered (the first is lost to acquisition),
// at both +12.5 and -12.5 kHz. At +6 dB and above the unfiltered receiver
// finds 37-38 syncs, but they are the neighbour's: 73 % of the wanted
// dibits are wrong.
func TestChannelFilterRejectsEqualPowerNeighbour(t *testing.T) {
	for _, off := range []float64{12_500, -12_500} {
		iq := withNeighbour(48_000, off, 0, 0.02)
		if got := countSyncs(iq, false); got > 2 {
			t.Errorf("neighbour at %+.0f Hz, filter off: %d of 40 syncs; the unfiltered discriminator was expected to be captured (0 measured)", off, got)
		}
		if got := countSyncs(iq, true); got < 36 {
			t.Errorf("neighbour at %+.0f Hz, filter on: %d of 40 syncs, want at least 36", off, got)
		}
	}
}

// TestChannelFilterHoldsOnNoise checks that noise alone never moves the
// centering NCO. Over noise the discriminator mean has no restoring force,
// so any step would be a random walk; the window means measured on white
// noise spread 166 Hz (0.05 s acquisition window) and 59 Hz (0.5 s tracking
// window) against thresholds of 2000 and 1000 Hz. 60 s of white noise at
// two levels.
func TestChannelFilterHoldsOnNoise(t *testing.T) {
	for _, sigma := range []float64{0.001, 0.3} {
		rx := New(Options{SampleRateHz: 48_000, DeviationHz: 1800, EnableChannelFilter: true,
			DibitSink: func([]uint8, int) {}})
		rng := rand.New(rand.NewSource(5))
		buf := make([]complex64, 48_000)
		for s := 0; s < 60; s++ {
			for i := range buf {
				buf[i] = complex(float32(rng.NormFloat64()*sigma), float32(rng.NormFloat64()*sigma))
			}
			rx.Process(buf)
		}
		if n := rx.ChannelFilterSteps(); n != 0 {
			t.Errorf("sigma %g: NCO stepped %d times on noise (now %.0f Hz)", sigma, n, rx.ChannelFilterOffsetHz())
		}
	}
}

// TestChannelFilterFollowsAndResets checks that an off-centre carrier moves
// the NCO onto it, that AFCOffsetHz keeps reporting the whole offset, and
// that Reset puts the NCO back to 0 Hz.
func TestChannelFilterFollowsAndResets(t *testing.T) {
	const offHz = 5000.0
	tx := demod.ModulateP25C4FM(neighbourFrames(20, 4), 48_000, 1800)
	rng := rand.New(rand.NewSource(6))
	iq := make([]complex64, len(tx))
	for i, v := range tx {
		ph := 2 * math.Pi * offHz * float64(i) / 48_000
		n := complex(rng.NormFloat64()*0.02, rng.NormFloat64()*0.02)
		iq[i] = complex64(complex128(v)*complex(math.Cos(ph), math.Sin(ph)) + n)
	}
	rx := New(Options{SampleRateHz: 48_000, DeviationHz: 1800, EnableChannelFilter: true,
		DibitSink: func([]uint8, int) {}})
	rx.Process(iq)
	if rx.ChannelFilterSteps() == 0 {
		t.Fatalf("NCO never moved for a carrier %.0f Hz off", offHz)
	}
	if got := rx.ChannelFilterOffsetHz(); math.Abs(got-offHz) > 1500 {
		t.Errorf("NCO at %.0f Hz, want within 1.5 kHz of %.0f", got, offHz)
	}
	if got := rx.AFCOffsetHz(); math.Abs(got-offHz) > 300 {
		t.Errorf("AFCOffsetHz %.0f, want within 300 Hz of %.0f", got, offHz)
	}
	rx.Reset()
	if rx.ChannelFilterOffsetHz() != 0 || rx.ChannelFilterSteps() != 0 {
		t.Errorf("after Reset: NCO %.0f Hz, %d steps; want 0, 0", rx.ChannelFilterOffsetHz(), rx.ChannelFilterSteps())
	}
}
