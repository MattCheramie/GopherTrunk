package receiver

import (
	"math"
	"math/rand"
	"testing"
)

// TestCarrierLoopKeepsWeakRealAirSignaling pins the fine carrier loop's
// effect on decode yield near the threshold, on the real MMR Phase 2 carrier
// (the committed 48 kHz slice: 6 signaling bursts clean). White noise is
// added so the wideband SNR (48 kHz) is -1 dB, where about half the bursts
// decode, over 300 fixed noise draws (1800 bursts), through the production
// soft path.
//
// The loop used to step its de-rotation phase by kp·e every symbol, on top of
// the frequency estimate. The detector is differential, so that step only
// adds the noise of the symbols it was computed from to the next
// differential. With it the receiver decoded 786 of 1800 bursts; without it
// (frequency estimate only, same time constant) 910, 16 % more. The bound
// sits midway, 62 bursts from each. The draws are fixed, so the test is
// deterministic; the margin is there so an unrelated small change in the
// chain does not flip it (a binomial spread on ~900 of 1800 is ~21 bursts).
func TestCarrierLoopKeepsWeakRealAirSignaling(t *testing.T) {
	iq := loadCS16(t, mmrPhase2Fixture)
	clean, _, _ := decodeMMRSignalling(iq, true)
	if len(clean) != 6 {
		t.Fatalf("clean slice decodes %d signaling bursts, want 6", len(clean))
	}
	var p float64
	for _, x := range iq {
		p += float64(real(x)*real(x) + imag(x)*imag(x))
	}
	p /= float64(len(iq))
	const (
		snrDB = -1.0
		draws = 300
		want  = 848
	)
	sd := math.Sqrt(p / math.Pow(10, snrDB/10) / 2)
	noisy := make([]complex64, len(iq))
	total := 0
	for seed := int64(0); seed < draws; seed++ {
		r := rand.New(rand.NewSource(0x1438 + seed))
		for i, x := range iq {
			noisy[i] = x + complex(float32(r.NormFloat64()*sd), float32(r.NormFloat64()*sd))
		}
		s, _, _ := decodeMMRSignalling(noisy, true)
		total += len(s)
	}
	t.Logf("%.0f dB: %d of %d signaling bursts decoded", snrDB, total, draws*len(clean))
	if total < want {
		t.Fatalf("%.0f dB: %d of %d signaling bursts decoded, want at least %d (frequency-only loop: 910; with the old proportional phase step: 786)",
			snrDB, total, draws*len(clean), want)
	}
}
