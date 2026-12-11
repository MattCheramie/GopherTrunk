package voice

import (
	"encoding/binary"
	"fmt"
)

// DMR Hytera "Basic Privacy" — the known-key descramble for the voice path.
//
// Hytera Basic Privacy is NOT an ETSI/DMRA cipher: it is a vendor static
// keystream XORed onto the FEC-decoded AMBE+2 vocoder payload. There is no
// Message Indicator and no key schedule — the keystream depends only on the
// key, repeats with a fixed period, and resets at the start of every voice
// superframe, so each superframe descrambles identically.
//
// The construction below is reference-derived from DSD-FME's own decoder
// (src/dsd_mbe.c, processMbeFrame, the `state->dmr_fid == 0x68` Hytera BP
// block; ISC-licensed). Nothing is ported — these are the protocol facts:
//
//   - The key is loaded into K1 (and, for the longer Hytera "Enhanced-BP"
//     variants, K2..K4). Basic Privacy is a 40-bit key: K1 only, K2=K3=K4=0.
//   - DSD-FME builds a 256-bit table T_Key MSB-first from K1..K4, then a
//     keystream pN by cycling T_Key[0..len] (len = 39 for a 40-bit key, i.e.
//     period 40). For the 40-bit case this reduces exactly to: the 40 key bits
//     laid out MSB-first (bit 39 first), repeating every 40 bits.
//   - The keystream is XORed onto the 49-bit FEC-decoded payload (ambe_d) AFTER
//     FEC, one keystream bit per payload bit. Voice frame n of a superframe
//     (n = 0..17) takes keystream bits [49n, 49n+49) — i.e. the keystream runs
//     continuously across the 18 frames (882 bits) and is re-anchored at the
//     start of each superframe.
//   - A frame carrying the AMBE+2 silence vector is sent in clear and passes
//     through untouched, but still occupies its 49-bit keystream span so the
//     later frames stay aligned (the same rule as Enhanced Privacy / ep.go).
//
// Scope: this implements the 40-bit Basic Privacy key (the common case and the
// one the feature request names). The longer 128-/256-bit Hytera variants pack
// K1..K4 with a vendor-specific alignment whose key-loading code DSD-FME keeps
// outside the decode path; those are deliberately NOT claimed here.
//
// NOT on-air verified. Like Enhanced Privacy (RC4) before the #1187 reporter
// confirmed it, this is reference-derived only: a self-consistent round trip
// would pass whether or not the bit mapping is right (the #764/#771 trap), so
// the tests pin the keystream bits against the DSD-FME construction by hand,
// and the daemon path awaits a known-key Hytera BP capture to confirm on air —
// see docs/dmr-encryption.md.

// HyteraBPKeyBits is the Basic Privacy key width (40 bits / 5 bytes), which is
// also the keystream repeat period.
const HyteraBPKeyBits = 40

// HyteraBPKey decodes the operator's key bytes into the 40-bit Basic Privacy
// key value (big-endian, as the key is written). A key longer than 5 bytes is
// rejected — the 128-/256-bit Hytera variants are not Basic Privacy and are not
// implemented. Shorter keys are accepted and occupy the low bits (the high
// bits are zero), matching DSD-FME masking K1 to 40 bits.
func HyteraBPKey(key []byte) (uint64, error) {
	if len(key) == 0 {
		return 0, fmt.Errorf("dmr/voice: hytera basic privacy needs a key")
	}
	if len(key) > 5 {
		return 0, fmt.Errorf("dmr/voice: hytera basic privacy is a 40-bit key (≤5 bytes), got %d bytes", len(key))
	}
	var buf [8]byte
	copy(buf[8-len(key):], key)
	return binary.BigEndian.Uint64(buf[:]) & 0xFF_FFFF_FFFF, nil
}

// hyteraBPKeystreamBit returns keystream bit pos for the 40-bit key k: the key
// bits laid out MSB-first (bit 39 at pos 0) and repeated with period 40 —
// equal to DSD-FME's pN[pos] for the Basic Privacy (K2==0) case.
func hyteraBPKeystreamBit(k uint64, pos int) byte {
	return byte((k >> uint(HyteraBPKeyBits-1-pos%HyteraBPKeyBits)) & 1)
}

// DescrambleSuperframeHyteraBP XORs the Hytera Basic Privacy keystream onto one
// superframe's frames IN PLACE. frames holds the superframe's FEC-decoded
// 49-bit payloads in transmission order (one bit per byte), index 0..17; a nil
// entry is a frame that failed FEC and is skipped, still consuming its 49-bit
// keystream span so later frames stay aligned. Silence-vector frames pass
// through in clear. It returns how many frames were descrambled and how many
// were silence.
//
// Unlike Enhanced Privacy there is no Message Indicator: the keystream is the
// same for every superframe of the call, so the caller needs no MI chain.
func DescrambleSuperframeHyteraBP(key []byte, frames [][]byte) (descrambled, silence int, err error) {
	if len(frames) > FramesPerSuperframe {
		return 0, 0, fmt.Errorf("dmr/voice: %d frames exceed a superframe", len(frames))
	}
	k, err := HyteraBPKey(key)
	if err != nil {
		return 0, 0, err
	}
	for i, f := range frames {
		if f == nil {
			continue
		}
		if len(f) != ambeInfoBits {
			return descrambled, silence, fmt.Errorf("dmr/voice: frame %d has %d bits, want %d", i, len(f), ambeInfoBits)
		}
		if IsAMBESilence(f) {
			silence++
			continue
		}
		base := i * ambeInfoBits
		for b := 0; b < ambeInfoBits; b++ {
			f[b] ^= hyteraBPKeystreamBit(k, base+b)
		}
		descrambled++
	}
	return descrambled, silence, nil
}
