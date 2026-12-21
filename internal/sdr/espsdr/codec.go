package espsdr

import (
	"fmt"
	"hash/crc32"
	"math"
)

// PayloadBytes is the size of the binary block after a DATA line for n
// samples at bits per component: ceil(n · bits · 2 / 8).
func PayloadBytes(n, bits int) int {
	return (n*bits*2 + 7) / 8
}

// CheckCRC reports whether payload carries the CRC-32 (zlib / IEEE 802.3
// polynomial) that its DATA line named.
func CheckCRC(payload []byte, want uint32) bool {
	return crc32.ChecksumIEEE(payload) == want
}

// Decode turns a CAP16 (bits 8) or CAP20 (bits 10) payload into n complex
// samples scaled to ±1. The firmware sends each sample as (I, −Q); Decode
// negates the second component back, so a signal above the tuned frequency
// comes out at a positive frequency.
//
// CAP16: one signed byte of I, then one of −Q (the top 8 of the 10 bits).
// CAP20: 20 bits per sample packed least significant bit first with no
// padding, I in bits 0–9 and −Q in bits 10–19, each signed 10-bit.
func Decode(payload []byte, n, bits int, out []complex64) ([]complex64, error) {
	if len(payload) < PayloadBytes(n, bits) {
		return out, fmt.Errorf("espsdr: %d-bit payload of %d bytes holds fewer than %d samples", bits, len(payload), n)
	}
	out = out[:0]
	switch bits {
	case 8:
		for j := range n {
			i := float32(int8(payload[2*j])) / 128
			q := -float32(int8(payload[2*j+1])) / 128
			out = append(out, complex(i, q))
		}
	case 10:
		var acc uint64
		held, k := 0, 0
		for range n {
			for held < 20 {
				acc |= uint64(payload[k]) << held
				k++
				held += 8
			}
			word := uint32(acc & 0xfffff)
			acc >>= 20
			held -= 20
			i := float32(signExtend10(word&0x3ff)) / 512
			q := -float32(signExtend10(word>>10)) / 512
			out = append(out, complex(i, q))
		}
	default:
		return out, fmt.Errorf("espsdr: no %d-bit capture format", bits)
	}
	return out, nil
}

func signExtend10(v uint32) int32 {
	return int32(v<<22) >> 22
}

// fullScale is the magnitude of one component at the converter's rail.
func fullScale(bits int) float32 {
	if bits == 8 {
		return 127.0 / 128
	}
	return 511.0 / 512
}

// clippedFraction is the share of samples with I or Q at the converter's
// rail: a strong continuous signal clips under the chips' Wi-Fi AGC.
func clippedFraction(iq []complex64, bits int) float64 {
	if len(iq) == 0 {
		return 0
	}
	limit := fullScale(bits)
	n := 0
	for _, s := range iq {
		if abs32(real(s)) >= limit || abs32(imag(s)) >= limit {
			n++
		}
	}
	return float64(n) / float64(len(iq))
}

func abs32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}

// removeDC subtracts the burst's mean. The receiver's own DC offset sits
// 35 to 45 dB over the noise at the LO; after the residual mix it would no
// longer be at the centre, where a power sweep looks for it. A signal within
// about rate/len(iq) of the LO goes with it.
func removeDC(iq []complex64) {
	if len(iq) == 0 {
		return
	}
	var si, sq float64
	for _, s := range iq {
		si += float64(real(s))
		sq += float64(imag(s))
	}
	m := complex(float32(si/float64(len(iq))), float32(sq/float64(len(iq))))
	for j := range iq {
		iq[j] -= m
	}
}

// mix shifts iq by −cyclesPerSample (a frequency in cycles per sample),
// starting at phase 0, in place. The board tunes in whole megahertz; the
// rest of the way to the asked-for frequency is this mix.
func mix(iq []complex64, cyclesPerSample float64) {
	if cyclesPerSample == 0 {
		return
	}
	// Re-anchor the rotator every 1024 samples so rounding cannot build up
	// over a 16k-sample burst.
	const anchor = 1024
	w := -2 * math.Pi * cyclesPerSample
	step := complex(math.Cos(w), math.Sin(w))
	for start := 0; start < len(iq); start += anchor {
		ph := w * float64(start)
		rot := complex(math.Cos(ph), math.Sin(ph))
		end := min(start+anchor, len(iq))
		for j := start; j < end; j++ {
			s := complex128(iq[j]) * rot
			iq[j] = complex64(s)
			rot *= step
		}
	}
}
