package tetra

import (
	"bytes"
	"time"
)

// Advanced-link LLC PDUs (EN 300 392-2 V3.8.1 §21.2.3). The advanced link
// segments a TL-SDU into LLC PDUs of its own, each carrying a sent TL-SDU
// number N(S) and a segment number S(S); the last segment ends with a 32-bit
// FCS "calculated over the entire TL-SDU" (§21.1.4.2), which may straddle the
// segment before it. It is set up for packet data (SNDCP) above all, and
// call control rides the basic link, but nothing in the standard keeps an
// MLE, MM or CMCE PDU off it, and a passive receiver can rebuild both the
// acknowledged and the unacknowledged transfers: §22.3.4.2 has the receiver
// store each segment by N(S) / S(S), deliver a TL-SDU once it is complete
// and correct, and suppress duplicates. GT dropped every advanced-link PDU
// (#1531).
//
// Layouts (Tables 21.1, 21.3, 21.17-21.20, 21.24-21.27), after the 4-bit
// LLC PDU type:
//
//	1001 AL-DATA / AL-FINAL (-AR):    FINAL(1) AR(1) N(S)(3) S(S)(8)
//	1010 AL-UDATA / AL-UFINAL:        FINAL(1) N(S)(8) S(S)(8)
//	1101 supplementary, subtype(2):
//	  00 AL-X-DATA / AL-X-FINAL (-AR): FINAL(1) AR(1) link(2) N(S)(5) S(S)(8) [FCS flag(1) when FINAL]
//	  01 AL-X-UDATA / AL-X-UFINAL:     FINAL(1) link(2) N(S)(8) S(S)(8) [FCS flag(1) when FINAL]
//	  10 AL-X-ACK / AL-X-RNR, 11 reserved
//	1000 AL-SETUP, 1011 AL-ACK / AL-RNR, 1100 AL-RECONNECT,
//	1110 layer 2 signalling, 1111 AL-DISC
//
// The segment is the rest of the TM-SDU ("the length depends on the MAC
// block used", §21.2.3.3). The original link always appends the FCS; the
// extended one only when its final segment's FCS flag is set.

// The advanced-link LLC PDU types (Table 21.1); a supplementary PDU's 2-bit
// subtype names an extended advanced-link PDU (Table 21.3).
const (
	llcALSetup       llcPDUType = 0x8
	llcALData        llcPDUType = 0x9
	llcALUData       llcPDUType = 0xA
	llcALAck         llcPDUType = 0xB
	llcALReconnect   llcPDUType = 0xC
	llcSupplementary llcPDUType = 0xD
	llcL2Signalling  llcPDUType = 0xE
	llcALDisc        llcPDUType = 0xF
	llcSuppXData     uint32     = 0x0
	llcSuppXUData    uint32     = 0x1
	llcSuppXAck      uint32     = 0x2
)

// alSegment is one advanced-link segment of a TL-SDU.
type alSegment struct {
	acknowledged bool  // AL-(X-)DATA / FINAL, else AL-(X-)UDATA / UFINAL
	extended     bool  // AL-X-*
	link         uint8 // advanced link number of an extended link (0 for the original link)
	ns           uint8 // sent TL-SDU number N(S)
	ss           uint8 // sent segment sequence number S(S)
	final        bool  // the last segment of its TL-SDU
	fcs          bool  // final only: the TL-SDU ends in a 32-bit FCS
	payload      []byte
}

// parseALSegment reads an advanced-link LLC PDU. isAL reports an LLC PDU
// type of 8..15; seg is set (isSeg) for the data segments only, the link
// control PDUs (set-up, acknowledgements, reconnect, disconnect, layer 2
// signalling) carry no TL-SDU and are only counted.
func parseALSegment(bits []byte) (seg alSegment, isSeg, isAL bool) {
	if len(bits) < 4 {
		return alSegment{}, false, false
	}
	r := &bitReader{bits: bits}
	switch llcPDUType(r.u(4)) {
	case llcALData:
		seg.acknowledged = true
		seg.final = r.bit() == 1
		r.u(1) // AR
		seg.ns = uint8(r.u(3))
		seg.ss = uint8(r.u(8))
		seg.fcs = seg.final
	case llcALUData:
		seg.final = r.bit() == 1
		seg.ns = uint8(r.u(8))
		seg.ss = uint8(r.u(8))
		seg.fcs = seg.final
	case llcSupplementary:
		switch r.u(2) {
		case llcSuppXData:
			seg.acknowledged, seg.extended = true, true
			seg.final = r.bit() == 1
			r.u(1) // AR
			seg.link = uint8(r.u(2))
			seg.ns = uint8(r.u(5))
			seg.ss = uint8(r.u(8))
		case llcSuppXUData:
			seg.extended = true
			seg.final = r.bit() == 1
			seg.link = uint8(r.u(2))
			seg.ns = uint8(r.u(8))
			seg.ss = uint8(r.u(8))
		default: // AL-X-ACK / AL-X-RNR, reserved
			return alSegment{}, false, true
		}
		if seg.final {
			seg.fcs = r.bit() == 1
		}
	case llcALSetup, llcALAck, llcALReconnect, llcL2Signalling, llcALDisc:
		return alSegment{}, false, true
	default:
		return alSegment{}, false, false // basic link
	}
	if r.pos > len(bits) {
		return alSegment{}, false, true // truncated header
	}
	seg.payload = bits[r.pos:]
	return seg, true, true
}

// alKey names one TL-SDU in flight: the MAC address its segments are sent
// to, the link, and its N(S).
type alKey struct {
	addr         MACAddress
	acknowledged bool
	extended     bool
	link         uint8
	ns           uint8
}

// alTLSDU is a TL-SDU being rebuilt from its segments.
type alTLSDU struct {
	segs      map[uint8][]byte
	finalSS   int // -1 until the final segment is seen
	fcs       bool
	started   time.Time
	delivered bool // complete; later copies of its segments are duplicates
}

const (
	// alReassemblyMax bounds the TL-SDUs held at once; the oldest is
	// dropped first.
	alReassemblyMax = 64
	// alReassemblyTTL drops a TL-SDU whose segments stopped coming (lost
	// segments a passive receiver never gets resent), and forgets one that
	// was delivered, so its N(S) can be reused.
	alReassemblyTTL = time.Minute
)

// alOutcome is what one segment did to its TL-SDU.
type alOutcome uint8

const (
	alPending   alOutcome = iota // stored; the TL-SDU is not complete yet
	alDuplicate                  // a copy of a segment of a delivered TL-SDU
	alPass                       // completed, FCS matched: deliver
	alFail                       // completed, FCS did not match: discarded
	alUnchecked                  // completed with no FCS (extended link): not trusted
)

// alReassembler rebuilds advanced-link TL-SDUs. Not safe for concurrent
// use: the control channel holds its mu around add.
type alReassembler struct {
	sdus map[alKey]*alTLSDU
}

// add stores seg, sent to addr at now, and reports what it completed. tl
// is the TL-SDU (FCS removed) for alPass and alUnchecked; segs is the number
// of segments of a completed TL-SDU (the last to arrive need not be the
// final one).
func (a *alReassembler) add(addr MACAddress, seg alSegment, now time.Time) (tl []byte, segs int, out alOutcome) {
	if a.sdus == nil {
		a.sdus = make(map[alKey]*alTLSDU)
	}
	a.expire(now)
	key := alKey{addr: addr, acknowledged: seg.acknowledged, extended: seg.extended, link: seg.link, ns: seg.ns}
	t := a.sdus[key]
	if t != nil {
		if prev, ok := t.segs[seg.ss]; ok {
			if bytes.Equal(prev, seg.payload) {
				if t.delivered {
					return nil, 0, alDuplicate
				}
				return nil, 0, alPending // a resend of a segment held already
			}
			// The same N(S) / S(S) with other contents: a new TL-SDU
			// reusing the number (it wraps at 8 on the original
			// acknowledged link), or a corrupt copy of the old one. Start
			// over from this segment.
			t = nil
		} else if t.delivered {
			// A segment its delivered TL-SDU never had: the number was
			// reused.
			t = nil
		}
	}
	if t == nil {
		if len(a.sdus) >= alReassemblyMax {
			a.dropOldest()
		}
		t = &alTLSDU{segs: make(map[uint8][]byte), finalSS: -1, started: now}
		a.sdus[key] = t
	}
	t.segs[seg.ss] = append([]byte(nil), seg.payload...)
	if seg.final {
		t.finalSS = int(seg.ss)
		t.fcs = seg.fcs
	}
	if t.finalSS < 0 {
		return nil, 0, alPending
	}
	segs = t.finalSS + 1
	var whole []byte
	for ss := 0; ss < segs; ss++ {
		p, ok := t.segs[uint8(ss)]
		if !ok {
			return nil, 0, alPending
		}
		whole = append(whole, p...)
	}
	if !t.fcs {
		t.delivered = true
		return whole, segs, alUnchecked
	}
	if len(whole) < llcFCSBits {
		delete(a.sdus, key)
		return nil, segs, alFail
	}
	n := len(whole) - llcFCSBits
	tl = whole[:n]
	var want uint32
	for _, b := range whole[n:] {
		want = want<<1 | uint32(b&1)
	}
	if llcFCS(tl) != want {
		// Not delivered and not kept: a later resend of the segments
		// rebuilds it.
		delete(a.sdus, key)
		return nil, segs, alFail
	}
	t.delivered = true
	return tl, segs, alPass
}

// expire drops TL-SDUs older than alReassemblyTTL.
func (a *alReassembler) expire(now time.Time) {
	for k, t := range a.sdus {
		if now.Sub(t.started) > alReassemblyTTL {
			delete(a.sdus, k)
		}
	}
}

func (a *alReassembler) dropOldest() {
	var (
		oldest alKey
		at     time.Time
		found  bool
	)
	for k, t := range a.sdus {
		if !found || t.started.Before(at) {
			oldest, at, found = k, t.started, true
		}
	}
	if found {
		delete(a.sdus, oldest)
	}
}

// mlePDName names the 3-bit MLE protocol discriminator a TL-SDU opens with
// (Table 18.87).
func mlePDName(tl []byte) string {
	if len(tl) < 3 {
		return "short"
	}
	switch tl[0]&1<<2 | tl[1]&1<<1 | tl[2]&1 {
	case 1:
		return "mm"
	case 2:
		return "cmce"
	case 4:
		return "sndcp"
	case 5:
		return "mle"
	case 6:
		return "tme"
	case 7:
		return "testing"
	}
	return "reserved"
}

// ingestAdvancedLink handles an advanced-link LLC PDU (parseLLC refused
// it): a segment is stored with the others of its TL-SDU, and a TL-SDU that
// completes with a matching FCS is returned (ok) for the same L3 handling as
// a basic-link one. A TL-SDU that completes without an FCS (an extended link
// may leave it out) is counted and not decoded: nothing then shows that its
// segments, rebuilt from many MAC PDUs, are one message, and a spliced CMCE
// PDU can end a real call (#1530).
func (c *ControlChannel) ingestAdvancedLink(m MACResource, sdu []byte) (tl []byte, fcs llcFCSResult, ok bool) {
	seg, isSeg, isAL := parseALSegment(sdu)
	if !isAL {
		return nil, llcFCSAbsent, false
	}
	if !isSeg {
		c.addStat(&c.stats.ALLinkPDUs, 1)
		return nil, llcFCSAbsent, false
	}
	c.addStat(&c.stats.ALSegments, 1)
	c.mu.Lock()
	tl, segs, out := c.alReassembly.add(m.Address, seg, c.now())
	c.mu.Unlock()
	switch out {
	case alPass:
		c.addStat(&c.stats.ALTLSDUPass, 1)
		c.log.Debug("tetra: advanced-link tl-sdu",
			"system", c.systemName,
			"acknowledged", seg.acknowledged, "extended", seg.extended,
			"ssi", m.Address.SSI, "ns", seg.ns, "segments", segs,
			"mle_pd", mlePDName(tl), "tl_sdu_bits", len(tl))
		return tl, llcFCSPass, true
	case alFail:
		c.addStat(&c.stats.ALTLSDUFail, 1)
		c.log.Debug("tetra: advanced-link tl-sdu fcs mismatch — discarded",
			"system", c.systemName, "ssi", m.Address.SSI, "ns", seg.ns, "segments", segs)
		return nil, llcFCSFail, false
	case alUnchecked:
		c.addStat(&c.stats.ALTLSDUUnchecked, 1)
		c.log.Debug("tetra: advanced-link tl-sdu without fcs — not decoded",
			"system", c.systemName, "ssi", m.Address.SSI, "ns", seg.ns, "segments", segs,
			"mle_pd", mlePDName(tl), "tl_sdu_bits", len(tl))
	}
	return nil, llcFCSAbsent, false
}
