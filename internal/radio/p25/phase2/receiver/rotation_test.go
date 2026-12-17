package receiver

import (
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
	"github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2"
)

// unseededRun runs the voice chain's receiver over the MMR carrier moved
// offHz, with the coarse carrier seed held off so the Costas loop (pull-in
// ±SymbolRate/8 = ±750 Hz) is all that tracks the carrier. A carrier
// 1500 Hz (SymbolRate/4) from where the loop locks turns every
// differential symbol by a quarter turn, which the loop's phase detector
// cannot see; that is the residual the framer's rotation search exists
// for (issue #915). It returns the receiver's dibits, the bursts the
// framer cuts from them and how many signaling bursts decode CRC-valid.
func unseededRun(t *testing.T, offHz float64) (dibits []uint8, bursts []phase2.AirBurst, validMAC int) {
	t.Helper()
	iq := keyUp(loadCS16(t, mmrPhase2Fixture), 48_000, 0, offHz, 40)
	masks := phase2.NewAirMasks(framing.PN44SeedFromIdentity(0xBEE00, 0x164, 0x164))
	fr := phase2.NewAirFramer()
	rx := New(Options{
		SampleRateHz: 48_000, ClockMode: ClockGardner, GardnerGain: 0.005,
		DibitSink: func(d []uint8, base int) {
			dibits = append(dibits, d...)
			for _, b := range fr.Process(d, base) {
				bursts = append(bursts, b)
				if b.DUID.IsSignalling() {
					if _, ok := phase2.DecodeAirMAC(b, masks); ok {
						validMAC++
					}
				}
			}
		},
	})
	rx.seeded = true // no coarse seed: the carrier stays where offHz put it
	rx.ArmTimingAcquisition()
	for i := 0; i < len(iq); i += 655 {
		rx.Process(iq[i:min(i+655, len(iq))])
	}
	return dibits, bursts, validMAC
}

// dibitMap aligns got against ref (lags ±8 dibits, skipping the first
// 2000 while the loops settle) and returns, at the best lag, the dibit
// each reference dibit most often reads as and the fraction that does.
func dibitMap(ref, got []uint8) (perm [4]uint8, frac [4]float64) {
	bestScore := -1
	for lag := -8; lag <= 8; lag++ {
		var m [4][4]int
		for i := 2000; i < len(ref); i++ {
			if j := i + lag; j >= 0 && j < len(got) {
				m[ref[i]&3][got[j]&3]++
			}
		}
		score := 0
		var p [4]uint8
		var f [4]float64
		for a := 0; a < 4; a++ {
			best, tot := 0, 0
			for b := 0; b < 4; b++ {
				tot += m[a][b]
				if m[a][b] > m[a][best] {
					best = b
				}
			}
			score += m[a][best]
			p[a] = uint8(best)
			if tot > 0 {
				f[a] = float64(m[a][best]) / float64(tot)
			}
		}
		if score > bestScore {
			bestScore, perm, frac = score, p, f
		}
	}
	return perm, frac
}

// TestCarrierQuarterTurnPermutesCanonicalDibits pins what a residual
// carrier error of SymbolRate/4 does to the receiver's canonical TIA
// dibits, measured on the real MMR carrier with the demodulator's own
// physics (no table under test): every differential phase steps a quarter
// turn, which in the canonical order (+π/4→0, +3π/4→1, −3π/4→3, −π/4→2)
// is the cycle 0→1→3→2→0, not (d+1) mod 4. Two quarter turns are 3−d.
func TestCarrierQuarterTurnPermutesCanonicalDibits(t *testing.T) {
	ref, _, _ := unseededRun(t, 0)
	for _, tc := range []struct {
		offHz float64
		want  [4]uint8
	}{
		{+1500, [4]uint8{1, 3, 0, 2}}, // one quarter turn forward: 0→1→3→2→0
		{-1500, [4]uint8{2, 0, 3, 1}}, // one quarter turn back: 0→2→3→1→0
		{+3000, [4]uint8{3, 2, 1, 0}}, // a half turn: 3−d
	} {
		// At 3000 Hz the matched filter sits half the signal's width off
		// center and dibits 1 and 3 read right only ~60 % of the time
		// (measured), so only the most frequent reading is asserted there.
		minFrac := 0.8
		if tc.offHz == 3000 {
			minFrac = 0.5
		}
		got, _, _ := unseededRun(t, tc.offHz)
		perm, frac := dibitMap(ref, got)
		t.Logf("%+5.0f Hz: reference dibit 0,1,2,3 reads as %v (%.2f %.2f %.2f %.2f)",
			tc.offHz, perm, frac[0], frac[1], frac[2], frac[3])
		if perm != tc.want {
			t.Errorf("%+.0f Hz: reference dibits 0..3 read as %v, want %v", tc.offHz, perm, tc.want)
		}
		for a, f := range frac {
			if f < minFrac {
				t.Errorf("%+.0f Hz: reference dibit %d reads as %d only %.2f of the time", tc.offHz, a, perm[a], f)
			}
		}
	}
}

// TestAirFramerDecodesAQuarterTurnOff is the regression for the framer's
// rotation table. With the coarse seed held off and the carrier moved
// 1500 Hz, the Costas loop locks a quarter turn off. The framer searched
// the S-ISCH under (d+r) mod 4, which is not what a quarter turn does to
// canonical dibits, so it never framed a burst; with the physical table it
// frames the carrier and the signaling decodes.
func TestAirFramerDecodesAQuarterTurnOff(t *testing.T) {
	_, refBursts, refValid := unseededRun(t, 0)
	if refValid < 5 {
		t.Fatalf("on frequency: %d CRC-valid signaling bursts; the test needs a decodable carrier", refValid)
	}
	for _, offHz := range []float64{+1500, -1500} {
		_, bursts, valid := unseededRun(t, offHz)
		t.Logf("%+5.0f Hz: %d bursts framed, %d CRC-valid signaling (on frequency: %d, %d)",
			offHz, len(bursts), valid, len(refBursts), refValid)
		if valid < refValid-1 {
			t.Errorf("%+.0f Hz: %d CRC-valid signaling bursts, want at least %d (on frequency: %d)",
				offHz, valid, refValid-1, refValid)
		}
	}
}
