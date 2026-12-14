package wmbus

import (
	"errors"
	"fmt"
	"math"

	"github.com/MattCheramie/GopherTrunk/internal/dsp"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/filter"
)

// ChannelHz is the T1 / C1 meter-to-other channel centre.
const ChannelHz = 868_950_000

// ChipRateHz is the nominal T and C mode chip rate. T mode meters may be
// several percent off it; the clock recovery tracks ±15 %.
const ChipRateHz = 100_000

// procRateHz is the rate the receiver demodulates at: 4 samples per chip.
// It was 8 until the S5 phone in issue #1256 could not keep up at 1.6 MS/s
// (8721 IQ chunks dropped in 78 s at home, about 4 % of the IQ on a
// 33-minute walk). At 4, with the shorter resampler below and the carrier
// correction moved after it, a live run takes 0.06 of an x86 core instead of
// 0.13 (BenchmarkReceiver), and the reporter's data decodes as well or
// better: their three 60 s captures 11 / 6 / 4 CRC-valid (was 10 / 6 / 4);
// the 23 Oct walk's 168 saved telegrams 61 one by one (53) and 78 in
// sequence (79); the 20 Oct walk's 156 telegrams 113 (110) and 133 (133).
const procRateHz = 400_000

const (
	nominalSPC = float64(procRateHz) / ChipRateHz // samples per chip
	// channelCutoffHz keeps the ±50 kHz (T1) / ±45 kHz (C1) FSK plus a
	// tuner error of about ±120 kHz (±140 ppm), and rejects neighbours
	// further out. It is the filter until the carrier has been found.
	channelCutoffHz = 170_000
	// lockedCutoffHz is the filter once the carrier is found (see afc):
	// the FSK plus room for one meter's carrier sitting off another's.
	lockedCutoffHz = 100_000
	// afcGain smooths the carrier estimate across frames: each CRC-valid
	// frame pulls it this far toward the carrier that frame was heard on.
	afcGain = 0.25
	// afcMaxHz bounds the correction: the wide filter cannot hear a
	// carrier further out than this anyway.
	afcMaxHz = 150_000
	// afcHoldSeconds is how long the narrow filter is kept without a
	// CRC-valid frame before the receiver widens it again, in case the
	// tuner has drifted away from the estimate.
	afcHoldSeconds = 120
	// thresholdWindow is the slicing-threshold average: 32 chips. Both
	// preambles, the access code and T mode data are DC-balanced over it.
	thresholdWindow = 128
	// sampleLoopGain and sampleLoopRateGain are the mid-chip clock's
	// phase and period gains, per transition.
	sampleLoopGain     = 0.15
	sampleLoopRateGain = 0.004
	// corrLen is the tone correlators' length in samples: a chip and a
	// quarter. toneDevRad is how far either side of the carrier they sit:
	// the C mode deviation (±45 kHz); a T mode tone (±50 kHz) is 5 kHz off
	// a correlator a hundred kHz wide. Both were swept on the issue #1256
	// walks (see toneStat): 4 and 6 samples, and 40 / 50 kHz, each decode
	// within 3 % of these.
	corrLen    = 5
	toneDevRad = 2 * math.Pi * 45_000 / procRateHz
	// toneRefresh is how often, in samples, the correlators are re-aimed
	// at the carrier estimate between frames.
	toneRefresh = 16
)

// interpAt linearly interpolates h at fractional index x, clamped to h.
func interpAt(h []float64, x float64) float64 {
	if x <= 0 {
		return h[0]
	}
	if x >= float64(len(h)-1) {
		return h[len(h)-1]
	}
	i := int(x)
	a := x - float64(i)
	return h[i] + a*(h[i+1]-h[i])
}

// ReceiverOptions configures a Receiver.
type ReceiverOptions struct {
	// SampleRateHz is the input IQ rate. Required.
	SampleRateHz float64
	// OffsetHz is where the wM-Bus channel sits relative to the input's
	// centre frequency; 0 when tuned to ChannelHz.
	OffsetHz float64
	// OnFrame receives every framed packet, including CRC failures.
	OnFrame func(Frame, FrameInfo)
	// NoBurstGate runs the demodulator on every sample, as the receiver
	// did before the burst gate (gate.go). For tests and A/B measurements.
	NoBurstGate bool
	// S1 also runs a mode S1 receiver (s1.go) on the same IQ, for the
	// 868.3 MHz channel at S1OffsetHz from the input's centre. With the
	// input centred on 868.625 MHz both fit a 1.6 MS/s stream: OffsetHz
	// +325 kHz, S1OffsetHz -325 kHz.
	S1         bool
	S1OffsetHz float64
}

// FrameInfo is receiver-side metadata for a frame.
type FrameInfo struct {
	// LevelDBFS is the channel power around the end of the frame.
	LevelDBFS float64
	// Sample is the input sample index at which the frame ended.
	Sample int64
	// Inverted reports that the frame was framed on the inverted chip
	// stream (a spectrum-inverted front end).
	Inverted bool
	// CarrierOffsetHz is where the frame's carrier sat relative to the
	// channel (ChannelHz, or the configured OffsetHz from the input's
	// centre), measured on its preamble. Every meter heard through one
	// tuner shares that tuner's frequency error, so on a run it mostly
	// measures the tuner.
	CarrierOffsetHz float64
}

// ReceiverStats counts receiver activity.
type ReceiverStats struct {
	Samples int64
	Framer  FramerStats // both polarities summed
	// CarrierOffsetHz is the receiver's carrier estimate relative to the
	// channel, learned from CRC-valid frames; CarrierLocked reports that
	// it has one (and is running the narrow channel filter).
	CarrierOffsetHz float64
	CarrierLocked   bool
	// Bursts counts the times the channel's power rose above its noise
	// floor (a telegram, another transmitter in the channel, or now and
	// then the noise itself), and Demodulated the input samples the
	// demodulator ran on: with the burst gate that is the IQ around those
	// bursts, not all of it (see gate.go).
	Bursts      int64
	Demodulated int64
	// Gated reports that the burst gate is on.
	Gated bool
	// S1Framer counts the S1 receiver's framing alone (it is included in
	// Framer too); zero without ReceiverOptions.S1.
	S1Framer FramerStats
}

// Receiver turns IQ into wM-Bus frames.
type Receiver struct {
	opts ReceiverOptions
	// nco moves the configured OffsetHz to DC at the input rate, ahead of
	// the resampler; afcNCO applies the learned carrier correction after
	// it, at the processing rate, where it costs a quarter as much at
	// 1.6 MS/s (it runs on every sample once a frame has set it).
	nco    *dsp.NCO
	afcNCO *dsp.NCO
	rs     *dsp.Resampler
	chf    *filter.FIR
	ratio  float64 // input samples per processed sample

	mixBuf, rsBuf, afcBuf, chBuf []complex64

	prev complex64

	ring   [thresholdWindow]float64
	ringN  int
	rIdx   int
	rSum   float64
	frozen bool
	thr    float64

	power float64

	// Chip clock recovery on the sliced stream.
	n         int64   // processed-sample counter
	level     bool    // current sliced level
	lastCross float64 // time of the last transition
	vPrev     float64
	spc       float64    // tracked samples per chip
	tSample   float64    // the next chip centre
	hist      [4]float64 // recent detector values, newest last
	histE     [4]float64 // both tones' energy at each of those values (see decide)

	// Tone-correlator detector (see toneStat): the recent channel-filtered
	// samples, and the two tones' phasors (cos, sin) per correlator tap.
	iq      [thresholdWindow]complex64
	iqIdx   int
	toneP   [corrLen][2]float64
	toneM   [corrLen][2]float64
	toneAge int

	framers [2]*framerBank // normal, inverted
	stats   ReceiverStats
	samples int64

	// Carrier tracking (afc): the learned offset from opts.OffsetHz, and
	// the processed-sample index of the last frame that set it.
	afcHz     float64
	appliedHz float64 // afcHz as it was when the block being sliced was mixed
	afcLocked bool
	narrow    bool
	afcAt     int64

	// gate, when set, keeps the demodulator off the IQ between bursts
	// (gate.go); skipFrac carries the fraction of a processed sample left
	// over when skipped input is counted into n.
	gate     *burstGate
	skipFrac float64

	// s1 is the mode S1 receiver, when ReceiverOptions.S1 is set.
	s1 *s1Receiver
}

// NewReceiver builds a Receiver.
func NewReceiver(o ReceiverOptions) (*Receiver, error) {
	if o.SampleRateHz < 400_000 {
		return nil, errors.New("wmbus: sample rate must be at least 400 kS/s")
	}
	if o.S1 && math.Abs(o.S1OffsetHz)+s1CutoffHz > o.SampleRateHz/2 {
		return nil, fmt.Errorf("wmbus: the S1 channel at %+.0f Hz does not fit %.0f S/s (centre the input on 868.625 MHz, or tune 868.3 MHz)", o.S1OffsetHz, o.SampleRateHz)
	}
	r := &Receiver{opts: o, spc: nominalSPC}
	if o.S1 {
		r.s1 = newS1Receiver(o, func(f Frame, info FrameInfo) {
			if o.OnFrame != nil {
				o.OnFrame(f, info)
			}
		})
	}
	if o.OffsetHz != 0 {
		r.nco = dsp.NewNCO(o.OffsetHz, o.SampleRateHz)
	}
	in := int(math.Round(o.SampleRateHz))
	if in != procRateHz {
		g := gcd(procRateHz, in)
		l, m := procRateHz/g, in/g
		// 6 taps per input-to-output ratio: the channel filter after
		// it does the selection, so this filter only has to keep what
		// folds into the channel down. 12 (the old value, 48 taps at
		// 1.6 MS/s) decoded the same frames from the #1256 captures.
		taps := (6*max(l, m) + l - 1) / l
		r.rs = dsp.NewResampler(l, m, max(taps, 8), 6)
	}
	r.ratio = o.SampleRateHz / procRateHz
	r.chf = channelFilter(channelCutoffHz)
	if !o.NoBurstGate {
		r.gate = newBurstGate(o.SampleRateHz)
	}
	for i := range r.framers {
		inv := i == 1
		r.framers[i] = newFramerBank(func(f Frame) {
			off := r.carrierHz(inv)
			if f.CRCOK && !inv {
				r.afc(off)
			}
			if o.OnFrame != nil {
				o.OnFrame(f, FrameInfo{
					LevelDBFS:       10 * math.Log10(r.power+1e-20),
					Sample:          int64(float64(r.n) * r.ratio),
					Inverted:        inv,
					CarrierOffsetHz: off,
				})
			}
		})
	}
	return r, nil
}

// channelFilter is the channel filter at the processing rate.
func channelFilter(cutoffHz float64) *filter.FIR {
	// 31 taps at 4 samples per chip span the same 78 µs the 63 did at 8.
	return filter.NewFIR(filter.LowpassKaiser(31, cutoffHz/procRateHz, 6))
}

// carrierHz is where the frame being delivered sat relative to the
// channel: the receiver's current correction plus what is left of the
// offset after it, which the slicing threshold measured on the preamble
// (the 0101… preamble is DC-balanced, and the threshold is held from the
// access code to the end of the frame). The inverted framer sees the
// discriminator negated.
func (r *Receiver) carrierHz(inverted bool) float64 {
	residual := r.thr * procRateHz / (2 * math.Pi)
	if inverted {
		residual = -residual
	}
	return r.appliedHz + residual
}

// afc re-centres the receiver on the carrier a CRC-valid frame was heard
// on, and narrows the channel filter around it.
//
// A real tuner can sit far off: the S5 + RTL-SDR in issue #1256 heard its
// meters about 50 kHz (58 ppm) low, so the lower FSK tone sat near -95 kHz
// and the wide filter needed for that let in noise from +170 kHz too. On
// that reporter's 156 saved telegrams, fed through one receiver in order,
// this took the CRC-valid count from 97 to 128.
// The offset is the tuner's, shared by every meter it hears, so it is
// learned across frames: the first CRC-valid frame sets it, later ones
// refine it. Only CRC-valid frames count, so noise cannot steer it, and
// the filter widens again after afcHoldSeconds without one, should the
// tuner drift outside it.
func (r *Receiver) afc(carrierHz float64) {
	carrierHz = min(max(carrierHz, -afcMaxHz), afcMaxHz)
	if r.afcLocked {
		r.afcHz += afcGain * (carrierHz - r.afcHz)
	} else {
		r.afcHz = carrierHz
	}
	r.afcLocked = true
	r.afcAt = r.n
	if r.afcNCO == nil {
		r.afcNCO = dsp.NewNCO(r.afcHz, procRateHz)
	} else {
		r.afcNCO.SetOffset(r.afcHz, procRateHz)
	}
	// The slicing threshold follows the new offset within its window
	// (32 chips), well before the next frame's access code.
	if !r.narrow {
		r.chf = channelFilter(lockedCutoffHz)
		r.narrow = true
	}
}

func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// Stats returns the receiver counters.
func (r *Receiver) Stats() ReceiverStats {
	s := r.stats
	s.Samples = r.samples
	s.CarrierOffsetHz, s.CarrierLocked = r.afcHz, r.afcLocked
	s.Gated = r.gate != nil
	for _, b := range r.framers {
		b.stats(&s.Framer)
	}
	if r.s1 != nil {
		r.s1.addStats(&s)
	}
	return s
}

// processBlock bounds how many input samples are mixed with one carrier
// correction, so a correction learned from a frame applies within a few
// milliseconds whatever chunk size the caller feeds.
const processBlock = 8192

// Process feeds IQ samples at the configured rate.
func (r *Receiver) Process(iq []complex64) {
	r.samples += int64(len(iq))
	if r.s1 != nil {
		r.s1.process(iq)
	}
	if r.nco != nil {
		// The burst gate measures the channel, so the channel is moved to
		// DC first.
		r.mixBuf = r.nco.Mix(r.mixBuf, iq)
		iq = r.mixBuf
	}
	if r.gate != nil {
		r.gate.feed(r, iq)
		return
	}
	for len(iq) > 0 {
		n := min(len(iq), processBlock)
		r.demod(iq[:n])
		iq = iq[n:]
	}
}

// demod runs the demodulator on one block of input, the channel at DC.
func (r *Receiver) demod(iq []complex64) {
	r.stats.Demodulated += int64(len(iq))
	// The correction this block is mixed with: a frame decoded from it
	// measures its residual offset against this, even if a frame earlier
	// in the block has already moved the NCO for the next one.
	r.appliedHz = r.afcHz
	if r.rs != nil {
		r.rsBuf = r.rs.Process(r.rsBuf[:0], iq)
		iq = r.rsBuf
	}
	if r.afcNCO != nil {
		r.afcBuf = r.afcNCO.Mix(r.afcBuf, iq)
		iq = r.afcBuf
	}
	if r.narrow && r.n-r.afcAt > afcHoldSeconds*procRateHz {
		// No CRC-valid frame for a while: widen the filter again around
		// the estimate, in case the tuner drifted outside the narrow one.
		r.chf = channelFilter(channelCutoffHz)
		r.narrow = false
	}
	r.chBuf = r.chf.Process(r.chBuf, iq)
	for _, x := range r.chBuf {
		r.sample(x)
	}
}

// Flush slices the samples still waiting in the threshold window and
// decides the chips after them, so a frame that ends the input is
// delivered. Call it once, at the end of the input.
func (r *Receiver) Flush() {
	if r.s1 != nil {
		r.s1.flush()
	}
	if r.gate != nil {
		r.gate.flush(r)
	}
	if r.ringN < thresholdWindow {
		return
	}
	for i := 1; i < thresholdWindow/2; i++ {
		r.n++
		r.clock(r.ring[(r.rIdx+thresholdWindow/2+i)%thresholdWindow]-r.thr, 0)
	}
	r.decide(float64(r.n))
}

func (r *Receiver) sample(x complex64) {
	r.n++
	r.iq[r.iqIdx] = x
	r.iqIdx = (r.iqIdx + 1) % thresholdWindow
	p := float64(real(x))*float64(real(x)) + float64(imag(x))*float64(imag(x))
	r.power += (p - r.power) / 512

	// FM discriminator. It no longer decides chips (toneStat does); it
	// measures the carrier, as the mean frequency over the threshold
	// window. It is deliberately not clipped: a clip around the estimate
	// was right when the discriminator sliced the chips, but it drags a
	// first estimate toward where the receiver started (a tuner 50 kHz
	// off read as 26 kHz off), and the correlators need the carrier
	// itself. Without it the issue #1256 walks decode 1349 telegrams one
	// by one instead of 1282.
	d := x * complex(real(r.prev), -imag(r.prev))
	r.prev = x
	f := math.Atan2(float64(imag(d)), float64(real(d)))

	// The window's mean absorbs a carrier offset of any size within the
	// channel filter; it is frozen while a frame is being received,
	// because C mode NRZ data is not DC-balanced.
	r.rSum += f - r.ring[r.rIdx]
	r.ring[r.rIdx] = f
	r.rIdx = (r.rIdx + 1) % thresholdWindow
	if r.ringN < thresholdWindow {
		r.ringN++
		return
	}
	busy := r.busy()
	if !busy || !r.frozen {
		r.thr = r.rSum / thresholdWindow
	}
	r.frozen = busy
	r.clock(r.toneStat())
}

// toneStat is the chip detector: the energy at the upper FSK tone minus
// the energy at the lower one, each measured by correlating the last
// corrLen samples (taken from the middle of the threshold window, where
// the carrier estimate is centred) against that tone. Positive is a 1.
//
// It replaced slicing the FM discriminator (issue #1256). A discriminator
// works on the noise in its whole input bandwidth (±100 kHz here, for
// ±45 kHz FSK at 100 kchip/s), and when the signal is not far above that
// its phase slips a cycle now and then: each slip is a wrong chip. Two
// tone correlators are the textbook non-coherent FSK detector: each sees
// only the noise in about a chip-rate bandwidth around its tone.
//
// The reporter's "strong telegrams that still fail" were not strong
// against the noise: their RTL-SDR's floor in the channel is about
// -44 dBFS, so a -28 dBFS telegram has 13 dB of signal-to-noise. On their
// 8 Nov walk, decoded one telegram at a time, the 188 telegrams with
// 8-16 dB went from 34 CRC-valid to 102, and the 160 with 16-28 dB from 94
// to 138. Over all five walks (2005 saved telegrams) the CRC-valid count
// went from 947 to 1392 one by one and from 1190 to 1418 in sequence,
// with 350 distinct meters instead of 296; all 43 newly decoded IDs that
// differ from the ID the live run read off a damaged header belong to
// meters the walks also decode elsewhere. On synthetic telegrams in white
// noise it decodes about 2 dB lower (detector_test.go).
//
// The value's scale follows the signal power, which is fine: the clock
// uses its zero crossings and the CRC repair only ranks a frame's bits.
// The second value is the two tones' energy together, which decide uses
// for that ranking.
func (r *Receiver) toneStat() (v, e float64) {
	if r.toneAge == 0 || (!r.frozen && r.toneAge >= toneRefresh) {
		// Aim the correlators at the carrier estimate. Held through a
		// frame, like the estimate itself.
		for k := 0; k < corrLen; k++ {
			sp, cp := math.Sincos((r.thr + toneDevRad) * float64(k))
			sm, cm := math.Sincos((r.thr - toneDevRad) * float64(k))
			r.toneP[k] = [2]float64{cp, sp}
			r.toneM[k] = [2]float64{cm, sm}
		}
		r.toneAge = 0
	}
	r.toneAge++
	var pr, pi, mr, mi float64
	m := r.iqIdx + thresholdWindow/2 // the window's middle sample, mod the ring
	for k := 0; k < corrLen; k++ {
		x := r.iq[(m-k)%thresholdWindow]
		xr, xi := float64(real(x)), float64(imag(x))
		pr += xr*r.toneP[k][0] - xi*r.toneP[k][1]
		pi += xr*r.toneP[k][1] + xi*r.toneP[k][0]
		mr += xr*r.toneM[k][0] - xi*r.toneM[k][1]
		mi += xr*r.toneM[k][1] + xi*r.toneM[k][0]
	}
	p, q := pr*pr+pi*pi, mr*mr+mi*mi
	return p - q, p + q
}

// clock is the chip clock: a timing loop that decides each chip from the
// sliced stream around the chip's centre. Every transition pulls the next
// centre toward half a chip after it, and the chip period toward the
// measured spacing.
//
// It replaced counting whole chips from the run between transitions, where
// a noise glitch inside a long run added two transitions and so extra
// chips: one glitch slipped the bit stream and failed every CRC block
// after it (issue #1256, strong real-air frames failing their CRC; on
// simulated 192-byte C mode frames at 13 dB SNR every failure was such a
// slip). Decided at the centre, a glitch costs at most one chip.
//
// e is the tones' energy that goes with v (toneStat), or 0 when there is
// none.
func (r *Receiver) clock(v, e float64) {
	t := float64(r.n)
	if hi := v > 0; hi != r.level {
		frac := 0.0
		if r.vPrev != v {
			frac = r.vPrev / (r.vPrev - v)
		}
		tc := t - 1 + frac
		if tc-r.lastCross > 200*nominalSPC {
			// Silence before this burst: restart the loop on it.
			r.spc = nominalSPC
			r.tSample = tc + r.spc/2
		} else if run := tc - r.lastCross; run < r.spc/2 {
			// A second crossing within half a chip of the last one is a
			// noise spike through the threshold, not a chip edge (chip
			// edges are a chip apart): it measures nothing, so the loop
			// ignores it and the run goes on being counted from the real
			// transition before it. It used to feed the loop a phase
			// error of up to half a chip that was pure noise — on a
			// clean -16.8 dBFS #1256 telegram one such spike, right
			// before a 107-chip run of NRZ zeros, kicked the period 0.2 %
			// and the phase a third of a sample, and the clock drifted
			// through the run and the 74-chip run after it: the last two
			// CRC blocks failed (clock_longrun_test.go). Replayed alone
			// the same telegram decoded, because the state the spike met
			// differed; across the reporter's 417-snippet walk the skip
			// changes the live count by +1 (239 → 240).
			r.level = hi
			r.push(v, e)
			r.decide(t)
			return
		} else {
			// The transition should fall half a chip before a centre;
			// e is how late it came, wrapped to ±half a chip.
			//
			// Known limit (#1256, measured on the 8 Nov walk): after a
			// long NRZ run the error is what accumulated over the whole
			// run, and this loop pulls it in 15 % per transition while
			// the rate term integrates every residual. Measured on all
			// five of the reporter's walks (2005 telegrams, 14 Nov), the
			// clock is NOT what limits yield: the two gains swept 0.08-0.25
			// / 0.001-0.01 move it ±2 % with these values on top; a rate
			// term divided by the run length was neutral (911/1179 cold /
			// live → 907/1178); a least-squares period over every
			// transition of the frame lost cold telegrams (883/1181); and
			// earlier, a phase gain scaled by run length (149/226 on one
			// walk) and a two-point long-baseline period (164/239). The
			// failures that remain are mostly strong telegrams with 3-5
			// bit errors spread over the frame (see repairBlock).
			e := tc - (r.tSample - r.spc/2)
			e -= r.spc * math.Round(e/r.spc)
			r.tSample += sampleLoopGain * e
			r.spc += sampleLoopRateGain * e
			// Between frames the period also follows short runs
			// directly: the loop alone cannot pull in a T mode meter
			// several percent off nominal within a preamble. Inside a
			// frame that estimate's noise would cost more than it
			// tracks, so only the loop runs there.
			if n := math.Round(run / r.spc); n >= 1 && n <= 4 && !r.frozen {
				r.spc += 0.1 * (run/n - r.spc)
			}
			r.spc = min(max(r.spc, nominalSPC*0.85), nominalSPC*1.15)
		}
		r.level = hi
		r.lastCross = tc
	}
	r.push(v, e)
	r.decide(t)
}

// push adds a detector value and its tone energy to the history decide
// reads.
func (r *Receiver) push(v, e float64) {
	copy(r.hist[:], r.hist[1:])
	r.hist[len(r.hist)-1] = v
	copy(r.histE[:], r.histE[1:])
	r.histE[len(r.histE)-1] = e
	r.vPrev = v
}

// decide pushes every chip whose centre lies before limit. A chip's value
// is the detector's output at its centre: toneStat has already integrated
// over the chip.
func (r *Receiver) decide(limit float64) {
	t := float64(r.n)
	for r.tSample <= limit {
		// The centre, as an index into hist.
		at := r.tSample - (t - float64(len(r.hist)-1))
		x := interpAt(r.hist[:], at)
		chip := uint8(0)
		if x > 0 {
			chip = 1
		}
		rel := float32(chipReliability(x, interpAt(r.histE[:], at)))
		r.framers[0].push(chip, rel)
		r.framers[1].push(chip^1, rel)
		r.tSample += r.spc
	}
}

// chipReliability is the reliability a C mode CRC repair ranks a chip's
// bit by (repairBlock tries its least reliable bits): x is the difference
// between the energies at the two tones, e their sum.
//
// It was |x|, how far the decision sat from the threshold. x²/e is |x|
// times |x|/e, the share of the energy that sits in the winning tone. A
// clean chip has nearly all of it there (|x|/e near 1); a chip that a
// burst of noise hit has energy in both tones, so its |x|/e falls even
// when |x| does not. The reporter's 11 Dec walk (issue #1256) had such
// bursts: about 3600 a second, 5 µs each, mostly 175 µs apart, as strong
// outside the channel as in it, a quarter of the noise energy between
// telegrams, against 1000-1500 a second and 4-7 % on the earlier walks.
// That walk's telegrams decoded about 6 dB worse than the 1 Dec walk's
// at the same signal-to-noise ratio, and its known bit errors sat on a
// burst three times as often as chance.
//
// Replayed one by one / in sequence on five walks (2,306 saved
// telegrams), x²/e decodes 1800 / 1835 where |x| decoded 1758 / 1782,
// gaining on every walk (11 Dec 83 / 86 → 86 / 94) and losing two
// telegrams on one. 49 of the 55 newly decoded frames carry a meter ID
// the walks also decode elsewhere; the other six carry the ID the phone
// read off the same header (two sit between decoded neighbours). Where
// the phone had repaired the same telegram live, from another receiver
// state, the bytes agree. The repair tries the
// same number of candidates, so the chance of passing a damaged block is
// unchanged (TestRepairGarbageBlockFalseAcceptRate). |x|³/e², and |x|
// scaled down where e is above its recent mean, measured within a few
// telegrams of x²/e. Leaving the bursts out of the tone correlators lost
// most telegrams: a detector broadband enough to see them also fires on
// the telegram's own chip transitions.
//
// With no energy (e = 0, the end-of-input flush) it is |x|.
func chipReliability(x, e float64) float64 {
	if e > 0 {
		return x * x / e
	}
	return math.Abs(x)
}
