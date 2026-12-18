package phase1

import (
	"errors"

	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
)

// P25 Terminator-with-Link-Control (TDULC, DUID 0xF) link-control
// extraction.
//
// A TDULC carries the same 72-bit Link Control word as an LDU1, behind
// a different FEC (TIA-102.BAAA-B 4.5.1): the 72-bit LCW is an outer
// RS(24,12,13) codeword of 24 six-bit symbols (144 bits); the symbols
// are taken in pairs and each pair is encoded with the (24,12,8)
// extended Golay code of BAAA-B 4.7 Table 3 (golay24.go), 288 bits.
// The region sits immediately after FS+NID in the status-stripped
// payload, and the 12 codewords follow one another with no interleave.
//
// #376: SDRTrunk ground truth on Victorian MMR shows Motorola talker
// aliases (LCO 0x15 header / 0x17 data) ride primarily in the TDULC,
// not LDU1, and the voice chain returned at the terminator before
// parsing it. ExtractTDULCLinkControl closes that gap; the recovered
// 9 LC octets feed the existing carriage-independent
// MotorolaTalkerAliasBuf unchanged.
//
// Verified on real air (#1438): on the two captures attached to that
// issue, GopherTrunk's C4FM receiver hands the sink 864 TDULCs and 863
// decode (all 569 of one capture with zero corrections). Until then this
// file used framing.GolayDecode24_12, a different (24,12) code, and
// decoded none.

const (
	// tdulcLCOffsetBits is the bit offset of the TDULC link-control
	// region inside the status-stripped LDU payload: right after the
	// Frame Sync and NID.
	tdulcLCOffsetBits = LDUFrameSyncBits + LDUNIDBits // 112

	// tdulcGolayCodewords is the number of (24,12,8) Golay inner
	// codewords protecting the TDULC LCW.
	tdulcGolayCodewords = 12

	// tdulcGolayBits is the inner codeword width.
	tdulcGolayBits = 24

	// tdulcLCRegionBits is the total inner-coded LC region width:
	// 12 × 24 = 288 bits.
	tdulcLCRegionBits = tdulcGolayCodewords * tdulcGolayBits
)

// ErrTDULCUncorrectable is returned when the outer RS(24,12,13) layer
// cannot recover the TDULC link-control word.
var ErrTDULCUncorrectable = errors.New("p25/phase1: TDULC Link Control RS-uncorrectable")

// ErrTDULCLength is returned when the LDU buffer is not the expected
// on-air length.
var ErrTDULCLength = errors.New("p25/phase1: TDULC frame wrong length")

// ExtractTDULCLinkControl recovers the 9 link-control octets from a
// TDULC (DUID 0xF) frame buffer. It returns the LC opcode (octet 0),
// the full 9 content octets, the corrected-error count, and
// ErrTDULCUncorrectable when the outer RS layer cannot recover the
// word. The caller is responsible for having confirmed the DUID via
// LDUDuid before calling.
func ExtractTDULCLinkControl(ldu []byte) (lcf uint8, content [lcContentOctets]byte, errs int, err error) {
	if len(ldu) != LDUTotalBits {
		return 0, content, 0, ErrTDULCLength
	}
	payload, perr := StripStatusSymbols(ldu)
	if perr != nil {
		return 0, content, 0, perr
	}
	if tdulcLCOffsetBits+tdulcLCRegionBits > len(payload) {
		return 0, content, 0, ErrTDULCLength
	}
	region := payload[tdulcLCOffsetBits : tdulcLCOffsetBits+tdulcLCRegionBits]

	// Inner Golay layer: 12 codewords → 24 RS symbols (6 bits each).
	var sym [lcesSymbolCount]byte
	totalErrs := 0
	for i := 0; i < tdulcGolayCodewords; i++ {
		cwBits := region[i*tdulcGolayBits : (i+1)*tdulcGolayBits]
		var cw uint32
		for _, b := range cwBits {
			cw = cw<<1 | uint32(b&1)
		}
		data, ge := golay24Decode(cw)
		if ge < 0 {
			// Beyond the Golay correction radius; count as a heavy
			// error and let the outer RS try to recover the symbol.
			totalErrs += 4
		} else {
			totalErrs += ge
		}
		// 12 data bits → two 6-bit RS symbols, high symbol first.
		sym[i*2] = byte((data >> 6) & 0x3F)
		sym[i*2+1] = byte(data & 0x3F)
	}

	// Outer RS(24,12,13) layer → 12 information symbols = 72 bits.
	info, rsErrs, rerr := framing.DecodeRS24_12(sym[:])
	if rerr != nil {
		return 0, content, totalErrs, ErrTDULCUncorrectable
	}
	totalErrs += rsErrs

	oct := bitsToOctets(rsSymbolsToBits(info[:]))
	copy(content[:], oct)
	return content[0], content, totalErrs, nil
}

// encodeTDULCLCRegion is the inverse of the inner+outer decode: it
// builds the 288-bit Golay-coded LC region for a 9-octet LC content
// word, computing the RS(24,12,13) parity so the region round-trips
// through ExtractTDULCLinkControl. Used to synthesise TDULC test
// frames (mirrors AssembleLinkControl for the LDU1 path).
func encodeTDULCLCRegion(content [lcContentOctets]byte) []byte {
	// Content bits → 12 RS info symbols → 24-symbol RS codeword.
	bits := octetsToBits(content[:])
	var info [12]byte
	for i := 0; i < 12; i++ {
		for j := 0; j < 6; j++ {
			info[i] = info[i]<<1 | (bits[i*6+j] & 1)
		}
	}
	cw := framing.EncodeRS24_12(info)

	// 24 RS symbols → 12 Golay codewords (two symbols each) → 288 bits.
	out := make([]byte, tdulcLCRegionBits)
	for i := 0; i < tdulcGolayCodewords; i++ {
		data := uint16(cw[i*2])<<6 | uint16(cw[i*2+1]&0x3F)
		enc := golay24Encode(data)
		for b := 0; b < tdulcGolayBits; b++ {
			out[i*tdulcGolayBits+b] = byte((enc >> uint(tdulcGolayBits-1-b)) & 1)
		}
	}
	return out
}
