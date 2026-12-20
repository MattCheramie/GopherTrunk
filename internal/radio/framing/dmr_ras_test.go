package framing

import (
	"math/rand"
	"testing"
)

// The values in these tests come from two transcriptions of dsd-fme's
// crypt-md5.c (ras_permute_order, apply_ras_permutation,
// ras_mac_calculator) made separately for issue #1567: this package, and a
// Python one written during the investigation. dsd-fme itself was not run.
// No Capacity Max capture is in the repository; the reporter's site is the
// on-air gate (#764/#771).

func TestDMRRASDefaultKey(t *testing.T) {
	if DMRRASDefaultKey != 0x6DF241BC4AE2EC {
		t.Fatalf("default key = %014X, want 6DF241BC4AE2EC (~0x920DBE43B51D13, 56 bits)", DMRRASDefaultKey)
	}
}

// The first two steps of the permutation walk, by hand: seed 0xBC4AE2EC is
// 3159024364; 3159024364 mod 104 = 28, so output bit 0 is input bit 28 and
// the walk continues from index 28 of the 103 left; 3159024364 mod 103 =
// 47, index 28+47 = 75 of the list without 28, which is input bit 76.
func TestDMRRASOrderStartsAsWorkedByHand(t *testing.T) {
	o := DefaultDMRRAS().order
	if o[0] != 28 || o[1] != 76 {
		t.Fatalf("order starts %d, %d; want 28, 76", o[0], o[1])
	}
}

func TestDMRRASOrderIsAPermutation(t *testing.T) {
	for _, seed := range []uint32{0, 1, 103, 104, 0xBC4AE2EC, 0xFFFFFFFF, 0x92604BD5} {
		o := dmrRASOrder(seed)
		var seen [dmrRASBits]bool
		for _, v := range o {
			if int(v) >= dmrRASBits || seen[v] {
				t.Fatalf("seed %08X: order is not a permutation: %v", seed, o)
			}
			seen[v] = true
		}
	}
}

// A FID 0x10 C_ALOHA (LB 1, PF 0, opcode 25) whose System Identity Code reads
// Tiny / net 1 / site 2 like the reporter's site.
var rasAlohaInfo = []byte{0x99, 0x10, 0x49, 0x01, 0x16, 0x00, 0x29, 0x00, 0x00, 0x00}

func TestDMRRASCSBKTrailer(t *testing.T) {
	r := DefaultDMRRAS()
	if got := r.CSBKCRC(rasAlohaInfo) ^ 0x5A5A; got != 0x4EC2 {
		t.Fatalf("RAS trailer = %04X, want 4EC2", got)
	}
	// The same block's standard trailer is something else, which is why a
	// decoder without RAS drops every block of the site.
	if std := CRCCCITTWithInit(rasAlohaInfo, 0) ^ 0x5A5A; std != 0x18EC {
		t.Fatalf("standard trailer = %04X, want 18EC", std)
	}
}

func TestDMRRASEmbeddedChecksum(t *testing.T) {
	lc := []byte{0x10, 0x10, 0x00, 0x00, 0x00, 0x64, 0x00, 0x04, 0xD2} // FLCO 0x10 FID 0x10, tg 100, src 1234
	if !DMRRASEmbeddedLC(lc) {
		t.Fatal("a FID 0x10 FLCO 0x10 LC is not recognised as RAS-form")
	}
	if got := DefaultDMRRAS().EmbeddedChecksum(lc); got != 17 {
		t.Fatalf("RAS checksum = %d, want 17 (standard 5, + key mod 32 = 12)", got)
	}
	for _, notRAS := range [][]byte{
		{0x00, 0x00, 0, 0, 0, 0x64, 0, 0x04, 0xD2}, // standard group voice
		{0x10, 0x00, 0, 0, 0, 0x64, 0, 0x04, 0xD2}, // FID 0
		{0x30, 0x10, 0, 0, 0, 0x64, 0, 0x04, 0xD2}, // both bits
		{0x90, 0x10, 0, 0, 0, 0x64, 0, 0x04, 0xD2}, // PF set
	} {
		if DMRRASEmbeddedLC(notRAS) {
			t.Errorf("%X read as RAS-form", notRAS[:2])
		}
	}
}

func TestDMRRASLCParityIsRSOverThePermutedBlock(t *testing.T) {
	r := DefaultDMRRAS()
	lc := []byte{0x10, 0x10, 0x00, 0x00, 0x00, 0x64, 0x00, 0x04, 0xD2}
	p := r.permuted(lc)
	// RS(16,13) with DMR's generator: the 16-octet word has the
	// generator's roots α^1..α^3, which VerifyRS12_9's syndrome check
	// tests for 12 octets; extend that check to 16 here.
	par := r.LCParity(lc)
	cw := append(append([]byte{}, p[:]...), par[:]...)
	for j := 1; j <= 3; j++ {
		var s byte
		for _, c := range cw {
			s = gfMul(s, rs129.exp[j]) ^ c
		}
		if s != 0 {
			t.Fatalf("syndrome %d = %02X: parity is not RS over the permuted block", j, s)
		}
	}
	full := append(append([]byte{}, lc...), par[0]^0x96, par[1]^0x96, par[2]^0x96)
	if !r.VerifyLC(full, RS129SeedVoiceLCHeader) {
		t.Fatal("VerifyLC rejects the block it built")
	}
	if VerifyRS12_9(full, RS129SeedVoiceLCHeader) {
		t.Fatal("the RAS parity also passes the standard RS(12,9) check")
	}
	full[4] ^= 0x01
	if r.VerifyLC(full, RS129SeedVoiceLCHeader) {
		t.Fatal("VerifyLC accepts a changed data octet")
	}
}

// A BPTC block with R(2) set decodes and says so; one without does not.
func TestBPTCReservedBitsRoundTrip(t *testing.T) {
	rng := rand.New(rand.NewSource(1567))
	info := make([]byte, 96)
	for i := range info {
		info[i] = byte(rng.Intn(2))
	}
	ch := EncodeBPTC196_96Reserved(info, BPTCReserved{R2: 1})
	got, res, n := DecodeBPTC196_96Reserved(ch)
	if n != 0 || !res.RAS() {
		t.Fatalf("corrections %d reserved %+v: want a clean RAS-flagged block", n, res)
	}
	for i := range info {
		if got[i] != info[i] {
			t.Fatalf("info bit %d differs", i)
		}
	}
	if _, res, _ := DecodeBPTC196_96Reserved(EncodeBPTC196_96(info)); res.RAS() {
		t.Fatal("a block with the reserved bits clear reads as RAS")
	}
	// R(2) corrected INTO 1 is not a RAS block (dsd-fme's rule).
	deInter := InterleaveBPTC(ch)
	deInter[1] ^= 1
	if _, res, n := DecodeBPTC196_96Reserved(DeinterleaveBPTC(deInter)); n != 1 || res.R2 != 1 || res.RAS() {
		t.Fatalf("corrected R(2): corrections %d reserved %+v, want R2 1 but not RAS", n, res)
	}
}

func TestEmbeddedLCAcceptsTheRASChecksum(t *testing.T) {
	lcOct := []byte{0x10, 0x10, 0x00, 0x00, 0x00, 0x64, 0x00, 0x04, 0xD2}
	bits := make([]byte, EmbLCBits)
	for i := range bits {
		bits[i] = lcOct[i/8] >> (7 - uint(i%8)) & 1
	}
	if _, n := DecodeEmbeddedLC(EncodeEmbeddedLCRAS(bits, DefaultDMRRAS())); n != 0 {
		t.Fatalf("RAS embedded LC: corrections %d, want 0", n)
	}
	// A standard-form LC with the RAS checksum stays rejected.
	std := append([]byte{}, bits...)
	std[3] = 0 // FLCO 0x10 → 0x00
	if _, n := DecodeEmbeddedLC(EncodeEmbeddedLCRAS(std, DefaultDMRRAS())); n >= 0 {
		t.Fatal("a standard-form LC passed on the RAS checksum")
	}
}
