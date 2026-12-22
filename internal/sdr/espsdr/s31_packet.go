package espsdr

import (
	"encoding/binary"
	"fmt"
	"slices"
)

// The ESP32-S31 streaming firmware (esp32s31-stream) sends its samples as
// ESR2 packets, one per UDP datagram, in its "RX protocol 2": a 32-byte
// little-endian header and 672 signed 8-bit (I, Q) pairs. Unlike the burst
// protocol and the ESP32-S3's IQS1 stream, the pairs are true I+jQ: nothing
// is negated. The 8 bits are the top 8 of the chip's 10-bit converter, so
// one step is 1/128 of full scale.
const (
	// ESR2PacketBytes is one packet's size.
	ESR2PacketBytes = 1376
	// ESR2PacketSamples is how many (I, Q) pairs one packet carries.
	ESR2PacketSamples = 672
	esr2HeaderBytes   = 32
	esr2Version       = 2
	esr2Bits          = 8
)

// S31Rates are the sample rates the streaming firmware runs at. Lower
// rates take every n-th sample of the converter with no digital filter, so
// whatever the analog filter (at least 13 MHz wide) passes beyond half the
// rate aliases in.
var S31Rates = []uint32{4_000_000, 8_000_000, 16_000_000, 20_000_000, 40_000_000}

// ESR2Header is a packet's header.
type ESR2Header struct {
	// Epoch numbers the acquisition: every configure, start or stop the
	// board takes begins a new one, and so does a restart the board makes
	// on its own.
	Epoch uint32
	// Rate is the sample rate in S/s.
	Rate uint32
	// Position is the first sample's index within the epoch; a jump is
	// samples lost on the board or on the way.
	Position uint64
	// TimeUS is the board's clock in microseconds since boot at the first
	// sample (the epoch's start time plus Position at Rate: a software
	// clock, not an RF timestamp).
	TimeUS uint64
}

// ParseESR2 checks one datagram and returns its header; the samples are
// p[32:1376].
func ParseESR2(p []byte) (ESR2Header, error) {
	if len(p) != ESR2PacketBytes {
		return ESR2Header{}, fmt.Errorf("espsdr: ESR2 packet of %d bytes (want %d)", len(p), ESR2PacketBytes)
	}
	if string(p[0:4]) != "ESR2" {
		return ESR2Header{}, fmt.Errorf("espsdr: packet does not start with ESR2 (%q)", p[0:4])
	}
	if v := binary.LittleEndian.Uint16(p[4:6]); v != esr2Version {
		return ESR2Header{}, fmt.Errorf("espsdr: ESR2 version %d (want %d)", v, esr2Version)
	}
	if b := binary.LittleEndian.Uint16(p[6:8]); b != esr2Bits {
		return ESR2Header{}, fmt.Errorf("espsdr: ESR2 packet of %d-bit samples (want %d)", b, esr2Bits)
	}
	h := ESR2Header{
		Epoch:    binary.LittleEndian.Uint32(p[8:12]),
		Rate:     binary.LittleEndian.Uint32(p[12:16]),
		Position: binary.LittleEndian.Uint64(p[16:24]),
		TimeUS:   binary.LittleEndian.Uint64(p[24:32]),
	}
	if !slices.Contains(S31Rates, h.Rate) {
		return ESR2Header{}, fmt.Errorf("espsdr: ESR2 packet at %d S/s, not a rate the firmware has", h.Rate)
	}
	return h, nil
}

// AppendESR2 appends one packet: the header and 672 (I, Q) pairs from iq
// (1344 bytes, I first). It is how a test board builds what the firmware
// sends.
func AppendESR2(dst []byte, h ESR2Header, iq []int8) []byte {
	if len(iq) != 2*ESR2PacketSamples {
		panic(fmt.Sprintf("espsdr: AppendESR2 needs %d values, got %d", 2*ESR2PacketSamples, len(iq)))
	}
	dst = append(dst, "ESR2"...)
	dst = binary.LittleEndian.AppendUint16(dst, esr2Version)
	dst = binary.LittleEndian.AppendUint16(dst, esr2Bits)
	dst = binary.LittleEndian.AppendUint32(dst, h.Epoch)
	dst = binary.LittleEndian.AppendUint32(dst, h.Rate)
	dst = binary.LittleEndian.AppendUint64(dst, h.Position)
	dst = binary.LittleEndian.AppendUint64(dst, h.TimeUS)
	for _, v := range iq {
		dst = append(dst, byte(v))
	}
	return dst
}

// s31WireBits is what one packet costs on an Ethernet link, in bits: the
// packet, then UDP (8), IPv4 (20), Ethernet header and check (18), preamble
// (8) and the gap between frames (12).
const s31WireBits = (ESR2PacketBytes + 8 + 20 + 18 + 8 + 12) * 8

// S31LinkMbps is the Ethernet bandwidth a stream at rate needs, in Mbit/s
// (686.7 at 40 MS/s).
func S31LinkMbps(rate uint32) float64 {
	return float64(rate) / ESR2PacketSamples * s31WireBits / 1e6
}

// S31MaxRateOnLink is the highest sample rate a link of mbps Mbit/s
// carries (about 5.8 MS/s at 100 Mbit/s).
func S31MaxRateOnLink(mbps float64) float64 {
	return mbps * 1e6 / s31WireBits * ESR2PacketSamples
}
