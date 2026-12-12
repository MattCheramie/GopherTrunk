package fft

import (
	"math"
	"math/bits"
)

// radix2 is an in-place, iterative radix-2 forward FFT on complex64 for
// power-of-two sizes. It backs Plan32 on architectures where the go-fft
// library has no assembly for its float32 passes (see simdFloat32): there
// the library's plain-Go transform is about as fast as this one, and this
// one lets the caller write its windowed input straight into bit-reversed
// order, which saves a pass over the buffer. That matters on the 32-bit
// Android phones `gophertrunk power` was tuned for (#1230).
//
// It keeps the samples in float32 and precomputes every twiddle once.
// Twiddles are computed in float64 and rounded once, so the error is that of
// float32 butterflies: about 1e-6 relative for the sizes a power spectrum
// uses — far below anything a dB display can show.
type radix2 struct {
	n   int
	rev []int32
	tw  []complex64 // stage h (h = 1, 2, 4, …, n/2) at tw[h-1 : 2h-1]
}

// isPow2 reports whether n is a power of two ≥ 2, the sizes radix2 serves.
func isPow2(n int) bool { return n >= 2 && n&(n-1) == 0 }

// newRadix2 plans an n-point transform; n must satisfy isPow2.
func newRadix2(n int) *radix2 {
	logN := bits.TrailingZeros(uint(n))
	p := &radix2{n: n, rev: make([]int32, n), tw: make([]complex64, n-1)}
	for i := range p.rev {
		p.rev[i] = int32(bits.Reverse32(uint32(i)) >> (32 - logN))
	}
	for h := 1; h < n; h <<= 1 {
		for k := 0; k < h; k++ {
			s, c := math.Sincos(-math.Pi * float64(k) / float64(h))
			p.tw[h-1+k] = complex(float32(c), float32(s))
		}
	}
	return p
}

// permute puts x, held in natural order, into bit-reversed order in place.
func (p *radix2) permute(x []complex64) {
	for i, j := range p.rev {
		if int(j) > i {
			x[i], x[j] = x[j], x[i]
		}
	}
}

// transformBitReversed runs the forward DFT, X[k] = Σ x[n]·e^(−2πikn/N), in
// place on x, which must hold the input in bit-reversed order (x[i] at
// rev[i]). On return x holds the spectrum in natural order.
func (p *radix2) transformBitReversed(x []complex64) {
	n := p.n
	x = x[:n]
	// Stage 1: every twiddle is 1.
	for i := 0; i+1 < n; i += 2 {
		a, b := x[i], x[i+1]
		x[i], x[i+1] = a+b, a-b
	}
	if n == 2 {
		return
	}
	// Stage 2: twiddles 1 and −i; multiplying by −i swaps the parts.
	for i := 0; i+3 < n; i += 4 {
		a0, a1, b0, b1 := x[i], x[i+1], x[i+2], x[i+3]
		t1 := complex(imag(b1), -real(b1))
		x[i], x[i+2] = a0+b0, a0-b0
		x[i+1], x[i+3] = a1+t1, a1-t1
	}
	for h := 4; h < n; h <<= 1 {
		tw := p.tw[h-1 : 2*h-1]
		for start := 0; start < n; start += 2 * h {
			lo := x[start : start+h]
			hi := x[start+h : start+2*h]
			lo, hi = lo[:len(tw)], hi[:len(tw)] // bounds-check elimination
			for k, w := range tw {
				// Spelled out in float32: Go evaluates a complex64
				// product in float64 (to limit cancellation), and the
				// widening/narrowing dominated this loop on 32-bit
				// targets. One rounding per operation is plenty for a
				// power spectrum.
				br, bi := real(hi[k]), imag(hi[k])
				wr, wi := real(w), imag(w)
				tr := br*wr - bi*wi
				ti := br*wi + bi*wr
				ar, ai := real(lo[k]), imag(lo[k])
				lo[k] = complex(ar+tr, ai+ti)
				hi[k] = complex(ar-tr, ai-ti)
			}
		}
	}
}
