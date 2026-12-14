package composer

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
)

// The SDR clock-error warning (issue #1438).
//
// An SDR whose reference clock is off receives every carrier off frequency
// by the same parts per million. The reporter's uncalibrated Airspy Minis
// sat +4.4 and +4.5 ppm off (+3.4 kHz at 770 MHz): the control channel
// locked, P25 Phase 2 voice decoded nothing, and it took raw IQ and an FFT
// to find out why. The voice chains now measure each call's carrier offset
// (carrier_offset.go), but a number in a record is only seen by someone who
// goes looking. This says it outright, once, when the evidence is in: the
// recent calls on one SDR all sat about the same ppm off, far enough that
// decoding depends on each call's coarse carrier acquisition.
//
// One call is not evidence. Its transmitter may be the one that is off (a
// handheld is allowed about 1.5 ppm), so the warning needs clockMinCalls
// calls that agree, and calls of a scan-list channel (one frequency, quite
// possibly one radio) count only when they span two frequencies. A trunked
// system's calls come from the site's repeaters, which are held far tighter
// than any SDR, so agreement among them is the SDR's clock.
const (
	// clockWindow is how many of an SDR's most recent calls are kept, and
	// clockMinCalls how many must be there before a verdict.
	clockWindow   = 5
	clockMinCalls = 3
	// Every kept call must lie within clockAgreePPM of their median, or
	// within clockAgreeHz of it where that is more (at 150 MHz one ppm is
	// 150 Hz, which is inside what one call's measurement moves by).
	clockAgreePPM = 1.0
	clockAgreeHz  = 300.0
	// clockWarnHz is the offset the median call must reach. Below about
	// 1 kHz every receiver's fine carrier loop pulls the carrier in by
	// itself (the P25 Phase 2 Costas loop reaches ±750 Hz); past it,
	// decoding depends on the coarse acquisition at each key-up, which is
	// where the reported calls were lost.
	clockWarnHz = 1000.0
	// clockRewarn is how long a warned SDR stays quiet while its error
	// stays within the agreement tolerance of what was reported.
	clockRewarn = 6 * time.Hour

	// The second witness (symbol timing). An SDR's one reference sets its
	// tuning and its sample rate, so a clock error shows as the same ppm in
	// the carrier and in the received symbol rate; a wrong frequency shows
	// in the carrier alone. The symbol rate reads "the same" within
	// clockSymAgreePPM, or clockSymAgreeFrac of the carrier's ppm where
	// that is more (a transmitter's own symbol clock is good to a ppm or
	// two, and a few seconds of one call measure it to about one).
	clockSymAgreePPM  = 1.5
	clockSymAgreeFrac = 0.35
	// clockSymMinCalls is how many of the kept calls must carry a symbol
	// timing reading before the calls' median is used as evidence. Only
	// readings whose own error estimate is within the tolerance above
	// count: the C4FM timing loop wanders on a weak signal (a 5 s call at
	// 17 dB C/N read a true 0 ppm as up to ±6), and a reading that loose
	// would call a bad SDR good or a good one bad.
	clockSymMinCalls = 2
	// clockControlMinSpanS is the shortest symbol-timing stretch a control
	// channel's reading is judged on. A control channel is one frequency,
	// so its carrier alone cannot tell a clock error from a channel that
	// was configured off frequency: the symbol rate has to settle it, and
	// over this long it is good to a small fraction of a ppm.
	clockControlMinSpanS = 10.0
)

// clockCause is what the symbol timing says about a carrier error.
type clockCause int

const (
	// clockCauseUnknown: no symbol timing, or the two numbers are too
	// close to zero and to each other to tell apart.
	clockCauseUnknown clockCause = iota
	// clockCauseSDR: the symbol rate is off by the carrier's ppm.
	clockCauseSDR
	// clockCauseFrequency: the carrier is off and the symbol rate is not.
	clockCauseFrequency
)

// clockSymTol is how close a symbol-rate error has to sit to a carrier
// error of carrierPPM, or to zero, to count as the same.
func clockSymTol(carrierPPM float64) float64 {
	return math.Max(clockSymAgreePPM, clockSymAgreeFrac*math.Abs(carrierPPM))
}

// judgeClockCause compares a carrier error with a symbol-rate error, both
// in ppm. A carrier error within twice the tolerance of zero settles
// nothing: "the symbol rate agrees" and "the symbol rate is on the nominal
// one" would then be the same reading. The caller passes only a symbol
// rate known to within the tolerance (clockReading.symUsable).
func judgeClockCause(carrierPPM, symPPM float64) clockCause {
	tol := clockSymTol(carrierPPM)
	switch {
	case math.Abs(carrierPPM) <= 2*tol:
		return clockCauseUnknown
	case math.Abs(symPPM-carrierPPM) <= tol:
		return clockCauseSDR
	case math.Abs(symPPM) <= tol:
		return clockCauseFrequency
	}
	return clockCauseUnknown
}

// clockReading is one call's carrier measurement.
type clockReading struct {
	ppm, hz float64
	freqHz  uint32
	// trunked: the call was granted by a control channel, so its
	// transmitter is a site's repeater.
	trunked bool
	// symPPM is the call's symbol timing reading, known to about
	// symErrPPM (haveSym).
	symPPM, symErrPPM float64
	haveSym           bool
}

// symUsable reports whether the reading's symbol timing is tight enough to
// judge a carrier error of carrierPPM by.
func (r clockReading) symUsable(carrierPPM float64) bool {
	return r.haveSym && r.symErrPPM <= clockSymTol(carrierPPM)
}

// clockVerdict is what the watcher found for one SDR.
type clockVerdict struct {
	calls   int
	ppm, hz float64 // the median call's
	freqsHz []uint32
	// symPPM is the median symbol timing of the calls that measured one
	// (haveSym: at least clockSymMinCalls did), and cause what it says
	// about the carrier error.
	symPPM  float64
	haveSym bool
	cause   clockCause
	// control: the verdict comes from a control channel's long lock, not
	// from calls.
	control bool
}

type sdrClock struct {
	recent      []clockReading
	warned      bool
	warnedAt    time.Time
	warnedPPM   float64
	warnedCause clockCause
}

// alreadyWarned reports whether a verdict of ppm and cause would repeat
// what the SDR was last warned about. A verdict that names a cause is news
// after a warning that could not: the first warning often comes before any
// call has run long enough for a symbol timing reading, and its remedy (a
// ppm correction) is the wrong one when the cause turns out to be the
// frequencies. Once a cause has been named, a different one is not news
// (calls and a control channel that disagree would otherwise take turns).
func (s *sdrClock) alreadyWarned(ppm, tol float64, cause clockCause, now time.Time) bool {
	if !s.warned || now.Sub(s.warnedAt) >= clockRewarn || math.Abs(ppm-s.warnedPPM) >= tol {
		return false
	}
	return cause == clockCauseUnknown || s.warnedCause != clockCauseUnknown
}

// clockWatch keeps each SDR's recent carrier measurements.
type clockWatch struct {
	mu    sync.Mutex
	bySDR map[string]*sdrClock
}

// observe adds one call's measurement for the SDR and reports a verdict
// when its recent calls agree on an error worth a warning that has not
// been given yet.
func (w *clockWatch) observe(serial string, r clockReading, now time.Time) (clockVerdict, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.bySDR == nil {
		w.bySDR = map[string]*sdrClock{}
	}
	s := w.bySDR[serial]
	if s == nil {
		s = &sdrClock{}
		w.bySDR[serial] = s
	}
	s.recent = append(s.recent, r)
	if len(s.recent) > clockWindow {
		s.recent = s.recent[len(s.recent)-clockWindow:]
	}
	if len(s.recent) < clockMinCalls {
		return clockVerdict{}, false
	}
	ppms := make([]float64, len(s.recent))
	hzs := make([]float64, len(s.recent))
	freqs := map[uint32]bool{}
	trunked := false
	lowHz := s.recent[0].freqHz
	for i, x := range s.recent {
		ppms[i], hzs[i] = x.ppm, x.hz
		freqs[x.freqHz] = true
		trunked = trunked || x.trunked
		lowHz = min(lowHz, x.freqHz)
	}
	// The agreement tolerance in ppm: clockAgreeHz at the lowest of the
	// calls' frequencies where that is the wider of the two.
	tol := clockAgreePPM
	if lowHz > 0 {
		tol = math.Max(tol, clockAgreeHz/float64(lowHz)*1e6)
	}
	sort.Float64s(ppms)
	sort.Float64s(hzs)
	med, medHz := ppms[len(ppms)/2], hzs[len(hzs)/2]
	if math.Abs(medHz) < clockWarnHz {
		// Back on frequency (recalibrated, or ppm set): a later error is
		// news again.
		s.warned = false
		return clockVerdict{}, false
	}
	if ppms[len(ppms)-1]-med > tol || med-ppms[0] > tol {
		return clockVerdict{}, false
	}
	if !trunked && len(freqs) < 2 {
		return clockVerdict{}, false
	}
	v := clockVerdict{calls: len(s.recent), ppm: med, hz: medHz}
	var syms []float64
	for _, x := range s.recent {
		if x.symUsable(med) {
			syms = append(syms, x.symPPM)
		}
	}
	if len(syms) >= clockSymMinCalls {
		sort.Float64s(syms)
		v.symPPM, v.haveSym = syms[len(syms)/2], true
		v.cause = judgeClockCause(v.ppm, v.symPPM)
	}
	if s.alreadyWarned(med, tol, v.cause, now) {
		return clockVerdict{}, false
	}
	s.warned, s.warnedAt, s.warnedPPM, s.warnedCause = true, now, med, v.cause
	for f := range freqs {
		v.freqsHz = append(v.freqsHz, f)
	}
	sort.Slice(v.freqsHz, func(i, j int) bool { return v.freqsHz[i] < v.freqsHz[j] })
	return v, true
}

// observeControl takes a control channel's carrier reading for the SDR:
// its offset, and the symbol timing of a stretch of at least
// clockControlMinSpanS. It reports a verdict when the carrier is far
// enough off and the symbol rate says why, and the SDR has not been warned
// about that error yet. A control channel whose symbol rate settles nothing
// reports nothing: one frequency's carrier is not evidence by itself.
func (w *clockWatch) observeControl(serial string, r clockReading, now time.Time) (clockVerdict, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.bySDR == nil {
		w.bySDR = map[string]*sdrClock{}
	}
	s := w.bySDR[serial]
	if s == nil {
		s = &sdrClock{}
		w.bySDR[serial] = s
	}
	if math.Abs(r.hz) < clockWarnHz {
		// The control channel is the SDR's steadiest reading: on frequency
		// here means on frequency, and a later error is news again. Only
		// when the calls agree, though: calls still sitting off frequency
		// on an on-frequency control channel are their own finding.
		if len(s.recent) == 0 {
			s.warned = false
		}
		return clockVerdict{}, false
	}
	if !r.symUsable(r.ppm) {
		return clockVerdict{}, false
	}
	cause := judgeClockCause(r.ppm, r.symPPM)
	if cause == clockCauseUnknown {
		return clockVerdict{}, false
	}
	tol := clockAgreePPM
	if r.freqHz > 0 {
		tol = math.Max(tol, clockAgreeHz/float64(r.freqHz)*1e6)
	}
	if s.alreadyWarned(r.ppm, tol, cause, now) {
		return clockVerdict{}, false
	}
	s.warned, s.warnedAt, s.warnedPPM, s.warnedCause = true, now, r.ppm, cause
	return clockVerdict{ppm: r.ppm, hz: r.hz, freqsHz: []uint32{r.freqHz},
		symPPM: r.symPPM, haveSym: true, cause: cause, control: true}, true
}

// clockRemedy is what to do about a clock error of ppm on an SDR of the
// given driver ("" when unknown). sdr.ppm is applied by some drivers and
// ignored by others, and telling an Airspy owner to set it sends them
// nowhere.
func clockRemedy(driver string, ppm float64) string {
	abs := math.Abs(ppm)
	switch driver {
	case "airspy", "hydrasdr":
		return fmt.Sprintf("sdr.ppm has no effect on this driver: write the correction into the unit with airspy_calibrate (about %.0f ppb, sign opposite to the offset), power-cycle it, and check that the offset reads near 0", abs*1000)
	case "airspyhf":
		return "sdr.ppm has no effect on this driver: correct the unit's own frequency calibration with the Airspy HF+ tools"
	case "hackrf":
		return "sdr.ppm has no effect on this driver: the HackRF needs a better reference (its TCXO option or an external 10 MHz clock)"
	case "ka9qradio", "sidecar":
		return "sdr.ppm has no effect on this driver: correct the frequency in the program that owns the radio"
	}
	n := math.Round(abs)
	if n < 1 {
		n = 1
	}
	return fmt.Sprintf("set this SDR's ppm to about %.0f or -%.0f (the sign is driver-specific: the right one brings the offset near 0)", n, n)
}

// noteCallClock feeds one finished call's carrier measurement to the clock
// watcher and logs the warning when the SDR's recent calls agree.
func (c *Composer) noteCallClock(carrier callCarrier, m carrierValues, trunked bool) {
	ppm, ok := carrierPPM(m.hz, carrier.freqHz)
	if !ok || carrier.sdrSerial == "" {
		return
	}
	r := clockReading{ppm: ppm, hz: m.hz, freqHz: carrier.freqHz, trunked: trunked,
		symPPM: m.symPPM, symErrPPM: m.symErrPPM, haveSym: m.haveSym}
	v, warn := c.clock.observe(carrier.sdrSerial, r, time.Now())
	if !warn {
		return
	}
	c.warnClock(carrier.sdrSerial, v)
}

// ControlSymbolTiming is a control channel's symbol-rate reading: the
// received symbol rate against the nominal one in ppm, the seconds of lock
// it was fitted over, and the reading's own error estimate.
type ControlSymbolTiming struct {
	PPM, SpanSeconds, ErrPPM float64
}

// NoteControlCarrier takes a locked control channel's carrier reading for
// the SDR that hosts it: the carrier's offset from the channel frequency,
// and its symbol timing (nil when the control channel's receiver does not
// measure it, or has not yet). The control channel is the one signal an SDR receives all day, so it
// settles a clock error when calls cannot: on an SDR that hosts no voice,
// and on one so far off that its voice chains never measure a carrier.
func (c *Composer) NoteControlCarrier(sdrSerial string, freqHz uint32, offsetHz float64, sym *ControlSymbolTiming) {
	ppm, ok := carrierPPM(offsetHz, freqHz)
	if !ok || sdrSerial == "" {
		return
	}
	r := clockReading{ppm: ppm, hz: offsetHz, freqHz: freqHz, trunked: true}
	if sym != nil && sym.SpanSeconds >= clockControlMinSpanS {
		r.symPPM, r.symErrPPM, r.haveSym = sym.PPM, sym.ErrPPM, true
	}
	v, warn := c.clock.observeControl(sdrSerial, r, time.Now())
	if !warn {
		return
	}
	c.warnClock(sdrSerial, v)
}

// warnClock logs a clock verdict for the SDR.
func (c *Composer) warnClock(serial string, v clockVerdict) {
	mhz := make([]string, len(v.freqsHz))
	for i, f := range v.freqsHz {
		mhz[i] = fmt.Sprintf("%.5f", float64(f)/1e6)
	}
	driver := ""
	if c.sdrDriver != nil {
		driver = c.sdrDriver(serial)
	}
	attrs := []any{"sdr", serial}
	if v.control {
		attrs = append(attrs, "source", "control channel")
	} else {
		attrs = append(attrs, "calls", v.calls)
	}
	attrs = append(attrs,
		"carrier_offset_ppm", math.Round(v.ppm*100)/100,
		"carrier_offset_hz", int(math.Round(v.hz)),
		"freqs_mhz", strings.Join(mhz, ","),
	)
	if v.haveSym {
		attrs = append(attrs, "symbol_timing_ppm", math.Round(v.symPPM*10)/10)
	}
	if c.sdrPPM != nil {
		if ppm, ok := c.sdrPPM(serial); ok {
			attrs = append(attrs, "ppm_configured", ppm)
		}
	}
	if driver != "" {
		attrs = append(attrs, "driver", driver)
	}
	what := "its recent calls' carriers all sat about the same ppm off frequency"
	if v.control {
		what = "its control channel's carrier sits off frequency"
	}
	if v.cause == clockCauseFrequency {
		// The carrier is off and the symbol rate is not: this SDR's
		// reference would have moved both. Sending the operator to sdr.ppm
		// would have them detune a good SDR.
		attrs = append(attrs, "remedy", "check the frequencies this SDR was given before touching its ppm: the system's band plan "+
			"or channel table, a control channel frequency typed off its channel, or a transmitter that is itself off frequency")
		c.log.Warn("composer: carriers on this SDR sit off frequency, but its clock does not look like the cause: "+what+
			", while the received symbol rate is on the nominal one, and an SDR whose reference is off shows the same ppm in both", attrs...)
		return
	}
	attrs = append(attrs, "remedy", clockRemedy(driver, v.ppm))
	msg := "composer: this SDR's clock looks off: " + what +
		", past what the receivers' fine carrier loops pull in, so decoding depends on each call's coarse acquisition"
	if v.cause == clockCauseSDR {
		msg += "; the received symbol rate is off by the same ppm, which a wrong frequency would not do"
	}
	if ppm, on := c.clockCorr.PPM(serial); on {
		// The SDR's wideband taps are already moved for it, so their calls
		// no longer hang on the coarse acquisition. The remedy stands:
		// nothing else this SDR feeds is corrected.
		attrs = append(attrs, "taps_follow_ppm", math.Round(ppm*100)/100)
		msg += ". Its wideband voice taps are being moved to follow the error its control channel measures (sdr.clock_correction), " +
			"so calls on them arrive centred; correct the SDR itself for everything else it feeds"
	}
	c.log.Warn(msg, attrs...)
}
