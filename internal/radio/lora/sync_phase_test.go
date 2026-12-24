package lora

import (
	"math"
	"math/rand"
	"testing"
)

// delayFrac delays in by d samples (any real d >= 0) with a
// Blackman-windowed sinc, written here so it shares nothing with the
// receiver's resamplers.
func delayFrac(in []complex64, d float64) []complex64 {
	const half = 32
	out := make([]complex64, len(in)+int(math.Ceil(d)))
	for k := range out {
		x := float64(k) - d
		i0 := int(math.Floor(x))
		var re, im float64
		for i := i0 - half + 1; i <= i0+half; i++ {
			if i < 0 || i >= len(in) {
				continue
			}
			u := x - float64(i)
			s := 1.0
			if u != 0 {
				s = math.Sin(math.Pi*u) / (math.Pi * u)
			}
			w := 0.42 + 0.5*math.Cos(math.Pi*u/half) + 0.08*math.Cos(2*math.Pi*u/half)
			re += float64(real(in[i])) * s * w
			im += float64(imag(in[i])) * s * w
		}
		out[k] = complex(float32(re), float32(im))
	}
	return out
}

// TestSyncFrameAtAnySubChipPhase decodes frames that start anywhere between
// two chips, after noise, at 2 samples per chip (what the receiver feeds
// the decoder). An over-the-air frame starts at a random instant, so every
// phase is as likely as the chip grid that every other fixture uses.
//
// Two faults made frames fail here. The search steps into the preamble one
// chip at a time from noise and locked on a window holding only its first
// chips, whose bin read up to 3 off under noise; and the timing solve
// dropped the preamble's fractional bin, which left a frame starting about
// half a chip off the grid read half a chip late, every symbol straddling
// two bins. Before the fix 13 of these 64 frames failed, at every SF from
// 7 to 10 and at both noise levels (in-band SNR 24 and 14 dB).
func TestSyncFrameAtAnySubChipPhase(t *testing.T) {
	const osf = 2
	pl := []byte("frame off the chip grid")
	fails := 0
	total := 0
	for _, sf := range []int{7, 8, 9, 10} {
		clean := LoRaModulate(pl, sf, 1, osf, BW125, true, 0x12)
		for _, sigma := range []float64{0.06, 0.2} { // ~24 and ~14 dB in-band
			for eighth := 0; eighth < 16; eighth += 2 { // 0 to 1.75 chips in quarter chips
				total++
				rng := rand.New(rand.NewSource(int64(1000*sf + 10*eighth + int(sigma*100))))
				lead := 3*len(clean)/(1<<uint(sf)) + rng.Intn(1<<uint(sf)) // a few hundred samples, any
				iq := delayFrac(clean, float64(lead)+float64(eighth)/4)
				iq = append(iq, make([]complex64, 2*len(clean)/8)...)
				for i := range iq {
					iq[i] += complex(float32(sigma*rng.NormFloat64()), float32(sigma*rng.NormFloat64()))
				}
				f, ok := NewDemodulator(sf, osf, BW125).DecodeFirst(iq)
				if !ok || !f.CRCOK || string(f.Payload) != string(pl) {
					fails++
					t.Errorf("SF%d, noise %.2f, start %.2f chips past the grid: ok=%v crc=%v cfo %.0f Hz",
						sf, sigma, float64(eighth)/8, ok, f.CRCOK, f.CFOHz)
				}
			}
		}
	}
	if fails > 0 {
		t.Logf("%d of %d frames failed", fails, total)
	}
}
