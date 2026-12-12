package tuner

import (
	"fmt"
	"testing"
)

// BenchmarkChannelizerBank runs the polyphase bank as the wideband engine
// builds it (48 kHz taps, 16 taps per branch, Kaiser β 9, bins chosen as
// widebandt2's channelizerBinsFor does: 16 at 2.4 MS/s, 64 at 10 MS/s) on
// 8192-sample chunks, with taps spread over ±40 % of the sample rate.
func BenchmarkChannelizerBank(b *testing.B) {
	for _, c := range []struct {
		name string
		rate float64
		bins int
		taps int
	}{
		{"2p4MS_8taps", 2_400_000, 16, 8},
		{"2p4MS_32taps", 2_400_000, 16, 32},
		{"10MS_32taps", 10_000_000, 64, 32},
	} {
		b.Run(c.name, func(b *testing.B) {
			bank := NewChannelizerBank(c.rate, 48_000, 0.05, c.bins, 16, 9.0)
			offs := make([]float64, c.taps)
			for i := range offs {
				offs[i] = -0.4*c.rate + 0.8*c.rate*(float64(i)+0.5)/float64(c.taps) + 3_125
			}
			for _, o := range offs {
				if err := bank.AddTap(o, func([]complex64) {}); err != nil {
					b.Fatal(fmt.Sprintf("AddTap(%.0f): %v", o, err))
				}
			}
			chunk := newToneGen(c.rate, 0.2, offs...).Next(8192)
			b.SetBytes(int64(len(chunk)))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				bank.Process(chunk)
			}
		})
	}
}
