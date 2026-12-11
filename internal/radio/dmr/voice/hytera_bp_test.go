package voice

import "testing"

// dsdfmeHyteraBPReferenceKeystream reproduces DSD-FME's Hytera Basic Privacy
// keystream VERBATIM for the 40-bit (K2=K3=K4=0) case — the full T_Key[256] /
// pN[882] construction from src/dsd_mbe.c — so the production code's simplified
// bit(39 − pos%40) formula is pinned against the reference algorithm, not
// merely against itself (the #764/#771 self-consistency trap). This is a
// DIFFERENT computation than hyteraBPKeystreamBit; agreement is the pin.
func dsdfmeHyteraBPReferenceKeystream(k1 uint64, nbits int) []byte {
	k1 = (k1 & 0xFF_FFFF_FFFF) << 24 // mask to 40 bits, then the K2==0 shift
	var tKey [256]byte
	for i := 0; i < 64; i++ {
		tKey[i] = byte((k1 >> uint(63-i)) & 1) // bit (63-i) of k1, MSB first
		// K2, K3, K4 are zero for Basic Privacy → tKey[64..255] stay 0.
	}
	const length = 39 // DSD-FME `len` for a 40-bit key; cycle period is len+1 = 40
	out := make([]byte, nbits)
	pos := 0
	for i := 0; i < nbits; i++ {
		out[i] = tKey[pos]
		pos++
		if pos > length {
			pos = 0
		}
	}
	return out
}

func TestHyteraBPKey(t *testing.T) {
	cases := []struct {
		in   []byte
		want uint64
	}{
		{[]byte{0x12, 0x34, 0x56, 0x78, 0x9A}, 0x12_3456_789A},
		{[]byte{0xFF, 0xFF, 0xFF, 0xFF, 0xFF}, 0xFF_FFFF_FFFF},
		{[]byte{0x00, 0x00, 0x00, 0x00, 0x01}, 0x1},
		{[]byte{0xAB, 0xCD}, 0xABCD}, // short key occupies the low bits
	}
	for _, c := range cases {
		got, err := HyteraBPKey(c.in)
		if err != nil {
			t.Errorf("HyteraBPKey(%x): %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("HyteraBPKey(%x) = %#x, want %#x", c.in, got, c.want)
		}
	}
	if _, err := HyteraBPKey(nil); err == nil {
		t.Error("empty key: expected an error")
	}
	if _, err := HyteraBPKey([]byte{1, 2, 3, 4, 5, 6}); err == nil {
		t.Error("6-byte key: expected an error (Basic Privacy is 40-bit)")
	}
}

// TestHyteraBPKeystreamBitLiteral pins hand-traced keystream bits so a
// bit-order (MSB vs LSB) or period error is caught independently of the
// descramble loop.
func TestHyteraBPKeystreamBitLiteral(t *testing.T) {
	// Key with only bit 39 (the MSB of the 40-bit key) set: keystream is a 1
	// at positions 0, 40, 80, … and 0 everywhere else.
	k := uint64(1) << 39
	for _, pos := range []int{0, 40, 80, 400} {
		if hyteraBPKeystreamBit(k, pos) != 1 {
			t.Errorf("MSB key: bit %d = 0, want 1", pos)
		}
	}
	for _, pos := range []int{1, 39, 41, 79} {
		if hyteraBPKeystreamBit(k, pos) != 0 {
			t.Errorf("MSB key: bit %d = 1, want 0", pos)
		}
	}
	// Key with only bit 0 (LSB) set: keystream is a 1 at positions 39, 79, …
	k = 1
	for _, pos := range []int{39, 79, 119} {
		if hyteraBPKeystreamBit(k, pos) != 1 {
			t.Errorf("LSB key: bit %d = 0, want 1", pos)
		}
	}
	for _, pos := range []int{0, 38, 40} {
		if hyteraBPKeystreamBit(k, pos) != 0 {
			t.Errorf("LSB key: bit %d = 1, want 0", pos)
		}
	}
}

// TestHyteraBPKeystreamMatchesReference pins the production formula against the
// verbatim DSD-FME T_Key/pN construction over a full superframe span.
func TestHyteraBPKeystreamMatchesReference(t *testing.T) {
	keys := []uint64{
		0x12_3456_789A,
		0xFF_FFFF_FFFF,
		0x00_0000_00FF,
		0xA5_A5A5_A5A5,
		0x1,
	}
	const span = FramesPerSuperframe * ambeInfoBits // 882
	for _, k := range keys {
		ref := dsdfmeHyteraBPReferenceKeystream(k, span)
		for pos := 0; pos < span; pos++ {
			if got := hyteraBPKeystreamBit(k, pos); got != ref[pos] {
				t.Fatalf("key %#x: keystream bit %d = %d, DSD-FME reference = %d", k, pos, got, ref[pos])
			}
		}
	}
}

// TestDescrambleSuperframeHyteraBP builds ciphertext by applying the INDEPENDENT
// reference keystream to known plaintext, then checks the production
// descrambler recovers the plaintext, passes silence through, and keeps the
// keystream aligned across a FEC-failed (nil) frame.
func TestDescrambleSuperframeHyteraBP(t *testing.T) {
	key := []byte{0x12, 0x34, 0x56, 0x78, 0x9A}
	k, _ := HyteraBPKey(key)
	const span = FramesPerSuperframe * ambeInfoBits
	ks := dsdfmeHyteraBPReferenceKeystream(k, span)

	// Known plaintext frames (one bit per byte). Make frame 7 silence and
	// frame 10 a FEC failure (nil); neither may disturb the others' alignment.
	plain := make([][]byte, FramesPerSuperframe)
	cipher := make([][]byte, FramesPerSuperframe)
	for i := 0; i < FramesPerSuperframe; i++ {
		f := make([]byte, ambeInfoBits)
		for b := 0; b < ambeInfoBits; b++ {
			f[b] = byte((i*7 + b*3) & 1) // arbitrary deterministic plaintext
		}
		plain[i] = f
		switch i {
		case 7:
			sf := make([]byte, ambeInfoBits)
			copy(sf, ambeSilence[:])
			plain[i] = sf
			cipher[i] = append([]byte(nil), sf...) // silence sent in clear
		case 10:
			cipher[i] = nil // FEC failure
		default:
			cf := make([]byte, ambeInfoBits)
			for b := 0; b < ambeInfoBits; b++ {
				cf[b] = f[b] ^ ks[i*ambeInfoBits+b]
			}
			cipher[i] = cf
		}
	}

	desc, sil, err := DescrambleSuperframeHyteraBP(key, cipher)
	if err != nil {
		t.Fatalf("DescrambleSuperframeHyteraBP: %v", err)
	}
	if sil != 1 {
		t.Errorf("silence count = %d, want 1", sil)
	}
	if desc != FramesPerSuperframe-2 { // all but the silence and the nil frame
		t.Errorf("descrambled count = %d, want %d", desc, FramesPerSuperframe-2)
	}
	for i := 0; i < FramesPerSuperframe; i++ {
		if i == 10 {
			continue // nil frame: nothing to check
		}
		for b := 0; b < ambeInfoBits; b++ {
			if cipher[i][b] != plain[i][b] {
				t.Fatalf("frame %d bit %d = %d, want %d (keystream misaligned?)", i, b, cipher[i][b], plain[i][b])
			}
		}
	}
}

func TestDescrambleSuperframeHyteraBPRejectsOversizeAndBadKey(t *testing.T) {
	if _, _, err := DescrambleSuperframeHyteraBP([]byte{1, 2, 3, 4, 5}, make([][]byte, FramesPerSuperframe+1)); err == nil {
		t.Error("oversize superframe: expected an error")
	}
	if _, _, err := DescrambleSuperframeHyteraBP(nil, make([][]byte, 1)); err == nil {
		t.Error("empty key: expected an error")
	}
}
