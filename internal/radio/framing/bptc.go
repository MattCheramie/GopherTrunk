// BPTC(196,96) — Block Product Turbo Code used by DMR (ETSI TS 102 361-1
// Annex B) to protect 96-bit information blocks (e.g. CSBKs, voice-header
// LCs) over a 196-bit channel codeword.
//
// On-air → matrix (decode):
//
//   - Deinterleave: deInter[a] = channel[(a*181) mod 196], a = 0..195
//     (ETSI §B.2.1). deInter[0] is the reserved R bit.
//   - The remaining 195 cells form a 13-row × 15-col product-code matrix,
//     cell (r,c) = deInter[r*15 + c + 1].
//   - Each of the 15 columns is a Hamming(13,9,3) codeword over rows 0..12
//     (data rows 0..8, parity rows 9..12).
//   - Each of the 9 data rows is a Hamming(15,11,3) codeword over cols 0..14
//     (data cols 0..10, parity cols 11..14).
//   - The 96 info bits are read from row 0 cols 3..10 (8 bits) then rows
//     1..8 cols 0..10 (11 bits each). Row 0 cols 0..2 are reserved zero.
//
// This matches the de-facto on-air implementation (MMDVM CBPTC19696, OP25,
// DSD) verified against ETSI TS 102 361-1 Annex B; see bptc_test.go for the
// canonical-layout golden vector that pins the bit positions and Hamming
// conventions independently of this file's encoder.

package framing

const bptcN = 196

// InterleaveBPTC applies the BPTC(196,96) interleaver: out[i] =
// in[(i*181) mod 196]. This is the on-air → deinterleaved mapping used by
// the decoder (deInter[a] = channel[(a*181) mod 196]).
func InterleaveBPTC(in []byte) []byte {
	if len(in) != bptcN {
		panic("framing: InterleaveBPTC requires 196 bits")
	}
	out := make([]byte, bptcN)
	for i := 0; i < bptcN; i++ {
		out[i] = in[(i*181)%bptcN]
	}
	return out
}

// DeinterleaveBPTC reverses InterleaveBPTC: out[(i*181) mod 196] = in[i].
// This is the deinterleaved → on-air mapping used by the encoder.
func DeinterleaveBPTC(in []byte) []byte {
	if len(in) != bptcN {
		panic("framing: DeinterleaveBPTC requires 196 bits")
	}
	out := make([]byte, bptcN)
	for i := 0; i < bptcN; i++ {
		out[(i*181)%bptcN] = in[i]
	}
	return out
}

// EncodeBPTC196_96 takes 96 information bits (each entry 0/1) and returns
// the 196 channel bits post-interleave.
func EncodeBPTC196_96(info []byte) []byte {
	return EncodeBPTC196_96Reserved(info, BPTCReserved{})
}

// EncodeBPTC196_96Reserved is EncodeBPTC196_96 with the reserved bits R(2),
// R(1), R(0) set from res (ReceivedR2 is ignored). It exists for synthetic
// fixtures of Capacity Max RAS blocks, which set R(2).
func EncodeBPTC196_96Reserved(info []byte, res BPTCReserved) []byte {
	if len(info) != 96 {
		panic("framing: EncodeBPTC196_96 requires 96 info bits")
	}
	var m [13][15]byte
	m[0][0], m[0][1], m[0][2] = res.R2&1, res.R1&1, res.R0&1
	// Place the 96 info bits: row 0 cols 3..10 (8 bits), then rows 1..8
	// cols 0..10 (11 bits each). Row 0 cols 0..2 are the reserved bits.
	idx := 0
	for c := 3; c <= 10; c++ {
		m[0][c] = info[idx] & 1
		idx++
	}
	for r := 1; r <= 8; r++ {
		for c := 0; c <= 10; c++ {
			m[r][c] = info[idx] & 1
			idx++
		}
	}
	// Row parity: Hamming(15,11,3) over cols 0..10 of rows 0..8.
	for r := 0; r < 9; r++ {
		var d uint16
		for c := 0; c < 11; c++ {
			d |= uint16(m[r][c]) << uint(c)
		}
		cw := HammingEncode15_11(d)
		// cw bit 0..3 = parity bits → matrix columns 11..14.
		m[r][11] = byte(cw & 1)
		m[r][12] = byte((cw >> 1) & 1)
		m[r][13] = byte((cw >> 2) & 1)
		m[r][14] = byte((cw >> 3) & 1)
	}
	// Column parity: Hamming(13,9,3) over rows 0..8 of each column.
	for c := 0; c < 15; c++ {
		var d uint16
		for r := 0; r < 9; r++ {
			d |= uint16(m[r][c]) << uint(r)
		}
		cw := HammingEncode13_9(d)
		// cw bit 0..3 = parity bits → matrix rows 9..12.
		m[9][c] = byte(cw & 1)
		m[10][c] = byte((cw >> 1) & 1)
		m[11][c] = byte((cw >> 2) & 1)
		m[12][c] = byte((cw >> 3) & 1)
	}
	// Flatten to the deinterleaved stream (R bit at index 0, cell (r,c) at
	// index r*15+c+1) and interleave onto the channel.
	deInter := make([]byte, bptcN)
	for r := 0; r < 13; r++ {
		for c := 0; c < 15; c++ {
			deInter[r*15+c+1] = m[r][c]
		}
	}
	return DeinterleaveBPTC(deInter)
}

// bptcMaxCorrections caps how many bit errors DecodeBPTC196_96 may claim to
// have fixed. The code's minimum distance is 9, so any word within 4 bits of
// a codeword decodes to it; past that the passes can walk noise to some
// codeword. Of 2 million uniformly random words, none ended within 16 bits
// of the codeword the passes reached, 3 within 18 and 59 within 20. At 5 %
// bit errors a cap of 14 keeps 99 % of the right decodes an unlimited cap
// keeps and drops a third of the wrong ones.
const bptcMaxCorrections = 14

// DecodeBPTC196_96 reverses the channel encoding: 196 channel bits →
// 96 information bits. Returns (info, corrections), corrections -1 when the
// block is rejected.
//
// Up to five passes run a Hamming(13,9) decode down every column and a
// Hamming(15,11) decode along every data row. The block is accepted when,
// after the passes:
//
//   - every data row (rows 0..8) is a Hamming(15,11) codeword (the row
//     pass runs last, so this always holds; it is checked all the same);
//   - at most one column is not a Hamming(13,9) codeword; and
//   - the codeword of the decoded data cells (rows 0..8 as decoded, column
//     parity rebuilt) is within bptcMaxCorrections bits of the received
//     block.
//
// corrections is that distance: the number of the 195 product-code bits
// that differ between the received block and the accepted codeword, i.e.
// the bit errors the decoder claims to have fixed. The reserved R(3) bit
// (on-air bit 0) is outside the product code and not counted. 0 means the
// block arrived as a codeword. The three reserved cells R(2)..R(0) are
// taken as decoded, not assumed zero, so a transmitter that sets them is
// not penalized.
//
// Why one dirty column is allowed: a pass that changes nothing ends the
// loop with every row and column clean, so a dirty column at exit means
// the fifth pass's row decodes still changed bits in it. The accepted
// codeword is rebuilt from the data cells, so that column's stale parity
// cells count toward the distance like any other error, and the cap
// decides. Two or more dirty columns mean the passes had not settled,
// which is what noise looks like: of uniformly random words 0.08 % end
// with no dirty column and 0.9 % with at most one. Requiring none cost
// 2.5 % of the right decodes at 1 % bit errors; dropping the column rule
// and keeping only the cap doubled the wrong decodes.
//
// Measured on 100,000 blocks per random bit error rate (right / wrong;
// wrong = accepted but not the info sent) and on uniformly random words:
//
//	            1 %         2 %         3 %          5 %         random accepted
//	old rule    98283/58    92912/914   83384/3864   54200/16814 9.6 %
//	this rule   99882/20    98280/305   92478/1368   64724/4285  0 of 2,000,000
//
// The old rule rejected a block if any single row or column decode failed
// in any pass, even when a later pass repaired it (two errors in one
// column: 180 of the 1170 such patterns on one codeword), and never checked
// that the result was a codeword.
func DecodeBPTC196_96(channel []byte) ([]byte, int) {
	info, _, n := DecodeBPTC196_96Reserved(channel)
	return info, n
}

// BPTCReserved holds a BPTC(196,96) block's three reserved bits: R(2), R(1)
// and R(0) sit in row 0, columns 0, 1 and 2 of the matrix, ahead of the 96
// information bits, and are covered by the row and column codes.
type BPTCReserved struct {
	R0, R1, R2 byte // after correction
	ReceivedR2 byte // R(2) as it was received, before correction
}

// RAS reports whether the reserved bits carry Motorola's Restricted Access
// to System flag (dmr_ras.go): R(2) = 1 and R(1) = R(0) = 0, with R(2)
// already 1 as received. dsd-fme (src/bptc.c) applies the same test, so a
// block that only becomes RAS-flagged through a correction is not one.
func (r BPTCReserved) RAS() bool {
	return r.R2 == 1 && r.R1 == 0 && r.R0 == 0 && r.ReceivedR2 == 1
}

// DecodeBPTC196_96Reserved is DecodeBPTC196_96 that also returns the
// block's reserved bits. They are meaningful only when the block decoded
// (corrections >= 0).
func DecodeBPTC196_96Reserved(channel []byte) ([]byte, BPTCReserved, int) {
	if len(channel) != bptcN {
		panic("framing: DecodeBPTC196_96 requires 196 bits")
	}
	// Deinterleave: deInter[a] = channel[(a*181) mod 196]. deInter[0] is
	// the reserved R bit; cell (r,c) sits at deInter[r*15+c+1].
	deInter := InterleaveBPTC(channel)
	res := BPTCReserved{ReceivedR2: deInter[1] & 1}
	var m [13][15]byte
	for r := 0; r < 13; r++ {
		for c := 0; c < 15; c++ {
			m[r][c] = deInter[r*15+c+1] & 1
		}
	}

	for pass := 0; pass < 5; pass++ {
		anyChanged := false
		// Column pass: Hamming(13,9) over rows 0..12 of each column.
		for c := 0; c < 15; c++ {
			var cw uint16
			for r := 0; r < 9; r++ {
				cw |= uint16(m[r][c]) << uint(r+4) // info → cw bits 4..12
			}
			cw |= uint16(m[9][c]) // parity bits → cw bits 0..3
			cw |= uint16(m[10][c]) << 1
			cw |= uint16(m[11][c]) << 2
			cw |= uint16(m[12][c]) << 3
			data, errs := HammingDecode13_9(cw)
			if errs == 1 {
				anyChanged = true
			}
			cw2 := HammingEncode13_9(data)
			for r := 0; r < 9; r++ {
				m[r][c] = byte((data >> uint(r)) & 1)
			}
			m[9][c] = byte(cw2 & 1)
			m[10][c] = byte((cw2 >> 1) & 1)
			m[11][c] = byte((cw2 >> 2) & 1)
			m[12][c] = byte((cw2 >> 3) & 1)
		}
		// Row pass: Hamming(15,11) over the 15 cells of rows 0..8.
		for r := 0; r < 9; r++ {
			var cw uint16
			for c := 0; c < 11; c++ {
				cw |= uint16(m[r][c]) << uint(c+4) // info → cw bits 4..14
			}
			cw |= uint16(m[r][11]) // parity bits → cw bits 0..3
			cw |= uint16(m[r][12]) << 1
			cw |= uint16(m[r][13]) << 2
			cw |= uint16(m[r][14]) << 3
			data, errs := HammingDecode15_11(cw)
			if errs == 1 {
				anyChanged = true
			}
			cw2 := HammingEncode15_11(data)
			for c := 0; c < 11; c++ {
				m[r][c] = byte((data >> uint(c)) & 1)
			}
			m[r][11] = byte(cw2 & 1)
			m[r][12] = byte((cw2 >> 1) & 1)
			m[r][13] = byte((cw2 >> 2) & 1)
			m[r][14] = byte((cw2 >> 3) & 1)
		}
		if !anyChanged {
			break
		}
	}

	// Accept check: rows 0..8 must be codewords, at most one column may
	// not be, and the codeword must be near the received block.
	for r := 0; r < 9; r++ {
		var cw uint16
		for c := 0; c < 11; c++ {
			cw |= uint16(m[r][c]) << uint(c+4)
		}
		cw |= uint16(m[r][11]) | uint16(m[r][12])<<1 | uint16(m[r][13])<<2 | uint16(m[r][14])<<3
		if HammingEncode15_11(cw>>4) != cw {
			return extractBPTCInfo(&m), BPTCReserved{}, -1
		}
	}
	dirty := 0
	for c := 0; c < 15; c++ {
		var cw uint16
		for r := 0; r < 9; r++ {
			cw |= uint16(m[r][c]) << uint(r+4)
		}
		cw |= uint16(m[9][c]) | uint16(m[10][c])<<1 | uint16(m[11][c])<<2 | uint16(m[12][c])<<3
		if HammingEncode13_9(cw>>4) != cw {
			dirty++
		}
	}
	info := extractBPTCInfo(&m)
	if dirty > 1 {
		return info, BPTCReserved{}, -1
	}
	// Distance from the received block to the codeword of the decoded data
	// cells: the rows are codewords already, so rebuilding the column
	// parity (rows 9..12) completes it.
	corrections := 0
	for c := 0; c < 15; c++ {
		var d uint16
		for r := 0; r < 9; r++ {
			d |= uint16(m[r][c]) << uint(r)
		}
		cw := HammingEncode13_9(d)
		for k := 0; k < 4; k++ {
			m[9+k][c] = byte(cw>>uint(k)) & 1
		}
		for r := 0; r < 13; r++ {
			corrections += int(m[r][c] ^ deInter[r*15+c+1]&1)
		}
	}
	if corrections > bptcMaxCorrections {
		return info, BPTCReserved{}, -1
	}
	res.R2, res.R1, res.R0 = m[0][0], m[0][1], m[0][2]
	return info, res, corrections
}

// extractBPTCInfo reads the 96 info bits: row 0 cols 3..10, then rows 1..8
// cols 0..10.
func extractBPTCInfo(m *[13][15]byte) []byte {
	info := make([]byte, 96)
	idx := 0
	for c := 3; c <= 10; c++ {
		info[idx] = m[0][c]
		idx++
	}
	for r := 1; r <= 8; r++ {
		for c := 0; c <= 10; c++ {
			info[idx] = m[r][c]
			idx++
		}
	}
	return info
}
