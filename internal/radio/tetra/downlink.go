package tetra

import "slices"

// Downlink control-channel slot decode with correct Normal Continuous Downlink
// Burst (NCDB) geometry + AACH-steered logical-channel selection + lower-MAC
// demux. This is what lets voice-call grants decode on real air.
//
// The legacy normal-burst path in Process slices a fixed count of dibits
// *after* the normal training sequence and feeds the bits straight to the L3
// parser. That is doubly wrong for a real downlink slot: (1) an NCDB carries its
// data in BKN1 *before* the training sequence and BKN2 *after* it (the fixed
// forward slice misses BKN1 and starts mid-AACH), and (2) the recovered bits are
// a MAC PDU whose header must be stripped to reach the L3 TM-SDU. downlinkNCDB
// fixes the geometry (mirroring TrafficExtractor); decodeDownlinkSlot fixes the
// channel/MAC demux.
//
// It runs additively alongside the legacy path: real bursts (with the full
// [L-115, L+127) span) are decoded here, while the synthetic fixtures the
// in-package tests feed — which place a single block contiguously after the
// training sequence, with no BKN1 look-back — are ignored here and still handled
// by the legacy path.

// AACH half-block geometry relative to the normal training sequence leading
// dibit L (ETSI EN 300 392-2 §9.4.4.3.2, matching traffic.go's BKN layout): the
// 30-bit access-assignment is split either side of the training sequence.
const (
	ndbAACH1Start = -7 // AACH half 1: [L-7, L)   — 7 dibits
	ndbAACH1Len   = 7
	ndbAACH2Start = 11 // AACH half 2: [L+11, L+19) — 8 dibits
	ndbAACH2Len   = 8
)

// downlinkNCDB scans the control-channel dibit stream for Normal Continuous
// Downlink Bursts and hands each burst's BKN1, AACH halves, and BKN2 to onSlot.
// A rolling buffer with look-back to BKN1 and look-ahead to BKN2 around each
// detected normal training sequence — the same shape as TrafficExtractor, but
// it also surfaces the AACH so the caller can classify the slot.
type downlinkNCDB struct {
	dets    []*SyncDetector
	scratch []int
	buf     []uint8
	softBuf []complex64 // per-symbol differentials, strictly parallel to buf (or empty)
	bufBase int
	pending []int
	// onSlot receives the burst's absolute dibit stream position L alongside the
	// slot's blocks — the continuity currency the MAC fragment reassembly uses to
	// refuse splicing pieces that are not stream-adjacent.
	onSlot func(pos int, bkn1, aach1, aach2, bkn2 []uint8, bkn1Diffs, bkn2Diffs []complex64)
}

func newDownlinkNCDB(onSlot func(pos int, bkn1, aach1, aach2, bkn2 []uint8, bkn1Diffs, bkn2Diffs []complex64)) *downlinkNCDB {
	d := &downlinkNCDB{onSlot: onSlot}
	// The π/4-DQPSK stream carries a residual 0..3 dibit rotation, so correlate
	// the normal training sequence (NTS1 + NTS2) under all four rotations.
	for _, base := range [][]uint8{NormalSyncDibits(), NormalSyncDibits2()} {
		for r := uint8(0); r < 4; r++ {
			d.dets = append(d.dets, NewSyncDetector(rotateDibits(base, r), 2))
		}
	}
	return d
}

// process consumes a window of dibits (baseIdx = absolute index of dibits[0],
// monotonically non-decreasing) and emits each fully-buffered NCDB.
func (d *downlinkNCDB) process(dibits []uint8, diffs []complex64, baseIdx int) {
	if len(d.buf) == 0 {
		d.bufBase = baseIdx
	}
	d.buf = append(d.buf, dibits...)
	// Keep the soft buffer strictly parallel to buf (same discipline as
	// processSB): append only while soft data is supplied every call, else drop
	// the soft path rather than misalign. Empty softBuf ⇒ hard-only decode.
	if diffs != nil && len(diffs) == len(dibits) && len(d.softBuf) == len(d.buf)-len(dibits) {
		d.softBuf = append(d.softBuf, diffs...)
	} else if len(d.softBuf) != len(d.buf) {
		d.softBuf = d.softBuf[:0]
	}

	ntsLen := len(NormalSyncDibits())
	for _, det := range d.dets {
		hits, _ := det.Process(d.scratch[:0], dibits, baseIdx)
		for _, trailing := range hits {
			L := trailing - (ntsLen - 1)
			dup := false
			for _, q := range d.pending {
				if q == L {
					dup = true
					break
				}
			}
			if !dup {
				d.pending = append(d.pending, L)
			}
		}
	}

	// Emit in stream order. The detectors run one after another over the
	// whole window, so their hits arrive grouped by training sequence and
	// rotation, not by position; the fragment reassembly judges each slot
	// against the slots before it (fragMissedSlotLocked, the on-grid
	// integrity checks in decodeDownlinkSlot), so a later slot decoded first
	// would be judged against a gap that is not there yet.
	slices.Sort(d.pending)

	bufEnd := d.bufBase + len(d.buf)
	kept := d.pending[:0:0]
	for _, L := range d.pending {
		needStart := L + ndbBKN1Start
		needEnd := L + ndbBKN2Start + ndbBlockDibits
		if needStart < d.bufBase {
			continue // look-back trimmed away; give up on this hit
		}
		if needEnd > bufEnd {
			kept = append(kept, L) // not enough look-ahead yet
			continue
		}
		d.emit(L)
	}
	d.pending = kept

	// Trim, keeping the trailing margin plus any unresolved hit's look-back.
	keepFrom := bufEnd - ndbTrimMargin
	for _, L := range d.pending {
		if ns := L + ndbBKN1Start; ns < keepFrom {
			keepFrom = ns
		}
	}
	if keepFrom > d.bufBase {
		drop := keepFrom - d.bufBase
		if drop > len(d.buf) {
			drop = len(d.buf)
		}
		if len(d.softBuf) == len(d.buf) {
			d.softBuf = append(d.softBuf[:0], d.softBuf[drop:]...)
		}
		d.buf = append(d.buf[:0], d.buf[drop:]...)
		d.bufBase += drop
	}
}

func (d *downlinkNCDB) emit(L int) {
	slice := func(off, n int) []uint8 {
		s := L + off - d.bufBase
		if s < 0 || s+n > len(d.buf) {
			return nil
		}
		return d.buf[s : s+n]
	}
	// softSlice returns the per-symbol differentials for the same span, or nil
	// when soft data is not available/aligned (hard-only decode downstream).
	softSlice := func(off, n int) []complex64 {
		if len(d.softBuf) != len(d.buf) {
			return nil
		}
		s := L + off - d.bufBase
		if s < 0 || s+n > len(d.softBuf) {
			return nil
		}
		return d.softBuf[s : s+n]
	}
	bkn1 := slice(ndbBKN1Start, ndbBlockDibits)
	aach1 := slice(ndbAACH1Start, ndbAACH1Len)
	aach2 := slice(ndbAACH2Start, ndbAACH2Len)
	bkn2 := slice(ndbBKN2Start, ndbBlockDibits)
	if bkn1 == nil || aach1 == nil || aach2 == nil || bkn2 == nil {
		return
	}
	d.onSlot(L, bkn1, aach1, aach2, bkn2, softSlice(ndbBKN1Start, ndbBlockDibits), softSlice(ndbBKN2Start, ndbBlockDibits))
}

// decodeDownlinkSlot classifies and decodes one NCDB. It reads the AACH to find
// the constellation rotation the slot decodes under, then recovers the slot's
// signalling — SCH/F over the full slot (BKN1+BKN2) and SCH/HD over each half —
// and hands each CRC-clean block to the MAC demux. CRC gates every decode, so
// trying all three channel shapes never double-counts: a full-slot SCH/F slot
// fails the half-slot SCH/HD CRC and vice versa.
func (c *ControlChannel) decodeDownlinkSlot(pos int, bkn1, aach1, aach2, bkn2 []uint8, bkn1Diffs, bkn2Diffs []complex64) {
	c.mu.Lock()
	colour := c.colourCode
	// Stamp the slot's stream position before any block decodes: the MAC
	// fragment reassembly uses it to verify that successive pieces of one
	// TM-SDU are stream-adjacent AND on the chain's own timeslot (see
	// fragMaxGapDibits / fragChainAtLocked). chainDelta places THIS slot
	// relative to the last ingested piece of the chain on this slot's
	// timeslot, for the integrity checks at the end: only a slot of the
	// chain's own control channel is a real slot whose loss can have eaten the
	// chain's continuation — a slot on another timeslot is another channel,
	// and the NCDB detector also emits spurious off-grid correlator hits (e.g.
	// at +92/+163 dibits on the 4 Sep field captures, tolerance-2 matches
	// inside burst payloads), which must not count as slot evidence of
	// anything.
	var chainDelta int
	chain := c.fragChainAtLocked(pos)
	fragActive := chain != nil
	if fragActive {
		chainDelta = pos - chain.lastPos
	}
	c.curSlotPos = pos
	c.noteSlotSeenLocked(pos)
	c.mu.Unlock()

	derot := func(d []uint8, rot uint8) []byte {
		return TetraDibitsToBits(rotateDibits(d, (4-rot)&3))
	}

	// The AACH is present in every downlink slot; it classifies the slot
	// (control vs traffic), which gates the SCHPDUsFail counter and the
	// fragment-chain integrity checks below — but ONLY when the decode is
	// CONFIDENT. DecodeAACH is a maximum-likelihood search that ALWAYS returns
	// the nearest RM(30,14) codeword — its errs is that codeword's Hamming
	// distance, and ParseAccessAssign accepts any 14 bits — so a faded/garbage
	// AACH "decodes" (typically at distance 4-6) to RANDOM header bits, a
	// coin-flip control/traffic classification. The old code took any errs >= 0
	// as authoritative, which let a lost control slot mid-reassembly read as
	// "traffic" and keep a fragment chain alive across the loss (one leg of
	// the 4-5 Sep phantom-neighbour splices); aachTrusted now requires
	// errs <= aachClassifyMaxErrs.
	//
	// ONE ML search, at rotation 0 only. The receiver's differential decode
	// leaves this path's dibit stream at a fixed rotation (the old loop's
	// "search all four" was unreachable: errs is never negative and
	// ParseAccessAssign accepts anything, so it always broke at r=0 — and
	// everything decodes on air that way). Searching the other rotations on
	// unconfident slots was tried and measured: on the 4 Sep capture most
	// emits ARE unconfident (spurious off-grid hits, timeshare-off periods),
	// and the extra RM(30,14) searches took the 120 s replay from 61 s to
	// 139 s — past real time. Decoding extra rotations of SCH would likewise
	// only multiply the 16-bit-CRC collision floor on garbage.
	var aa AccessAssign
	var aachTrusted bool
	aachDi := append(append([]uint8{}, aach1...), aach2...)
	if rec, errs := DecodeAACH(derot(aachDi, 0), colour); errs >= 0 && errs <= aachClassifyMaxErrs {
		if parsed, ok := ParseAccessAssign(rec); ok {
			aa, aachTrusted = parsed, true
		}
	}
	// The slot's usage marker feeds the traffic-activity tracker (#1607),
	// which also needs to hear about a slot it cannot classify, to keep time.
	c.observeSlotAACH(pos, aa, aachTrusted)
	rots := []uint8{0}

	// Soft data (the per-symbol differentials) lets the longer SCH/F and SCH/HD
	// blocks decode ~1.5–2 dB deeper on a marginal constellation — the same soft
	// path the BSCH/BNCH already use. Try soft first, fall back to the hard slice.
	// softType5FromDiffs(diffs, (4-r)&3) hard-slices to derot(dibits, r), so soft
	// and hard use the identical rotation. CRC gates both, so no double-count.
	haveF := bkn1Diffs != nil && bkn2Diffs != nil && len(bkn1Diffs) == len(bkn1) && len(bkn2Diffs) == len(bkn2)

	recovered := 0
	var fullOK, half1OK, half2OK bool
	for _, r := range rots {
		full := append(append([]uint8{}, bkn1...), bkn2...)
		if haveF {
			fullDiffs := append(append([]complex64{}, bkn1Diffs...), bkn2Diffs...)
			if rec, ok := DecodeSCHFSoft(softType5FromDiffs(fullDiffs, (4-r)&3), colour); ok {
				c.ingestMAC(rec)
				recovered++
				fullOK = true
			} else if rec, ok := DecodeSCHF(derot(full, r), colour); ok {
				c.ingestMAC(rec)
				recovered++
				fullOK = true
			}
		} else if rec, ok := DecodeSCHF(derot(full, r), colour); ok {
			c.ingestMAC(rec)
			recovered++
			fullOK = true
		}
		if c.decodeDownlinkHalf(bkn1, bkn1Diffs, r, derot, colour) {
			recovered++
			half1OK = true
		}
		if c.decodeDownlinkHalf(bkn2, bkn2Diffs, r, derot, colour) {
			recovered++
			half2OK = true
		}
	}

	// Decode-health telemetry (debug-gated). SCHPDUs counts CRC-clean signalling
	// blocks off the real NCDB slot — one for a full-slot SCH/F, up to two for a
	// two-half SCH/HD slot — the metric that stayed 0 on air when it was bolted to
	// the legacy fixed-slice path. SCHPDUsFail counts a slot the AACH confirms is
	// carrying control that yielded no CRC-clean block: a real signalling-payload
	// decode failure. The AACH gate keeps same-carrier traffic (TCH) slots and
	// correlator noise (AACH itself fails to decode) out of the failure count.
	if recovered > 0 {
		c.addStat(&c.stats.SCHPDUs, int64(recovered))
		// Payload heartbeat: a CRC-clean SCH block is what distinguishes a
		// genuinely decoding channel from the BSCH-only "locked but deaf" state
		// (wrong AFC alias latch) the payload-drought check escapes.
		c.notePayloadActivity()
	} else if aachTrusted && aa.IsControlChannel() {
		c.addStat(&c.stats.SCHPDUsFail, 1)
	}

	// Fragment-chain integrity. A control slot that yielded no CRC-clean block
	// is a lost signalling block. If a fragmented TM-SDU is mid-reassembly, its
	// continuation may be exactly what was lost — splicing the pieces either
	// side of the gap yields a plausible-looking corrupt L3 PDU, and because
	// broadcast content and fragmentation split points repeat, the SAME corrupt
	// reassembly can repeat bit-identically (defeating confirm-twice dedup
	// downstream, e.g. bogus D-NWRK-BROADCAST neighbour cells). Abandon the
	// chain; the broadcast rebroadcasts within seconds.
	//
	// Only a slot ON THE CHAIN'S OWN TIMESLOT counts as evidence: spurious
	// off-grid correlator emits are not slots, and their garbage "decodes"
	// prove nothing (gating on the grid is what lets the checks below stay
	// aggressive without aborting every chain on a busy carrier); a slot on
	// another timeslot belongs to another channel, whose loss cannot have
	// eaten this chain's continuation (§23.4.3.1.1 b) ii) counts failures "on
	// this control channel").
	//
	// "Lost" is judged per BLOCK, not per slot: the 4-5 Sep field splices got
	// past the old slot-level check (recovered == 0) through two holes it left
	// open. (1) A control slot where one SCH/HD half decodes and the other
	// fails CRC counted as recovered — but on an AACH-confirmed control slot
	// both halves carry signalling (SCH/HD or BNCH; half-slot stealing exists
	// only on traffic slots), so the failed half IS a lost block. A decoded
	// SCH/F consumes the whole slot (the halves' CRCs cannot also pass), so
	// fullOK means nothing was lost. (2) A slot whose AACH itself does not
	// decode CONFIDENTLY is unclassifiable — DecodeAACH always returns the
	// nearest codeword, so a faded AACH is a coin-flip classification, and the
	// old code kept the chain whenever the coin read "traffic". Both abandons
	// cost one broadcast cycle at worst; a spliced corrupt PDU costs a phantom
	// neighbour site that repeats until restart.
	slotFullyRecovered := fullOK || (half1OK && half2OK)
	if fragActive && !slotFullyRecovered && chainDelta > 0 {
		switch {
		case aachTrusted && aa.IsControlChannel():
			if recovered == 0 {
				c.abandonFragment(pos, "undecoded control slot mid-reassembly")
			} else {
				c.abandonFragment(pos, "half-slot signalling block lost mid-reassembly")
			}
		case !aachTrusted:
			c.abandonFragment(pos, "unclassifiable slot mid-reassembly")
		}
		// aachTrusted && !IsControlChannel(): a confirmed traffic slot carries no
		// control signalling — nothing of the chain's can have been lost in it.
	}
}

// decodeDownlinkHalf decodes one SCH/HD half-slot under rotation r, soft-first
// (when the per-symbol differentials are available and aligned) then hard. It
// reports whether a CRC-clean block was recovered so the caller can count it.
func (c *ControlChannel) decodeDownlinkHalf(bkn []uint8, diffs []complex64, r uint8, derot func([]uint8, uint8) []byte, colour uint32) bool {
	if diffs != nil && len(diffs) == len(bkn) {
		if rec, ok := DecodeSCHHDSoft(softType5FromDiffs(diffs, (4-r)&3), colour); ok {
			c.ingestMAC(rec)
			return true
		}
	}
	if rec, ok := DecodeSCHHD(derot(bkn, r), colour); ok {
		c.ingestMAC(rec)
		return true
	}
	return false
}

// ingestMAC demultiplexes a recovered logical-channel block (type-1 bits) at the
// MAC layer: a MAC-RESOURCE PDU's channel-allocation element becomes a voice
// grant, and its TM-SDU is handed to the L3 parser. A TM-SDU too large for one
// block arrives as a start-fragment MAC-RESOURCE plus following MAC-FRAG /
// MAC-END PDUs, reassembled here. Broadcast (SYSINFO) frequency parameters are
// learned; SYSINFO identity already reaches Ingest via the sync-burst lock path.
//
// One MAC block may carry several MAC PDUs (PDU association, EN 300 392-2
// §23.4.2.3): "The MAC header of the next PDU shall immediately follow the end
// of the current PDU", the end being given by the length indication, and a
// Null PDU or fill bits close the block. ingestMAC therefore walks the block
// PDU by PDU — see associatedPDUOffset and ingestAssociatedPDU for when it
// continues; every boundary not proven by a valid length indication ends the
// walk.
func (c *ControlChannel) ingestMAC(recovered []byte) {
	next := c.ingestMACPDU(recovered)
	for next > 0 {
		recovered = recovered[next:]
		next = c.ingestAssociatedPDU(recovered)
	}
}

// macNullPDUBits is the size of the downlink Null PDU. A downlink MAC block
// remainder shorter than it is fill, never another PDU (§23.4.2.3 b): "For the
// downlink, the Null PDU size to be used for the comparison in b) shall be 16
// bits", and "Association shall not be performed if the remainder of the MAC
// block is less than the size of the appropriate Null PDU").
const macNullPDUBits = 16

// associatedPDUOffset returns the bit offset, from the start of a complete
// (non-fragment) MAC-RESOURCE whose PDU occupies the first part of a
// blockBits-long remainder of a MAC block, at which the next associated PDU
// starts — or 0 when no further PDU can follow. The length indication covers
// the whole PDU, header included (§23.4.2.3 NOTE 2), so the next header starts
// right there; but only when it is a real length (1..0x3a — not reserved, not
// the second-half-stolen or start-of-fragmentation markers of Table 21.55),
// covers at least the header that was parsed (a shorter PDU means the header
// is not what it claims to be), and leaves room for at least a Null PDU.
func associatedPDUOffset(m MACResource, blockBits int) int {
	n := macPDULengthBits(m.LengthInd)
	if n == 0 || n < m.TMSDUBitOffset || blockBits-n < macNullPDUBits {
		return 0
	}
	return n
}

// ingestAssociatedPDU handles a MAC PDU that follows another in the same MAC
// block (§23.4.2.3) and returns the offset of the PDU after it, or 0 to end
// the walk. It is stricter than the first PDU of a block, whose start the
// burst itself proves: here the start is inferred, so a PDU is handled only
// when it is a MAC-RESOURCE whose header fits the remainder and whose length
// indication is consistent with it. Everything else ends the walk unhandled:
//
//   - a Null PDU (address type 000): "there shall be no subsequent PDUs in
//     that block" (§21.4.3.1);
//   - fill bits ('1' then '0's, §23.4.3.2) — they read as a broadcast /
//     supplementary type or as a MAC-RESOURCE with the reserved length 0;
//   - a reserved length indication, or one that runs a whole octet or more
//     past the block (a last PDU's length may round up past the block end by
//     less than an octet, §23.4.2.3 a);
//   - MAC-FRAG / MAC-END and broadcast PDUs. A fragment continuing a
//     reassembly by association is the boundary class the D-NWRK-BROADCAST
//     splice fixes were tuned on; a MAC-FRAG has no length indication, so it
//     is always the last PDU of its block anyway. A MAC-END at the START of
//     a block is walked past (ingestMACPDU, macEndAssociatedOffset): its
//     length indication is read where Table 21.59 puts it, after the
//     position-of-grant bit.
//
// A start-of-fragmentation MAC-RESOURCE is the last PDU of its block (its
// first fragment fills the rest) and is handled like one opening a block.
func (c *ControlChannel) ingestAssociatedPDU(bits []byte) int {
	if len(bits) < macNullPDUBits || MACPDUType(bits[0]<<1|bits[1]) != MACPDUResource {
		return 0
	}
	m, ok := ParseMACResource(bits, false)
	if !ok || m.NullPDU || m.TMSDUBitOffset > len(bits) {
		return 0
	}
	if !m.StartFragment {
		n := macPDULengthBits(m.LengthInd)
		if n == 0 || n < m.TMSDUBitOffset || n-len(bits) >= 8 {
			return 0
		}
	}
	c.log.Debug("tetra: associated mac-resource in the same mac block",
		"system", c.systemName,
		"address_type", m.Address.Type,
		"ssi", m.Address.SSI,
		"length_ind", m.LengthInd,
		"chan_alloc", m.ChanAlloc != nil,
		"remaining_bits", len(bits))
	return c.ingestResource(m, bits)
}

// ingestResource handles a parsed MAC-RESOURCE (not a Null PDU) at the start
// of bits and returns the offset of an associated PDU after it, or 0.
func (c *ControlChannel) ingestResource(m MACResource, bits []byte) int {
	if m.StartFragment {
		// The TM-SDU is truncated here and continues in following
		// MAC-FRAG/MAC-END PDUs. The physical resource (carrier/timeslot/GSSI)
		// is fully known from this MAC header, so publish the grant now — no
		// latency cost, and robust to a lost MAC-END — and stash the partial
		// TM-SDU so the MAC-END can recover the complete L3 CMCE PDU (the
		// call-id→group mapping / release / talker a single block can't carry).
		if m.ChanAlloc != nil {
			c.publishGrantFromMAC(m, CMCEMessage{}, false)
		}
		if sdu := m.tmSDU(bits); sdu != nil {
			c.stashFragment(m, sdu)
		}
		return 0
	}
	c.ingestResourceTMSDU(m, m.tmSDU(bits), nil)
	return associatedPDUOffset(m, len(bits))
}

// ingestMACPDU handles the first MAC PDU of a block and returns the offset of
// an associated PDU after it, or 0 when none can follow.
func (c *ControlChannel) ingestMACPDU(recovered []byte) int {
	if len(recovered) < 2 {
		return 0
	}
	switch MACPDUType(recovered[0]<<1 | recovered[1]) {
	case MACPDUResource:
		m, ok := ParseMACResource(recovered, false)
		if !ok || m.NullPDU {
			return 0
		}
		if m.Encrypted {
			// The cell encrypts its signalling: the reason a traffic run
			// may have no decodable grant (see activity.go).
			c.traffic.noteEncrypted()
		}
		return c.ingestResource(m, recovered)
	case MACPDUFragEnd:
		// Continuation of a start-fragment TM-SDU (§21.4.3.3/.4). MAC-FRAG appends;
		// MAC-END completes the reassembly and runs the same L3 handling as a
		// single-block MAC-RESOURCE, keyed by the stashed start-fragment context.
		// A MAC-END may carry the chain's channel allocation (§23.5.4.1); it
		// is followed for the start fragment's addressee, gated in
		// ingestResourceTMSDU. A MAC-FRAG fills the rest of its block, so
		// nothing follows it; the walk continues after a MAC-END at its
		// length indication (macEndAssociatedOffset), whether or not it
		// completed a chain.
		sub, ok := macFragmentSubtype(recovered)
		if !ok {
			return 0
		}
		switch sub {
		case macFrag:
			c.appendFragment(macFragmentPayload(recovered))
		case macEnd:
			if m, sdu, alloc, ok := c.takeFragment(recovered); ok {
				c.ingestResourceTMSDU(m, sdu, alloc)
			}
			return macEndAssociatedOffset(recovered)
		}
	case MACPDUBroadcast:
		// Learn the cell's full SYSINFO frequency parameters (main carrier +
		// frequency band + offset + duplex spacing + reverse operation) so grant
		// carrier numbers resolve to their absolute Hz *including the offset
		// field* (see carrierFrequency), and the true downlink/uplink carrier can
		// be reported. SYSINFO identity (MCC/MNC/LA) still reaches the lock via the
		// sync-burst path.
		if si, ok := ParseSysInfo(recovered); ok {
			c.learnSysInfo(si)
		}
		// The rest of the 124-bit block: SCCH allocation, power/access
		// parameters and the D-MLE-SYSINFO TM-SDU (LA + subscriber class +
		// BS service details). Logged on change by learnSysInfoExt.
		if ext, ok := ParseSysInfoExtended(recovered); ok {
			c.learnSysInfoExt(ext)
		}
	}
	return 0
}

// ingestResourceTMSDU runs the L3 handling for a MAC-RESOURCE whose TM-SDU is
// complete — either delivered in a single block or reassembled from a
// start-fragment + MAC-FRAG/MAC-END chain. sdu is the TM-SDU bits (nil for a
// bare grant with no TM-SDU). It decodes the CMCE PDU (to enrich the grant with
// its emergency flag + source SSI and to drive call-state), publishes a voice
// grant for any channel allocation — unless the CMCE is a teardown (D-RELEASE /
// D-DISCONNECT) whose allocation is the resource being reclaimed, which would
// otherwise spawn a zero-byte ghost call — and acts on the call-control PDU.
//
// endAlloc is the channel allocation of the MAC-END that completed a
// fragmented chain (nil for a single block, or a MAC-END without one). It
// refers to the MS or MSs "addressed in the MAC-RESOURCE PDU that contained
// the first fragment" (§23.5.4.1), so it is followed as m's own allocation,
// unless refuseMACEndAllocation turns it down.
func (c *ControlChannel) ingestResourceTMSDU(m MACResource, sdu []byte, endAlloc *ChannelAllocation) {
	var (
		msg      CMCEMessage
		haveCMCE bool
		fcs      llcFCSResult
	)
	if sdu != nil && m.Encrypted {
		// Air-interface encrypted (class 2/3 cell, EN 300 392-7 §6.5.1): the
		// TM-SDU, and everything after the channel allocation flag, is
		// ciphertext (§6.4.0, §6.7.1.2). Only the MAC header ahead of it is
		// clear. Random ciphertext parses as plausible CMCE / MM / MLE often
		// enough to end real calls and invent identities, so it never reaches
		// the L3 parsers. m.Encrypted is false for a payload ParseMACResource
		// was told is already deciphered. A fragmented TM-SDU arrives here
		// with its start fragment's MACResource, so the chain is covered.
		c.addStat(&c.stats.EncryptedTMSDUs, 1)
		sdu = nil
	}
	if sdu != nil {
		// The MAC TM-SDU is an LLC PDU (§21.2): strip the basic-link header (and
		// any FCS trailer) to reach the TL-SDU — the MLE PDU — before the 3-bit MLE
		// discriminator + CMCE fields line up. Feeding the raw TM-SDU into
		// ParseCMCE misframes every L3 address (corrupts ISSI/GSSI). A TL-SDU
		// that fails its FCS is discarded, never handed to CMCE/MM (§22.3.1.5).
		var (
			tl []byte
			ok bool
		)
		tl, fcs, ok = parseLLC(sdu)
		switch fcs {
		case llcFCSPass:
			c.addStat(&c.stats.LLCFCSPass, 1)
		case llcFCSFail:
			c.addStat(&c.stats.LLCFCSFail, 1)
			c.log.Debug("tetra: llc fcs mismatch — tl-sdu discarded",
				"system", c.systemName,
				"llc_pdu_hex", packBitsHex(sdu),
				"llc_pdu_bits", len(sdu))
		}
		if !ok && fcs == llcFCSAbsent {
			// Not a basic-link PDU: an advanced-link segment, rebuilt with the
			// others of its TL-SDU (§21.2.3), or one of its control PDUs.
			tl, fcs, ok = c.ingestAdvancedLink(m, sdu)
		}
		if ok {
			msg, haveCMCE = ParseCMCE(tl)
			// MLE D-NWRK-BROADCAST: the serving cell's advertised neighbours
			// (per-cell carrier, optionally band/offset/duplex + MCC/MNC/LA).
			// Cheap to try — it bails on the 3-bit protocol discriminator for
			// every non-MLE TL-SDU.
			if nb, ok := ParseDNwrkBroadcast(tl); ok {
				c.learnNeighbourCells(nb, tl)
			} else if t, isMLE := ParseMLESubsystemType(tl); isMLE && t == mlePDUTypeDNwrkBroadcast {
				// A TL-SDU that names itself D-NWRK-BROADCAST but fails the
				// full parse (truncated list, or the trailing-residue gate) is
				// misframed or spliced upstream. Keep the raw hex instrument
				// alive — it is what pinned the 4-5 Sep splice mechanism from
				// a field report alone.
				c.log.Debug("tetra: rejecting misframed d-nwrk-broadcast",
					"system", c.systemName,
					"tl_sdu_hex", packBitsHex(tl))
			}
			// MLE D-RESTORE-ACK wraps the call-restoration CMCE SDU for an MS
			// that re-selected onto this cell mid-call — decode it like the
			// direct CMCE PDU it carries, so the restored call's state (call-id
			// binding, talker, release) keeps flowing after a cell change.
			if !haveCMCE {
				if restored, ok := ParseCMCERestoreAck(tl); ok {
					c.log.Debug("tetra: mle d-restore-ack — call restored after cell re-selection",
						"system", c.systemName,
						"cmce_type", restored.Type,
						"call_id", restored.CallIdentifier)
					msg, haveCMCE = restored, true
				}
			}
			c.observeMLESubsystem(tl)
			c.handleMM(m, tl)
			// Keep the broadcast/SYSINFO L3 path (Ingest no longer emits grants).
			if pdu, err := PDUFromBits(tl); err == nil {
				c.Ingest(pdu)
			}
		}
	}
	if endAlloc != nil {
		if reason := refuseMACEndAllocation(m, fcs, msg, haveCMCE); reason == "" {
			// A conforming BS sent no allocation in the start fragment; if a
			// non-conforming one sent both, the MAC-END's is the one that
			// stands for the completed message.
			m.ChanAlloc = endAlloc
			c.addStat(&c.stats.MACEndAllocFollowed, 1)
		} else {
			c.addStat(&c.stats.MACEndAllocRefused, 1)
			c.log.Debug("tetra: mac-end channel allocation not followed",
				"system", c.systemName,
				"reason", reason,
				"dst", m.Address.SSI,
				"carrier", endAlloc.CarrierNumber,
				"timeslot", endAlloc.Timeslot,
				"cmce_type", msg.Type,
				"have_cmce", haveCMCE)
		}
	}
	if m.ChanAlloc != nil && !(haveCMCE && isCMCETeardown(msg.Type)) {
		c.publishGrantFromMAC(m, msg, haveCMCE)
	}
	if haveCMCE {
		c.handleCMCE(m, msg)
	}
}

// refuseMACEndAllocation decides whether a MAC-END's channel allocation is
// followed for the chain's MAC-RESOURCE addressee, returning "" to follow it
// or the reason not to.
//
// A single-block MAC-RESOURCE allocation is protected by the block's own CRC
// and carries its own address. A MAC-END allocation is protected by the
// MAC-END block's CRC, but its addressee comes from a different block, the
// start fragment, so a MAC-END spliced onto the wrong chain would send a call
// to another group's channel. sdrtrunk (#3014) follows it unless the TM-SDU's
// LLC FCS fails. The FCS (§22.3.1.5, annex C) is the strongest evidence the
// chain is one message, but GT's real captures carry no "with FCS" LLC PDU
// at all, so an FCS-only rule would follow nothing in practice. The rule:
//
//   - encrypted chain: never. The allocation is ciphertext (EN 300 392-7
//     §6.7.1.2) and parseMACFragment does not read it; this is the second
//     guard.
//   - FCS present and failing: never (the TL-SDU is discarded anyway).
//   - CMCE teardown (D-RELEASE / D-DISCONNECT): never, the same ghost-call
//     exception as a single block (the allocation is the reclaimed resource).
//   - FCS present and passing: follow, as a single block would.
//   - no FCS: follow only when the reassembled TM-SDU decodes as a CMCE
//     call-control PDU that is not a teardown (D-SETUP, D-CONNECT,
//     D-TX GRANTED, D-TX CEASED, or one restored by D-RESTORE-ACK). By then
//     the chain has already passed GT's continuity checks (every piece
//     stream-adjacent and on the chain's slot grid, no lost control block in
//     between; fragChainAdjacentLocked / decodeDownlinkSlot), and the CMCE
//     PDU ties the allocation to a call. A TM-SDU that is not call control
//     (MM, MLE, SNDCP, or a misframed PDU) does not get its allocation
//     followed, although a single block's would be: the MAC-END path is the
//     one with a splice risk, so it asks for more.
func refuseMACEndAllocation(m MACResource, fcs llcFCSResult, msg CMCEMessage, haveCMCE bool) string {
	switch {
	case m.Encrypted:
		return "encrypted chain"
	case fcs == llcFCSFail:
		return "llc fcs failed"
	case haveCMCE && isCMCETeardown(msg.Type):
		return "teardown"
	case fcs == llcFCSPass:
		return ""
	case !haveCMCE:
		return "no fcs and no call-control pdu"
	}
	return ""
}

// publishGrantFromMAC turns a MAC-RESOURCE channel allocation into a voice
// grant. The physical resource (carrier + timeslot) and the addressed group SSI
// come from the MAC layer (reliable, bit-accurate). When the same MAC-RESOURCE's
// CMCE TM-SDU decoded (haveCMCE), the grant is enriched with the correctly
// decoded emergency flag and — when present — the calling party's source SSI.
// An allocation that assigns no timeslot is a return to the control channel and
// publishes nothing.
func (c *ControlChannel) publishGrantFromMAC(m MACResource, msg CMCEMessage, haveCMCE bool) {
	// A grant on the CC is itself enough to declare the channel locked.
	c.maybeLock(LockState{FrequencyHz: c.freqHz})
	assigned := m.ChanAlloc.Timeslot & 0xF
	if assigned == 0 {
		// "Timeslot assigned" 0000 assigns no channel: the addressed MS is
		// sent to its common control channel (§23.5.4.3.2), which is how a
		// call ends for it. Whatever the TM-SDU beside it is (or whether it
		// decoded at all), there is no traffic channel here to follow.
		c.addStat(&c.stats.ChanAllocToControl, 1)
		c.log.Debug("tetra: channel allocation returns the ms to the control channel; not a grant",
			"system", c.systemName,
			"dst", m.Address.SSI,
			"carrier", m.ChanAlloc.CarrierNumber,
			"cmce_type", msg.Type,
			"have_cmce", haveCMCE)
		return
	}
	g := VoiceGrant{
		DestSSI:       m.Address.SSI,
		CarrierNumber: m.ChanAlloc.CarrierNumber,
		TimeslotMap:   assigned,
		// The MAC address usage marker (present when the party is addressed by
		// SSI+usage, §21.4.3.1) is the call's downlink usage marker — the reliable
		// key the voice chain uses to demultiplex concurrent same-carrier calls by
		// matching it against each traffic slot's AACH marker. Absent (0) on a
		// plain-SSI grant, which falls the voice chain back to CRC-gated isolation.
		UsageMarker: m.Address.UsageMarker,
		Encrypted:   m.Encrypted,
	}
	if haveCMCE {
		g.Emergency = msg.Emergency
		if msg.HasPriority {
			g.Priority = msg.Priority
		}
	}
	c.classifyParties(&g, m, msg, haveCMCE)
	c.publishGrant(g)
}

// classifyParties fills a grant's GroupID (DestSSI), SourceID (SourceSSI) and
// Individual flag from the MAC address and the decoded CMCE, so a unit-to-unit
// call's subscriber ISSI is not surfaced as a talkgroup.
//
// The reliable on-air signal (confirmed against real captures): a CMCE
// calling/transmitting party SSI (msg.PartySSI) is always an *individual* radio,
// and a grant that carries one is addressed under the group's GSSI (the MAC
// address) with that party as the source. Any SSI ever seen as a party is
// therefore an individual; a later grant addressed to it (e.g. a D-CONNECT to the
// calling party, which has no party field of its own) is an individual-addressed
// PDU, not a talkgroup grant.
func (c *ControlChannel) classifyParties(g *VoiceGrant, m MACResource, msg CMCEMessage, haveCMCE bool) {
	addr := m.Address.SSI
	g.DestSSI = addr
	g.SourceSSI = 0
	g.Individual = false

	if haveCMCE && msg.PartySSI != 0 {
		// Group call addressed under the GSSI, with the calling/transmitting party
		// as the source. Definitive — no history needed. Learn the party as an
		// individual so a later PDU addressed to it is classified correctly.
		g.SourceSSI = msg.PartySSI
		c.noteIndividual(msg.PartySSI)
		// Party == addressed SSI means the PDU is addressed to the transmitting
		// radio itself: this is an INDIVIDUAL (point-to-point) call, not a group —
		// you can't call yourself. Flag it and drop the impossible self-source so
		// the call is not surfaced as "group X, source X" (the tg==src the operator
		// reported). The counterparty isn't in this PDU, so the source is unknown.
		if g.SourceSSI == g.DestSSI {
			g.Individual = true
			g.SourceSSI = 0
		}
		return
	}

	// No party field on this PDU. If the addressed SSI is one we have seen act as
	// a party, it is an individual radio: mark the grant Individual so discovery /
	// the UI do not treat the subscriber ISSI as a talkgroup. Fold onto the real
	// group when a prior setup mapped this call to one.
	if c.isIndividual(addr) {
		if resolved := c.resolveGroup(msg.CallIdentifier, addr); resolved != 0 && resolved != addr && !c.isIndividual(resolved) {
			g.DestSSI = resolved
			g.SourceSSI = addr
			return
		}
		g.Individual = true
	}
	// This PDU carried no calling/transmitting party, so the source is still
	// blank — restore it from the call's learned source (bound at D-SETUP /
	// D-TX-GRANTED). ETSI strips the SSIs from compressed mid-call signalling, so
	// without this a D-CONNECT / follow-on grant loses the caller after the setup
	// burst. Guarded against re-stamping the destination as its own source.
	c.backfillCallSource(g, msg.CallIdentifier)
}

// backfillCallSource restores a grant's blank source from the persistent
// call-identifier → source-ISSI binding (rememberCallSource). No-op when the
// source is already known, the call identifier is absent, or the learned source
// is the grant's own destination (which would surface a "group X, source X").
func (c *ControlChannel) backfillCallSource(g *VoiceGrant, callID uint16) {
	if g.SourceSSI != 0 || callID == 0 {
		return
	}
	if src := c.resolveCallSource(callID); src != 0 && src != g.DestSSI {
		g.SourceSSI = src
	}
}

// handleCMCE acts on a decoded CMCE call-control PDU that rode in a MAC-RESOURCE
// addressed to m.Address.SSI (the GSSI for a group call). It learns the
// call-identifier → group mapping from setup PDUs so a later release/talker PDU
// resolves to the talkgroup the engine keys calls by, ends a call on D-RELEASE,
// and surfaces the transmitting party on D-TX-GRANTED.
func (c *ControlChannel) handleCMCE(m MACResource, msg CMCEMessage) {
	switch msg.Type {
	case CMCETypeDSetup, CMCETypeDConnect:
		// Map the call identifier to the group SSI — the MAC address a group setup
		// is addressed under — so a later release/talker resolves to the talkgroup
		// the engine tracks the call by. Fall back to the CMCE temporary address
		// only when the MAC address is not an SSI (0). Skip a known individual: a
		// D-CONNECT addressed to the calling party must not overwrite the mapping
		// with the radio ID (which would misattribute the release/talker).
		gssi := m.Address.SSI
		if gssi == 0 {
			gssi = msg.GroupSSI
		}
		if !c.isIndividual(gssi) {
			c.rememberCall(msg.CallIdentifier, gssi)
		}
		// Bind the call identifier to its calling party (D-SETUP carries it) so a
		// later party-less PDU on this call — a D-CONNECT, a follow-on grant — can
		// restore the source that ETSI strips from the compressed mid-call
		// signalling (the individual-call "missing SRC" symptom).
		c.rememberCallSource(msg.CallIdentifier, msg.PartySSI)
		// Surface the decoded basic-service communication type for empirical
		// confirmation of the point-to-point/group enum mapping (spec-derived,
		// capture-unconfirmed — see CMCEMessage.CommsType). On an operator's
		// known individual-vs-group capture, comms_type_raw should split cleanly
		// by call nature; only then does it earn a place in classifyParties.
		if msg.Type == CMCETypeDSetup && msg.HasBasicSvc {
			c.log.Debug("tetra: d-setup basic service",
				"system", c.systemName,
				"call_id", msg.CallIdentifier,
				"comms_type", commsTypeString(msg.CommsType),
				"comms_type_raw", msg.CommsType,
				"circuit_mode", msg.CircuitMode,
				"svc_enc", msg.BasicSvcEnc,
				"dst", m.Address.SSI,
				"src", msg.PartySSI,
				"group", msg.GroupSSI)
		}
	case CMCETypeDRelease, CMCETypeDDisconnect:
		// Both end the call: D-RELEASE from the SwMI, D-DISCONNECT the
		// infrastructure-initiated disconnect (EN 300 392-2 §14.5.1.3.3).
		gssi := c.resolveGroup(msg.CallIdentifier, m.Address.SSI)
		c.publishRelease(gssi, msg.DisconnectCause)
		c.forgetCall(msg.CallIdentifier)
	case CMCETypeDTxGranted:
		if msg.PartySSI != 0 {
			gssi := c.resolveGroup(msg.CallIdentifier, m.Address.SSI)
			c.publishTalker(gssi, msg.PartySSI)
			// The transmitting party is the current source for this call; bind it so
			// a follow-on party-less grant restores it.
			c.rememberCallSource(msg.CallIdentifier, msg.PartySSI)
		}
	case CMCETypeDTxCeased:
		// Transmission boundary within a call; no engine action today (a
		// CallSourceUpdate cannot represent "talker stopped"). Hook for a future
		// KindCallSegment emission.
	}
}
