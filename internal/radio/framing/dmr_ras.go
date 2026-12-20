package framing

// Motorola Capacity Max "Restricted Access to System" (RAS), issue #1567.
//
// A RAS site authenticates its signalling: every CSBK trailer, the RS
// parity of a Voice LC Header / Terminator with LC, and the 5-bit
// checksum of an embedded LC is replaced by a value computed with a
// 56-bit site key. Nothing is enciphered: the fields read as usual, only
// their check differs, so a decoder that does not know the scheme throws
// every block away (CSBK CRC mismatch, "voice header RS(12,9) parity
// mismatch") while the radios work. The construction is dsd-fme's
// (src/crypt-md5.c ras_permute_order / apply_ras_permutation /
// ras_mac_calculator, src/dmr_dburst.c, src/bptc.c), read, not ported:
//
//   - The 13-byte MAC input is the block's data (10 octets of a CSBK, 9 of
//     a full LC) followed by the key's top bytes (key >> 48, >> 40, …) up
//     to 13 octets.
//   - Its 104 bits are permuted by an order drawn from the key's low 32
//     bits (seed mod count, walking a shrinking list); bit 0 is the MSB of
//     byte 0 on both sides.
//   - A CSBK carries CRC-CCITT of the permuted bytes, stored with the CSBK
//     mask like a standard trailer. A full LC carries RS(16,13) parity of
//     the permuted bytes (DMR's RS(12,9) generator over 13 bytes), stored
//     with the usual header / terminator mask. An embedded LC carries
//     (standard checksum + key mod 32) mod 31.
//   - A block that carries a MAC sets the BPTC reserved bits to R(2) = 1,
//     R(1) = R(0) = 0 (BPTCReserved.RAS); an embedded LC has no reserved
//     bits and is recognised by its FID 0x10 and FLCO pattern.
//
// Capacity Max ships with a default key, and dsd-fme tries it on a FID
// 0x10 C_ALOHA: the reporter's dsd-fme printed "Capacity Max {RAS Okay}",
// which it prints only when that key checks out. A site programmed with its
// own key derives it from a password (MD5); that path is not built here.

// DMRRASDefaultKey is the Capacity Max default RAS key, the 56-bit
// complement of 0x920DBE43B51D13 (dsd-fme capmax_ras_check).
const DMRRASDefaultKey uint64 = ^uint64(0x920DBE43B51D13) & 0xFFFFFFFFFFFFFF

const dmrRASBits = 104 // 13 octets

// DMRRAS checks the RAS message authentication of one site key.
type DMRRAS struct {
	key   uint64
	order [dmrRASBits]uint8
}

var defaultDMRRAS = NewDMRRAS(DMRRASDefaultKey)

// DefaultDMRRAS returns the checker for DMRRASDefaultKey. It is shared and
// read-only.
func DefaultDMRRAS() *DMRRAS { return defaultDMRRAS }

// NewDMRRAS builds the checker for a 56-bit effective key.
func NewDMRRAS(key uint64) *DMRRAS {
	r := &DMRRAS{key: key & 0xFFFFFFFFFFFFFF}
	r.order = dmrRASOrder(uint32(r.key))
	return r
}

// Key returns the 56-bit effective key.
func (r *DMRRAS) Key() uint64 { return r.key }

// dmrRASOrder is the bit permutation: order[i] is the input bit that lands
// at output bit i.
func dmrRASOrder(seed uint32) [dmrRASBits]uint8 {
	var remaining [dmrRASBits]uint8
	for i := range remaining {
		remaining[i] = uint8(i)
	}
	var order [dmrRASBits]uint8
	count := dmrRASBits
	pos := 0
	for i := 0; i < dmrRASBits; i++ {
		idx := int(seed % uint32(count))
		actual := (pos + idx) % count
		order[i] = remaining[actual]
		copy(remaining[actual:count-1], remaining[actual+1:count])
		count--
		if count > 0 {
			pos = actual % count
		}
	}
	return order
}

// permuted builds the 13-byte MAC input from data (at most 13 octets) and
// the key, and returns it permuted.
func (r *DMRRAS) permuted(data []byte) [13]byte {
	var in [13]byte
	n := copy(in[:], data)
	shift := 48
	for i := n; i < 13; i++ {
		in[i] = byte(r.key >> uint(shift))
		shift -= 8
	}
	var out [13]byte
	for i, src := range r.order {
		if in[src/8]>>(7-src%8)&1 != 0 {
			out[i/8] |= 1 << (7 - uint(i%8))
		}
	}
	return out
}

// CSBKCRC is the RAS counterpart of CRCCCITTWithInit(info[:10], 0): the
// CRC a RAS site sends in place of a CSBK's own, before the CSBK mask.
func (r *DMRRAS) CSBKCRC(data []byte) uint16 {
	p := r.permuted(data[:10])
	return CRCCCITTWithInit(p[:], 0)
}

// LCParity is the RAS counterpart of EncodeRS12_9's parity octets: what a
// RAS site sends in octets 9..11 of a full LC, before the header /
// terminator mask.
func (r *DMRRAS) LCParity(lc []byte) [3]byte {
	p := r.permuted(lc[:9])
	return rs129Parity(p[:])
}

// VerifyLC reports whether a 12-octet full LC (9 data octets + parity
// XOR'd with seed, as VerifyRS12_9 takes it) carries this key's MAC.
func (r *DMRRAS) VerifyLC(cw []byte, seed [3]byte) bool {
	if len(cw) != 12 {
		return false
	}
	want := r.LCParity(cw[:9])
	for i := 0; i < 3; i++ {
		if cw[9+i]^seed[i] != want[i] {
			return false
		}
	}
	return true
}

// EmbeddedChecksum is the 5-bit checksum a RAS site sends with an embedded
// LC (9 octets).
func (r *DMRRAS) EmbeddedChecksum(lc []byte) byte {
	total := 0
	for _, b := range lc[:9] {
		total += int(b)
	}
	return byte((total%31 + int(r.key&0x1F)) % 31)
}

// DMRRASEmbeddedLC reports whether an embedded LC (9 octets) has the form
// that carries a RAS checksum: PF and the reserved bit clear, FID 0x10, and
// exactly one of the FLCO's 0x10 / 0x20 bits set (dsd-fme's 0x1010 / 0x2010
// test on the first 16 bits masked with 0x30FF).
func DMRRASEmbeddedLC(lc []byte) bool {
	if len(lc) < 2 || lc[0]&0xC0 != 0 {
		return false
	}
	v := (uint16(lc[0])<<8 | uint16(lc[1])) & 0x30FF
	return v == 0x1010 || v == 0x2010
}

// VerifyDMRFullLC checks the parity of a 12-octet full LC (Voice LC Header
// or Terminator with LC; seed is the block's mask): the standard RS(12,9),
// or, on a block whose BPTC reserved bits carry the RAS flag, the Capacity
// Max default-key MAC. ras reports that the MAC is what checked.
func VerifyDMRFullLC(cw []byte, seed [3]byte, res BPTCReserved) (ok, ras bool) {
	if VerifyRS12_9(cw, seed) {
		return true, false
	}
	if res.RAS() && DefaultDMRRAS().VerifyLC(cw, seed) {
		return true, true
	}
	return false, false
}
