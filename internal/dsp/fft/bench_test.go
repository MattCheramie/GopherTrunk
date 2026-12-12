package fft

import (
	"math/rand"
	"strconv"
	"testing"
)

// BenchmarkForward is one complex128 forward transform through New at the
// sizes the tree uses (powers of two) and a few it may (1000, 1009 prime).
func BenchmarkForward(b *testing.B) {
	for _, n := range []int{64, 256, 1024, 4096, 16384, 1000, 1009} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			p := New(n)
			r := rand.New(rand.NewSource(1))
			in := make([]complex128, n)
			for i := range in {
				in[i] = complex(r.NormFloat64(), r.NormFloat64())
			}
			out := make([]complex128, n)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				p.Forward(out, in)
			}
		})
	}
}

// BenchmarkNewForward256 is plan construction plus one 256-point forward
// transform, the shape of call sites that build a plan per call.
func BenchmarkNewForward256(b *testing.B) {
	in := make([]complex128, 256)
	for i := range in {
		in[i] = complex(float64(i%7), 0)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		New(256).Forward(in, in)
	}
}
