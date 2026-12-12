package mbe

import (
	"math"
	"math/rand"
	"testing"
)

// BenchmarkSynthUnvoicedOverlapAdd is the §6.4 unvoiced synthesis of one
// frame (forward 256-point FFT, spectral shaping, inverse FFT, window and
// overlap-add), as the vocoders run it per 20 ms frame.
func BenchmarkSynthUnvoicedOverlapAdd(b *testing.B) {
	p := Params{Header: Header{W0: math.Pi / 30, L: 10}}
	var M [57]float64
	for l := range M {
		M[l] = 1
	}
	r := rand.New(rand.NewSource(1))
	noise := make([]float64, UnvoicedFFTSize)
	for i := range noise {
		noise[i] = r.NormFloat64()
	}
	var s SynthState
	dst := make([]float64, SamplesPerFrame)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		SynthUnvoicedOverlapAdd(&s, p, &M, noise, dst)
	}
}
