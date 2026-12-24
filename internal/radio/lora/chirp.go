// Package lora implements a pure-Go LoRa (Semtech CSS) physical-layer
// modem: chirp synthesis, dechirp/FFT demodulation, the symbol -> bit
// forward-error-correction chain (Gray, diagonal interleaver, Hamming,
// whitening, CRC), an explicit-header codec, and a matching modulator
// used to synthesise test IQ.
//
// LoRa modulates data as cyclic time-shifts of a linear chirp ("symbol").
// One symbol spans N = 2^SF chips; the integer shift in [0,N) is the
// symbol value. A receiver "dechirps" by multiplying against a locally
// generated reference chirp and taking an FFT — the peak bin recovers the
// symbol value. See demod.go for the receive state machine and
// modulator.go for the transmit path.
//
// The bit layer (whitening, CRC, explicit header, Hamming, interleaver,
// Gray / chip mapping, the reduced-rate first block and LDRO) follows the
// Semtech air format and is pinned by literal vectors from two independent
// hardware-validated implementations — see bitexact_test.go (#586). The
// modulator exists to synthesise test IQ; round trips through it are not
// evidence of interoperability on their own.
package lora

import "math"

// Bandwidth is a LoRa channel bandwidth in Hz. Sub-GHz LoRa (SX127x,
// SX126x) uses 125, 250 and 500 kHz in the field; 2.4 GHz LoRa (SX1280,
// SX1281) has four bandwidths of its own. The modem is bandwidth-agnostic
// (it runs at osf*BW), so a bandwidth matters to the decoder only through
// the Low Data Rate Optimization rule (ldro.go) and the frame metadata.
type Bandwidth int

const (
	BW125 Bandwidth = 125_000
	BW250 Bandwidth = 250_000
	BW500 Bandwidth = 500_000

	// The SX1280's LoRa bandwidths (Semtech SX1280/SX1281 datasheet
	// Rev 3.2, Table 14-48: 1625.0, 812.5, 406.25 and 203.125 kHz; the
	// datasheet names them LORA_BW_1600 / 800 / 400 / 200 and other
	// sources round them to "1.6 MHz" or "812 kHz"). They are the chip's
	// 52 MHz crystal divided by 32, 64, 128 and 256.
	BW203  Bandwidth = 203_125
	BW406  Bandwidth = 406_250
	BW812  Bandwidth = 812_500
	BW1625 Bandwidth = 1_625_000
)

// Bandwidths2G4 lists the 2.4 GHz (SX1280) bandwidths, narrowest first.
var Bandwidths2G4 = []Bandwidth{BW203, BW406, BW812, BW1625}

// near2G4 is how close (a fraction) a bandwidth may be to a 2.4 GHz value
// before it is taken for that value written rounded ("812 kHz", "1.6 MHz",
// the datasheet's own LORA_BW_800 / LORA_BW_1600). The modem runs at the
// configured rate, so 812000 for 812500 moves an SF12 chirp 2.5 chips over
// one symbol, and the LDRO rule would be the sub-GHz one.
const near2G4 = 0.02

// Snap2G4 returns the 2.4 GHz bandwidth b is a rounding of, and true when
// b is within 2 % of one but not equal to it. Otherwise it returns b and
// false.
func Snap2G4(b Bandwidth) (Bandwidth, bool) {
	for _, v := range Bandwidths2G4 {
		if b == v {
			return b, false
		}
		if math.Abs(float64(b)-float64(v))/float64(v) < near2G4 {
			return v, true
		}
	}
	return b, false
}

// Is2G4 reports whether b is one of the SX1280's 2.4 GHz bandwidths. No
// sub-GHz LoRa chip offers any of them, so the bandwidth alone tells which
// family's rules a frame follows.
func (b Bandwidth) Is2G4() bool {
	for _, v := range Bandwidths2G4 {
		if b == v {
			return true
		}
	}
	return false
}

// SF bounds. LoRa defines spreading factors 7..12 (SF6 exists but is
// rarely deployed and uses implicit-header only — out of scope here).
const (
	MinSF = 7
	MaxSF = 12
)

// DefaultOversample is the samples-per-chip factor the modem runs at. A
// value of 2 puts the channel sample rate at 2*BW, which is enough to
// resolve the dechirp peak and estimate fractional carrier offset while
// keeping the FFT small. Folding (demod.go) reclaims the full SNR.
const DefaultOversample = 2

// SymbolLen returns the number of complex samples in one LoRa symbol for
// the given spreading factor and oversample factor: sps = 2^SF * osf.
func SymbolLen(sf, osf int) int { return (1 << uint(sf)) * osf }

// GenChirp builds one base chirp symbol of length SymbolLen(sf, osf). When
// up is true it returns the base upchirp whose instantaneous frequency
// sweeps from -BW/2 to +BW/2 across the symbol; when false it returns the
// downchirp (the complex conjugate), used as the dechirp reference for
// data symbols and as the SFD template.
//
// The waveform is defined at sample rate Fs = osf*BW so it is independent
// of the absolute bandwidth — only osf and sf shape it:
//
//	phase(n) = 2*pi * ( -n/(2*osf) + n^2 / (2*N*osf^2) )
//	chirp[n] = exp(j*phase(n))           (conjugated when up == false)
func GenChirp(sf, osf int, up bool) []complex64 {
	n := 1 << uint(sf)
	sps := n * osf
	out := make([]complex64, sps)
	nf := float64(n)
	of := float64(osf)
	for k := 0; k < sps; k++ {
		kf := float64(k)
		phase := 2 * math.Pi * (-kf/(2*of) + (kf*kf)/(2*nf*of*of))
		s := complex(float32(math.Cos(phase)), float32(math.Sin(phase)))
		if !up {
			s = complex(real(s), -imag(s)) // conjugate -> downchirp
		}
		out[k] = s
	}
	return out
}

// GenSymbolChirp builds the modulated upchirp carrying symbol value v in
// [0, 2^SF). A LoRa data symbol is the base upchirp advanced by v chips,
// i.e. a cyclic shift of the base upchirp by v*osf samples. Dechirping it
// against the base downchirp and folding the FFT yields a single peak at
// bin v (see demod.peakBin).
func GenSymbolChirp(sf, osf, v int) []complex64 {
	base := GenChirp(sf, osf, true)
	sps := len(base)
	shift := (v * osf) % sps
	out := make([]complex64, sps)
	for k := 0; k < sps; k++ {
		out[k] = base[(k+shift)%sps]
	}
	return out
}
