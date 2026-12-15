package composer

import (
	"log/slog"
	"math"
	"sort"
	"sync"
	"time"
)

// The clock correction (issue #1438).
//
// An SDR whose reference is off receives every channel off frequency by the
// channel's own frequency times the error. A control channel's receiver
// takes that in its stride (the wideband P25 Phase 1 control tap decodes the
// same from 8 kHz below to 8 kHz above), and it measures the offset to a few
// Hz while it does. A voice chain is far less tolerant: it starts at the
// grant, has to find the carrier afresh at every key-up, and the P25 Phase 2
// chain finds one only to about 3.4 kHz off, which is 4.4 ppm at 770 MHz.
// The reporter's uncalibrated Airspy Mini sat exactly there.
//
// So what the control channel has measured is handed to the voice taps that
// share its SDR (wbvoice.Options.ClockErrorPPM): each tap mixes by that much
// more, and the voice chain gets a centred carrier, as it would from a
// calibrated SDR.
//
// A control channel's carrier alone is not evidence of a clock error: a
// control channel typed off its true frequency reads the same, and moving
// every voice tap by a typing error would mistune channels that were right.
// The symbol timing tells the two apart (see clockCause): an SDR's one
// reference sets its tuning and its sample rate, so a clock error shows the
// same ppm in the received symbol rate, and a wrong frequency does not. A
// correction is therefore established only on the same verdict the clock
// warning needs (judgeClockCause says "the SDR"), which in turn needs a
// receiver that reports its symbol timing: P25 control channels today.
//
// Once established, the estimate follows the control channel's carrier for as
// long as the symbol timing does not contradict it, including back down
// toward zero, where the verdict by itself could no longer tell. It is the
// median of the last three readings: one reading that caught an estimator
// blip moves nothing, and a real step is followed on the second reading
// that shows it. It is held while the control channel is not decoding (a
// crystal does not jump), and dropped when two usable readings in a row have
// the symbol timing disagree with the carrier.

const (
	// clockCorrSourceStale is how long the control channel a correction
	// came from may go without a reading before another control channel on
	// the same SDR is listened to in its place. While the source reports,
	// others are ignored: two control channels would otherwise take turns
	// pulling the estimate between their own small frequency errors.
	clockCorrSourceStale = 30 * time.Second
	// clockCorrMedianOf is how many of the source's latest readings (one
	// every few seconds) the estimate is the median of.
	clockCorrMedianOf = 3
	// clockCorrReleaseAfter is how many readings in a row must contradict
	// an established correction (carrier and symbol rate no longer off by
	// the same ppm) before it is dropped. One can be the carrier estimate
	// jumping for a block.
	clockCorrReleaseAfter = 2
	// clockCorrMaxPPM bounds what is accepted as a clock error. Crystals
	// are tens of ppm off at worst.
	clockCorrMaxPPM = 50.0
	// clockCorrLogStepPPM is how far the estimate must move from the value
	// last logged before it is logged again.
	clockCorrLogStepPPM = 0.5
)

// ClockCorrection keeps, per physical SDR, the clock error its control
// channel has established. The daemon feeds it the control channels'
// readings (NoteControl) and gives each wideband voice tap its SDR's
// estimate (PPM). Switched off (SetEnabled, sdr.clock_correction: false) it
// establishes nothing and reports nothing; so does a nil *ClockCorrection.
type ClockCorrection struct {
	log *slog.Logger

	mu    sync.Mutex
	off   bool
	bySDR map[string]*sdrCorrection
}

type sdrCorrection struct {
	on  bool
	ppm float64
	// recent holds the source's latest readings, oldest first; ppm is
	// their median.
	recent [clockCorrMedianOf]float64
	// against counts the source's readings in a row that contradicted the
	// correction.
	against int
	// freqHz is the control channel the estimate follows, at the time of
	// its last reading.
	freqHz uint32
	at     time.Time
	// loggedPPM is the estimate when a line was last written.
	loggedPPM float64
}

// NewClockCorrection returns an empty tracker. log may be nil.
func NewClockCorrection(log *slog.Logger) *ClockCorrection {
	if log == nil {
		log = slog.Default()
	}
	return &ClockCorrection{log: log, bySDR: map[string]*sdrCorrection{}}
}

// SetEnabled switches the correction on or off. Switching it off forgets
// what was established: taps bound from then on sit on their nominal
// frequencies, and switching it back on starts from the control channels'
// next readings.
func (c *ClockCorrection) SetEnabled(on bool) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.off = !on
	if !on {
		c.bySDR = map[string]*sdrCorrection{}
	}
}

// PPM is the clock error established for the SDR, in parts per million
// (positive: it receives every carrier above its nominal frequency); ok is
// false while none is.
func (c *ClockCorrection) PPM(serial string) (ppm float64, ok bool) {
	if c == nil {
		return 0, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.bySDR[serial]
	if c.off || s == nil || !s.on {
		return 0, false
	}
	return s.ppm, true
}

// NoteControl takes one settled reading of a locked control channel on the
// SDR: the carrier's offset from the channel frequency (positive: above),
// and its symbol timing (nil when the receiver does not measure it, or has
// not yet).
func (c *ClockCorrection) NoteControl(serial string, freqHz uint32, offsetHz float64, sym *ControlSymbolTiming, now time.Time) {
	if c == nil || serial == "" || freqHz == 0 || math.IsNaN(offsetHz) || math.IsInf(offsetHz, 0) {
		return
	}
	ppm := offsetHz / float64(freqHz) * 1e6
	// Only a symbol timing reading tight enough to judge this carrier by
	// says anything; without one the estimate is held as it is.
	if sym == nil || sym.SpanSeconds < clockControlMinSpanS || math.IsNaN(sym.PPM) || sym.ErrPPM > clockSymTol(ppm) {
		return
	}
	agree := math.Abs(sym.PPM-ppm) <= clockSymTol(ppm)

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.off {
		return
	}
	s := c.bySDR[serial]
	if s == nil {
		s = &sdrCorrection{}
		c.bySDR[serial] = s
	}
	attrs := func() []any {
		return []any{
			"sdr", serial,
			"control_mhz", math.Round(float64(freqHz)/10) / 1e5,
			"carrier_offset_hz", int(math.Round(offsetHz)),
			"carrier_offset_ppm", math.Round(ppm*100) / 100,
			"symbol_timing_ppm", math.Round(sym.PPM*100) / 100,
			"symbol_timing_err_ppm", math.Round(sym.ErrPPM*100) / 100,
		}
	}

	if !s.on {
		if judgeClockCause(ppm, sym.PPM) != clockCauseSDR || math.Abs(ppm) > clockCorrMaxPPM {
			return
		}
		s.on, s.freqHz, s.at, s.loggedPPM, s.against = true, freqHz, now, ppm, 0
		s.restart(ppm)
		c.log.Info("sdr: this SDR's clock is off, and its voice taps now follow the error its control channel measures: "+
			"the control channel's carrier and its symbol rate are off by the same ppm, which a wrong frequency would not do. "+
			"Each tap is moved by its channel's frequency times that error, so voice arrives centred as it would from a calibrated SDR "+
			"(sdr.clock_correction: false leaves the taps on the nominal frequencies)",
			append(attrs(), "clock_ppm", math.Round(ppm*100)/100)...)
		return
	}

	// Another control channel on the same SDR, while the one the estimate
	// follows is still reporting: not its turn.
	if freqHz != s.freqHz && now.Sub(s.at) < clockCorrSourceStale {
		return
	}
	if !agree || math.Abs(ppm) > clockCorrMaxPPM {
		s.at = now
		if s.against++; s.against < clockCorrReleaseAfter {
			return
		}
		s.on = false
		c.log.Info("sdr: voice taps on this SDR are back on their nominal frequencies: its control channel's carrier and symbol rate "+
			"no longer read the same error, so the carrier offset is not (or no longer only) this SDR's clock",
			append(attrs(), "clock_ppm_was", math.Round(s.ppm*100)/100)...)
		return
	}
	s.against = 0
	if freqHz != s.freqHz {
		// A new source (the control hunt moved on): its reading is as good
		// as the old one's, so take it whole.
		s.freqHz = freqHz
		s.restart(ppm)
	} else {
		s.take(ppm)
	}
	s.at = now
	if math.Abs(s.ppm-s.loggedPPM) >= clockCorrLogStepPPM {
		s.loggedPPM = s.ppm
		c.log.Info("sdr: this SDR's clock error has moved; its voice taps follow",
			append(attrs(), "clock_ppm", math.Round(s.ppm*100)/100)...)
	}
}

// restart makes ppm the whole history: the reading a correction was
// established on, or a new source's first.
func (s *sdrCorrection) restart(ppm float64) {
	for i := range s.recent {
		s.recent[i] = ppm
	}
	s.ppm = ppm
}

// take adds the source's next reading and re-reads the median.
func (s *sdrCorrection) take(ppm float64) {
	copy(s.recent[:], s.recent[1:])
	s.recent[len(s.recent)-1] = ppm
	sorted := s.recent
	sort.Float64s(sorted[:])
	s.ppm = sorted[len(sorted)/2]
}
