package receiver_test

// Regression test for issue #813: on real P25 Phase 2 traffic the ALGID/KID
// (algorithm_id/key_id) never populated even when superframes locked, because
// the receiver emitted dibits in demod.DQPSK.Decode's convention (the two
// negative-phase symbols 2↔3 transposed relative to TIA-102.BBAC). Sync could
// be made to lock by matching that transposed convention, but the MAC PDU
// channel coding is written against canonical TIA-102 dibits, so the payload
// never decoded. The fix canonicalises the receiver's dibit output
// (canonicalDibitRemap, mirroring the verified Phase 1 CQPSK lsmDibitRemap).
//
// This test is deliberately INDEPENDENT of GopherTrunk's own Phase 2 modulator:
// it drives a real MAC_PTT-borne Encryption Sync, in the air format the
// production decode reads (AirFramer + DecodeAirMAC), through the production
// receiver via demod.ModulateP25Phase2 — the standard π/4-DQPSK-family phase
// map and transmit filter a real transmitter uses — with every S-ISCH set to
// the authoritative sync word, and asserts the ALGID/KID come back out. It
// fails without the remap (the framer never frames the transposed stream)
// and passes with it.

import (
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
	"github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2"
	rx "github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2/receiver"
)

// leadInDibits returns n deterministic varied dibits so the receiver's coarse
// carrier seed and Gardner timing loop warm up before the first superframe sync.
func leadInDibits(n int, seed uint32) []uint8 {
	out := make([]uint8, n)
	x := seed | 1
	for i := range out {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		out[i] = uint8(x & 0x3)
	}
	return out
}

// pttSeed scrambles the synthetic air streams, as a site identity does.
var pttSeed = framing.PN44SeedFromIdentity(0xBEE00, 0x164, 0x164)

const (
	pttWantAlg = 0x84
	pttWantKey = 0x1234
)

// pttStream builds nSF air-format superframes behind a lead-in, each with a
// scrambled FACCH MAC_PTT burst carrying an Encryption Sync with a distinctive
// ALGID/KID (the operationally useful fields of issue #813) in timeslot 0 and
// VOICE-4 bursts in the rest, every S-ISCH the authoritative sync word, and
// modulates them with the standard's phase map and transmit filter at 8
// samples per symbol.
func pttStream(t *testing.T, nSF int, leadIn int, leadSeed uint32) []complex64 {
	t.Helper()
	const sps, span = 8, 8
	masks := phase2.NewAirMasks(pttSeed)
	ptt := phase2.AirMACPTTBytes(phase2.MACPTT{
		Encryption: phase2.EncryptionSync{
			AlgorithmID:      pttWantAlg,
			KeyID:            pttWantKey,
			MessageIndicator: [9]byte{9, 8, 7, 6, 5, 4, 3, 2, 1},
		},
		Source: 202419,
		Group:  20000,
	})
	var slots [phase2.AirSlotsPerSuperframe]phase2.AirSlotContent
	for i := range slots {
		slots[i] = phase2.AirSlotContent{DUID: phase2.DUIDVoice4, Voice: silentVoice(4)}
	}
	slots[0] = phase2.AirSlotContent{DUID: phase2.DUIDFACCHScrambled, MAC: ptt}

	dibits := leadInDibits(leadIn, leadSeed)
	// One trailing superframe so the framer cuts the last MAC_PTT burst.
	for n := 0; n <= nSF; n++ {
		sf, err := phase2.EncodeAirSuperframe(slots, masks, uint8(n&3))
		if err != nil {
			t.Fatal(err)
		}
		dibits = append(dibits, sf...)
	}
	stampSpecSync(dibits, leadIn)
	return demod.ModulateP25Phase2(dibits, sps, span)
}

// countPTT runs bursts through the production MAC decode and counts the
// MAC_PTT PDUs that carry the wanted ALGID/KID.
func countPTT(bursts []phase2.AirBurst) int {
	masks := phase2.NewAirMasks(pttSeed)
	got := 0
	for _, b := range bursts {
		if !b.DUID.IsSignalling() {
			continue
		}
		m, ok := phase2.DecodeAirMAC(b, masks)
		if !ok {
			continue
		}
		if p, ok := m.PTT(); ok && int(p.Encryption.AlgorithmID) == pttWantAlg &&
			int(p.Encryption.KeyID) == pttWantKey {
			got++
		}
	}
	return got
}

// runPTT drives iq through a receiver built from opts in production-sized
// chunks and frames its output: hard dibits through DibitSink, or, with
// opts.SoftDecision, dibits plus reliabilities through SoftSink so the MAC
// decode can retry a failed burst with its least reliable symbols erased.
func runPTT(iq []complex64, opts rx.Options) []phase2.AirBurst {
	fr := phase2.NewAirFramer()
	var bursts []phase2.AirBurst
	var rel []float32
	if opts.SoftDecision {
		opts.SoftSink = func(d []uint8, s []complex64, base int) {
			rel = phase2.SoftReliability(s, rel)
			bursts = append(bursts, fr.ProcessSoft(d, rel, base)...)
		}
	} else {
		opts.DibitSink = func(d []uint8, base int) {
			bursts = append(bursts, fr.Process(d, base)...)
		}
	}
	r := rx.New(opts)
	for off := 0; off < len(iq); off += 192 { // production-sized chunks
		end := off + 192
		if end > len(iq) {
			end = len(iq)
		}
		r.Process(iq[off:end])
	}
	return bursts
}

func TestReceiverRecoversEncryptionSyncPayload(t *testing.T) {
	// Lead-in (past the coarse-seed budget) + several superframes so at least
	// one arrives after warmup.
	iq := pttStream(t, 6, 800, 0xB813)
	bursts := runPTT(iq, rx.Options{
		SampleRateHz: 8 * rx.SymbolRate,
		ClockMode:    rx.ClockGardner,
		GardnerGain:  0.005, // the value the voice/CC paths use
	})
	if len(bursts) == 0 {
		t.Fatalf("no bursts framed from standard-modulated air "+
			"(OutboundSyncHex=0x%X); receiver dibit convention does not match real air (issue #813)",
			phase2.OutboundSyncHex)
	}
	if got := countPTT(bursts); got == 0 {
		t.Fatalf("ALGID/KID not recovered from standard-modulated Phase 2 air: "+
			"%d bursts framed, no MAC_PTT with alg=%#x key=%#x (issue #813: MAC payload decoded 2↔3 transposed)",
			len(bursts), pttWantAlg, pttWantKey)
	}
}
