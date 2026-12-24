package receiver_test

// Regression test for issue #813: P25 Phase 2 superframe sync never locked on
// real off-air traffic because OutboundSyncHex was a garbled 48-bit constant.
//
// The sync word in the stimulus is deliberately INDEPENDENT of the constant
// the decoder uses (OutboundSyncHex, which EncodeAirSuperframe also writes),
// so it can expose a wrong sync word: every S-ISCH is overwritten with the
// authoritative value (0x575D57F7FF), the stream is modulated with the
// standard π/4-DQPSK-family differential phase map (SDRtrunk Dibit.java:
// 00→+π/4, 01→+3π/4, 10→−π/4, 11→−3π/4) and the standard's transmit filter,
// and pushed through the production receiver + AirFramer. It fails (nothing
// framed) with the old constant and passes with the corrected one.

import (
	"math"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/filter"
	"github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2"
	rx "github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2/receiver"
)

// authoritative P25 Phase 2 outbound frame sync (OP25/SDRtrunk, TIA-102.BBAC).
const specSyncHex uint64 = 0x575D57F7FF

// standard π/4-DQPSK-family differential phase per (standard) dibit value.
func specSyncPhase(d uint8) float64 {
	switch d & 3 {
	case 0:
		return math.Pi / 4
	case 1:
		return 3 * math.Pi / 4
	case 2:
		return -math.Pi / 4
	default:
		return -3 * math.Pi / 4
	}
}

func hexToDibitsMSB(hex uint64, n int) []uint8 {
	out := make([]uint8, n)
	for i := 0; i < n; i++ {
		out[i] = uint8((hex >> uint(2*(n-1-i))) & 3)
	}
	return out
}

// specModulate differentially modulates dibits with the standard phase map and
// shapes them with the standard's transmit filter to sps samples/symbol: a
// transmit model whose phase map is stated here, independent of the
// modulator's.
func specModulate(dibits []uint8, sps, span int) []complex64 {
	up := make([]complex64, len(dibits)*sps)
	theta := 0.0
	for i, d := range dibits {
		theta += specSyncPhase(d)
		up[i*sps] = complex(float32(math.Cos(theta)), float32(math.Sin(theta)))
	}
	return filter.NewFIR(demod.P25Phase2TransmitPulse(sps, span)).Process(nil, up)
}

// stampSpecSync overwrites the S-ISCH of every air-format superframe in
// dibits (timeslots 2, 3, 6, 7, 10, 11 of each 2160-dibit superframe from
// offset start) with the authoritative sync word, so the stimulus does not
// depend on the decoder's own constant.
func stampSpecSync(dibits []uint8, start int) {
	sync := hexToDibitsMSB(specSyncHex, phase2.AirISCHDibits)
	const sfLen = phase2.AirSlotsPerSuperframe * phase2.AirPacketDibits
	for sf := start; sf+sfLen <= len(dibits); sf += sfLen {
		for slot := 0; slot < phase2.AirSlotsPerSuperframe; slot++ {
			if slot%4 >= 2 {
				off := sf + slot*phase2.AirPacketDibits
				copy(dibits[off:off+phase2.AirISCHDibits], sync)
			}
		}
	}
}

// silentVoice is a voice burst's frames, all zero.
func silentVoice(n int) [][]byte {
	out := make([][]byte, n)
	for i := range out {
		out[i] = make([]byte, phase2.VoiceFrameBytes)
	}
	return out
}

func TestSuperframeLocksOnSpecSync(t *testing.T) {
	const (
		sps  = 8
		span = 8
	)
	// Six air-format superframes of clear VOICE-4 bursts, every S-ISCH the
	// authoritative sync word.
	var slots [phase2.AirSlotsPerSuperframe]phase2.AirSlotContent
	for i := range slots {
		slots[i] = phase2.AirSlotContent{DUID: phase2.DUIDVoice4, Voice: silentVoice(4)}
	}
	var dibits []uint8
	for i := 0; i < 6; i++ {
		sf, err := phase2.EncodeAirSuperframe(slots, nil, uint8(i&3))
		if err != nil {
			t.Fatal(err)
		}
		dibits = append(dibits, sf...)
	}
	stampSpecSync(dibits, 0)
	iq := specModulate(dibits, sps, span)

	framed := 0
	fr := phase2.NewAirFramer()
	r := rx.New(rx.Options{
		SampleRateHz: sps * rx.SymbolRate,
		ClockMode:    rx.ClockGardner,
		DibitSink:    func(d []uint8, base int) { framed += len(fr.Process(d, base)) },
	})
	for off := 0; off < len(iq); off += 192 { // production-sized chunks
		end := off + 192
		if end > len(iq) {
			end = len(iq)
		}
		r.Process(iq[off:end])
	}

	// Two superframes' worth of bursts: the framer has locked and held.
	if framed < 2*phase2.AirSlotsPerSuperframe {
		t.Fatalf("spec-conformant P25 Phase 2 sync did not lock: framed %d bursts, want >= %d "+
			"(OutboundSyncHex=0x%X does not match real-air sync)",
			framed, 2*phase2.AirSlotsPerSuperframe, phase2.OutboundSyncHex)
	}
}

// TestOutboundSyncIs40Bit guards the width invariant hexToDibits depends on: a
// value wider than SyncDibits*2 bits silently drops its top bits (the original
// issue #813 defect, a 48-bit constant used as 20 dibits).
func TestOutboundSyncIs40Bit(t *testing.T) {
	if phase2.OutboundSyncHex>>(2*phase2.SyncDibits) != 0 {
		t.Fatalf("OutboundSyncHex=0x%X exceeds %d bits; top bits are silently dropped by hexToDibits",
			phase2.OutboundSyncHex, 2*phase2.SyncDibits)
	}
}
