package tetra

// TETRA LLC (Logical Link Control) sublayer — the layer that sits between the
// MAC and the MLE, per ETSI EN 300 392-2 V3.8.1 §21.2. The MAC delivers a
// TM-SDU (via the TMA-SAP) that is an *LLC PDU*, not the MLE PDU directly: a
// basic-link header (LLC PDU type + sequence numbers, and an optional 32-bit
// FCS trailer) wraps the TL-SDU, and the TL-SDU is what carries the 3-bit MLE
// protocol discriminator + CMCE/MM/… PDU. Skipping this layer — feeding the raw
// MAC TM-SDU straight into ParseCMCE — reads every L3 field at the wrong bit
// offset (the basic-link header is 4–6 bits wide), which corrupts the decoded
// ISSI/GSSI. osmo-tetra strips it in tetra_llc_pdu_parse() before
// tetra_mle_decode(); tetra-kit does the same in llc.cc. This file handles the
// basic link (the sublayer used for CMCE call-control signalling on the MCCH);
// the advanced link (AL-*, set up for packet data / SNDCP above all) segments
// a TL-SDU over several PDUs and is rebuilt in llc_advanced.go (#1531).

// llcPDUType is the 4-bit LLC PDU type (§21.2.1, Table 21.1). The basic link
// values (0..7) are handled here; 8..15 are the advanced link's, its
// supplementary PDUs and layer 2 signalling (llc_advanced.go).
type llcPDUType uint8

const (
	llcBLADATA    llcPDUType = 0x0 // BL-ADATA without FCS
	llcBLDATA     llcPDUType = 0x1 // BL-DATA without FCS
	llcBLUDATA    llcPDUType = 0x2 // BL-UDATA without FCS
	llcBLACK      llcPDUType = 0x3 // BL-ACK without FCS
	llcBLADATAFCS llcPDUType = 0x4 // BL-ADATA with FCS
	llcBLDATAFCS  llcPDUType = 0x5 // BL-DATA with FCS
	llcBLUDATAFCS llcPDUType = 0x6 // BL-UDATA with FCS
	llcBLACKFCS   llcPDUType = 0x7 // BL-ACK with FCS
)

// llcFCSBits is the width of the Frame Check Sequence carried by the "with FCS"
// basic-link PDUs (Tables 21.5/21.7/21.9/21.11), checked and stripped from the
// tail of the PDU before the TL-SDU is handed up.
const llcFCSBits = 32

// llcFCSPoly is the annex C generator polynomial (eq. C.1)
//
//	G(x) = 1 + x + x^2 + x^4 + x^5 + x^7 + x^8 + x^10 + x^11 + x^12 + x^16 + x^22 + x^23 + x^26 + x^32
//
// with the x^32 term implicit, highest power in the top bit.
const llcFCSPoly uint32 = 0x04C11DB7

// llcFCS computes the LLC Frame Check Sequence of EN 300 392-2 annex C over a
// one-bit-per-byte frame, first-transmitted bit first. The annex's procedure,
// step by step: (1) complement the first 32 bits of the frame, or all of them
// when the frame is shorter (the annex notes this differs from ISO/IEC 13239
// for short frames, so it is NOT a register preset); (2) the n bits are the
// coefficients of M(x) of degree n-1, the first bit the highest power;
// (3) R(x) = M(x)·x^32 mod G(x); (5) the FCS is R(x) complemented, sent
// highest coefficient first. The shift register below computes step 3 directly:
// each frame bit enters at the x^32 end.
func llcFCS(bits []byte) uint32 {
	var reg uint32
	for i, b := range bits {
		bit := uint32(b & 1)
		if i < 32 {
			bit ^= 1 // step 1
		}
		feedback := reg>>31 ^ bit
		reg <<= 1
		if feedback != 0 {
			reg ^= llcFCSPoly
		}
	}
	return ^reg // step 5
}

// llcFCSResult is the outcome of the basic-link FCS check.
type llcFCSResult uint8

const (
	llcFCSAbsent llcFCSResult = iota // PDU type carries no FCS (or was not basic link)
	llcFCSPass                       // FCS present and matches the TL-SDU
	llcFCSFail                       // FCS present and does not match: TL-SDU discarded
)

// ParseLLC strips the basic-link LLC header (and any trailing FCS) from a MAC
// TM-SDU and returns the TL-SDU (the MLE PDU) as a one-bit-per-byte slice, ready
// for ParseCMCE / PDUFromBits. It reports ok=false when the PDU is not a
// basic-link PDU (advanced link, supplementary, or layer-2 signalling: an
// advanced-link TL-SDU spans several PDUs, see ingestAdvancedLink), when the
// slice is too short to hold the header, or when a "with FCS" PDU fails its
// FCS (see parseLLC).
//
// Header widths (§21.2.2, Tables 21.4/21.6/21.8/21.10):
//
//	BL-ADATA: type(4) + N(R)(1) + N(S)(1)   = 6 bits
//	BL-DATA:  type(4) + N(S)(1)             = 5 bits
//	BL-ACK:   type(4) + N(R)(1)             = 5 bits
//	BL-UDATA: type(4)                       = 4 bits
//
// The "with FCS" variants carry the same header and an extra 32-bit FCS at the
// end of the PDU (after the TL-SDU), which is excluded from the returned slice.
func ParseLLC(bits []byte) (tlSDU []byte, ok bool) {
	tl, _, ok := parseLLC(bits)
	return tl, ok
}

// parseLLC is ParseLLC that also reports the FCS outcome, so the control
// channel can count rejected PDUs. A "with FCS" PDU is checked per §22.3.1.5:
// the FCS is calculated "over the TL-SDU" (not the LLC header) and, when the
// receiving LLC detects errors, it "shall not pass the erroneous TL-SDU to the
// service user". A failure therefore returns ok=false with llcFCSFail.
func parseLLC(bits []byte) (tlSDU []byte, fcs llcFCSResult, ok bool) {
	if len(bits) < 4 {
		return nil, llcFCSAbsent, false
	}
	r := &bitReader{bits: bits}
	t := llcPDUType(r.u(4))

	hasFCS := false
	switch t {
	case llcBLADATA:
		r.u(2) // N(R) + N(S)
	case llcBLDATA:
		r.u(1) // N(S)
	case llcBLACK:
		r.u(1) // N(R)
	case llcBLUDATA:
		// header is the 4-bit type only
	case llcBLADATAFCS:
		r.u(2)
		hasFCS = true
	case llcBLDATAFCS, llcBLACKFCS:
		r.u(1)
		hasFCS = true
	case llcBLUDATAFCS:
		hasFCS = true
	default:
		// Advanced-link / supplementary / L2-signalling PDU: no TL-SDU of its
		// own (ingestAdvancedLink rebuilds one from the segments).
		return nil, llcFCSAbsent, false
	}

	end := len(bits)
	if hasFCS {
		end -= llcFCSBits
	}
	if r.pos >= end {
		// Header consumed everything (or the FCS overlaps the header): no TL-SDU.
		// BL-ACK legitimately carries no TL-SDU; treat as an empty basic-link PDU.
		return nil, llcFCSAbsent, false
	}
	tl := bits[r.pos:end]
	if !hasFCS {
		return tl, llcFCSAbsent, true
	}
	fr := &bitReader{bits: bits, pos: end}
	if fr.u(llcFCSBits) != llcFCS(tl) {
		return nil, llcFCSFail, false
	}
	return tl, llcFCSPass, true
}
