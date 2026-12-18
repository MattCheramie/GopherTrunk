package siglab

import (
	"fmt"
	"math"
	"math/rand"
	"testing"
)

// twoLevelFSK is a continuous-phase 2-FSK carrier of random bits: the shape of
// an unknown narrowband data burst.
func twoLevelFSK(seed int64, seconds, rate, baud, devHz float64) []complex64 {
	rng := rand.New(rand.NewSource(seed))
	n := int(seconds * rate)
	iq := make([]complex64, n)
	samplesPerBit := rate / baud
	phase, next := 0.0, samplesPerBit
	bit := rng.Intn(2)
	for i := range iq {
		if float64(i) >= next {
			bit = rng.Intn(2)
			next += samplesPerBit
		}
		f := -devHz
		if bit == 1 {
			f = devHz
		}
		iq[i] = complex64(complex(math.Cos(phase), math.Sin(phase)))
		phase += 2 * math.Pi * f / rate
	}
	return iq
}

// TestIdentifyTwoLevelFSKIsNotP25Phase2: a 2-FSK burst is not P25 Phase 2.
//
// The H-DQPSK slicer decides on the phase step between symbols, and its
// decision regions are the four quadrants. A 2-FSK carrier at ±1200 Hz steps
// ±72° per 6000 Hz symbol (±36° at ±600 Hz), so it comes out as a stream of
// two dibits a quadrant apart. The Phase 2 sync word is itself made of two
// dibits a quadrant apart, so such a stream matches it by chance many times a
// second. Without the frame-period check every case below was named
// p25-phase2 with a confidence of 0.45 to 0.62, over the 0.40 floor.
func TestIdentifyTwoLevelFSKIsNotP25Phase2(t *testing.T) {
	const rate = 48000
	for _, c := range []struct{ baud, dev float64 }{
		{4800, 1200},
		{3600, 1200}, // the Motorola Type II control channel's rate and deviation
		{2400, 1200},
		{1200, 600},
	} {
		for seed := int64(1); seed <= 3; seed++ {
			name := fmt.Sprintf("%.0f-baud-%.0f-Hz-seed-%d", c.baud, c.dev, seed)
			t.Run(name, func(t *testing.T) {
				iq := twoLevelFSK(seed, 1, rate, c.baud, c.dev)
				idr, err := IdentifyIQ(iq, name, IdentifyConfig{SampleRateHz: rate, Format: FormatF32})
				if err != nil {
					t.Fatalf("IdentifyIQ: %v", err)
				}
				if !idr.Inconclusive {
					t.Errorf("random 2-FSK identified as %q (confidence %.2f), want inconclusive\n  candidates: %v",
						idr.Winner, idr.Confidence, topN(idr, 3))
				}
			})
		}
	}
}

// TestIdentifyP25Phase2OnRealAir holds the other side: the frame-period check
// must not cost a real Phase 2 carrier its identification. The capture is the
// idle MMR voice channel at 420.650 MHz (1.09 s, three superframes), where the
// sync words are whole 180-dibit packets apart.
func TestIdentifyP25Phase2OnRealAir(t *testing.T) {
	idr, err := Identify("../radio/p25/phase2/receiver/testdata/mmr-s9-420650k-p2-48k.cs16",
		IdentifyConfig{SampleRateHz: 48000, Format: FormatS16})
	if err != nil {
		t.Fatalf("Identify: %v", err)
	}
	if idr.Winner != "p25-phase2" || idr.Inconclusive {
		t.Fatalf("winner = %q (confidence %.2f, inconclusive %v), want p25-phase2\n  candidates: %v",
			idr.Winner, idr.Confidence, idr.Inconclusive, topN(idr, 3))
	}
	for _, c := range idr.Candidates {
		if c.Protocol != "p25-phase2" {
			continue
		}
		if c.ModalSpacing <= 0 || c.ModalSpacing%180 != 0 {
			t.Errorf("sync words %d dibits apart, want a whole number of 180-dibit packets", c.ModalSpacing)
		}
		if c.SyncHits < 12 {
			t.Errorf("sync hits = %d, want at least 12 of the capture's 18", c.SyncHits)
		}
	}
}
