package lora

import (
	"math/rand"
	"testing"
)

// noiseIQ is n samples of complex white noise of standard deviation sigma
// per component.
func noiseIQ(n int, sigma float64, rng *rand.Rand) []complex64 {
	out := make([]complex64, n)
	for i := range out {
		out[i] = complex(float32(sigma*rng.NormFloat64()), float32(sigma*rng.NormFloat64()))
	}
	return out
}

// TestPreambleSearchCostsOneWindowPerSymbol: searching a stretch with no
// frame in it dechirps and transforms one window per symbol. The search
// used to step one chip at a time, 2^SF windows a symbol, which put the
// receiver many times slower than real time: 14x at 125 kHz with the SF
// detected, 107x at 812.5 kHz.
func TestPreambleSearchCostsOneWindowPerSymbol(t *testing.T) {
	for _, sf := range []int{7, 9, 12} {
		d := newDechirper(sf, DefaultOversample)
		const symbols = 64
		buf := noiseIQ(symbols*d.sps, 1, rand.New(rand.NewSource(int64(sf))))
		if s := d.syncFrame(buf, 0); s.ok {
			t.Fatalf("SF%d: a frame found in noise", sf)
		}
		if d.windows > symbols {
			t.Errorf("SF%d: %d windows for %d symbols of noise, want at most one per symbol", sf, d.windows, symbols)
		}
	}
}

// TestDecodeFromInsideAFrameFindsTheNext: a search that starts inside a
// frame's payload, as the receiver's does after a frame it could not
// decode, finds the frame after it. The chip-step search took any one
// payload chirp for a preamble (its bin moves one per chip step), found no
// SFD after it, and returned the buffer's end, so the next frame was lost.
func TestDecodeFromInsideAFrameFindsTheNext(t *testing.T) {
	const sf, osf = 9, DefaultOversample
	rng := rand.New(rand.NewSource(5))
	first := LoRaModulate([]byte("the frame the search starts inside of"), sf, 4, osf, BW125, true, 0x12)
	pl := []byte("the frame after it")
	second := LoRaModulate(pl, sf, 1, osf, BW125, true, 0x12)
	sps := osf << sf
	buf := append(noiseIQ(3*sps, 0.05, rng), first...)
	buf = append(buf, noiseIQ(2*sps, 0.05, rng)...)
	buf = append(buf, second...)
	buf = append(buf, noiseIQ(3*sps, 0.05, rng)...)
	for i := range buf {
		buf[i] += complex(float32(0.05*rng.NormFloat64()), float32(0.05*rng.NormFloat64()))
	}

	// Start in the first frame's payload, a few symbols past its header.
	start := 3*sps + (PreambleSymbols+4+HeaderSymbols+5)*sps + sps/3
	f, _, ok := NewDemodulator(sf, osf, BW125).DecodeFrom(buf, start)
	if !ok || !f.CRCOK || string(f.Payload) != string(pl) {
		t.Fatalf("from inside the first frame: ok=%v crc=%v payload %q, want %q", ok, f.CRCOK, f.Payload, pl)
	}
}

// TestSearchResumesPastAPreambleWithNoSFD: a run of identical chirps with
// no SFD after it (a preamble whose frame was lost to a collision or a
// fade, or an interferer) locks the search, which then finds no SFD. The
// search used to resume at the end of the buffer, losing the frame behind
// the run; it resumes past the run's lock.
func TestSearchResumesPastAPreambleWithNoSFD(t *testing.T) {
	const sf, osf = 8, DefaultOversample
	rng := rand.New(rand.NewSource(9))
	sps := osf << sf
	buf := noiseIQ(3*sps, 0.05, rng)
	for i := 0; i < 10; i++ {
		buf = append(buf, GenSymbolChirp(sf, osf, 77)...)
	}
	buf = append(buf, noiseIQ(30*sps, 0.05, rng)...) // past the SFD scan
	pl := []byte("behind the orphan preamble")
	buf = append(buf, LoRaModulate(pl, sf, 2, osf, BW125, true, 0x12)...)
	buf = append(buf, noiseIQ(3*sps, 0.05, rng)...)

	m := NewDemodulator(sf, osf, BW125)
	var got []Frame
	for start := 0; start < len(buf); {
		f, end, ok := m.DecodeFrom(buf, start)
		if ok {
			got = append(got, f)
		}
		if end <= start {
			t.Fatalf("no progress at %d", start)
		}
		start = end
	}
	if len(got) != 1 || string(got[0].Payload) != string(pl) || !got[0].CRCOK {
		t.Fatalf("DecodeFrom loop found %d frames, want the one behind the orphan preamble", len(got))
	}
	if fs := m.DecodeBuffer(buf); len(fs) != 1 || string(fs[0].Payload) != string(pl) {
		t.Fatalf("DecodeBuffer found %d frames, want the one behind the orphan preamble", len(fs))
	}
}
