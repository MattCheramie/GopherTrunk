package fft

import (
	"math"
	"math/rand"
	"sync"
	"testing"
)

// The overlap-save channelizer (internal/dsp/tuner) runs a forward Plan32
// of inRate/40 points per block and one unscaled inverse per tap. These
// tests hold both directions to the direct DFT at the sizes it plans.

// bankSmallSizes are tap inverse sizes (rate/40: 48, 144 and 25 kHz taps)
// and a forward size small enough for a full O(N²) reference.
var bankSmallSizes = []int{625, 1200, 3600, 6000}

// bankLargeSizes are forward block sizes: 2.4, 3 and 10 MS/s.
var bankLargeSizes = []int{60000, 75000, 250000}

func randomVector32(r *rand.Rand, n int) []complex64 {
	x := make([]complex64, n)
	for i := range x {
		x[i] = complex(float32(r.NormFloat64()), float32(r.NormFloat64()))
	}
	return x
}

// tol32 is the single-precision bound the other Plan32 tests use.
func tol32(n int) float64 { return 4 * 6e-8 * math.Max(1, math.Log2(float64(n))) }

func TestPlan32InverseMatchesNaiveDFT(t *testing.T) {
	r := rand.New(rand.NewSource(11))
	for _, n := range bankSmallSizes {
		x := randomVector32(r, n)
		p := New32(n)
		wantF := naiveDFT(to128(x), -1)
		wantI := naiveDFT(to128(x), +1) // unscaled
		dst := make([]complex64, n)
		p.Forward(dst, x)
		if e := relErr(to128(dst), wantF); e > tol32(n) {
			t.Errorf("n=%d: forward relative error %.3g, want ≤ %.3g", n, e, tol32(n))
		}
		keep := append([]complex64(nil), x...)
		p.Inverse(dst, x)
		if e := relErr(to128(dst), wantI); e > tol32(n) {
			t.Errorf("n=%d: inverse relative error %.3g, want ≤ %.3g", n, e, tol32(n))
		}
		for i := range x {
			if x[i] != keep[i] {
				t.Fatalf("n=%d: out-of-place inverse modified src at %d", n, i)
			}
		}
		inPlace := append([]complex64(nil), x...)
		p.Inverse(inPlace, inPlace)
		if e := relErr(to128(inPlace), wantI); e > tol32(n) {
			t.Errorf("n=%d: in-place inverse relative error %.3g", n, e)
		}
	}
}

// At the forward block sizes a full O(N²) reference is too slow, so a spread
// of bins is checked against the direct sum, each relative to the vector's
// norm (the bound the library states), and the round trip covers every bin.
func TestPlan32LargeBankSizes(t *testing.T) {
	r := rand.New(rand.NewSource(12))
	for _, n := range bankLargeSizes {
		x := randomVector32(r, n)
		x128 := to128(x)
		var norm float64
		for _, v := range x128 {
			norm += real(v)*real(v) + imag(v)*imag(v)
		}
		norm = math.Sqrt(norm)
		p := New32(n)
		fwd := make([]complex64, n)
		inv := make([]complex64, n)
		p.Forward(fwd, x)
		p.Inverse(inv, x)
		for i := 0; i < 48; i++ {
			k := (i * 7919) % n
			if i == 0 {
				k = 0
			} else if i == 1 {
				k = n - 1
			}
			var accF, accI complex128
			for j, v := range x128 {
				// int64: k·j passes 2^31 at these sizes, and int is 32 bits on 386 and arm.
				s, c := math.Sincos(2 * math.Pi * float64(int64(k)*int64(j)%int64(n)) / float64(n))
				accF += v * complex(c, -s)
				accI += v * complex(c, s)
			}
			// One bin's error is at most the vector error ‖e‖ ≤ tol·‖X‖ =
			// tol·√N·‖x‖.
			lim := tol32(n) * math.Sqrt(float64(n)) * norm
			if d := complex128(fwd[k]) - accF; math.Hypot(real(d), imag(d)) > lim {
				t.Errorf("n=%d: forward bin %d off by %.3g (limit %.3g)", n, k, math.Hypot(real(d), imag(d)), lim)
			}
			if d := complex128(inv[k]) - accI; math.Hypot(real(d), imag(d)) > lim {
				t.Errorf("n=%d: inverse bin %d off by %.3g (limit %.3g)", n, k, math.Hypot(real(d), imag(d)), lim)
			}
		}
		// Round trip: Inverse(Forward(x)) = N·x.
		p.Inverse(inv, fwd)
		back := make([]complex128, n)
		for i, v := range inv {
			back[i] = complex128(v) / complex(float64(n), 0)
		}
		if e := relErr(back, x128); e > 2*tol32(n) {
			t.Errorf("n=%d: round trip relative error %.3g, want ≤ %.3g", n, e, 2*tol32(n))
		}
	}
}

// Both backends' inverse, including the radix-2 one that only the 32-bit
// targets pick, out of place and in place.
func TestPlan32InverseBackends(t *testing.T) {
	r := rand.New(rand.NewSource(13))
	for _, n := range []int{2, 8, 64, 1024, 4096} {
		x := randomVector32(r, n)
		want := naiveDFT(to128(x), +1)
		for _, radix := range []bool{false, true} {
			p := newPlan32(n, radix)
			dst := make([]complex64, n)
			keep := append([]complex64(nil), x...)
			p.Inverse(dst, x)
			if e := relErr(to128(dst), want); e > tol32(n) {
				t.Errorf("n=%d radix2=%v: inverse relative error %.3g", n, radix, e)
			}
			for i := range x {
				if x[i] != keep[i] {
					t.Fatalf("n=%d radix2=%v: inverse modified src", n, radix)
				}
			}
			inPlace := append([]complex64(nil), x...)
			p.Inverse(inPlace, inPlace)
			if e := relErr(to128(inPlace), want); e > tol32(n) {
				t.Errorf("n=%d radix2=%v: in-place inverse relative error %.3g", n, radix, e)
			}
		}
	}
}

func TestPlan32InversePanicsOnLength(t *testing.T) {
	p := New32(1200)
	defer func() {
		if recover() == nil {
			t.Error("no panic on a short dst")
		}
	}()
	p.Inverse(make([]complex64, 1199), make([]complex64, 1200))
}

// The channelizer runs taps on a worker pool; taps of one rate may share a
// plan. A shared plan must give every goroutine its answer alone (run under
// -race to check the plan is not written to).
func TestPlan32InverseConcurrentUse(t *testing.T) {
	const workers, rounds = 8, 20
	for _, n := range []int{1200, 3600, 1024} {
		for _, radix := range []bool{false, true} {
			if radix && !isPow2(n) {
				continue
			}
			p := newPlan32(n, radix)
			r := rand.New(rand.NewSource(int64(n)))
			in := make([][]complex64, workers)
			want := make([][]complex64, workers)
			for w := range in {
				in[w] = randomVector32(r, n)
				want[w] = make([]complex64, n)
				p.Inverse(want[w], in[w])
			}
			var wg sync.WaitGroup
			bad := make(chan int, workers)
			for w := 0; w < workers; w++ {
				wg.Add(1)
				go func(w int) {
					defer wg.Done()
					out := make([]complex64, n)
					for i := 0; i < rounds; i++ {
						p.Inverse(out, in[w])
						for k := range out {
							if out[k] != want[w][k] {
								bad <- w
								return
							}
						}
					}
				}(w)
			}
			wg.Wait()
			close(bad)
			for w := range bad {
				t.Errorf("n=%d radix2=%v: worker %d got a different inverse under concurrency", n, radix, w)
			}
		}
	}
}

// The channelizer calls Forward and Inverse on every block: neither may
// allocate once the plan is built.
func TestPlan32DoesNotAllocate(t *testing.T) {
	if raceEnabled {
		// go-fft keeps its scratch in a sync.Pool, and under the race
		// detector a Pool drops items at random, so a call there may
		// allocate a new one.
		t.Skip("sync.Pool drops items at random under -race")
	}
	for _, n := range []int{1200, 3600, 60000, 75000} {
		p := New32(n)
		src := randomVector32(rand.New(rand.NewSource(1)), n)
		dst := make([]complex64, n)
		p.Forward(dst, src) // warm any lazily built state
		p.Inverse(dst, src)
		if a := testing.AllocsPerRun(20, func() { p.Forward(dst, src) }); a != 0 {
			t.Errorf("n=%d: Forward allocates %.1f times per call", n, a)
		}
		if a := testing.AllocsPerRun(20, func() { p.Inverse(dst, src) }); a != 0 {
			t.Errorf("n=%d: Inverse allocates %.1f times per call", n, a)
		}
	}
}
