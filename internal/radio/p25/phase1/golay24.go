package phase1

import "math/bits"

// P25 (24,12,8) extended Golay code, TIA-102.BAAA-B 4.7 Table 3.
//
// The code is systematic: a codeword is the 12 data bits followed by 12
// parity bits. golay24Parity[i] is the parity word of Table 3 row i+1,
// which belongs to data bit 11-i (row 1 is data word 4000 octal, the
// most significant data bit). Dropping the last parity bit gives the
// (23,12,7) code the IMBE voice frames use.
//
// framing.GolayEncode24_12 is a different (24,12) code: 4094 of its 4096
// codewords differ from Table 3's. It must not be used for P25.
var golay24Parity = [12]uint16{
	06165, 03073, 07550, 03664, 01732, 06631,
	03315, 01547, 06706, 05227, 04476, 04353,
}

// golay24Uncorrectable marks a syndrome no pattern of up to three bit
// errors produces.
const golay24Uncorrectable = ^uint32(0)

// golay24Errors maps a 12-bit syndrome to the error pattern of weight
// three or less that produces it. With minimum distance 8, every such
// pattern has its own syndrome.
var golay24Errors = buildGolay24Errors()

func golay24ParityOf(data uint16) uint16 {
	var p uint16
	for i := 0; i < 12; i++ {
		if data&(1<<uint(11-i)) != 0 {
			p ^= golay24Parity[i]
		}
	}
	return p
}

func golay24Syndrome(cw uint32) uint16 {
	return golay24ParityOf(uint16(cw>>12)&0xFFF) ^ uint16(cw&0xFFF)
}

func buildGolay24Errors() *[4096]uint32 {
	var t [4096]uint32
	for i := range t {
		t[i] = golay24Uncorrectable
	}
	t[0] = 0
	for a := 0; a < 24; a++ {
		for b := a; b < 24; b++ {
			for c := b; c < 24; c++ {
				e := uint32(1)<<uint(a) | uint32(1)<<uint(b) | uint32(1)<<uint(c)
				t[golay24Syndrome(e)] = e
			}
		}
	}
	return &t
}

// golay24Encode returns the 24-bit codeword for 12 data bits: data in
// bits 23..12, parity in bits 11..0.
func golay24Encode(data uint16) uint32 {
	data &= 0xFFF
	return uint32(data)<<12 | uint32(golay24ParityOf(data))
}

// golay24Decode corrects up to three bit errors in a 24-bit codeword. It
// returns the 12 data bits and the number of bits corrected, or -1 when
// the word is more than three bits from every codeword (the data bits
// are then returned as received).
func golay24Decode(cw uint32) (uint16, int) {
	cw &= 0xFFFFFF
	e := golay24Errors[golay24Syndrome(cw)]
	if e == golay24Uncorrectable {
		return uint16(cw >> 12), -1
	}
	return uint16((cw^e)>>12) & 0xFFF, bits.OnesCount32(e)
}
