package spectrum

import (
	"math/rand"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/fft"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/window"
)

func benchIQ(n int) []complex64 {
	r := rand.New(rand.NewSource(1))
	iq := make([]complex64, n)
	for i := range iq {
		iq[i] = complex(float32(r.NormFloat64()), float32(r.NormFloat64()))
	}
	return iq
}

// BenchmarkWelch4096 is a 4096-point Welch PSD with 50 % overlap over
// 65536 samples (31 segments).
func BenchmarkWelch4096(b *testing.B) {
	const n = 4096
	plan := fft.New(n)
	win := window.Hann(n)
	var winSum float64
	for _, w := range win {
		winSum += w * w
	}
	iq := benchIQ(1 << 16)
	b.SetBytes(int64(len(iq)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		Welch(plan, win, winSum, iq, n/2)
	}
}

// BenchmarkAverageDB4096 is the averaged 4096-point spectrum over 65536
// samples (16 frames), plan construction included as the function does it.
func BenchmarkAverageDB4096(b *testing.B) {
	iq := benchIQ(1 << 16)
	b.SetBytes(int64(len(iq)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		AverageDB(iq, 0, 2_400_000, 4096)
	}
}
