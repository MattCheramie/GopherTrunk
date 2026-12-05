package composer

import (
	"math"
	"sync/atomic"

	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// Carrier offset reporting (issue #1438). An SDR whose clock is a few ppm off
// puts every channel it receives a few kHz off frequency: on the reporter's
// uncalibrated Airspy Mini (+4.4 ppm, +3.4 kHz at 770 MHz) the control channel
// still locked, but the P25 Phase 2 voice chain decoded nothing, and no log
// line said why, because each receiver's carrier loop removes the offset
// before anything is printed. A voice chain whose receiver measures the
// carrier now publishes that measurement through its boundary tracker, which
// puts it in the no-voice line and the call's diagnostic record, in Hz and in
// ppm of the grant frequency, beside the sdr.ppm configured for the SDR the
// IQ came from.

// callCarrier is what a call's boundary tracker needs to put a measured
// carrier offset in context.
type callCarrier struct {
	// freqHz is the grant's voice frequency, for the offset in ppm.
	freqHz uint32
	// sdrSerial is the physical SDR the call's IQ came from: the tap's
	// parent for a wideband voice tap, else the voice source itself.
	sdrSerial string
	// ppm is the frequency correction configured for that SDR (sdr.ppm).
	ppm     int
	havePPM bool
}

// callCarrierFor builds the call's carrier context at call start.
func (c *Composer) callCarrierFor(cs trunking.CallStart, src IQSource) callCarrier {
	cc := callCarrier{freqHz: cs.Grant.FrequencyHz, sdrSerial: cs.DeviceSerial}
	if ts, ok := src.(tapGeometrySource); ok {
		if g := ts.TapGeometry(); g.PhysicalSerial != "" {
			cc.sdrSerial = g.PhysicalSerial
		}
	}
	if c.sdrPPM != nil {
		cc.ppm, cc.havePPM = c.sdrPPM(cc.sdrSerial)
	}
	return cc
}

// carrierPPM is an offset of hz at freqHz in parts per million, rounded to
// 0.01; ok is false when the frequency is unknown.
func carrierPPM(hz float64, freqHz uint32) (float64, bool) {
	if freqHz == 0 {
		return 0, false
	}
	return math.Round(hz/float64(freqHz)*1e8) / 100, true
}

// noteCarrierOffset publishes the chain's latest measurement of the received
// carrier's offset from the tuned frequency, in Hz (positive: the carrier sits
// above it). Called from the chain goroutine, only once the receiver has
// measured a carrier; read by the no-voice line (bt.run) and the record.
func (bt *boundaryTracker) noteCarrierOffset(hz float64) {
	if math.IsNaN(hz) || math.IsInf(hz, 0) {
		return
	}
	bt.reading.store(hz)
	bt.diag.setCarrierOffset(hz)
}

// carrierReading is a chain's latest carrier offset measurement, written
// by the chain goroutine and read by the tracker's timer goroutine and,
// once the chain has drained, by the composer.
type carrierReading struct {
	bits atomic.Uint64
	have atomic.Bool
}

func (r *carrierReading) store(hz float64) {
	if r == nil {
		return
	}
	r.bits.Store(math.Float64bits(hz))
	r.have.Store(true)
}

// load returns the latest measurement; ok is false when the chain never
// measured a carrier (and for a nil reading).
func (r *carrierReading) load() (hz float64, ok bool) {
	if r == nil || !r.have.Load() {
		return 0, false
	}
	return math.Float64frombits(r.bits.Load()), true
}

// carrierAttrs are the no-voice line's carrier fields: the SDR, its
// configured ppm, and the offset the chain measured, or that it measured
// none (no window held a carrier: the transmitter never keyed up on this
// frequency, or the signal was too weak to measure).
func (bt *boundaryTracker) carrierAttrs() []any {
	attrs := []any{"sdr", bt.carrier.sdrSerial}
	if bt.carrier.havePPM {
		attrs = append(attrs, "ppm_configured", bt.carrier.ppm)
	}
	hz, ok := bt.reading.load()
	if !ok {
		return append(attrs, "carrier_offset", "not measured")
	}
	attrs = append(attrs, "carrier_offset_hz", int(math.Round(hz)))
	if ppm, ok := carrierPPM(hz, bt.carrier.freqHz); ok {
		attrs = append(attrs, "carrier_offset_ppm", ppm)
	}
	return attrs
}
