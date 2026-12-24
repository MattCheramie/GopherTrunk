package lora

import "strings"

// Low Data Rate Optimization (LDRO). At high spreading factors the LoRa
// symbol becomes long enough that transmitter/receiver clock drift can
// smear the dechirp peak across the two least-significant chip bins over
// one symbol, corrupting the low bits. LDRO removes those two bits from
// use: the payload is carried in a reduced-rate mode with ppm = SF-2
// meaningful bits per symbol (the transmitted bin is always 4k+1, see
// fec.go symbolToChip), so a +/-1 bin drift no longer changes the decoded
// value. This mirrors Semtech's SX127x `LowDataRateOptimize` bit.
//
// LDRO is not signalled in the explicit header — it is a property of the
// (SF, BW) pair the whole network agrees on. For sub-GHz LoRa the
// Semtech-recommended rule enables it whenever the symbol time
// Ts = 2^SF / BW is at least 16 ms, i.e. SF11/SF12 at 125 kHz and SF12 at
// 250 kHz. The 2.4 GHz SX1280 has no LDRO setting at all: its datasheet
// (Rev 3.2, section 7.4.4.1) counts SF11 and SF12 payload symbols at
// 4*(SF-2) bits per symbol against 4*SF below, at every bandwidth, and
// relaxes the tolerated frequency drift 16-fold "in SF11 & SF12" (section
// 6.2.7.2): the reduced-rate payload at SF > 10 whatever the symbol time.
// At 812.5 kHz SF11's symbol lasts 2.5 ms, so the 16 ms rule would leave
// it off and nothing would decode. GopherTrunk applies the rule of the
// chip family the bandwidth names (Bandwidth.Is2G4), on both the modulator
// and the demodulator so a synthesized frame and a live capture agree
// without extra configuration; an operator can still force it on or off
// per sub-channel for a network that deviates from the recommendation.
//
// The first block (explicit header plus the first SF-7 payload nibbles)
// is ALWAYS reduced-rate at 4/8, whatever LDRO says; LDRO only decides the
// payload blocks after it (see header.go).

// LDROMode selects how Low Data Rate Optimization is decided for a
// sub-channel.
type LDROMode uint8

const (
	// LDROAuto applies the Semtech Ts >= 16 ms rule from (SF, BW). It is
	// the zero value so an unset mode auto-detects.
	LDROAuto LDROMode = iota
	// LDROOff forces the reduced-rate payload off regardless of SF/BW.
	LDROOff
	// LDROOn forces the reduced-rate payload on regardless of SF/BW.
	LDROOn
)

// ldroSymbolMs is the symbol-duration threshold (milliseconds) at or above
// which the automatic rule enables LDRO.
const ldroSymbolMs = 16.0

// sx1280LDROMinSF is the lowest spreading factor at which the SX1280 sends
// the reduced-rate payload (SF > 10, see the comment above).
const sx1280LDROMinSF = 11

// AutoLDRO reports whether the automatic rule enables LDRO for the given
// spreading factor and bandwidth: on a 2.4 GHz bandwidth SF >= 11, as the
// SX1280 does; otherwise symbol time Ts = 2^SF / BW >= 16 ms.
func AutoLDRO(sf int, bw Bandwidth) bool {
	if bw <= 0 || sf <= 0 {
		return false
	}
	if bw.Is2G4() {
		return sf >= sx1280LDROMinSF
	}
	symbolMs := float64(int(1)<<uint(sf)) / float64(bw) * 1000
	return symbolMs >= ldroSymbolMs
}

// ResolveLDRO turns an LDROMode into the concrete on/off decision for a
// sub-channel, consulting AutoLDRO only in LDROAuto mode.
func ResolveLDRO(mode LDROMode, sf int, bw Bandwidth) bool {
	switch mode {
	case LDROOn:
		return true
	case LDROOff:
		return false
	default:
		return AutoLDRO(sf, bw)
	}
}

// ParseLDROMode maps a config string to an LDROMode. Empty / "auto" ->
// LDROAuto; "on"/"true"/"1" -> LDROOn; "off"/"false"/"0" -> LDROOff.
// ok is false for an unrecognised value (the caller falls back to auto).
func ParseLDROMode(s string) (LDROMode, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "auto":
		return LDROAuto, true
	case "on", "true", "1", "yes":
		return LDROOn, true
	case "off", "false", "0", "no":
		return LDROOff, true
	default:
		return LDROAuto, false
	}
}

// payloadPPM returns the number of interleaver rows (meaningful bits per
// symbol) for a payload block: SF normally, SF-2 when LDRO reduces the
// rate. The first block is always SF-2 rows (see header.go).
func payloadPPM(sf int, ldro bool) int {
	if ldro {
		return sf - 2
	}
	return sf
}
