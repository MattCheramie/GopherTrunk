package powersweep

import (
	"math/rand"
	"strconv"
	"testing"
)

// BenchmarkHopAccumulate is one hop's worth of accumulate (64 FFT frames of
// windowing, transform and power sums, with the DC line bookkeeping on) at
// the sweep's common FFT sizes. ns/op is per hop; MB/s is mega-samples per
// second.
func BenchmarkHopAccumulate(b *testing.B) {
	for _, n := range []int{512, 1024, 4096, 16384} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			a := newAccumulator(n)
			iq := make([]complex64, 64*n)
			r := rand.New(rand.NewSource(1))
			for i := range iq {
				iq[i] = complex(float32(r.NormFloat64()), float32(r.NormFloat64()))
			}
			b.SetBytes(int64(len(iq)))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				a.reset()
				a.add(iq)
			}
		})
	}
}
