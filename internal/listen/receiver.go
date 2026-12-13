// Package listen turns an SDR's wideband IQ into audio a person can listen
// to: pick a frequency inside the span the SDR is already receiving, pick a
// demodulator, get 16-bit mono PCM. It backs the web Spectrum panel's Listen
// control (GET /api/v1/spectrum/listen), a quick "is this SDR hearing what I
// think it is" check, not a general-purpose receiver: there is no squelch,
// no stereo and no tuning aid.
//
// One Receiver is one chain:
//
//	mix the wanted frequency to 0 Hz
//	→ anti-aliased integer decimation to a channel rate
//	→ channel filter → demodulator → audio filters
//	→ rational resample to the audio rate → int16
//
// The chain is streaming: every stage keeps its state across Process calls,
// so the PCM does not depend on how the IQ is cut into chunks.
package listen

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/filter"
)

// Mode names a demodulator.
type Mode string

const (
	// ModeNFM is narrow FM (PMR446, amateur and business radio): a ±8 kHz
	// channel, audio 300 Hz to 4 kHz.
	ModeNFM Mode = "nfm"
	// ModeWFM is broadcast FM, mono: a ±100 kHz channel, de-emphasis, audio
	// to about 15 kHz.
	ModeWFM Mode = "wfm"
	// ModeAM is envelope-detected AM (the air band, AM broadcast): a ±5 kHz
	// channel.
	ModeAM Mode = "am"
	// ModeUSB is upper sideband: the 300 to 3000 Hz above the tuned
	// frequency.
	ModeUSB Mode = "usb"
	// ModeLSB is lower sideband: the 300 to 3000 Hz below the tuned
	// frequency.
	ModeLSB Mode = "lsb"
)

// Modes lists every mode, in the order a selector shows them.
func Modes() []Mode { return []Mode{ModeNFM, ModeWFM, ModeAM, ModeUSB, ModeLSB} }

// ParseMode accepts a mode name in any letter case.
func ParseMode(s string) (Mode, error) {
	m := Mode(strings.ToLower(strings.TrimSpace(s)))
	for _, known := range Modes() {
		if m == known {
			return m, nil
		}
	}
	return "", fmt.Errorf("listen: unknown mode %q (want nfm, wfm, am, usb or lsb)", s)
}

// SpanFraction is how far from the SDR's centre, as a fraction of its sample
// rate, a frequency can sit and still be listened to. Past ±0.47 the signal
// is in the roll-off of the tuner's own anti-alias filter and mixing it down
// would fold the far side of the span onto it.
const SpanFraction = 0.47

// InSpan reports whether a frequency offsetHz from the centre of a stream at
// sampleRateHz can be listened to.
func InSpan(offsetHz, sampleRateHz float64) bool {
	return sampleRateHz > 0 && math.Abs(offsetHz) <= SpanFraction*sampleRateHz
}

// Audio levels. Output is float with 1.0 = int16 full scale until the last
// step; the references below put ordinary modulation comfortably under it
// and a final clamp catches the rest, so nothing can wrap.
const (
	// fullDeviationLevel is the output level of an FM signal at the mode's
	// reference deviation, and of AM at 100 % modulation.
	fullDeviationLevel = 0.7
	// nfmDeviationHz is narrow FM's reference deviation (a 25 kHz channel's
	// ±5 kHz; a 12.5 kHz channel's ±2.5 kHz plays 6 dB quieter).
	nfmDeviationHz = 5_000
	// wfmDeviationHz is broadcast FM's peak deviation.
	wfmDeviationHz = 75_000
	// ssbLevel is where the SSB gain control holds the audio's peaks.
	ssbLevel = 0.5
)

// Filter shapes.
const (
	kaiserBeta = 8.6
	// kaiserWidth relates a Kaiser (beta 8.6, ~87 dB) low-pass's length to
	// its transition width: taps = kaiserWidth * rate / width.
	kaiserWidth = 5.5

	// ssbLowHz and ssbHighHz bound the SSB audio passband.
	ssbLowHz  = 300
	ssbHighHz = 3_000
	// ssbCentreHz is the middle of that passband. The mixer tunes this far
	// into the sideband so one real low-pass selects it; the audio is
	// shifted back afterwards.
	ssbCentreHz = (ssbLowHz + ssbHighHz) / 2

	// audioResampleWidthHz is the transition width of the audio resampler's
	// anti-alias filter, centred on the output Nyquist frequency. At
	// broadcast FM's 32 kHz it is flat to 13 kHz and has reached its
	// stopband at the 19 kHz stereo pilot, which would otherwise fold to
	// 13 kHz.
	audioResampleWidthHz = 6_000

	// rampSeconds is the fade applied when the output is muted (wanted
	// frequency out of span) and when it returns.
	rampSeconds = 0.005
)

// modeSpec is one mode's chain.
type modeSpec struct {
	// audioHz is the audio rate aimed for.
	audioHz float64
	// chanHz is the lowest channel rate; the plan picks one between it and
	// chanRateSlack times it.
	chanHz float64
	// minInHz is the lowest SDR rate the mode works at.
	minInHz float64
	// decimTaps is the decimator's length per output sample, in units of
	// the decimation factor: it sets how sharply the decimator cuts off
	// around the channel rate's Nyquist frequency.
	decimTaps int
	// cutoffHz / widthHz shape the channel filter: half-width (−6 dB) and
	// transition width.
	cutoffHz, widthHz float64
	// audioHPHz is the audio high-pass corner (0 = none) and audioHPOrder
	// the number of cascaded second-order sections.
	audioHPHz    float64
	audioHPOrder int
	// audioLPHz is the audio low-pass cutoff at the channel rate (0 = the
	// resampler's own filter is the only low-pass).
	audioLPHz float64
}

var modeSpecs = map[Mode]modeSpec{
	// 300 Hz high-pass: a tuning error is a DC offset out of an FM
	// discriminator, and sub-audible CTCSS / DCS signalling (67 to 250 Hz)
	// is a hum. 4 kHz low-pass: discriminator noise rises with frequency,
	// so the band above speech is mostly hiss.
	ModeNFM: {audioHz: 16_000, chanHz: 48_000, minInHz: 16_000, decimTaps: 8,
		cutoffHz: 8_000, widthHz: 4_000, audioHPHz: 300, audioHPOrder: 2, audioLPHz: 4_000},
	// The decimator is twice as long as the narrow modes': the channel
	// fills most of the channel rate here, so the decimator's own roll-off
	// is what keeps a station two or three channels away from folding in.
	// A 30 Hz high-pass takes out the DC of a tuning error and nothing a
	// listener hears.
	ModeWFM: {audioHz: 32_000, chanHz: 240_000, minInHz: 150_000, decimTaps: 16,
		cutoffHz: 100_000, widthHz: 30_000, audioHPHz: 30, audioHPOrder: 1},
	// The envelope detector takes the carrier out itself, but its estimate
	// of the carrier starts from one sample and settles over a few tenths of
	// a second; the 100 Hz high-pass takes out the offset that leaves.
	ModeAM: {audioHz: 16_000, chanHz: 48_000, minInHz: 16_000, decimTaps: 8,
		cutoffHz: 5_000, widthHz: 2_000, audioHPHz: 100, audioHPOrder: 1, audioLPHz: 5_000},
	// The channel filter is the audio filter: half of the 2.7 kHz passband
	// either side of its centre, falling fast enough to be in its stopband
	// at the suppressed carrier 300 Hz below the passband's edge.
	ModeUSB: {audioHz: 16_000, chanHz: 16_000, minInHz: 16_000, decimTaps: 8,
		cutoffHz: (ssbHighHz - ssbLowHz) / 2, widthHz: 500},
	ModeLSB: {audioHz: 16_000, chanHz: 16_000, minInHz: 16_000, decimTaps: 8,
		cutoffHz: (ssbHighHz - ssbLowHz) / 2, widthHz: 500},
}

// Options configures a Receiver.
type Options struct {
	// SampleRateHz is the rate of the IQ handed to Process.
	SampleRateHz float64
	// Mode is the demodulator.
	Mode Mode
	// DeemphasisUs is broadcast FM's de-emphasis time constant in
	// microseconds: 50 (most of the world, and the default when 0) or 75
	// (the Americas, South Korea). Other modes ignore it.
	DeemphasisUs int
}

// Receiver demodulates one frequency out of a wideband IQ stream. Not safe
// for concurrent use.
type Receiver struct {
	mode   Mode
	inRate float64
	plan   ratePlan

	// tuneShiftHz is added to the wanted offset before mixing: the SSB
	// modes tune to the middle of their sideband, not to the carrier.
	tuneShiftHz float64
	mix         mixer
	offsetHz    float64
	offsetSet   bool

	decim      *dsp.Resampler // nil when the plan does not decimate
	chanFilter *filter.FIR

	fm     *demod.FM
	am     *demod.AM
	ssbOsc *dsp.NCO // shifts the selected sideband back up to audio

	// amFill is how many channel-rate samples the filters ahead of the AM
	// detector take to fill, and amWait how many of them are still to come
	// since the receiver last opened. The detector sets its carrier level
	// from the first sample it sees, so it is kept off the stream until that
	// sample is signal and not a filter filling up.
	amFill, amWait int

	// gain takes the demodulator's output to full-scale-relative audio.
	gain    float32
	audioHP []*filter.Biquad
	deemph  *filter.DeEmphasis
	audioLP *filter.RealFIR
	agc     *dsp.AudioAGC
	resamp  *dsp.RealResampler // nil when the channel rate is the audio rate

	// Mute state: muted is set while the wanted frequency is out of span.
	// ramp is the gain applied to the output, moved rampStep per sample
	// towards 0 (muted) or 1; held is the last sample written while open,
	// which a mute fades out from.
	muted    bool
	ramp     float32
	rampStep float32
	held     float32

	zeros   []complex64
	mixBuf  []complex64
	decBuf  []complex64
	chanBuf []complex64
	audio   []float32
	resBuf  []float32
}

// New builds a receiver for opts.
func New(opts Options) (*Receiver, error) {
	spec, ok := modeSpecs[opts.Mode]
	if !ok {
		return nil, fmt.Errorf("listen: unknown mode %q (want nfm, wfm, am, usb or lsb)", string(opts.Mode))
	}
	in := opts.SampleRateHz
	if !(in > 0) || math.IsInf(in, 0) {
		return nil, fmt.Errorf("listen: sample rate %v Hz is not a rate", in)
	}
	if in < spec.minInHz {
		return nil, fmt.Errorf("listen: %s needs an SDR sample rate of at least %.0f Hz, this stream is %.0f Hz",
			opts.Mode, spec.minInHz, in)
	}
	tau := filter.DeEmphasis50us
	switch opts.DeemphasisUs {
	case 0, 50:
	case 75:
		tau = filter.DeEmphasis75us
	default:
		return nil, fmt.Errorf("listen: de-emphasis %d µs is not 50 or 75", opts.DeemphasisUs)
	}

	plan := planRates(in, spec.chanHz, spec.audioHz)
	r := &Receiver{mode: opts.Mode, inRate: in, plan: plan, ramp: 1}
	r.mix.reset()
	if plan.decim > 1 {
		// One polyphase branch: a plain decimating FIR that computes only
		// the samples it keeps, cut off at the channel rate's Nyquist
		// frequency.
		r.decim = dsp.NewResampler(1, plan.decim, plan.decim*spec.decimTaps+1, kaiserBeta)
	}
	chanTaps := kaiserTaps(plan.chanRate, spec.widthHz)
	r.chanFilter = filter.NewFIR(filter.LowpassKaiser(
		chanTaps, normCutoff(spec.cutoffHz, plan.chanRate), kaiserBeta))

	switch opts.Mode {
	case ModeNFM, ModeWFM:
		r.fm = demod.NewFM()
		dev := float64(nfmDeviationHz)
		if opts.Mode == ModeWFM {
			dev = wfmDeviationHz
			r.deemph = filter.NewDeEmphasis(tau, plan.chanRate)
		}
		// The discriminator's output is radians per sample; times
		// rate/2π it is the deviation in Hz.
		r.gain = float32(plan.chanRate / (2 * math.Pi) * fullDeviationLevel / dev)
	case ModeAM:
		// The detector divides the envelope by the carrier it tracks, so
		// its output is the modulation depth whatever the signal level.
		r.am = demod.NewAM(plan.chanRate)
		r.gain = fullDeviationLevel
		r.amFill = chanTaps + spec.decimTaps
		r.amWait = r.amFill
	case ModeUSB, ModeLSB:
		// dsp.NCO shifts +offset down to 0 Hz, so a negative offset is a
		// shift up: USB's sideband goes back above 0 Hz, LSB's (whose
		// spectrum is mirrored about the carrier) below it, where taking
		// the real part folds it onto the same audio frequencies.
		r.tuneShiftHz = ssbCentreHz
		back := -float64(ssbCentreHz)
		if opts.Mode == ModeLSB {
			r.tuneShiftHz = -ssbCentreHz
			back = ssbCentreHz
		}
		r.ssbOsc = dsp.NewNCO(back, plan.chanRate)
		r.gain = 1
		// A sideband signal has no carrier to set the level by, and levels
		// on one band differ by 60 dB or more. The gain control follows the
		// audio's peaks: fast down so a strong signal does not stay
		// clipped, slow up so the gain does not pump between words.
		r.agc = dsp.NewAudioAGC(dsp.AudioAGCConfig{
			Reference:  ssbLevel,
			Attack:     2 * time.Millisecond,
			Release:    time.Second,
			MaxGain:    1e5,
			SampleRate: plan.chanRate,
		})
	}

	for i := 0; i < spec.audioHPOrder && spec.audioHPHz > 0; i++ {
		r.audioHP = append(r.audioHP, filter.NewHighPass(plan.chanRate, spec.audioHPHz))
	}
	if spec.audioLPHz > 0 {
		// Half the cutoff is a transition narrow enough for speech-band
		// filters and still a short filter.
		r.audioLP = filter.NewRealFIR(filter.LowpassKaiser(
			kaiserTaps(plan.chanRate, spec.audioLPHz/2), normCutoff(spec.audioLPHz, plan.chanRate), kaiserBeta))
	}
	if plan.l != plan.m {
		tapsPerBranch := int(math.Ceil(kaiserWidth * plan.chanRate / audioResampleWidthHz))
		if tapsPerBranch < 8 {
			tapsPerBranch = 8
		}
		r.resamp = dsp.NewRealResampler(plan.l, plan.m, tapsPerBranch, kaiserBeta)
	}
	if n := rampSeconds * plan.audioRate; n >= 1 {
		r.rampStep = float32(1 / n)
	} else {
		r.rampStep = 1
	}
	return r, nil
}

// Mode is the receiver's demodulator.
func (r *Receiver) Mode() Mode { return r.mode }

// AudioRateHz is the rate of the PCM Process returns. It is the mode's
// nominal rate (16000, or 32000 for broadcast FM) whenever the SDR rate lets
// the chain reach that exactly, which every whole-number SDR rate in use
// does; otherwise it is the rate the chain really produces, rounded to the
// nearest hertz.
func (r *Receiver) AudioRateHz() uint32 { return uint32(math.Round(r.plan.audioRate)) }

// ChannelRateHz is the rate the channel filter and demodulator run at.
func (r *Receiver) ChannelRateHz() float64 { return r.plan.chanRate }

// Decimation is the integer decimation between the SDR rate and the channel
// rate.
func (r *Receiver) Decimation() int { return r.plan.decim }

// Process demodulates one chunk of SDR IQ and appends the PCM to dst[:0],
// returning it. offsetHz is where the wanted frequency sits relative to the
// stream's centre for this chunk: it may change between calls (the SDR was
// retuned), and the mixer's phase carries over so a change does not put a
// phase jump on top of the frequency step. While the offset is out of span
// (InSpan) the output is silence, as many samples as the chunk would have
// produced. iq is not modified.
func (r *Receiver) Process(dst []int16, iq []complex64, offsetHz float64) []int16 {
	dst = dst[:0]
	if len(iq) == 0 {
		return dst
	}
	open := InSpan(offsetHz, r.inRate)
	var x []complex64
	if open {
		if !r.offsetSet || offsetHz != r.offsetHz {
			r.mix.setOffset(offsetHz+r.tuneShiftHz, r.inRate)
			r.offsetHz, r.offsetSet = offsetHz, true
		}
		if r.muted && r.am != nil {
			// The filters hold silence again: the detector starts over
			// once the signal has refilled them.
			r.am.Reset()
			r.amWait = r.amFill
		}
		r.mixBuf = r.mix.mix(r.mixBuf, iq)
		x = r.mixBuf
	} else {
		// The chain still runs, on silence, so every stage's sample
		// counters move exactly as they would have and the output keeps
		// its rate.
		if len(r.zeros) < len(iq) {
			r.zeros = make([]complex64, len(iq))
		}
		x = r.zeros[:len(iq)]
	}
	r.muted = !open

	if r.decim != nil {
		r.decBuf = r.decim.Process(r.decBuf, x)
		x = r.decBuf
	}
	r.chanBuf = r.chanFilter.Process(r.chanBuf, x)
	x = r.chanBuf

	switch {
	case r.fm != nil:
		r.audio = r.fm.Process(r.audio, x)
	case r.am != nil:
		r.audio = r.envelope(r.audio, x, open)
	default:
		x = r.ssbOsc.Mix(x, x)
		if cap(r.audio) < len(x) {
			r.audio = make([]float32, len(x))
		}
		r.audio = r.audio[:len(x)]
		for i, z := range x {
			r.audio[i] = real(z)
		}
	}
	audio := r.audio
	if r.gain != 1 {
		for i := range audio {
			audio[i] *= r.gain
		}
	}
	for _, hp := range r.audioHP {
		hp.ProcessFloat32(audio)
	}
	if r.deemph != nil {
		audio = r.deemph.Process(audio, audio)
	}
	if r.audioLP != nil {
		audio = r.audioLP.Process(audio, audio)
	}
	if r.agc != nil {
		audio = r.agc.Process(audio, audio)
	}
	if r.resamp != nil {
		r.resBuf = r.resamp.Process(r.resBuf, audio)
		audio = r.resBuf
	}

	for _, v := range audio {
		var s float32
		if open {
			if r.ramp < 1 {
				if r.ramp += r.rampStep; r.ramp > 1 {
					r.ramp = 1
				}
			}
			s = clampPCM(v * 32767 * r.ramp)
			r.held = s
		} else {
			if r.ramp > 0 {
				if r.ramp -= r.rampStep; r.ramp < 0 {
					r.ramp = 0
				}
			}
			s = r.held * r.ramp
		}
		dst = append(dst, int16(s))
	}
	return dst
}

// envelope runs the AM detector over x. It writes silence instead while the
// receiver is muted and, after it opens, until the filters ahead of the
// detector have filled: a detector started on a filter's first, near-zero
// output takes that for the carrier level and reads everything after it as
// several hundred per cent modulation until its estimate catches up.
func (r *Receiver) envelope(dst []float32, x []complex64, open bool) []float32 {
	if cap(dst) < len(x) {
		dst = make([]float32, len(x))
	} else {
		dst = dst[:len(x)]
	}
	skip := len(x)
	if open {
		skip = min(r.amWait, len(x))
		r.amWait -= skip
	}
	clear(dst[:skip])
	if skip < len(x) {
		r.am.Process(dst[skip:skip], x[skip:])
	}
	return dst
}

// clampPCM holds a sample, in int16 units, inside what an int16 can carry,
// so that converting it cannot wrap. A sample that is not a number (the IQ
// held one) becomes silence.
func clampPCM(s float32) float32 {
	switch {
	case s != s:
		return 0
	case s > math.MaxInt16:
		return math.MaxInt16
	case s < math.MinInt16:
		return math.MinInt16
	}
	return s
}

// kaiserTaps is the (odd) length of a Kaiser low-pass at rateHz whose
// transition is widthHz wide.
func kaiserTaps(rateHz, widthHz float64) int {
	n := int(math.Ceil(kaiserWidth * rateHz / widthHz))
	if n < 15 {
		n = 15
	}
	if n%2 == 0 {
		n++
	}
	return n
}

// normCutoff is cutoffHz as a fraction of rateHz, kept under Nyquist for a
// stream too slow to hold the whole channel.
func normCutoff(cutoffHz, rateHz float64) float64 {
	fc := cutoffHz / rateHz
	if fc > 0.45 {
		fc = 0.45
	}
	return fc
}

// mixer shifts a stream down by a frequency: it multiplies by a phasor that
// turns the other way. The phasor is advanced by a rotation per sample
// rather than computed from a phase, and pulled back onto the unit circle
// every mixerRenorm samples. The products are written out in float32: Go
// evaluates a complex64 multiply through float64, and this loop runs at the
// SDR's full rate.
type mixer struct {
	pr, pi float32 // phasor
	sr, si float32 // rotation per sample
	left   int     // samples until the next renormalisation
}

const mixerRenorm = 1024

func (m *mixer) reset() {
	m.pr, m.pi = 1, 0
	m.sr, m.si = 1, 0
	m.left = mixerRenorm
}

// setOffset makes the mixer bring a component at +offsetHz to 0 Hz. The
// phasor is left where it is, so the mixed signal's phase is continuous
// across a retune.
func (m *mixer) setOffset(offsetHz, rateHz float64) {
	theta := -2 * math.Pi * offsetHz / rateHz
	m.sr, m.si = float32(math.Cos(theta)), float32(math.Sin(theta))
}

func (m *mixer) mix(dst, src []complex64) []complex64 {
	if cap(dst) < len(src) {
		dst = make([]complex64, len(src))
	} else {
		dst = dst[:len(src)]
	}
	pr, pi, sr, si, left := m.pr, m.pi, m.sr, m.si, m.left
	for i, x := range src {
		xr, xi := real(x), imag(x)
		dst[i] = complex(xr*pr-xi*pi, xr*pi+xi*pr)
		pr, pi = pr*sr-pi*si, pr*si+pi*sr
		if left--; left <= 0 {
			mag := float32(math.Sqrt(float64(pr)*float64(pr) + float64(pi)*float64(pi)))
			if mag > 0 {
				pr, pi = pr/mag, pi/mag
			} else {
				pr, pi = 1, 0
			}
			left = mixerRenorm
		}
	}
	m.pr, m.pi, m.left = pr, pi, left
	return dst
}
