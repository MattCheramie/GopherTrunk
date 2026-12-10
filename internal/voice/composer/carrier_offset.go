package composer

import (
	"math"
	"sync"

	dsync "github.com/MattCheramie/GopherTrunk/internal/dsp/sync"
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
	// tapHz is what the call's tap already took out for the SDR's measured
	// clock error, ahead of the chain's receiver (0 when nothing did). The
	// chain's own measurement is of what is left, so the carrier's offset
	// as the SDR receives it is the two together.
	tapHz float64
}

// callCarrierFor builds the call's carrier context at call start.
func (c *Composer) callCarrierFor(cs trunking.CallStart, src IQSource) callCarrier {
	cc := callCarrier{freqHz: cs.Grant.FrequencyHz, sdrSerial: cs.DeviceSerial}
	if ts, ok := src.(tapGeometrySource); ok {
		g := ts.TapGeometry()
		if g.PhysicalSerial != "" {
			cc.sdrSerial = g.PhysicalSerial
		}
		cc.tapHz = g.ClockCorrectionHz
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
//
// What is published is the offset from the GRANT frequency as the SDR
// receives it: where the call's tap was already moved for the SDR's clock
// error (callCarrier.tapHz), that is added back, so the record and the clock
// watcher read the SDR's whole error whether or not a tap corrected for it.
func (bt *boundaryTracker) noteCarrierOffset(hz float64) {
	if math.IsNaN(hz) || math.IsInf(hz, 0) {
		return
	}
	bt.reading.storeCarrier(hz+bt.carrier.tapHz, 0, 0, false)
}

// noteCarrierParts is noteCarrierOffset for a receiver that removes the
// carrier in two stages: coarseHz, what its one-shot acquisition (or the
// chain's autotune) took out, and trackHz, where its tracking loop sits on
// top of that. The offset is their sum, plus what the call's tap took out
// ahead of the receiver (see noteCarrierOffset). The split says how a call
// was decoded: a call whose coarse stage found nothing and whose loop sits at
// the edge of its range was decoded on luck.
func (bt *boundaryTracker) noteCarrierParts(coarseHz, trackHz float64) {
	hz := coarseHz + trackHz + bt.carrier.tapHz
	if math.IsNaN(hz) || math.IsInf(hz, 0) {
		return
	}
	bt.reading.storeCarrier(hz, coarseHz, trackHz, true)
}

// noteSymbolTiming publishes the received symbol rate against the nominal
// one, in ppm (positive: symbols arrive faster than this SDR's sample clock
// says they should), the seconds of locked signal it was fitted over, and
// the reading's own error estimate (dsync.ClockReading.ErrPPM).
// It is the second witness to a clock error: an SDR's one reference sets
// its tuning and its sample rate alike, so an SDR that is off shows the
// same ppm in the carrier and in the symbol rate, while a wrong frequency
// (a band plan, a typed channel, a drifting transmitter) moves the carrier
// and leaves the symbol rate alone.
func (bt *boundaryTracker) noteSymbolTiming(r dsync.ClockReading) {
	if math.IsNaN(r.PPM) || math.IsInf(r.PPM, 0) || math.IsNaN(r.ErrPPM) {
		return
	}
	bt.reading.storeSymbolTiming(r)
}

// carrierValues is what a chain has measured of its carrier so far.
type carrierValues struct {
	// hz is the carrier's offset from the tuned frequency; have is false
	// until the chain measured one.
	hz   float64
	have bool
	// coarseHz + trackHz = hz, for a two-stage receiver (haveParts).
	coarseHz, trackHz float64
	haveParts         bool
	// symPPM is the symbol rate's offset over symSpanS seconds, known to
	// about symErrPPM (haveSym).
	symPPM, symSpanS, symErrPPM float64
	haveSym                     bool
}

// carrierReading is a chain's latest carrier measurement, written by the
// chain goroutine and read by the tracker's timer goroutine and, once the
// chain has drained, by the composer.
type carrierReading struct {
	mu sync.Mutex
	v  carrierValues
}

func (r *carrierReading) storeCarrier(hz, coarseHz, trackHz float64, parts bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.v.hz, r.v.have = hz, true
	r.v.coarseHz, r.v.trackHz, r.v.haveParts = coarseHz, trackHz, parts
	r.mu.Unlock()
}

func (r *carrierReading) storeSymbolTiming(c dsync.ClockReading) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.v.symPPM, r.v.symSpanS, r.v.symErrPPM, r.v.haveSym = c.PPM, c.SpanSeconds, c.ErrPPM, true
	r.mu.Unlock()
}

// load returns the latest carrier offset; ok is false when the chain never
// measured a carrier (and for a nil reading).
func (r *carrierReading) load() (hz float64, ok bool) {
	v := r.values()
	return v.hz, v.have
}

// values returns everything measured so far (zero for a nil reading).
func (r *carrierReading) values() carrierValues {
	if r == nil {
		return carrierValues{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.v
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
	v := bt.reading.values()
	if !v.have {
		return append(attrs, "carrier_offset", "not measured")
	}
	attrs = append(attrs, "carrier_offset_hz", int(math.Round(v.hz)))
	if ppm, ok := carrierPPM(v.hz, bt.carrier.freqHz); ok {
		attrs = append(attrs, "carrier_offset_ppm", ppm)
	}
	if bt.carrier.tapHz != 0 {
		attrs = append(attrs, "carrier_tap_hz", int(math.Round(bt.carrier.tapHz)))
	}
	if v.haveParts {
		attrs = append(attrs, "carrier_coarse_hz", int(math.Round(v.coarseHz)), "carrier_afc_hz", int(math.Round(v.trackHz)))
	}
	if v.haveSym {
		attrs = append(attrs, "symbol_timing_ppm", math.Round(v.symPPM*10)/10,
			"symbol_timing_err_ppm", math.Round(v.symErrPPM*10)/10)
	}
	return attrs
}

// trackSmoother steadies a tracking loop's reading for the record. A loop
// that follows the data (the DMR receiver's 64-symbol AFC moves about
// 120 Hz, one sigma, on random symbols) gives a different number every time
// it is read, and the record keeps the last one; this is a one-pole mean
// over about ten readings, started afresh when the coarse stage under the
// loop moves (the loop then tracks a different residual).
type trackSmoother struct {
	coarse, mean float64
	have         bool
}

const trackSmootherAlpha = 0.1

func (t *trackSmoother) add(coarseHz, trackHz float64) float64 {
	if !t.have || math.Abs(coarseHz-t.coarse) > 1 {
		t.coarse, t.mean, t.have = coarseHz, trackHz, true
		return t.mean
	}
	t.mean += trackSmootherAlpha * (trackHz - t.mean)
	return t.mean
}

// symbolClockSource is a receiver whose timing loop can be read for a
// symbol-rate measurement (dsync.ClockRate).
type symbolClockSource interface {
	SymbolClock() (symbols int64, pos float64, ok bool)
	SamplesPerSymbol() float64
}

// symbolTiming measures a call's received symbol rate from its receiver's
// timing loop and publishes it through the boundary tracker. One of the
// observe methods is called from the chain goroutine after each block; see
// dsync.ClockRateTracker for what it leaves out.
//
// The measurement is a line through the loop's sampling instants, and
// samples lost upstream put a step in that line: one dropped 16 KiB chunk
// in a 9.5 s stretch read 0 ppm as -10. So everything the chain knows about
// a discontinuity ends the stretch: the IQ loss count of the call's stream
// (the driver's drops and the tap's), and whatever its framer saw
// (discontinuity). Losses nobody counted are left to the reading's own
// error estimate.
type symbolTiming struct {
	bt *boundaryTracker
	rx symbolClockSource
	tr *dsync.ClockRateTracker
	// lost reads the IQ chunks the call's stream has lost so far; nil when
	// the source cannot say.
	lost   func() uint64
	lostAt uint64
	// marks is the last framer discontinuity count seen (haveMarks).
	marks     int
	haveMarks bool
	evidence  *dsync.FrameEvidence
}

func newSymbolTiming(bt *boundaryTracker, rx symbolClockSource, sampleRateHz float64) *symbolTiming {
	return &symbolTiming{bt: bt, rx: rx, lost: bt.iqLost,
		tr:       dsync.NewClockRateTracker(sampleRateHz, rx.SamplesPerSymbol(), 0),
		evidence: dsync.NewFrameEvidence(sampleRateHz)}
}

// reseeded tells the measurement that the loop's phase was set from outside
// (a feed-forward timing seed): the line it was fitting has a step in it.
func (s *symbolTiming) reseeded() { s.tr.Break() }

// discontinuity takes a cumulative count of the breaks in the symbol stream
// the chain's framer has seen (frames that arrived short, a slot grid that
// moved). A change ends the stretch.
func (s *symbolTiming) discontinuity(count int) {
	if s.haveMarks && count != s.marks {
		s.tr.Break()
	}
	s.marks, s.haveMarks = count, true
}

// observe takes the loop's bookkeeping after a block; locked says whether
// the chain knows the loop is on the call's carrier.
func (s *symbolTiming) observe(locked bool) {
	n, pos, ok := s.rx.SymbolClock()
	if !ok {
		return
	}
	s.take(n, pos, locked)
}

// observeFrames is observe for a chain with no framer to ask: decoded is
// its cumulative count of decoded frames, and a frame decoded within the
// last 0.4 s is what says the loop is on the carrier.
func (s *symbolTiming) observeFrames(decoded int64) {
	n, pos, ok := s.rx.SymbolClock()
	if !ok {
		return
	}
	s.take(n, pos, s.evidence.OnCarrier(decoded, pos))
}

func (s *symbolTiming) take(n int64, pos float64, locked bool) {
	if s.lost != nil {
		if lost := s.lost(); lost != s.lostAt {
			// The hole is at most a queue (0.4 s) ahead of this block; the
			// new stretch's settling time covers it.
			s.lostAt = lost
			s.tr.Break()
		}
	}
	s.tr.Observe(n, pos, locked)
	if r, ok := s.tr.Reading(); ok {
		s.bt.noteSymbolTiming(r)
	}
}
