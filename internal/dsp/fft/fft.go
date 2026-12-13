// Package fft is the one place GopherTrunk takes its Fourier transforms
// from. Every transform is backed by github.com/go-fft/fft, a pure-Go
// (cgo-free) library that serves any length: mixed-radix passes for lengths
// with small prime factors, Rader's or Bluestein's algorithm otherwise.
// Call sites see only this package, so the backend can change without
// disturbing them.
//
// Three entry points:
//
//   - New: a complex128 plan of any length behind the Plan interface.
//     Forward is unnormalized, Inverse divides by the length.
//   - New32: a complex64 plan for hot paths that keep their samples in
//     float32 (the `power` sweep, #1230; the overlap-save channelizer),
//     forward and unscaled inverse, in place or not.
//     On architectures where the library has no float32 assembly it uses
//     the in-tree radix-2 transform for power-of-two sizes.
//   - RealForward: the non-redundant half spectrum of a real sequence.
//
// The library's plans are immutable once built and safe for concurrent use
// by several goroutines, so one Plan or Plan32 may be shared. (The gonum
// plan this package used to wrap was not; call sites that lock around a
// plan were written for it and keep their locks.)
package fft

import (
	"sync"

	gofft "github.com/go-fft/fft"
)

// Plan is a complex128 transform of a fixed length.
type Plan interface {
	// Size is the transform length.
	Size() int
	// Forward writes X[k] = Σ x[n]·e^(−2πikn/N) of in to out and returns
	// it. in must hold exactly Size() samples. out is reused when its
	// capacity is at least Size() (it may be in itself) and allocated
	// otherwise.
	Forward(out, in []complex128) []complex128
	// Inverse writes the inverse transform of in, divided by Size(), to
	// out and returns it, with the same length and out rules as Forward.
	Inverse(out, in []complex128) []complex128
}

type plan struct {
	n int
	p *gofft.Plan
}

// New returns an n-point complex128 plan. Any n ≥ 0 is accepted.
//
// Plans are immutable, so New hands out one shared plan per length instead
// of building a new one each time: several call sites ask for a plan on
// every call (the vocoders' unvoiced synthesis does once per 20 ms frame),
// and building a plan costs more than the transform at those sizes. The
// cache is bounded (lengths up to maxCachedPlanSize, maxCachedPlanPoints in
// total), so a caller that asks for many different lengths, as a capture of
// arbitrary length does, cannot grow it without limit; past the bound New
// builds a plan the caller owns.
func New(n int) Plan {
	if n > maxCachedPlanSize {
		return &plan{n: n, p: gofft.NewPlan(n)}
	}
	planCache.mu.RLock()
	p := planCache.plans[n]
	planCache.mu.RUnlock()
	if p != nil {
		return p
	}
	p = &plan{n: n, p: gofft.NewPlan(n)}
	planCache.mu.Lock()
	defer planCache.mu.Unlock()
	if q := planCache.plans[n]; q != nil {
		return q
	}
	if planCache.points+n <= maxCachedPlanPoints {
		planCache.plans[n] = p
		planCache.points += n
	}
	return p
}

const (
	maxCachedPlanSize   = 1 << 14
	maxCachedPlanPoints = 1 << 18
)

var planCache = struct {
	mu     sync.RWMutex
	plans  map[int]*plan
	points int
}{plans: map[int]*plan{}}

func (p *plan) Size() int { return p.n }

func (p *plan) prepare(out, in []complex128) []complex128 {
	if len(in) != p.n {
		panic("fft: input length != plan size")
	}
	if cap(out) < p.n {
		return make([]complex128, p.n)
	}
	return out[:p.n]
}

func (p *plan) Forward(out, in []complex128) []complex128 {
	out = p.prepare(out, in)
	return p.p.FFT(out, in)
}

func (p *plan) Inverse(out, in []complex128) []complex128 {
	out = p.prepare(out, in)
	return p.p.IFFT(out, in)
}

// Plan32 is a complex64 transform of a fixed length. Its arithmetic
// is float32 throughout, with tables computed in float64 and rounded once,
// so the error is about 1e-6 of the vector's norm at the sizes a power
// spectrum uses: far below anything a dB display shows.
//
// The go-fft library serves it wherever that library has assembly for its
// float32 passes (simdFloat32). Elsewhere a power-of-two size is served by
// the in-tree radix-2 transform, which on those targets is as fast or
// faster in a windowed power spectrum (measured on 32-bit x86: the library
// 7 to 25 % slower per `power` hop).
type Plan32 struct {
	n int
	p *gofft.Plan32 // nil when r serves the plan
	r *radix2
}

// New32 plans an n-point complex64 transform. Any n ≥ 0 is accepted.
func New32(n int) *Plan32 { return newPlan32(n, !simdFloat32) }

// newPlan32 is New32 with the backend choice explicit, so tests cover both
// on every architecture.
func newPlan32(n int, preferRadix2 bool) *Plan32 {
	if preferRadix2 && isPow2(n) {
		return &Plan32{n: n, r: newRadix2(n)}
	}
	return &Plan32{n: n, p: gofft.NewPlan32(n)}
}

// Size is the transform length.
func (p *Plan32) Size() int { return p.n }

// Forward writes X[k] = Σ x[n]·e^(−2πikn/N) of src to dst, both of length
// Size(), unnormalized. dst may be src itself (an in-place transform); src
// is otherwise left unchanged. It panics on a length other than Size().
func (p *Plan32) Forward(dst, src []complex64) {
	if len(src) != p.n || len(dst) != p.n {
		panic("fft: input length != plan size")
	}
	if p.r == nil {
		p.p.FFT(dst, src)
		return
	}
	if &dst[0] == &src[0] {
		p.r.permute(dst)
	} else {
		for i, s := range src {
			dst[p.r.rev[i]] = s
		}
	}
	p.r.transformBitReversed(dst)
}

// Inverse writes x[n] = Σ X[k]·e^(+2πikn/N) of src to dst, both of length
// Size(): the inverse DFT NOT divided by N, so Inverse(Forward(x)) is N·x.
// A caller that filters in the frequency domain folds 1/N into its own
// coefficients instead of paying a pass over the output. dst may be src
// itself; src is otherwise left unchanged. It panics on a length other than
// Size().
func (p *Plan32) Inverse(dst, src []complex64) {
	if len(src) != p.n || len(dst) != p.n {
		panic("fft: input length != plan size")
	}
	if p.r == nil {
		p.p.IFFTNorm(dst, src, gofft.NormForward) // NormForward: inverse unscaled
		return
	}
	// The radix-2 transform is forward only: conj(F(conj(X))) is the
	// unscaled inverse.
	if &dst[0] == &src[0] {
		for i, s := range dst {
			dst[i] = complex(real(s), -imag(s))
		}
		p.r.permute(dst)
	} else {
		for i, s := range src {
			dst[p.r.rev[i]] = complex(real(s), -imag(s))
		}
	}
	p.r.transformBitReversed(dst)
	for i, s := range dst {
		dst[i] = complex(real(s), -imag(s))
	}
}

// ForwardWindowed writes the unnormalized forward transform of src[i]·win[i]
// to dst: the windowed transform a power spectrum takes, as one call so each
// backend can fold the window into its own first pass over the samples. All
// three slices have length Size() (it panics otherwise); src is left
// unchanged and dst must not be src.
func (p *Plan32) ForwardWindowed(dst, src []complex64, win []float32) {
	if len(src) != p.n || len(dst) != p.n || len(win) != p.n {
		panic("fft: input length != plan size")
	}
	if p.r == nil {
		for i, w := range win {
			s := src[i]
			dst[i] = complex(real(s)*w, imag(s)*w)
		}
		p.p.FFT(dst, dst)
		return
	}
	rev := p.r.rev[:len(win)]
	for i, w := range win {
		s := src[i]
		dst[rev[i]] = complex(real(s)*w, imag(s)*w)
	}
	p.r.transformBitReversed(dst)
}

// RealForward returns the first len(x)/2+1 bins (0 … N/2) of the
// unnormalized forward transform of the real sequence x; the rest are their
// conjugate mirror. x is not modified.
func RealForward(x []float64) []complex128 {
	return gofft.RFFT(x)
}

// Cmplx64ToCmplx128 / Cmplx128ToCmplx64 are convenience converters for the
// IQ pipeline (which is complex64) at the boundary of a complex128 Plan.
func Cmplx64ToCmplx128(dst []complex128, src []complex64) []complex128 {
	if cap(dst) < len(src) {
		dst = make([]complex128, len(src))
	} else {
		dst = dst[:len(src)]
	}
	for i, s := range src {
		dst[i] = complex(float64(real(s)), float64(imag(s)))
	}
	return dst
}

func Cmplx128ToCmplx64(dst []complex64, src []complex128) []complex64 {
	if cap(dst) < len(src) {
		dst = make([]complex64, len(src))
	} else {
		dst = dst[:len(src)]
	}
	for i, s := range src {
		dst[i] = complex(float32(real(s)), float32(imag(s)))
	}
	return dst
}
