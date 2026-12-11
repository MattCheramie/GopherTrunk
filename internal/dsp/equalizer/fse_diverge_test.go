package equalizer

import (
	"math"
	"math/rand"
	"testing"
)

// fseReference is the FSE as it was before the divergence guard: the same
// Process, statement for statement, with no check on |y|². The guard must be
// invisible on every stream this copes with.
type fseReference struct {
	taps, hist []complex64
	histPos    int
	stepSize   float32
	target     float32
	leak       float32
	center     int
}

func newFSEReference(symbolSpan int, stepSize, target, leak float32) *fseReference {
	n := 2 * symbolSpan
	f := &fseReference{
		taps: make([]complex64, n), hist: make([]complex64, n),
		stepSize: stepSize, target: target, leak: leak, center: n / 2,
	}
	f.taps[f.center] = complex(1, 0)
	return f
}

func (f *fseReference) push(x complex64) {
	f.hist[f.histPos] = x
	f.histPos++
	if f.histPos == len(f.hist) {
		f.histPos = 0
	}
}

func (f *fseReference) Process(mid, on complex64) (complex64, float32) {
	f.push(mid)
	f.push(on)
	n := len(f.taps)
	newest := f.histPos - 1
	if newest < 0 {
		newest = n - 1
	}
	var yr, yi float32
	idx := newest
	for k := 0; k < n; k++ {
		hr, hi := real(f.hist[idx]), imag(f.hist[idx])
		tr, ti := real(f.taps[k]), imag(f.taps[k])
		yr += tr*hr - ti*hi
		yi += tr*hi + ti*hr
		idx--
		if idx < 0 {
			idx = n - 1
		}
	}
	y := complex(yr, yi)
	mag2 := yr*yr + yi*yi
	err := mag2 - f.target
	mu := f.stepSize
	keep := 1 - f.leak
	idx = newest
	for k := 0; k < n; k++ {
		xr, xi := real(f.hist[idx]), imag(f.hist[idx])
		ur := yr*xr + yi*xi
		ui := yi*xr - yr*xi
		tr, ti := real(f.taps[k]), imag(f.taps[k])
		f.taps[k] = complex(keep*tr-mu*err*ur, keep*ti-mu*err*ui)
		idx--
		if idx < 0 {
			idx = n - 1
		}
	}
	if ct := f.taps[f.center]; ct != 0 {
		mag := float32(math.Hypot(float64(real(ct)), float64(imag(ct))))
		derot := complex(real(ct)/mag, -imag(ct)/mag)
		for k := range f.taps {
			f.taps[k] *= derot
		}
	}
	return y, err
}

// qpskPair returns the [mid, on] T/2 samples of the next random unit-modulus
// QPSK symbol through a half-symbol echo, scaled by amp, with noise added.
type qpskSource struct {
	rnd  *rand.Rand
	prev complex64
}

func (q *qpskSource) next(amp, echo, noise float64) (mid, on complex64) {
	syms := [4]complex64{complex(1, 0), complex(0, 1), complex(-1, 0), complex(0, -1)}
	s := syms[q.rnd.Intn(4)]
	n := func() float32 { return float32(q.rnd.NormFloat64() * noise) }
	mid = complex(float32(echo)*real(q.prev)*float32(amp)+n(), float32(echo)*imag(q.prev)*float32(amp)+n())
	on = complex(real(s)*float32(amp)+n(), imag(s)*float32(amp)+n())
	q.prev = s
	return mid, on
}

func finiteC(c complex64) bool {
	return finite32(real(c)) && finite32(imag(c))
}

// TestFSEGuardIsBitExactOnAStreamItCopesWith runs the guarded FSE beside the
// unguarded original on signals at the working level, at the settings the P25
// CQPSK path uses: a clean one, one with a half-symbol echo, and one at about
// 10 dB signal-to-noise. Every output and every tap must be identical, and the
// guard must never have fired.
func TestFSEGuardIsBitExactOnAStreamItCopesWith(t *testing.T) {
	for _, tc := range []struct {
		name        string
		echo, noise float64
	}{
		{"clean", 0, 0},
		{"half-symbol echo", 0.6, 0.02},
		{"10 dB", 0.3, 0.22},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := NewFSE(6, 0.025, 1.0, 5e-4)
			ref := newFSEReference(6, 0.025, 1.0, 5e-4)
			src := &qpskSource{rnd: rand.New(rand.NewSource(11))}
			for i := 0; i < 20000; i++ {
				mid, on := src.next(0.95, tc.echo, tc.noise)
				y, e := f.Process(mid, on)
				wy, we := ref.Process(mid, on)
				if y != wy || e != we {
					t.Fatalf("symbol %d: got (%v, %v), the unguarded equalizer gives (%v, %v)", i, y, e, wy, we)
				}
			}
			for k, tap := range f.Taps() {
				if tap != ref.taps[k] {
					t.Fatalf("tap %d = %v, the unguarded equalizer has %v", k, tap, ref.taps[k])
				}
			}
			if f.Diverged() != 0 {
				t.Errorf("the guard fired %d times on a stream the equalizer copes with", f.Diverged())
			}
		})
	}
}

// TestFSEReseedsAfterALevelStep is the regression for the equalizer side of
// issue #1492. The CMA update is cubic in the amplitude, so a stretch of input
// far above the working level (a transmitter keying up before the AGC ahead of
// the equalizer has followed it) overflows the taps to Inf and then NaN within
// a few symbols. A NaN tap never recovers on its own: the unguarded equalizer
// puts out NaN for the rest of the stream. The guarded one re-seeds, and is
// equalizing again once the level is back.
func TestFSEReseedsAfterALevelStep(t *testing.T) {
	f := NewFSE(6, 0.025, 1.0, 5e-4)
	ref := newFSEReference(6, 0.025, 1.0, 5e-4)
	src := &qpskSource{rnd: rand.New(rand.NewSource(3))}

	amp := func(i int) float64 {
		if i >= 2000 && i < 2100 {
			return 0.95 * 30 // +30 dB for 100 symbols
		}
		return 0.95
	}
	var refBad int
	var tailErr float64
	const n, tail = 6000, 1000
	for i := 0; i < n; i++ {
		mid, on := src.next(amp(i), 0.3, 0.02)
		y, _ := f.Process(mid, on)
		if !finiteC(y) {
			t.Fatalf("symbol %d: output %v is not finite", i, y)
		}
		if wy, _ := ref.Process(mid, on); !finiteC(wy) {
			refBad++
		}
		if i >= n-tail {
			tailErr += math.Abs(math.Hypot(float64(real(y)), float64(imag(y))) - 1)
		}
	}
	// The fixture has to be one the unguarded equalizer does not survive, or
	// this test proves nothing.
	if refBad < n-2200 {
		t.Fatalf("fixture: the unguarded equalizer put out only %d non-finite symbols; the step did not break it", refBad)
	}
	for k, tap := range f.Taps() {
		if !finiteC(tap) {
			t.Fatalf("tap %d = %v after the step", k, tap)
		}
	}
	if f.Diverged() == 0 {
		t.Error("Diverged() = 0: the guard never fired on a +30 dB step")
	}
	if mean := tailErr / tail; mean > 0.1 {
		t.Errorf("mean | |y| - 1 | over the last %d symbols = %.3f, want <= 0.1: the equalizer did not re-converge", tail, mean)
	}
}

// TestFSENonFiniteInputDoesNotStay: a NaN handed to the equalizer (nothing
// ahead of it should, but one sample is all it takes) used to sit in the delay
// line and, through the update, in every tap. It now costs the symbols it
// touches and nothing else.
func TestFSENonFiniteInputDoesNotStay(t *testing.T) {
	f := NewFSE(6, 0.025, 1.0, 5e-4)
	src := &qpskSource{rnd: rand.New(rand.NewSource(5))}
	nan := float32(math.NaN())
	for i := 0; i < 3000; i++ {
		mid, on := src.next(0.95, 0, 0.02)
		if i == 1000 {
			on = complex(nan, nan)
		}
		y, _ := f.Process(mid, on)
		if !finiteC(y) {
			t.Fatalf("symbol %d: output %v is not finite", i, y)
		}
	}
	for k, tap := range f.Taps() {
		if !finiteC(tap) {
			t.Fatalf("tap %d = %v after a NaN input sample", k, tap)
		}
	}
}
