package fft

import (
	"math"
	"math/cmplx"
	"math/rand"
	"sync"
	"testing"
)

// The tests in this file hold the wrapper to an independent reference: a
// direct O(n²) DFT in float64 written out here, sharing nothing with the
// library behind the package.

// naiveDFT returns Σ x[n]·e^(sign·2πikn/N) for every k, unscaled.
func naiveDFT(x []complex128, sign float64) []complex128 {
	n := len(x)
	out := make([]complex128, n)
	for k := range out {
		var acc complex128
		for j, v := range x {
			// Reduce k·j mod n before the angle so large sizes keep their
			// precision.
			ang := sign * 2 * math.Pi * float64((k*j)%n) / float64(n)
			s, c := math.Sincos(ang)
			acc += v * complex(c, s)
		}
		out[k] = acc
	}
	return out
}

func randomVector(r *rand.Rand, n int) []complex128 {
	x := make([]complex128, n)
	for i := range x {
		x[i] = complex(r.NormFloat64(), r.NormFloat64())
	}
	return x
}

// relErr is ‖got − want‖ / ‖want‖.
func relErr(got, want []complex128) float64 {
	var num, den float64
	for i := range want {
		d := got[i] - want[i]
		num += real(d)*real(d) + imag(d)*imag(d)
		den += real(want[i])*real(want[i]) + imag(want[i])*imag(want[i])
	}
	if den == 0 {
		return math.Sqrt(num)
	}
	return math.Sqrt(num / den)
}

// Sizes: powers of two, smooth composites, and primes (1009 is prime with
// 1008 = 2⁴·3²·7, 251 is prime with 250 = 2·5³, 1013 is prime with
// 1012 = 2²·11·23 — the three routes a non-smooth length can take).
var refSizes = []int{1, 2, 4, 8, 64, 512, 4096, 3, 6, 12, 100, 360, 1000, 7, 251, 1009, 1013}

func TestForwardMatchesNaiveDFT(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for _, n := range refSizes {
		x := randomVector(r, n)
		want := naiveDFT(x, -1)
		got := New(n).Forward(nil, x)
		if e := relErr(got, want); e > 1e-12 {
			t.Errorf("n=%d: forward relative error %.3g, want ≤ 1e-12", n, e)
		}
	}
}

func TestInverseIsDividedByN(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	for _, n := range refSizes {
		x := randomVector(r, n)
		want := naiveDFT(x, +1)
		for i := range want {
			want[i] /= complex(float64(n), 0)
		}
		got := New(n).Inverse(nil, x)
		if e := relErr(got, want); e > 1e-12 {
			t.Errorf("n=%d: inverse relative error %.3g, want ≤ 1e-12", n, e)
		}
	}
}

func TestPlanOutBufferRules(t *testing.T) {
	const n = 12
	p := New(n)
	if p.Size() != n {
		t.Fatalf("Size() = %d, want %d", p.Size(), n)
	}
	x := randomVector(rand.New(rand.NewSource(3)), n)
	want := naiveDFT(x, -1)

	// Enough capacity: out is reused, resliced to n.
	buf := make([]complex128, 2, 3*n)
	got := p.Forward(buf, x)
	if len(got) != n || &got[0] != &buf[0] {
		t.Errorf("Forward did not reuse an out of sufficient capacity")
	}
	if e := relErr(got, want); e > 1e-12 {
		t.Errorf("reused out: relative error %.3g", e)
	}
	// Too little capacity: a new slice.
	small := make([]complex128, n-1)
	got = p.Forward(small, x)
	if len(got) != n || &got[0] == &small[0] {
		t.Errorf("Forward should allocate when cap(out) < n")
	}
	// out == in: in place.
	in := append([]complex128(nil), x...)
	got = p.Forward(in, in)
	if &got[0] != &in[0] {
		t.Errorf("Forward(in, in) did not run in place")
	}
	if e := relErr(got, want); e > 1e-12 {
		t.Errorf("in place: relative error %.3g", e)
	}
	back := p.Inverse(got, got)
	if e := relErr(back, x); e > 1e-12 {
		t.Errorf("in-place round trip: relative error %.3g", e)
	}
	// src is untouched by an out-of-place transform.
	src := append([]complex128(nil), x...)
	p.Forward(nil, src)
	p.Inverse(nil, src)
	for i := range src {
		if src[i] != x[i] {
			t.Fatalf("out-of-place transform modified its input at %d", i)
		}
	}
}

func TestPlanPanicsOnWrongLength(t *testing.T) {
	p := New(8)
	for name, f := range map[string]func(){
		"forward short": func() { p.Forward(nil, make([]complex128, 7)) },
		"forward long":  func() { p.Forward(nil, make([]complex128, 9)) },
		"inverse short": func() { p.Inverse(nil, make([]complex128, 7)) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			f()
		}()
	}
	p32 := New32(8)
	for name, f := range map[string]func(){
		"32 src short": func() { p32.Forward(make([]complex64, 8), make([]complex64, 7)) },
		"32 dst short": func() { p32.Forward(make([]complex64, 7), make([]complex64, 8)) },
		"32 dst long":  func() { p32.Forward(make([]complex64, 9), make([]complex64, 8)) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			f()
		}()
	}
}

func to64(x []complex128) []complex64 {
	out := make([]complex64, len(x))
	for i, v := range x {
		out[i] = complex64(v)
	}
	return out
}

func to128(x []complex64) []complex128 {
	out := make([]complex128, len(x))
	for i, v := range x {
		out[i] = complex128(v)
	}
	return out
}

func TestPlan32MatchesNaiveDFT(t *testing.T) {
	r := rand.New(rand.NewSource(4))
	for _, n := range refSizes {
		x := to64(randomVector(r, n))
		// Reference on the float32 input, widened, in float64.
		want := naiveDFT(to128(x), -1)
		// Single precision: allow 4·eps32·log2(N), as for the float32
		// radix-2 transform this replaced.
		tol := 4 * 6e-8 * math.Max(1, math.Log2(float64(n)))

		p := New32(n)
		if p.Size() != n {
			t.Fatalf("Size() = %d, want %d", p.Size(), n)
		}
		src := append([]complex64(nil), x...)
		dst := make([]complex64, n)
		p.Forward(dst, src)
		if e := relErr(to128(dst), want); e > tol {
			t.Errorf("n=%d: out-of-place relative error %.3g, want ≤ %.3g", n, e, tol)
		}
		for i := range src {
			if src[i] != x[i] {
				t.Fatalf("n=%d: out-of-place transform modified src at %d", n, i)
			}
		}
		inPlace := append([]complex64(nil), x...)
		p.Forward(inPlace, inPlace)
		if e := relErr(to128(inPlace), want); e > tol {
			t.Errorf("n=%d: in-place relative error %.3g, want ≤ %.3g", n, e, tol)
		}
	}
}

func TestRealForwardMatchesNaiveDFT(t *testing.T) {
	r := rand.New(rand.NewSource(5))
	for _, n := range []int{2, 8, 128, 1000, 1009, 1024, 4096} {
		x := make([]float64, n)
		cx := make([]complex128, n)
		for i := range x {
			x[i] = r.NormFloat64()
			cx[i] = complex(x[i], 0)
		}
		keep := append([]float64(nil), x...)
		want := naiveDFT(cx, -1)[:n/2+1]
		got := RealForward(x)
		if len(got) != n/2+1 {
			t.Fatalf("n=%d: %d bins, want %d", n, len(got), n/2+1)
		}
		if e := relErr(got, want); e > 1e-12 {
			t.Errorf("n=%d: real forward relative error %.3g", n, e)
		}
		for i := range x {
			if x[i] != keep[i] {
				t.Fatalf("n=%d: RealForward modified its input", n)
			}
		}
	}
}

// One plan shared by several goroutines must give each the answer it gives
// alone (run under -race to check the plan is not written to).
func TestPlansAreSafeForConcurrentUse(t *testing.T) {
	const workers, rounds = 8, 50
	for _, n := range []int{1024, 1009, 360} {
		p := New(n)
		p32 := New32(n)
		r := rand.New(rand.NewSource(int64(n)))
		inputs := make([][]complex128, workers)
		wants := make([][]complex128, workers)
		inputs32 := make([][]complex64, workers)
		wants32 := make([][]complex64, workers)
		for w := range inputs {
			inputs[w] = randomVector(r, n)
			wants[w] = p.Forward(nil, inputs[w])
			inputs32[w] = to64(inputs[w])
			wants32[w] = make([]complex64, n)
			p32.Forward(wants32[w], inputs32[w])
		}
		var wg sync.WaitGroup
		errs := make(chan string, workers)
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				out := make([]complex128, n)
				back := make([]complex128, n)
				out32 := make([]complex64, n)
				for i := 0; i < rounds; i++ {
					p.Forward(out, inputs[w])
					for k := range out {
						if out[k] != wants[w][k] {
							errs <- "complex128 forward differs under concurrency"
							return
						}
					}
					p.Inverse(back, out)
					if relErr(back, inputs[w]) > 1e-12 {
						errs <- "complex128 round trip differs under concurrency"
						return
					}
					p32.Forward(out32, inputs32[w])
					for k := range out32 {
						if out32[k] != wants32[w][k] {
							errs <- "complex64 forward differs under concurrency"
							return
						}
					}
				}
			}(w)
		}
		wg.Wait()
		close(errs)
		for e := range errs {
			t.Errorf("n=%d: %s", n, e)
		}
	}
}

func TestToneLandsInItsBin(t *testing.T) {
	const n, bin = 1000, 37
	x := make([]complex64, n)
	for i := range x {
		s, c := math.Sincos(2 * math.Pi * bin * float64(i) / n)
		x[i] = complex(float32(c), float32(s))
	}
	New32(n).Forward(x, x)
	best := 0
	for k := range x {
		if cmplx.Abs(complex128(x[k])) > cmplx.Abs(complex128(x[best])) {
			best = k
		}
	}
	if best != bin || math.Abs(cmplx.Abs(complex128(x[bin]))-n) > 1e-3*n {
		t.Errorf("tone peak at bin %d (|X|=%.3f), want bin %d with |X|≈%d", best, cmplx.Abs(complex128(x[best])), bin, n)
	}
}

// New hands out one shared plan per length, and the cache stays bounded:
// lengths over maxCachedPlanSize are never kept, and once the cached lengths
// add up to maxCachedPlanPoints further lengths get a plan of their own.
// Either way the plan transforms correctly.
func TestNewSharesPlansWithinBounds(t *testing.T) {
	if New(256) != New(256) {
		t.Error("New(256) built a second plan for a cached length")
	}
	big := maxCachedPlanSize * 2
	if New(big) == New(big) {
		t.Errorf("New(%d) shared a plan over the cached size limit", big)
	}

	planCache.mu.Lock()
	saved, savedPoints := planCache.plans, planCache.points
	planCache.plans, planCache.points = map[int]*plan{}, maxCachedPlanPoints-100
	planCache.mu.Unlock()
	defer func() {
		planCache.mu.Lock()
		planCache.plans, planCache.points = saved, savedPoints
		planCache.mu.Unlock()
	}()
	if New(64) != New(64) {
		t.Error("New(64) not shared while the cache had room")
	}
	a, b := New(96), New(96) // 64 + 96 > the 100 points left
	if a == b {
		t.Error("New(96) was cached past maxCachedPlanPoints")
	}
	in := make([]complex128, 96)
	in[1] = 1
	out := a.Forward(nil, in)
	want := naiveDFT(in, -1)
	for i := range out {
		if cmplx.Abs(out[i]-want[i]) > 1e-12 {
			t.Fatalf("uncached plan bin %d = %v, want %v", i, out[i], want[i])
		}
	}

	// Concurrent first use of one length ends with a single shared plan.
	var wg sync.WaitGroup
	got := make([]Plan, 8)
	for i := range got {
		wg.Add(1)
		go func() { defer wg.Done(); got[i] = New(32) }() // 64 + 32 fits
	}
	wg.Wait()
	for i, p := range got {
		if p != got[0] {
			t.Errorf("concurrent first use: caller %d got its own New(32) plan", i)
		}
	}
}
