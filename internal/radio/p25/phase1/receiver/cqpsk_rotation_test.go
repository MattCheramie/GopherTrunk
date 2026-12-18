package receiver

import (
	"io"
	"log/slog"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase1"
)

// cqpskControlStream is a P25 Phase 1 control channel in canonical dibits:
// random lead-in (a scrambled channel's broad spectrum), then repeated
// FSW + NID(TSDU) + RFSS Status Broadcast TSBK frames with status symbols,
// separated by random filler.
func cqpskControlStream(repeats int) []uint8 {
	rng := uint32(0x1438)
	next := func() uint8 {
		rng = rng*1664525 + 1013904223
		return uint8((rng >> 16) & 3)
	}
	frame := append([]uint8(nil), phase1.FrameSyncWord[:]...)
	nid := phase1.EncodeNIDBits(0x293, phase1.DUIDTrunkingSignaling)
	for i := 0; i < 32; i++ {
		frame = append(frame, nid[2*i]<<1|nid[2*i+1])
	}
	tsbk := phase1.AssembleTSBK(phase1.TSBK{LB: true, Opcode: phase1.OpRFSSStatusBroadcast})
	frame = append(frame, phase1.EncodeTSBKChannel(tsbk)...)
	frame = phase1.InjectControlStatusSymbols(frame)
	var out []uint8
	for i := 0; i < 600; i++ {
		out = append(out, next())
	}
	for r := 0; r < repeats; r++ {
		out = append(out, frame...)
		for i := 0; i < 60; i++ {
			out = append(out, next())
		}
	}
	return out
}

// cqpskTSBKsAtOffset modulates the control stream as LSM, moves its carrier
// offHz, demodulates it with the real CQPSK receiver and decodes it with
// the control channel's default (all-rotation) sync search, as the CQPSK
// pipelines run it. The coarse carrier seed is held off, so the Costas
// loop (whose phase detector works modulo a quarter turn) is all that
// tracks the carrier: a carrier SymbolRate/4 = 1200 Hz away turns every
// differential symbol a quarter turn and the loop cannot see it. The
// rotation the sync search meets therefore comes from the demodulator's
// physics, not from a table under test. It returns the CRC-valid TSBKs and
// the receiver's dibits.
func cqpskTSBKsAtOffset(t *testing.T, offHz float64) (crcOK int, dibits []uint8) {
	t.Helper()
	const fs = 48_000.0
	clean := dibitsToLSMIQ(t, cqpskControlStream(40), 10, PulseSpanSymbols, RolloffAlpha)
	iq := demod.ApplyImpairments(clean, fs, demod.Impairments{FreqOffsetHz: offHz, SNRdB: 30, Seed: 1})
	bus := events.NewBus(64)
	defer bus.Close()
	cc := phase1.New(phase1.Options{
		Bus: bus,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		PDUSink: func(b phase1.SignalingBlock) {
			if b.CRCOK {
				crcOK++
			}
		},
	})
	r := New(Options{
		SampleRateHz: fs,
		DemodMode:    DemodCQPSK,
		DibitSink: func(d []uint8, base int) {
			dibits = append(dibits, d...)
			cc.Process(d, base)
		},
	})
	r.cq.seeded = true // no coarse seed: the carrier stays where offHz put it
	for i := 0; i < len(iq); i += 192 {
		r.Process(iq[i:min(i+192, len(iq))])
	}
	return crcOK, dibits
}

// TestCQPSKQuarterTurnPermutesCanonicalDibits: on the LSM path a carrier
// 1200 Hz from where the Costas loop locks steps every canonical dibit
// through the cycle 0→1→3→2→0 (+π/4 → +3π/4 → −3π/4 → −π/4), not
// (d+1) mod 4. (At 2400 Hz, two quarter turns, the matched filter sits
// most of the way off the signal and the demodulated dibits are mostly
// noise, so that case is pinned on the sync search alone, in phase1.)
func TestCQPSKQuarterTurnPermutesCanonicalDibits(t *testing.T) {
	_, ref := cqpskTSBKsAtOffset(t, 0)
	for _, tc := range []struct {
		offHz float64
		want  [4]uint8
	}{
		{+1200, [4]uint8{1, 3, 0, 2}},
		{-1200, [4]uint8{2, 0, 3, 1}},
	} {
		_, got := cqpskTSBKsAtOffset(t, tc.offHz)
		perm, frac := lsmDibitMap(ref, got)
		t.Logf("%+5.0f Hz: reference dibit 0,1,2,3 reads as %v (%.2f %.2f %.2f %.2f)",
			tc.offHz, perm, frac[0], frac[1], frac[2], frac[3])
		if perm != tc.want {
			t.Errorf("%+.0f Hz: reference dibits 0..3 read as %v, want %v", tc.offHz, perm, tc.want)
		}
	}
}

// lsmDibitMap aligns got against ref (lags ±8 dibits, skipping the first
// 1000 while the loops settle) and returns, at the best lag, the dibit each
// reference dibit most often reads as and the fraction that does.
func lsmDibitMap(ref, got []uint8) (perm [4]uint8, frac [4]float64) {
	bestScore := -1
	for lag := -8; lag <= 8; lag++ {
		var m [4][4]int
		for i := 1000; i < len(ref); i++ {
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

// TestCQPSKControlChannelDecodesQuarterTurnsOff is the regression for the
// Phase 1 sync search's rotation table on the CQPSK path: it searched
// (d+k) mod 4, which on canonical LSM dibits is a quarter turn for no k, so
// a carrier 1200 Hz from the loop's lock never synced. With the physical
// table both decode.
func TestCQPSKControlChannelDecodesQuarterTurnsOff(t *testing.T) {
	ref, _ := cqpskTSBKsAtOffset(t, 0)
	if ref < 30 {
		t.Fatalf("on frequency: %d CRC-valid TSBKs of 40; the test needs a decodable stream", ref)
	}
	for _, offHz := range []float64{+1200, -1200} {
		got, _ := cqpskTSBKsAtOffset(t, offHz)
		t.Logf("%+5.0f Hz: %d CRC-valid TSBKs (on frequency: %d)", offHz, got, ref)
		if got < ref-2 {
			t.Errorf("%+.0f Hz: %d CRC-valid TSBKs, want at least %d (on frequency: %d)", offHz, got, ref-2, ref)
		}
	}
}
