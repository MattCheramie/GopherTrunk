package receiver_test

// End-to-end soft-decision test for issue #915: modulate real-shaped P25 Phase 2
// air-format superframes carrying a MAC_PTT (ALGID/KID) payload, add AWGN, and
// drive them through the production receiver with SoftDecision off vs on. With
// soft decision the MAC decode retries a burst its hard Reed-Solomon decode
// cannot correct with the least reliable symbols erased (DecodeAirMAC, issue
// #1364), so it must recover at least as many payloads as the hard path at
// every noise level, and exactly as many on a clean signal.

import (
	"math/rand"
	"testing"

	rx "github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2/receiver"
)

// sdStream is the MAC_PTT air stream the soft-decision and equalizer tests
// share.
func sdStream(t *testing.T, nSF int) []complex64 {
	t.Helper()
	return pttStream(t, nSF, 600, 0xB915)
}

func sdDecode(iq []complex64, soft bool) int {
	return countPTT(runPTT(iq, rx.Options{
		SampleRateHz: 8 * rx.SymbolRate,
		ClockMode:    rx.ClockGardner,
		GardnerGain:  0.005,
		SoftDecision: soft,
	}))
}

func sdAddNoise(iq []complex64, sigma float64, seed int64) []complex64 {
	rng := rand.New(rand.NewSource(seed))
	out := make([]complex64, len(iq))
	for i, s := range iq {
		out[i] = s + complex(float32(rng.NormFloat64()*sigma), float32(rng.NormFloat64()*sigma))
	}
	return out
}

// TestSoftDecisionNoiseless: clean signal ⇒ soft and hard recover the same.
func TestSoftDecisionNoiseless(t *testing.T) {
	iq := sdStream(t, 6)
	hard := sdDecode(iq, false)
	soft := sdDecode(iq, true)
	if hard == 0 {
		t.Fatalf("hard recovered 0 payloads on clean signal")
	}
	if soft != hard {
		t.Fatalf("clean signal: soft recovered %d, hard %d — must match", soft, hard)
	}
}

// TestSoftDecisionBeatsHard: the soft path recovers more MAC payloads than
// hard across the noisy sweep, and never fewer.
func TestSoftDecisionBeatsHard(t *testing.T) {
	base := sdStream(t, 40)
	totalHard, totalSoft := 0, 0
	for _, sigma := range []float64{0.30, 0.35, 0.40} {
		var hSum, sSum int
		for seed := int64(1); seed <= 4; seed++ {
			iq := sdAddNoise(base, sigma, seed)
			hSum += sdDecode(iq, false)
			sSum += sdDecode(iq, true)
		}
		t.Logf("sigma=%.2f  hard=%d  soft=%d  (of 41 MAC_PTT bursts × 4 seeds)", sigma, hSum, sSum)
		if sSum < hSum {
			t.Errorf("sigma=%.2f: soft %d recovered FEWER than hard %d", sigma, sSum, hSum)
		}
		totalHard += hSum
		totalSoft += sSum
	}
	t.Logf("TOTAL hard=%d soft=%d", totalHard, totalSoft)
	if totalSoft <= totalHard {
		t.Errorf("soft-decision did not improve payload recovery (hard=%d soft=%d)", totalHard, totalSoft)
	}
}
