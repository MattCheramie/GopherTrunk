package tuner

import (
	"errors"
	"math"
	"math/cmplx"
	"math/rand"
	"testing"
)

// directDFT is an O(n²) float64 BlockFFT: independent of the default
// planner's library, so a bank built on it checks that the bank uses only the
// interface's contract (forward DFT, unscaled inverse).
type directDFT struct {
	n  int
	tw []complex128 // e^{−j2πm/n}
}

func newDirectDFT(n int) *directDFT {
	d := &directDFT{n: n, tw: make([]complex128, n)}
	for m := range d.tw {
		s, c := math.Sincos(-2 * math.Pi * float64(m) / float64(n))
		d.tw[m] = complex(c, s)
	}
	return d
}

func (d *directDFT) Size() int { return d.n }

func (d *directDFT) Forward(dst, src []complex64) { d.transform(dst, src, false) }

func (d *directDFT) Inverse(dst, src []complex64) { d.transform(dst, src, true) }

func (d *directDFT) transform(dst, src []complex64, inverse bool) {
	n := d.n
	out := make([]complex128, n)
	for k := 0; k < n; k++ {
		var acc complex128
		idx := 0
		for j := 0; j < n; j++ {
			w := d.tw[idx]
			if inverse {
				w = cmplx.Conj(w)
			}
			acc += complex128(src[j]) * w
			idx += k
			if idx >= n {
				idx -= n
			}
		}
		out[k] = acc
	}
	for k := range out {
		dst[k] = complex64(out[k])
	}
}

// countingFFT wraps a plan and counts its calls.
type countingFFT struct {
	BlockFFT
	fwd, inv *int
}

func (c countingFFT) Forward(dst, src []complex64) { *c.fwd++; c.BlockFFT.Forward(dst, src) }
func (c countingFFT) Inverse(dst, src []complex64) { *c.inv++; c.BlockFFT.Inverse(dst, src) }

// withPlanner swaps NewBlockFFT for the duration of a test.
func withPlanner(t *testing.T, p func(n int) (BlockFFT, error)) {
	t.Helper()
	old := NewBlockFFT
	NewBlockFFT = p
	t.Cleanup(func() { NewBlockFFT = old })
}

// The bank runs only through NewBlockFFT: a bank built on an independent
// direct DFT gives the same output as the default planner's, and the planner
// is asked for exactly the forward and per-tap inverse sizes.
func TestOverlapSaveUsesBlockFFTPlanner(t *testing.T) {
	// 96 kS/s keeps the direct DFT affordable: 2400-point forward,
	// 1200-point inverse for a 48 kHz tap, 600 for 24 kHz.
	const inRate = 96_000.0
	r := rand.New(rand.NewSource(11))
	in := noiseIQ(r, int(inRate)/2, 0.3)
	tone := newToneGen(inRate, 0.5, 7_312.5).Next(len(in))
	for i := range in {
		in[i] += tone[i]
	}
	run := func() (a, b []complex64) {
		bank, err := NewOverlapSaveBank(inRate, 48000, 0.05)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := bank.AddTapAtRate(7_000, 48000, collect(&a)); err != nil {
			t.Fatal(err)
		}
		if _, err := bank.AddTapFiltered(-11_017, 24000, 6250, collect(&b)); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < len(in); i += 3000 {
			bank.Process(in[i:min(i+3000, len(in))])
		}
		return a, b
	}
	refA, refB := run()

	var sizes []int
	var fwd, inv int
	withPlanner(t, func(n int) (BlockFFT, error) {
		sizes = append(sizes, n)
		return countingFFT{newDirectDFT(n), &fwd, &inv}, nil
	})
	gotA, gotB := run()

	if want := []int{2400, 1200, 600}; len(sizes) != len(want) || sizes[0] != want[0] || sizes[1] != want[1] || sizes[2] != want[2] {
		t.Fatalf("planner asked for sizes %v, want %v", sizes, want)
	}
	blocks := len(refA) / 960
	if fwd != blocks || inv != 2*blocks {
		t.Errorf("forward calls %d, inverse calls %d; want %d and %d for %d blocks", fwd, inv, blocks, 2*blocks, blocks)
	}
	cmp := func(name string, ref, got []complex64) {
		if len(ref) != len(got) || len(ref) == 0 {
			t.Fatalf("%s: %d samples with the direct DFT, %d with the default", name, len(got), len(ref))
		}
		var num, den float64
		for i := range ref {
			d := complex128(got[i] - ref[i])
			num += real(d)*real(d) + imag(d)*imag(d)
			den += real(complex128(ref[i]))*real(complex128(ref[i])) + imag(complex128(ref[i]))*imag(complex128(ref[i]))
		}
		rel := math.Sqrt(num / den)
		t.Logf("%s: relative RMS difference direct DFT vs default %.2e", name, rel)
		if rel > 1e-5 {
			t.Errorf("%s: direct-DFT bank differs from the default by %.2e RMS", name, rel)
		}
	}
	cmp("48 kHz wide tap", refA, gotA)
	cmp("24 kHz filtered tap", refB, gotB)
}

// SupportsRate and the constructor answer from the planner: a planner that
// refuses a size makes the matching rate unsupported, and one that accepts
// a size the default planner refuses makes it supported.
func TestOverlapSaveRatesFollowPlanner(t *testing.T) {
	refuse := errors.New("no plan")
	withPlanner(t, func(n int) (BlockFFT, error) {
		if n == 1200 { // a 48 kHz tap at 20 ms blocks
			return nil, refuse
		}
		return newDirectDFT(n), nil
	})
	b, err := NewOverlapSaveBank(96_000, 24000, 0.05)
	if err != nil {
		t.Fatal(err)
	}
	if b.SupportsRate(48000) {
		t.Error("SupportsRate(48000) true though the planner refuses 1200 points")
	}
	if _, err := b.AddTapAtRate(0, 48000, func([]complex64) {}); !errors.Is(err, refuse) {
		t.Errorf("AddTapAtRate(48000): %v, want the planner's error", err)
	}
	// 28 kHz → 700 points (factor 7): the default planner refuses it,
	// this one builds it.
	if !b.SupportsRate(28000) {
		t.Error("SupportsRate(28000) false though the planner builds 700 points")
	}
	// The constructor's forward size goes through the planner too.
	withPlanner(t, func(n int) (BlockFFT, error) { return nil, refuse })
	if _, err := NewOverlapSaveBank(96_000, 48000, 0.05); !errors.Is(err, refuse) {
		t.Errorf("constructor with a refusing planner: %v, want the planner's error", err)
	}
	withPlanner(t, func(n int) (BlockFFT, error) { return newDirectDFT(n + 1), nil })
	if _, err := NewOverlapSaveBank(96_000, 48000, 0.05); err == nil {
		t.Error("constructor accepted a plan of the wrong size")
	}
}
