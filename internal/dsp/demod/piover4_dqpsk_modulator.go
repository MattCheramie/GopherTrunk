package demod

import (
	"math"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/filter"
)

// PiOver4DQPSKModulator synthesises a π/4-shifted differential
// QPSK IQ stream from a dibit sequence. Pairs with the existing
// PiOver4DQPSK demodulator in this package so integration tests
// and offline harnesses can produce IQ the production TETRA
// receiver (rotation = π/4) locks on. P25 Phase 2 fixtures use
// ModulateP25Phase2, which carries the standard dibit map and the
// standard's transmit filter.
//
// Signal chain (TX side):
//
//	dibit → raw phase increment ∈ {0, π/2, π, -π/2}
//	      → +rotation per symbol (π/4 for TETRA)
//	      → cumulative phase φ[k]
//	      → complex symbol exp(j · φ[k])
//	      → impulse train × sps (symbol at slot 0, zero
//	        elsewhere within each symbol period)
//	      → RRC pulse-shape filter (matches the receiver's RRC
//	        matched filter; unit-energy normalised)
//	      → IQ
//
// The receiver pipeline runs the inverse: RRC matched filter →
// clock recovery → arg(s · conj(s_prev)) - rotation, sliced into
// one of four quadrants to recover the dibit.
//
// Stateful across Modulate calls: the cumulative phase + RRC FIR
// history carry forward so long streams can be chunked. Reset
// clears both. Single-shot callers can use the ModulatePiOver4DQPSK
// convenience function below.
type PiOver4DQPSKModulator struct {
	sps      int
	rrc      []float32
	rotation float64

	// FIR history is complex — symbol pulses live in I/Q,
	// unlike the real-valued C4FM modulator.
	shapeHist []complex64
	histPos   int

	// phase is the cumulative differential phase, carried
	// across Modulate calls.
	phase float64
}

// NewPiOver4DQPSKModulator constructs a modulator. sps is samples
// per symbol; span is the RRC half-span in symbols; alpha is the
// RRC roll-off; rotation is the per-symbol constellation offset
// (math.Pi/4 for TETRA).
//
// Panics if any of sps, span, alpha is non-positive — deterministic
// programmer errors, not runtime configuration.
func NewPiOver4DQPSKModulator(sps, span int, alpha, rotation float64) *PiOver4DQPSKModulator {
	if sps <= 0 || span <= 0 || alpha <= 0 {
		panic("demod: PiOver4DQPSKModulator requires positive sps, span, alpha")
	}
	rrc := filter.RootRaisedCosine(sps, span, alpha)
	return &PiOver4DQPSKModulator{
		sps:       sps,
		rrc:       rrc,
		rotation:  rotation,
		shapeHist: make([]complex64, len(rrc)),
	}
}

// Reset clears the FIR history and the differential phase
// accumulator so the next Modulate call starts a fresh,
// phase-zero stream.
func (m *PiOver4DQPSKModulator) Reset() {
	for i := range m.shapeHist {
		m.shapeHist[i] = 0
	}
	m.histPos = 0
	m.phase = 0
}

// Modulate converts a dibit sequence (each entry 0..3) to
// len(dibits) * sps IQ samples. Subsequent calls continue the
// phase accumulator and FIR history from where the previous call
// left off, so long streams can be chunked.
func (m *PiOver4DQPSKModulator) Modulate(dibits []uint8) []complex64 {
	out := make([]complex64, len(dibits)*m.sps)
	N := len(m.rrc)
	for di, d := range dibits {
		// Advance the differential phase by rotation + raw
		// dibit phase. The mapping matches the receiver's
		// quadrant decode (DQPSK.Decode):
		//   dibit 00 → +0
		//   dibit 01 → +π/2
		//   dibit 11 → -π/2
		//   dibit 10 → +π (or -π — symmetric)
		m.phase += m.rotation + dibitToDQPSKPhase(d)
		// Wrap into a tight numeric range to avoid float drift
		// over long streams.
		for m.phase >= 2*math.Pi {
			m.phase -= 2 * math.Pi
		}
		for m.phase < 0 {
			m.phase += 2 * math.Pi
		}
		sym := complex(
			float32(math.Cos(m.phase)),
			float32(math.Sin(m.phase)),
		)
		for k := 0; k < m.sps; k++ {
			// Impulse-train sample: complex symbol at slot 0,
			// zero elsewhere within the symbol period.
			var x complex64
			if k == 0 {
				x = sym
			}
			m.shapeHist[m.histPos] = x
			m.histPos = (m.histPos + 1) % N

			// FIR convolve (real-valued taps × complex history):
			//   y[n] = Σ rrc[k] · hist[n-k]
			var accI, accQ float32
			idx := m.histPos - 1
			if idx < 0 {
				idx = N - 1
			}
			for k := 0; k < N; k++ {
				accI += m.rrc[k] * real(m.shapeHist[idx])
				accQ += m.rrc[k] * imag(m.shapeHist[idx])
				idx--
				if idx < 0 {
					idx = N - 1
				}
			}
			out[di*m.sps+k] = complex(accI, accQ)
		}
	}
	return out
}

// ModulatePiOver4DQPSK is the convenience wrapper for single-shot
// callers: constructs a fresh modulator, runs Modulate once, and
// returns the IQ buffer.
func ModulatePiOver4DQPSK(dibits []uint8, sps, span int, alpha, rotation float64) []complex64 {
	return NewPiOver4DQPSKModulator(sps, span, alpha, rotation).Modulate(dibits)
}

// ModulateHDQPSKSpec synthesises a P25 Phase 2 H-DQPSK IQ stream from a dibit
// sequence using the STANDARD π/4-DQPSK-family differential phase map
// (TIA-102.BBAB 4.2.1 and Table 1: 00→+π/4, 01→+3π/4, 10→−π/4, 11→−3π/4) —
// the mapping a real base station transmits. This differs from
// ModulatePiOver4DQPSK, whose phase map is the inverse of DQPSK.Decode's own
// (non-canonical) convention and so encodes the two negative-phase symbols with
// the dibit values 2↔3 transposed relative to real air. Phase 2 fixtures must
// use a standard-map modulator so the IQ round-trips through the production
// receiver's canonicalising dibit remap (issue #813): spec-modulate → receiver
// → the original canonical dibits.
//
// sps is samples per symbol; span is the filter length in symbols; alpha is
// the RRC roll-off. Single-shot: an impulse train × unit-energy RRC, with no
// cross-call state, since fixtures modulate a whole stream at once.
//
// A real Phase 2 transmitter is not an RRC: ModulateP25Phase2 shapes with the
// standard's own transmit filter, and is what a fixture standing in for a
// real carrier should use. This one remains for a fixture that wants an RRC
// on purpose.
func ModulateHDQPSKSpec(dibits []uint8, sps, span int, alpha float64) []complex64 {
	return filter.NewFIR(filter.RootRaisedCosine(sps, span, alpha)).Process(nil, hdqpskImpulses(dibits, sps))
}

// ModulateP25Phase2 synthesises a P25 Phase 2 H-DQPSK IQ stream the way a
// base station transmits it: the standard dibit map of ModulateHDQPSKSpec,
// shaped by P25Phase2TransmitPulse (TIA-102.BBAB 4.2.1, equation 6) instead
// of an RRC. sps is samples per symbol (the stream runs at sps × 6000 Hz);
// span is the filter length in symbols, as for ModulateHDQPSKSpec, so the
// two put a symbol at the same output sample.
func ModulateP25Phase2(dibits []uint8, sps, span int) []complex64 {
	return filter.NewFIR(P25Phase2TransmitPulse(sps, span)).Process(nil, hdqpskImpulses(dibits, sps))
}

// p25Phase2SymbolRate and p25Phase2PulseEdgeHz are the Phase 2 symbol rate
// and the frequency where the transmit filter of TIA-102.BBAB 4.2.1 reaches
// zero.
const (
	p25Phase2SymbolRate  = 6000.0
	p25Phase2PulseEdgeHz = 7200.0
)

// P25Phase2TransmitPulse returns the P25 Phase 2 transmit filter of
// TIA-102.BBAB 4.2.1 (equation 6) at sps samples per symbol, span symbols
// long (sps·span + 1 taps), normalised to unit energy like RootRaisedCosine.
//
// The standard gives the filter in frequency: a raised cosine in amplitude,
// H(f) = (1 + cos(πf/7200))/2 for |f| < 7200 Hz and 0 above, 6 dB down at
// 3.6 kHz. Its impulse response, with x = 2·7200·t, is
//
//	h(t) = sinc(x) / (1 − x²),    sinc(x) = sin(πx)/(πx),
//
// 1 at x = 0 and 1/2 at x = ±1. It is not a Nyquist pulse at 6000
// symbols/s: a neighbouring symbol centre (x = ±2.4) carries 2.7 % of the
// peak. The real carrier in samples/mmr follows this spectrum within a
// fraction of a dB from 4 to 6 kHz (TestP25Phase2RealAirCarrierSpectrum in
// the voice composer).
func P25Phase2TransmitPulse(sps, span int) []float32 {
	n := sps*span + 1
	mid := (n - 1) / 2
	taps := make([]float32, n)
	var energy float64
	for i := range taps {
		t := float64(i-mid) / (float64(sps) * p25Phase2SymbolRate)
		x := 2 * p25Phase2PulseEdgeHz * t
		var h float64
		switch {
		case x == 0:
			h = 1
		case math.Abs(math.Abs(x)-1) < 1e-9:
			h = 0.5
		default:
			h = math.Sin(math.Pi*x) / (math.Pi * x * (1 - x*x))
		}
		taps[i] = float32(h)
		energy += h * h
	}
	if energy > 0 {
		k := float32(1 / math.Sqrt(energy))
		for i := range taps {
			taps[i] *= k
		}
	}
	return taps
}

// hdqpskImpulses is the symbol impulse train both Phase 2 modulators shape:
// one unit symbol every sps samples, its phase advanced by the standard dibit
// map (00→+π/4, 01→+3π/4, 10→−π/4, 11→−3π/4).
func hdqpskImpulses(dibits []uint8, sps int) []complex64 {
	up := make([]complex64, len(dibits)*sps)
	theta := 0.0
	for i, d := range dibits {
		switch d & 3 {
		case 0b00:
			theta += math.Pi / 4
		case 0b01:
			theta += 3 * math.Pi / 4
		case 0b10:
			theta += -math.Pi / 4
		default: // 0b11
			theta += -3 * math.Pi / 4
		}
		up[i*sps] = complex(float32(math.Cos(theta)), float32(math.Sin(theta)))
	}
	return up
}

// dibitToDQPSKPhase returns the raw differential phase
// increment encoded by a 0..3 dibit value. Inverse of the
// quadrant decode in DQPSK.Decode (after the rotation offset is
// subtracted).
func dibitToDQPSKPhase(dibit uint8) float64 {
	switch dibit & 3 {
	case 0b00:
		return 0
	case 0b01:
		return math.Pi / 2
	case 0b11:
		return -math.Pi / 2
	case 0b10:
		return math.Pi
	}
	return 0
}
