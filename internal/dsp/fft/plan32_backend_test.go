package fft

import (
	"math"
	"math/rand"
	"testing"
)

// Plan32 has two backends: the library, and the in-tree radix-2 transform
// for power-of-two sizes where the library has no float32 assembly. Both are
// held to the direct DFT here on every architecture, through every entry
// point, so the one a given build does not pick is still tested.
func TestPlan32BackendsMatchNaiveDFT(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	for _, n := range []int{2, 4, 8, 64, 256, 1024, 4096} {
		src := make([]complex64, n)
		ref := make([]complex128, n)
		win := make([]float32, n)
		wref := make([]complex128, n)
		for i := range src {
			src[i] = complex(float32(r.NormFloat64()), float32(r.NormFloat64()))
			ref[i] = complex128(src[i])
			win[i] = float32(0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(n)))
			wref[i] = complex(float64(real(src[i])*win[i]), float64(imag(src[i])*win[i]))
		}
		want, wantWin := naiveDFT(ref, -1), naiveDFT(wref, -1)
		tol := 4 * 1.2e-7 * math.Log2(float64(n)+1) * math.Sqrt(float64(n)) * 2
		check := func(name string, got []complex64, want []complex128) {
			t.Helper()
			for k := range got {
				d := complex128(got[k]) - want[k]
				if math.Hypot(real(d), imag(d)) > tol {
					t.Fatalf("n=%d %s: bin %d = %v, want %v (tol %.2g)", n, name, k, got[k], want[k], tol)
				}
			}
		}
		for _, radix := range []bool{false, true} {
			p := newPlan32(n, radix)
			if (p.r != nil) != radix {
				t.Fatalf("n=%d: newPlan32(radix2=%v) picked the other backend", n, radix)
			}
			name := map[bool]string{false: "library", true: "radix-2"}[radix]

			keep := append([]complex64(nil), src...)
			dst := make([]complex64, n)
			p.Forward(dst, src)
			check(name+" Forward", dst, want)

			inPlace := append([]complex64(nil), src...)
			p.Forward(inPlace, inPlace)
			check(name+" Forward in place", inPlace, want)

			p.ForwardWindowed(dst, src, win)
			check(name+" ForwardWindowed", dst, wantWin)

			for i := range src {
				if src[i] != keep[i] {
					t.Fatalf("n=%d %s: src[%d] was modified", n, name, i)
				}
			}
		}
	}
}

// The radix-2 backend is only for power-of-two sizes; any other size comes
// from the library whatever the architecture prefers.
func TestPlan32RadixOnlyForPowersOfTwo(t *testing.T) {
	for _, n := range []int{0, 1, 3, 6, 100, 1000, 1009} {
		if p := newPlan32(n, true); p.r != nil {
			t.Errorf("n=%d: radix-2 backend picked for a size it cannot serve", n)
		}
	}
	if p := New32(1024); (p.r != nil) == simdFloat32 {
		t.Errorf("New32(1024): radix-2 backend = %v with simdFloat32 = %v", p.r != nil, simdFloat32)
	}
}

func TestPlan32ForwardWindowedPanicsOnLength(t *testing.T) {
	for _, radix := range []bool{false, true} {
		p := newPlan32(8, radix)
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("radix2=%v: no panic on a short window", radix)
				}
			}()
			p.ForwardWindowed(make([]complex64, 8), make([]complex64, 8), make([]float32, 7))
		}()
	}
}
