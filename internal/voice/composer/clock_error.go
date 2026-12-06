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
)

// clockReading is one call's carrier measurement.
type clockReading struct {
	ppm, hz float64
	freqHz  uint32
	// trunked: the call was granted by a control channel, so its
	// transmitter is a site's repeater.
	trunked bool
}

// clockVerdict is what the watcher found for one SDR.
type clockVerdict struct {
	calls   int
	ppm, hz float64 // the median call's
	freqsHz []uint32
}

type sdrClock struct {
	recent    []clockReading
	warned    bool
	warnedAt  time.Time
	warnedPPM float64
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
	if s.warned && now.Sub(s.warnedAt) < clockRewarn && math.Abs(med-s.warnedPPM) < tol {
		return clockVerdict{}, false
	}
	s.warned, s.warnedAt, s.warnedPPM = true, now, med
	v := clockVerdict{calls: len(s.recent), ppm: med, hz: medHz}
	for f := range freqs {
		v.freqsHz = append(v.freqsHz, f)
	}
	sort.Slice(v.freqsHz, func(i, j int) bool { return v.freqsHz[i] < v.freqsHz[j] })
	return v, true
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
func (c *Composer) noteCallClock(carrier callCarrier, hz float64, trunked bool) {
	ppm, ok := carrierPPM(hz, carrier.freqHz)
	if !ok || carrier.sdrSerial == "" {
		return
	}
	v, warn := c.clock.observe(carrier.sdrSerial, clockReading{ppm: ppm, hz: hz, freqHz: carrier.freqHz, trunked: trunked}, time.Now())
	if !warn {
		return
	}
	mhz := make([]string, len(v.freqsHz))
	for i, f := range v.freqsHz {
		mhz[i] = fmt.Sprintf("%.5f", float64(f)/1e6)
	}
	driver := ""
	if c.sdrDriver != nil {
		driver = c.sdrDriver(carrier.sdrSerial)
	}
	attrs := []any{
		"sdr", carrier.sdrSerial,
		"calls", v.calls,
		"carrier_offset_ppm", math.Round(v.ppm*100) / 100,
		"carrier_offset_hz", int(math.Round(v.hz)),
		"freqs_mhz", strings.Join(mhz, ","),
	}
	if carrier.havePPM {
		attrs = append(attrs, "ppm_configured", carrier.ppm)
	}
	if driver != "" {
		attrs = append(attrs, "driver", driver)
	}
	attrs = append(attrs, "remedy", clockRemedy(driver, v.ppm))
	c.log.Warn("composer: this SDR's clock looks off: its recent calls' carriers all sat about the same ppm off frequency, "+
		"past what the receivers' fine carrier loops pull in, so decoding depends on each call's coarse acquisition", attrs...)
}
