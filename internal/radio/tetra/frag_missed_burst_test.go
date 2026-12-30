package tetra

import (
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/events"
)

// Missed-burst regressions for the MAC fragment reassembly (#1530).
// §23.4.3.1.1 b) ii) discards a partly rebuilt TM-SDU when the MS "fails to
// decode an SCH MAC block on this control channel". decodeDownlinkSlot already
// abandons on a slot that arrived and failed, but a burst whose training
// sequence was not detected emits no slot at all, so nothing abandoned and a
// MAC-END one frame later spliced straight across the lost continuation.

// feedSyncBurstAt runs a synchronisation burst through Process so that it lands
// at NCDB-equivalent stream position pos (the position decodeDownlinkSlot would
// report for a normal burst in the same slot), with the given SYNC sharing
// mode. Only the BSCH decodes; the BNCH is idle.
func feedSyncBurstAt(t *testing.T, cc *ControlChannel, pos int, sharing uint8) {
	t.Helper()
	syncInfo := make([]byte, 60)
	putBits(syncInfo, 4, 6, 0)
	putBits(syncInfo, 23, 2, uint32(sharing))
	putBits(syncInfo, 31, 10, 3)
	putBits(syncInfo, 41, 14, 5)
	const lead = 50
	var s []uint8
	s = append(s, make([]uint8, lead)...)
	s = append(s, TetraBitsToDibits(EncodeBSCH(syncInfo))...)
	s = append(s, SyncTrainingDibits()...)
	s = append(s, make([]uint8, sbBroadcastDibits+sbBNCHDibits+300)...)
	stsLead := lead + sbBSCHDibits
	before, _ := cc.BSCHCounts()
	cc.SetChannelCoding(ChannelCodingOn)
	cc.Process(s, pos-sbNCDBOffset-stsLead)
	if after, _ := cc.BSCHCounts(); after != before+1 {
		t.Fatalf("sync burst at %d did not decode (BSCH ok %d → %d)", pos, before, after)
	}
}

// TestFragmentReassemblyAbandonedOnMissedBurst: start fragment, then NO burst
// at all where the chain's control channel has its next slot (one TDMA frame
// on), then a MAC-END one frame after that. The chain must not complete. The
// old code reassembled it (delta 2040 is inside fragMaxGapDibits and on grid).
func TestFragmentReassemblyAbandonedOnMissedBurst(t *testing.T) {
	cc, sub, full, split := fragTestChain(t)
	ingestMACAt(cc, 2*tdmaFrameDibits, macEndPDU(full[split:]))
	if enrichedGrantSeen(sub, 0x0123AB) {
		t.Error("MAC-END spliced across a control-channel slot whose burst was never received")
	}

	// The same through a MAC-FRAG: the continuation after the missed slot is
	// refused, so the MAC-END that follows finds no chain.
	cc2, sub2, full2, split2 := fragTestChain(t)
	mid := split2 + 16
	ingestMACAt(cc2, 2*tdmaFrameDibits, macFragPDU(full2[split2:mid]))
	ingestMACAt(cc2, 3*tdmaFrameDibits, macEndPDU(full2[mid:]))
	if enrichedGrantSeen(sub2, 0x0123AB) {
		t.Error("MAC-FRAG spliced across a missed control-channel slot")
	}
}

// TestFragmentReassemblySurvivesSyncBurstSlot is the no-harm control: frame 18
// can put a synchronisation burst on the MCCH between two fragments. A decoded
// SB is a received slot, so the chain completes.
func TestFragmentReassemblySurvivesSyncBurstSlot(t *testing.T) {
	cc, sub, full, split := fragTestChain(t)
	feedSyncBurstAt(t, cc, tdmaFrameDibits, SharingContinuous)
	ingestMACAt(cc, 2*tdmaFrameDibits, macEndPDU(full[split:]))
	if !enrichedGrantSeen(sub, 0x0123AB) {
		t.Error("a sync burst on the chain's control channel abandoned the reassembly")
	}
}

// TestFragmentReassemblyMissedBurstScopedToChainTimeslot: only the chain's own
// timeslot counts. A burst received on another timeslot does not stand in for
// the missing one, and under MCCH sharing (slot 1 legitimately silent in
// other BSs' reserved frames, §23.3.2.2) a silent slot proves nothing, so the
// check stands down.
func TestFragmentReassemblyMissedBurstScopedToChainTimeslot(t *testing.T) {
	cc, sub, full, split := fragTestChain(t)
	feedSyncBurstAt(t, cc, 255, SharingContinuous) // timeslot 2, not the chain's
	ingestMACAt(cc, 2*tdmaFrameDibits, macEndPDU(full[split:]))
	if enrichedGrantSeen(sub, 0x0123AB) {
		t.Error("a burst on another timeslot stood in for the chain's missed slot")
	}

	cc2, sub2, full2, split2 := fragTestChain(t)
	feedSyncBurstAt(t, cc2, 255, SharingMCCH)
	ingestMACAt(cc2, 2*tdmaFrameDibits, macEndPDU(full2[split2:]))
	if !enrichedGrantSeen(sub2, 0x0123AB) {
		t.Error("under MCCH sharing a silent slot-1 frame abandoned the reassembly")
	}
}

// withFill pads a MAC PDU to n bits with fill bits ("1" then "0"s, §23.4.3.2)
// and sets its fill-bit indication at fillIdx.
func withFill(bits []byte, fillIdx, n int) []byte {
	out := append([]byte{}, bits...)
	out[fillIdx] = 1
	out = append(out, 1)
	for len(out) < n {
		out = append(out, 0)
	}
	return out
}

// ncdbSlotStream lays out one 255-dibit downlink slot per entry: nil is a
// slot with no burst the detector can find; otherwise the entry's BKN1/BKN2
// sit either side of the given normal training sequence with a common-control
// AACH, at the NCDB geometry decodeDownlinkSlot reads.
type ncdbTestSlot struct {
	bkn1, bkn2 []uint8
	nts        []uint8
}

func ncdbSlotStream(t *testing.T, colour uint32, slots []*ncdbTestSlot) []uint8 {
	t.Helper()
	aach1, aach2 := controlAACHDibits(t, colour)
	stream := make([]uint8, 0, 255*len(slots)+255)
	for _, sl := range slots {
		slot := make([]uint8, 255)
		if sl != nil {
			const nts = 122
			copy(slot[nts+ndbBKN1Start:], sl.bkn1)
			copy(slot[nts+ndbAACH1Start:], aach1)
			copy(slot[nts:], sl.nts)
			copy(slot[nts+ndbAACH2Start:], aach2)
			copy(slot[nts+ndbBKN2Start:], sl.bkn2)
		}
		stream = append(stream, slot...)
	}
	return append(stream, make([]uint8, 255)...)
}

// TestFragmentReassemblyMissedBurstEndToEnd drives the production Process path
// with real NCDBs: start fragment (SCH/F) in slot 0, the chain's next slot one
// frame on, MAC-END (SCH/F) one frame after that. With the middle slot present
// (two clean SCH/HD halves) the chain completes; with its burst missing it
// does not. The middle slot is sent with NTS2 and the MAC-END with NTS1, so the
// NTS1 detector finds the later burst first: the NCDB path must still decode
// slots in stream order, or the present-slot case would read as missed.
func TestFragmentReassemblyMissedBurstEndToEnd(t *testing.T) {
	const (
		colour   = 0
		gssi     = 0x0F5670
		party    = 0x0123AB
		carrier  = 2716
		timeslot = assignTS4 // the allocation's "timeslot assigned" bit map
	)
	full := cmceSetupEmergencyParty(0x1234, party)
	split := 24
	schf := func(info []byte) (bkn1, bkn2 []uint8) {
		d := TetraBitsToDibits(EncodeSCHF(info, colour))
		return d[:ndbBlockDibits], d[ndbBlockDibits:]
	}
	s1, s2 := schf(withFill(macResourceStartFragment(gssi, carrier, timeslot, full[:split]), 2, 268))
	e1, e2 := schf(withFill(macEndPDU(full[split:]), 3, 268))
	half := benignSCHHDHalf(t, colour)

	run := func(middle bool) bool {
		bus := events.NewBus(32)
		defer bus.Close()
		sub := bus.Subscribe()
		defer sub.Close()
		cc := New(Options{Bus: bus, SystemName: "Sys", FrequencyHz: 467_913_000})
		cc.SetChannelCoding(ChannelCodingOn)
		cc.SetColourCode(colour)
		slots := make([]*ncdbTestSlot, 9)
		slots[0] = &ncdbTestSlot{bkn1: s1, bkn2: s2, nts: NormalSyncDibits()}
		if middle {
			slots[4] = &ncdbTestSlot{bkn1: half, bkn2: half, nts: NormalSyncDibits2()}
		}
		slots[8] = &ncdbTestSlot{bkn1: e1, bkn2: e2, nts: NormalSyncDibits()}
		cc.Process(ncdbSlotStream(t, colour, slots), 0)
		return enrichedGrantSeen(sub, party)
	}
	if !run(true) {
		t.Error("chain with every control-channel slot received did not reassemble")
	}
	if run(false) {
		t.Error("chain reassembled across a control-channel slot whose burst was never received")
	}
}
