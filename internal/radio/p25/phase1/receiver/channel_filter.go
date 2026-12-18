package receiver

import (
	"math"

	"github.com/MattCheramie/GopherTrunk/internal/dsp"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/filter"
)

// ChannelCutoffHz is the one-sided cutoff of the optional channel-select
// low-pass (Options.EnableChannelFilter): half the 12.5 kHz P25 channel
// spacing, the same cutoff the P25 Phase 1 voice front end uses. The
// control-channel callers hand the receiver a 48 kHz stream that passes
// about ±24 kHz, two 12.5 kHz neighbours either side, and an FM
// discriminator neither rejects that noise nor separates two carriers of
// comparable power.
const ChannelCutoffHz = 6250.0

// channelFilterSpanSymbols sets the channel-select FIR length to
// 2*span*sps+1 taps (181 at 48 kHz): a Kaiser skirt about 1.5 kHz wide,
// with the 12.5 kHz neighbour more than 80 dB down. Same length and shape
// as the DMR receiver's channel filter.
const channelFilterSpanSymbols = 9

// channelFilterBeta is the Kaiser shape of the channel-select FIR.
const channelFilterBeta = 8.6

// The filter must follow the carrier. Without it the receiver tolerates a
// large tuner error, because an offset is only DC after the discriminator
// and CoarseAFC removes it. A fixed ±6.25 kHz filter ahead of the
// discriminator cuts the carrier's far sideband instead. Over the nine MMR
// real-air captures (TSBKs, unfiltered / fixed filter / following): clean at
// 6 kHz 344 / 0 / 333; with noise at -3 dB, at 4 kHz 2 / 172 / 326 and at
// 6 kHz 0 / 0 / 314. So a centering NCO ahead of the filter takes over the
// offset CoarseAFC measures once it is clearly a carrier offset and not
// noise. A step costs nothing measurable once compensate removes the
// transient (before it, each step cost about 2 TSBKs per capture).
//
// Two windows average CoarseAFC's residual side by side; either one moves
// the NCO. On noise alone their means spread 166 Hz (short) and 59 Hz
// (long), white or real receiver noise alike, and no step ever happened in
// 300 s of white noise or on the real captures' empty spectrum. The
// thresholds sit 12 and 17 sigma above those spreads.
const (
	// followBlockSeconds is the processing block when the filter is on
	// (10 ms). Blocks are cut on absolute sample boundaries, so the output
	// does not depend on how the caller chunks its IQ.
	followBlockSeconds = 0.010

	// followShortSeconds / followShortHz catch a large offset fast: a
	// carrier 3 kHz or more off is pulled in within about 0.1 s (the real
	// captures are 1.09 s grabs, so a 0.5 s first look would cost half of
	// each one).
	followShortSeconds = 0.05
	followShortHz      = 2000.0

	// followLongSeconds / followLongHz centre a smaller offset. Below 1 kHz
	// the fixed filter decodes as well as centered, so it is left alone.
	followLongSeconds = 0.5
	followLongHz      = 1000.0

	// followSettleSeconds is how long after a step the windows ignore
	// CoarseAFC while it re-measures the residual with more of the carrier
	// inside the filter.
	followSettleSeconds = 0.030

	// followMaxHz bounds the NCO: the pull-in range measured on the real
	// captures (clean, 10 kHz pulls in; 12 kHz does not, as the carrier
	// then lies wholly outside the filter and nothing reaches CoarseAFC).
	followMaxHz = 10_000.0
)

// channelFilter is the centering NCO plus channel-select FIR the C4FM path
// runs ahead of the FM discriminator when Options.EnableChannelFilter is set.
type channelFilter struct {
	rate float64

	fir    *filter.FIR
	nco    *dsp.NCO
	freqHz float64 // NCO frequency: the carrier offset it removes
	mixed  []complex64
	out    []complex64

	blockLen   int // samples per processing block
	blockFill  int // samples into the current block
	settleLen  int // samples to skip after a step
	settleLeft int
	short      followWindow
	long       followWindow
	steps      int

	// A step reaches the matched-filter output through the FIR and the
	// matched filter, not at once. remain[i] is the fraction of a step not
	// yet through both filters i samples after it, and pendHz/pendIdx the
	// step being compensated (see compensate).
	remain  []float32
	pendHz  float64
	pendIdx int
}

// followWindow averages the residual offset, weighted by samples.
type followWindow struct {
	len   int     // window length, samples
	thrHz float64 // |mean| above this moves the NCO
	sum   float64 // Σ residualHz · samples
	n     int
}

// add folds in n samples at residualHz and returns the window mean and true
// when the window is full (and restarts it).
func (w *followWindow) add(residualHz float64, n int) (float64, bool) {
	w.sum += residualHz * float64(n)
	w.n += n
	if w.n < w.len {
		return 0, false
	}
	mean := w.sum / float64(w.n)
	w.sum, w.n = 0, 0
	return mean, true
}

func (w *followWindow) clear() { w.sum, w.n = 0, 0 }

func newChannelFilter(sampleRateHz float64, sps float64) *channelFilter {
	ft := filter.LowpassKaiser(2*channelFilterSpanSymbols*int(sps+0.5)+1, ChannelCutoffHz/sampleRateHz, channelFilterBeta)
	cf := &channelFilter{
		rate:      sampleRateHz,
		fir:       filter.NewFIR(ft),
		nco:       dsp.NewNCO(0, sampleRateHz),
		blockLen:  max(1, int(math.Round(followBlockSeconds*sampleRateHz))),
		settleLen: int(math.Round(followSettleSeconds * sampleRateHz)),
		short:     followWindow{len: int(math.Round(followShortSeconds * sampleRateHz)), thrHz: followShortHz},
		long:      followWindow{len: int(math.Round(followLongSeconds * sampleRateHz)), thrHz: followLongHz},
	}
	cf.fir.EnableFolded()
	// The frequency step through FIR and matched filter is the running sum
	// of the two filters' combined impulse response (instantaneous
	// frequency treated as linear through the filters, which holds while
	// the carrier sits inside the passband).
	mt := demod.P25C4FMRxTaps(sampleRateHz)
	h := make([]float64, len(ft)+len(mt)-1)
	var total float64
	for i, a := range ft {
		for j, b := range mt {
			h[i+j] += float64(a) * float64(b)
			total += float64(a) * float64(b)
		}
	}
	cf.remain = make([]float32, len(h))
	var acc float64
	for i, v := range h {
		acc += v
		cf.remain[i] = float32(1 - acc/total)
	}
	return cf
}

// compensate corrects matched-filter output for a step still passing
// through the filters. At a step CoarseAFC's estimate drops by the step at
// once while the shift reaches the matched filter's output over
// len(remain) samples; the part not yet through is added back here, ahead
// of CoarseAFC. hzToAFC converts Hz to CoarseAFC units.
func (cf *channelFilter) compensate(buf []float32, hzToAFC float64) {
	if cf.pendHz == 0 {
		return
	}
	a := cf.pendHz * hzToAFC
	for i := range buf {
		if cf.pendIdx >= len(cf.remain) {
			cf.pendHz = 0
			return
		}
		buf[i] -= float32(a) * cf.remain[cf.pendIdx]
		cf.pendIdx++
	}
}

// apply de-rotates iq by the NCO and channel-filters it. The mix is skipped
// while the NCO sits at exactly 0 Hz, so a centered carrier costs only the
// FIR. The returned slice is reused across calls.
func (cf *channelFilter) apply(iq []complex64) []complex64 {
	src := iq
	if cf.freqHz != 0 {
		cf.mixed = cf.nco.Mix(cf.mixed, iq)
		src = cf.mixed
	}
	cf.out = cf.fir.Process(cf.out, src)
	return cf.out
}

// observe feeds one block's CoarseAFC residual (Hz, n samples) into the
// windows. It returns the step, in Hz, the NCO took (0 when it did not
// move); the caller removes the same amount from CoarseAFC.
func (cf *channelFilter) observe(residualHz float64, n int) float64 {
	if cf.settleLeft > 0 {
		cf.settleLeft -= n
		return 0
	}
	var move float64
	if mean, full := cf.short.add(residualHz, n); full && math.Abs(mean) > cf.short.thrHz {
		move = mean
	}
	if mean, full := cf.long.add(residualHz, n); full && math.Abs(mean) > cf.long.thrHz && move == 0 {
		move = mean
	}
	if move == 0 {
		return 0
	}
	next := math.Max(-followMaxHz, math.Min(followMaxHz, cf.freqHz+move))
	step := next - cf.freqHz
	cf.short.clear()
	cf.long.clear()
	if step == 0 {
		return 0
	}
	cf.freqHz = next
	cf.nco.SetOffset(cf.freqHz, cf.rate)
	cf.steps++
	cf.pendHz, cf.pendIdx = step, 0
	cf.settleLeft = cf.settleLen
	return step
}

// reset clears the FIR history, the NCO, the windows and the step count.
func (cf *channelFilter) reset() {
	cf.fir.Reset()
	cf.nco.Reset()
	cf.freqHz = 0
	cf.nco.SetOffset(0, cf.rate)
	cf.blockFill = 0
	cf.settleLeft = 0
	cf.short.clear()
	cf.long.clear()
	cf.pendHz, cf.pendIdx = 0, 0
	cf.steps = 0
}
