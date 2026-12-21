package espsdr

import (
	"fmt"
	"math"
	"slices"
)

// The streaming firmware reports no version, and builds before
// 8 November 2026 (ESP-SDR issue #21, fixed by commits ddc31f9 and
// 89193f1) delivered part of every 2016-sample DMA block one 16128-sample
// ring lap late at 20 and 40 MS/s, with every drop counter at zero: about
// 19 % of the samples at 40 MS/s. A stream that is merely late in places
// holds no duplicate a host could find, so the check looks for something
// else those builds did. Until 89193f1 the PHY's packet-search watchdog
// reset the baseband every ~139 ms, and the converter's output held one
// I/Q value for about 1.7 µs each time; the same commit turned the
// watchdog off. A stream that holds one value that long, again and again,
// comes from a build that also has the misplaced samples.
const (
	// s31HoldSeconds is how long the old builds held one value.
	s31HoldSeconds = 1.7e-6
	// s31HoldPeriodSeconds is how often they did.
	s31HoldPeriodSeconds = 0.139
	// s31HoldShare is the share of a hold a run must reach to count.
	s31HoldShare = 0.6
	// s31HoldMinRun is the shortest run that can be told from noise; at 4
	// and 8 MS/s a hold is too few samples, and the check says so.
	s31HoldMinRun = 8
	// s31CheckSeconds is how much stream the check judges: room for about
	// seven holds.
	s31CheckSeconds = 1.0
	// s31CheckBlockSeconds is the block over which the chance of a repeat
	// is measured.
	s31CheckBlockSeconds = 0.001
	// s31HoldsToFlag is how many holds make the verdict.
	s31HoldsToFlag = 3
	// s31ChanceLimit is how many runs of that length noise may be expected
	// to make by chance in the judged stream before the check gives no
	// verdict.
	s31ChanceLimit = 0.01
)

// StreamCheck is the verdict of the check on a stream's first second.
type StreamCheck int

const (
	// StreamCheckPending: not enough stream judged yet.
	StreamCheckPending StreamCheck = iota
	// StreamCheckPassed: no hold seen where one would show.
	StreamCheckPassed
	// StreamCheckOldFirmware: the holds of a build before 8 November 2026.
	StreamCheckOldFirmware
	// StreamCheckInconclusive: the rate is too low, or the stream too
	// quiet, for a hold to stand out from chance.
	StreamCheckInconclusive
)

func (c StreamCheck) String() string {
	switch c {
	case StreamCheckPassed:
		return "passed"
	case StreamCheckOldFirmware:
		return "old firmware"
	case StreamCheckInconclusive:
		return "inconclusive"
	}
	return "pending"
}

// StreamCheckResult is what the check found.
type StreamCheckResult struct {
	Verdict StreamCheck
	// Holds is how many held values were found; SpacingSeconds the median
	// time between them (0 with fewer than two).
	Holds          int
	SpacingSeconds float64
	// HoldSamples is the shortest run that counted as a hold.
	HoldSamples int
	// Seconds is how much stream was judged.
	Seconds float64
	// Why says what the verdict rests on.
	Why string
}

// holdCheck runs over the stream's raw samples, before any correction.
type holdCheck struct {
	rate    uint32
	minRun  int
	want    uint64 // samples to judge
	covered uint64 // samples judged

	have     bool
	last     uint16
	run      int
	runStart uint64 // covered count at the run's first sample

	block, blockEq int
	blockLen       int
	maxRepeat      float64 // the highest block share of a sample repeating the one before

	holds  []uint64
	result StreamCheckResult
}

func newHoldCheck(rate uint32) *holdCheck { return newHoldCheckFor(rate, s31CheckSeconds) }

// newHoldCheckFor judges seconds of stream.
func newHoldCheckFor(rate uint32, seconds float64) *holdCheck {
	hold := s31HoldSeconds * float64(rate)
	return &holdCheck{
		rate:     rate,
		minRun:   int(s31HoldShare * hold),
		want:     uint64(seconds * float64(rate)),
		blockLen: max(1, int(s31CheckBlockSeconds*float64(rate))),
	}
}

// done reports whether the check has its verdict.
func (c *holdCheck) done() bool { return c.result.Verdict != StreamCheckPending }

// gap tells the check that the samples it gets next do not follow the
// last ones.
func (c *holdCheck) gap() {
	c.endRun()
	c.have = false
}

// feed takes one packet's raw (I, Q) bytes.
func (c *holdCheck) feed(iq []byte) {
	if c.done() {
		return
	}
	for i := 0; i+1 < len(iq); i += 2 {
		v := uint16(iq[i]) | uint16(iq[i+1])<<8
		if c.have && v == c.last {
			c.run++
			c.blockEq++
		} else {
			c.endRun()
			c.run, c.runStart, c.last, c.have = 1, c.covered, v, true
		}
		c.covered++
		if c.block++; c.block == c.blockLen {
			c.maxRepeat = max(c.maxRepeat, float64(c.blockEq)/float64(c.block))
			c.block, c.blockEq = 0, 0
		}
		if c.covered >= c.want {
			c.endRun()
			c.finish()
			return
		}
	}
}

// endRun counts the run that just ended when it is a hold. A value at the
// converter's rail is left out: a strong signal holds both components
// there for as long as it stays beyond full scale.
func (c *holdCheck) endRun() {
	if !c.have || c.run < max(c.minRun, s31HoldMinRun) {
		return
	}
	i, q := int8(c.last), int8(c.last>>8)
	if i == 127 || i == -128 || q == 127 || q == -128 {
		return
	}
	c.holds = append(c.holds, c.runStart)
	c.run = 0
}

func (c *holdCheck) finish() {
	r := &c.result
	r.Holds, r.HoldSamples = len(c.holds), max(c.minRun, s31HoldMinRun)
	r.Seconds = float64(c.covered) / float64(c.rate)
	if len(c.holds) >= 2 {
		gaps := make([]float64, 0, len(c.holds)-1)
		for k := 1; k < len(c.holds); k++ {
			gaps = append(gaps, float64(c.holds[k]-c.holds[k-1])/float64(c.rate))
		}
		slices.Sort(gaps)
		r.SpacingSeconds = gaps[len(gaps)/2]
	}
	if c.minRun < s31HoldMinRun {
		r.Verdict = StreamCheckInconclusive
		r.Why = fmt.Sprintf("at %s a 1.7 µs hold is %.0f samples, too few to tell from noise; run the check at 16 MS/s or more",
			formatRate(c.rate), s31HoldSeconds*float64(c.rate))
		return
	}
	// The chance that noise repeats one value for a whole hold, judged by
	// the block where samples repeated most often.
	chance := float64(c.covered) * math.Pow(c.maxRepeat, float64(r.HoldSamples-1))
	if chance > s31ChanceLimit {
		r.Verdict = StreamCheckInconclusive
		r.Why = fmt.Sprintf("the stream is too quiet to judge: in its busiest millisecond for repeats %.0f %% of the samples repeated the one before, so noise alone could hold one value for %d samples; raise the gain or tune where there is a signal",
			100*c.maxRepeat, r.HoldSamples)
		return
	}
	if len(c.holds) >= s31HoldsToFlag {
		r.Verdict = StreamCheckOldFirmware
		r.Why = fmt.Sprintf("the stream held one I/Q value for %d samples or more %d times in %.1f s (median %.0f ms apart), as builds before 8 November 2026 do every ~%.0f ms",
			r.HoldSamples, len(c.holds), r.Seconds, 1000*r.SpacingSeconds, 1000*s31HoldPeriodSeconds)
		return
	}
	r.Verdict = StreamCheckPassed
	r.Why = fmt.Sprintf("no 1.7 µs hold in %.1f s of stream (%d found, %d would mark a build before 8 November 2026)", r.Seconds, len(c.holds), s31HoldsToFlag)
}

// OldFirmwareWarning is the warning for a stream whose check found the
// holds.
func (r StreamCheckResult) OldFirmwareWarning(addr string) string {
	return fmt.Sprintf("the ESP32-S31 at %s looks like streaming firmware built before 8 November 2026: %s. Those builds also deliver part of every DMA block a ring lap late without counting it "+
		"(ESP-SDR issue #21), which leaves a spectrum looking normal but ruins demodulation: update the board's esp32s31-stream firmware", addr, r.Why)
}
