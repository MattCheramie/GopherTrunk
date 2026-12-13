package sync

import "math"

// ClockRate measures the symbol rate a timing loop recovered against the
// nominal one, from the loop's own bookkeeping (issue #1438).
//
// A timing loop (MuellerMuller, Gardner) emits one symbol per nominal period
// plus or minus what its error term moved it by. Each of those moves is
// noise, but they add up to the truth: over a stretch the loop stayed locked
// with no slip, the sample position of its next symbol instant advances by
// exactly the received symbol period for every symbol it emitted. So a line
// fitted through (symbols emitted, position of the next symbol instant) has
// the received period as its slope, to a precision set by the loop's phase
// jitter and the length of the stretch. Measured on the Mueller-Müller loop
// with random four-level symbols (clock_rate_test.go): about 4 ppm (one
// sigma) from one second at 4800 baud, 0.3 ppm from five seconds, falling
// with the length to the power 1.5. A caller should not report a stretch
// shorter than a few seconds.
//
// What the caller must guarantee is that every point comes from one locked
// stretch on a carrier. A loop that ran on noise between two points, was
// re-seeded (SetPhase), reset, or slipped a symbol puts a step in the line.
// Reset starts a new stretch.
//
// The points are fitted as the drift from the nominal period, in samples,
// so the sums stay small however long the stretch is.
type ClockRate struct {
	nominal float64 // samples per symbol the loop was built for

	have       bool
	n0         int64   // first point
	p0         float64 // first point
	lastX      float64 // symbols since the first point, at the last point
	k          float64 // points
	sx, sy     float64
	sxx, sxy   float64
	spanSample float64
}

// NewClockRate returns a meter for a loop whose nominal period is sps
// samples per symbol.
func NewClockRate(sps float64) *ClockRate {
	return &ClockRate{nominal: sps}
}

// Reset forgets the stretch.
func (c *ClockRate) Reset() {
	*c = ClockRate{nominal: c.nominal}
}

// Add takes one point: symbols, how many symbols the loop has emitted, and
// pos, the sample position of its next symbol instant (samples processed so
// far plus the loop's Mu). A point whose symbol count does not exceed the
// last one is ignored.
func (c *ClockRate) Add(symbols int64, pos float64) {
	if math.IsNaN(pos) || math.IsInf(pos, 0) {
		return
	}
	if !c.have {
		c.have = true
		c.n0, c.p0 = symbols, pos
		c.k = 1
		return
	}
	x := float64(symbols - c.n0)
	if x <= c.lastX {
		return
	}
	// Drift from the nominal period: 0 on a loop that needed no correction.
	y := (pos - c.p0) - x*c.nominal
	c.lastX = x
	c.k++
	c.sx += x
	c.sy += y
	c.sxx += x * x
	c.sxy += x * y
	c.spanSample = pos - c.p0
}

// SpanSamples is the length of the stretch so far, in samples.
func (c *ClockRate) SpanSamples() float64 { return c.spanSample }

// Points is how many points the stretch holds.
func (c *ClockRate) Points() int { return int(c.k) }

// PPM is the received symbol rate against the nominal one in parts per
// million, positive when symbols arrive faster than the loop was built for
// (fewer samples per symbol). ok is false until the stretch holds three
// points.
//
// Read against a carrier offset in ppm: an SDR whose one reference clock
// runs slow tunes low, so every carrier reads high by that many ppm, and it
// samples slow, so every symbol clock reads fast by the same number. A
// transmitter that is off frequency, or a grant resolved to the wrong
// frequency, moves the carrier and leaves the symbol rate where it was.
func (c *ClockRate) PPM() (ppm float64, ok bool) {
	if c.k < 3 {
		return 0, false
	}
	den := c.k*c.sxx - c.sx*c.sx
	if den <= 0 {
		return 0, false
	}
	slope := (c.k*c.sxy - c.sx*c.sy) / den // samples of drift per symbol
	period := c.nominal + slope
	if period <= 0 {
		return 0, false
	}
	return (c.nominal/period - 1) * 1e6, true
}

// A ClockRateTracker's timings. A first-order timing loop follows a rate
// offset with a standing phase lag that takes a while to build (about 0.5 s
// on the P25 Phase 2 Gardner loop at its production gain), and a line fitted
// while it builds reads low: a true 30 ppm read 20.6 from a stretch starting
// 0.2 s after lock and 29.6 from one starting 1 s after it. So a stretch's
// first clockSettleSeconds are left out. The last clockHoldbackSeconds are
// held back as well, because whatever tells the caller the carrier has gone
// (a framer falling off its grid, voice frames stopping) says so late, and
// the loop ran on noise in between.
const (
	clockSettleSeconds   = 1.5
	clockHoldbackSeconds = 0.75
	clockPointSeconds    = 0.05
	// clockGapSeconds: observations further apart than this are two
	// stretches. A caller that observes only while it decodes (once per
	// voice frame, say) went quiet because the carrier did, and the loop
	// ran on noise meanwhile.
	clockGapSeconds = 0.4
	// ClockRateMinSpanSeconds is the shortest stretch a tracker reports.
	ClockRateMinSpanSeconds = 3.0
	// clockMaxFitPoints bounds the points kept for the error estimate; a
	// stretch that outgrows it keeps every other point and takes new ones
	// half as often.
	clockMaxFitPoints = 2400
)

// A reading's error estimate (ClockReading.ErrPPM). The fitted line says
// nothing about how far to trust it, and the cases that matter are the ones
// a straight-line fit hides: a loop wandering on a weak signal (the C4FM
// Mueller-Müller loop read a true 0 ppm as up to ±6 from 5 s at 17 dB C/N,
// against ±0.9 at 37 dB), a slipped symbol, and a step where samples went
// missing upstream and nobody said so (one 16 KiB chunk lost from the
// middle of a 9.5 s stretch read 0 ppm as -10). All of them bend the drift
// away from a line slowly, so the estimate is taken from the stretch cut
// into consecutive segments: the scatter of the segment means about their
// own line gives the slope's standard error, with the point-to-point jitter
// averaged out of it and the slow part left in. Eight segments and four are
// both tried (shorter segments miss a wander slower than themselves) and
// the larger error kept.
//
// ErrPPM is clockErrSigmas of those standard errors. Measured on both P25
// receivers over 150 s streams at seven noise levels, cut into 5, 10 and
// 30 s stretches, the error of a reading was 1 to 2.5 standard errors (one
// sigma) wherever the loop held, and a step in the middle of a stretch
// biases the slope by 4.2. It is never reported below clockErrFloorPPM: a
// transmitter's own symbol clock, and the 2 % a loop reads short of a large
// offset, are not in the scatter.
const (
	clockErrSigmas   = 5.0
	clockErrFloorPPM = 0.2
)

// ClockReading is a tracker's symbol-rate reading.
type ClockReading struct {
	// PPM is the received symbol rate against the nominal one (see
	// ClockRate.PPM for the sign).
	PPM float64
	// SpanSeconds is the length of the stretch it was fitted over.
	SpanSeconds float64
	// ErrPPM is the reading's own error estimate: PPM is not known better
	// than this, whatever the length of the stretch. A consumer comparing
	// the reading with something should ask for ErrPPM under its tolerance.
	ErrPPM float64
}

// ClockRateTracker feeds a ClockRate from a running timing loop and keeps
// the reading of its best stretch. The caller hands it the loop's bookkeeping
// after each block (Observe) and says when the loop was re-seeded or reset,
// or samples were lost upstream (Break); the tracker takes care of settling
// time, of the tail a carrier loss leaves, of starting over when the loop
// was not on a carrier, and of saying how far each reading can be trusted.
type ClockRateTracker struct {
	rateHz float64
	sps    float64
	// window is the longest stretch fitted as one line, in samples; 0 for
	// no limit. A windowed tracker reports its latest full window (a control
	// channel locked for hours should report its clock now, not the mean
	// since it locked); an unwindowed one reports the stretch with the
	// smallest error estimate.
	window float64

	cur      *ClockRate
	started  bool
	startPos float64
	pointPos float64
	lastPos  float64
	lastSyms int64
	pend     []clockPoint
	// fit holds the points of the current stretch that went into cur, for
	// the error estimate; every is the spacing new points are taken at.
	fit       []clockPoint
	every     float64 // samples
	errAt     int     // len(fit) the cached estimate was made at
	errPPM    float64
	errOK     bool
	done      ClockReading
	doneSpan  float64 // samples
	haveDone  bool
	havePoint bool
}

type clockPoint struct {
	syms int64
	pos  float64
}

// NewClockRateTracker returns a tracker for a loop running at sampleRateHz
// with a nominal period of sps samples per symbol. windowSeconds bounds the
// stretch fitted as one line (0: no bound).
func NewClockRateTracker(sampleRateHz, sps, windowSeconds float64) *ClockRateTracker {
	return &ClockRateTracker{rateHz: sampleRateHz, sps: sps, window: windowSeconds * sampleRateHz,
		cur: NewClockRate(sps), every: clockPointSeconds * sampleRateHz}
}

// Observe takes the loop's bookkeeping after a block: symbols emitted so
// far, the sample position of its next symbol instant, and whether the loop
// is on a carrier it is known to be locked to. An unlocked block ends the
// stretch.
func (t *ClockRateTracker) Observe(symbols int64, pos float64, locked bool) {
	if !locked || symbols < t.lastSyms || pos < t.lastPos || (t.started && pos-t.lastPos > clockGapSeconds*t.rateHz) {
		t.Break()
		if !locked {
			return
		}
	}
	t.lastSyms, t.lastPos = symbols, pos
	if !t.started {
		t.started, t.startPos = true, pos
	}
	if pos-t.startPos < clockSettleSeconds*t.rateHz {
		return
	}
	if t.havePoint && pos-t.pointPos < t.every {
		return
	}
	t.havePoint, t.pointPos = true, pos
	t.pend = append(t.pend, clockPoint{symbols, pos})
	hold := clockHoldbackSeconds * t.rateHz
	n := 0
	for n < len(t.pend) && t.pend[n].pos <= pos-hold {
		t.cur.Add(t.pend[n].syms, t.pend[n].pos)
		t.fit = append(t.fit, t.pend[n])
		n++
	}
	if len(t.fit) > clockMaxFitPoints {
		half := t.fit[:0]
		for i := 0; i < len(t.fit); i += 2 {
			half = append(half, t.fit[i])
		}
		t.fit, t.every, t.errAt = half, 2*t.every, 0
	}
	if n > 0 {
		t.pend = append(t.pend[:0], t.pend[n:]...)
	}
	if t.window > 0 && t.cur.SpanSamples() >= t.window {
		// A full window: report it and start the next one where this one
		// ended. The loop is still locked, so nothing has to settle.
		t.finish()
		t.cur.Reset()
		t.resetFit()
	}
}

func (t *ClockRateTracker) resetFit() {
	t.fit, t.errAt, t.errOK = t.fit[:0], 0, false
	t.every = clockPointSeconds * t.rateHz
}

// Break ends the stretch: the loop was re-seeded or reset, the caller knows
// of lost samples, or it knows the loop slipped. Points still held back are
// dropped.
func (t *ClockRateTracker) Break() {
	t.finish()
	t.cur.Reset()
	t.resetFit()
	t.pend = t.pend[:0]
	t.started, t.havePoint = false, false
	t.lastSyms, t.lastPos = 0, 0
}

// Reset forgets every stretch and reading.
func (t *ClockRateTracker) Reset() {
	t.Break()
	t.haveDone = false
}

// current is the reading of the stretch being fitted; ok is false until it
// is ClockRateMinSpanSeconds long and its error can be estimated.
func (t *ClockRateTracker) current() (ClockReading, bool) {
	span := t.cur.SpanSamples()
	if span < ClockRateMinSpanSeconds*t.rateHz {
		return ClockReading{}, false
	}
	ppm, ok := t.cur.PPM()
	if !ok {
		return ClockReading{}, false
	}
	if t.errAt != len(t.fit) {
		t.errAt = len(t.fit)
		t.errPPM, t.errOK = t.fitErrPPM()
	}
	if !t.errOK {
		return ClockReading{}, false
	}
	return ClockReading{PPM: ppm, SpanSeconds: span / t.rateHz, ErrPPM: t.errPPM}, true
}

// finish keeps the current stretch's reading: always for a windowed
// tracker (the latest window is the one wanted), and for an unwindowed one
// when it is better than the one kept.
func (t *ClockRateTracker) finish() {
	r, ok := t.current()
	if !ok {
		return
	}
	if t.window == 0 && t.haveDone && r.ErrPPM >= t.done.ErrPPM {
		return
	}
	t.done, t.doneSpan, t.haveDone = r, t.cur.SpanSamples(), true
}

// Reading is the tracker's symbol-rate reading; ok is false until a stretch
// of ClockRateMinSpanSeconds has been fitted. A windowed tracker reports
// its latest full window, and the window being filled until there is one;
// an unwindowed tracker the stretch with the smallest error estimate.
func (t *ClockRateTracker) Reading() (ClockReading, bool) {
	cur, ok := t.current()
	switch {
	case !ok:
	case !t.haveDone, t.window == 0 && cur.ErrPPM < t.done.ErrPPM:
		return cur, true
	}
	return t.done, t.haveDone
}

// fitErrPPM is the current stretch's error estimate (see clockErrSigmas).
func (t *ClockRateTracker) fitErrPPM() (float64, bool) {
	se8, ok8 := t.segmentSE(8)
	se4, ok4 := t.segmentSE(4)
	if !ok4 {
		return 0, false
	}
	se := se4
	if ok8 && se8 > se {
		se = se8
	}
	return math.Max(clockErrFloorPPM, clockErrSigmas*se*1e6), true
}

// segmentSE cuts the stretch's points into m consecutive segments of equal
// length and returns the standard error of the slope of the line through
// the segments' mean drift, in samples of drift per sample. ok is false
// when a segment holds no point.
func (t *ClockRateTracker) segmentSE(m int) (float64, bool) {
	n := len(t.fit)
	if n < 2*m {
		return 0, false
	}
	p0 := t.fit[0]
	w := (t.fit[n-1].pos - p0.pos) / float64(m)
	if w <= 0 {
		return 0, false
	}
	var mx, my, cnt [8]float64
	for _, p := range t.fit {
		k := int((p.pos - p0.pos) / w)
		if k >= m {
			k = m - 1
		}
		x := p.pos - p0.pos
		mx[k] += x
		my[k] += x - float64(p.syms-p0.syms)*t.sps
		cnt[k]++
	}
	var ax, ay float64
	for k := 0; k < m; k++ {
		if cnt[k] == 0 {
			return 0, false
		}
		mx[k] /= cnt[k]
		my[k] /= cnt[k]
		ax += mx[k]
		ay += my[k]
	}
	ax /= float64(m)
	ay /= float64(m)
	var cxx, cxy, cyy float64
	for k := 0; k < m; k++ {
		cxx += (mx[k] - ax) * (mx[k] - ax)
		cxy += (mx[k] - ax) * (my[k] - ay)
		cyy += (my[k] - ay) * (my[k] - ay)
	}
	if cxx <= 0 {
		return 0, false
	}
	rss := cyy - cxy*cxy/cxx
	if rss < 0 {
		rss = 0
	}
	return math.Sqrt(rss / float64(m-2) / cxx), true
}

// FrameEvidence says whether a timing loop is on its carrier from a
// cumulative count of decoded frames, for a ClockRateTracker fed from a
// receiver that has no framer to ask: a frame decoded within the last
// clockGapSeconds vouches for the loop, and nothing else does (a control
// channel's lock outlives its carrier by seconds, and the loop coasts on
// noise meanwhile).
type FrameEvidence struct {
	window float64 // samples
	count  int64
	pos    float64
	have   bool
}

// NewFrameEvidence returns the evidence for a loop at sampleRateHz.
func NewFrameEvidence(sampleRateHz float64) *FrameEvidence {
	return &FrameEvidence{window: clockGapSeconds * sampleRateHz}
}

// OnCarrier takes the decoded-frame count and the loop's position after a
// block and reports whether a frame was decoded recently enough. The first
// call only records the count: frames decoded before it say nothing about
// now.
func (e *FrameEvidence) OnCarrier(decoded int64, pos float64) bool {
	switch {
	case !e.have:
		e.count, e.have = decoded, true
		e.pos = pos - e.window // no evidence yet
	case decoded != e.count:
		e.count, e.pos = decoded, pos
	}
	return pos-e.pos < e.window
}
