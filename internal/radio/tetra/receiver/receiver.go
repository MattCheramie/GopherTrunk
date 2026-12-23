// Package receiver wires the IQ → π/4-DQPSK dibit chain that feeds
// the TETRA TMO control-channel state machine.
//
//	IQ samples
//	  → RRC matched filter (internal/dsp/demod.PiOver4DQPSK, α = 0.35)
//	  → naive decimation to one sample per symbol
//	  → π/4-rotated differential decode → 0..3 dibit
//	  → tetra.DibitSink
//
// TETRA TMO is true π/4-DQPSK (rotation = π/4) at 18000 sym/s with
// α = 0.35 RRC pulse shaping per ETSI EN 300 392-2. The receiver is
// deliberately minimal: matched filter + decoder + naive symbol-
// time decimation. Symbol-time clock recovery on complex IQ
// (Gardner / Mueller-Müller on |y|² envelope) is a follow-up; the
// connector that lands later wraps a proper timing-recovery loop
// around this once a real-air capture is available.
//
// The receiver is stateful and not safe for concurrent Process
// calls. Instantiate one per tuned frequency / per call chain.
package receiver

import (
	"math"
	"strings"

	"github.com/MattCheramie/GopherTrunk/internal/dsp"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/equalizer"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/filter"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/sync"
	"github.com/MattCheramie/GopherTrunk/internal/radio/tetra"
)

// TETRA TMO on-air parameters (ETSI EN 300 392-2).
const (
	// SymbolRate is the channel symbol rate. Each symbol carries
	// one dibit (2 bits) for a total channel capacity of 36 kbps
	// before TDMA slot multiplexing (4 slots / 56.67 ms frame).
	SymbolRate = 18000.0
	// RolloffAlpha is the RRC roll-off the matched filter is
	// designed around. 0.35 is the standard TETRA pulse shape.
	RolloffAlpha = 0.35
	// PulseSpanSymbols is the half-span of the RRC pulse on each
	// side of the symbol time.
	PulseSpanSymbols = 8
	// Rotation is the constellation offset for true π/4-DQPSK
	// (TETRA / IS-136). The PiOver4DQPSK helper subtracts this from
	// each phase delta before quadrant classification, so a clean
	// +π/4 phase delta lands squarely in the 0b00 quadrant.
	Rotation = math.Pi / 4
	// ChannelCutoffHz is the one-sided cutoff of the optional channel-
	// select filter. A TETRA channel is 25 kHz wide (occupied ≈ ±12 kHz
	// at α = 0.35), but the channelised stream is much wider (the live
	// DDC decimates to 144 kHz, a ±72 kHz passband), so adjacent
	// carriers leak in and the RRC matched filter alone does not reject
	// them. A ≈±12.5 kHz channel filter ahead of the matched filter
	// removes them — measured to cut the on-air symbol error rate by an
	// order of magnitude (issue #553). 15 kHz keeps the passband flat
	// across the wanted signal's ±12.15 kHz occupied band (so it is a
	// noop on a clean single-carrier capture) while its sharp skirt
	// rejects a neighbour ≥~20 kHz away; the on-air win is flat from
	// ~12.5–16.5 kHz, so the exact cutoff is not critical.
	ChannelCutoffHz = 15_000.0
)

// channelFilterSpanSymbols sets the channel-select FIR length to
// 2*span*sps+1 taps so its group delay (span*sps samples) is a whole
// number of symbols — the same trick the RRC matched filter uses. A
// fractional-symbol delay would shift the naive decimator off the
// symbol centres and disrupt Gardner acquisition. 9 symbols gives a
// ~145-tap filter at the 8-sps production rate: a sharp enough skirt to
// reject a neighbour ~20 kHz away.
const channelFilterSpanSymbols = 9

// channelFilterBeta is the Kaiser shape for the channel-select FIR
// (matches the halfband design's ~70 dB stopband).
const channelFilterBeta = 8.6

// Equalizer defaults (see Options.EnableEqualizer). Applied by New when the
// corresponding Options field is <= 0. Validated on the reporter's captures
// (soft-decision TCH/S yield 410→778, ~1.9×) and the synthetic multipath
// fixtures: snapEvery=200 converges within a few hundred symbols; mu=6e-3 tracks
// a same-carrier multipath channel without over-shooting the near-unit-modulus
// symbols the AFC hands the equalizer.
const (
	DefaultEqualizerTaps     = 11
	DefaultEqualizerMu       = 6e-3
	DefaultEqualizerSnapshot = 200
)

// Channel-rate handling (issue #1438). Every stage of Process is built on a
// whole number of samples per symbol: the matched filter, the carrier AFC's
// blocks, the channel filter's whole-symbol delay, the timing loop. The rate
// the receiver is handed is often not one. The control-channel
// down-converters resample to exactly 144 kHz, but a voice chain's front end
// divides the SDR rate by a whole number (2.4 and 3 MS/s give 150 kHz, 8.33
// samples per symbol; 2.048 MS/s 146286 Hz; 2.5 MS/s 147059 Hz; 250 kS/s is
// passed through at 13.9), and a wideband voice tap arrives at 48 kHz (2.67).
// Such a stream used to be demodulated as if it had the rounded count, so
// the timing loop ran several percent off the symbol rate and no burst was
// ever framed: TETRA voice on a dedicated voice SDR decoded only at SDR
// rates 144 kHz divides. It is now resampled, first thing, to demodSPS
// samples per symbol, the rate every stage is tuned and verified at.
const (
	// demodSPS is the samples per symbol an off-rate stream is resampled
	// to: 144 kHz, the rate of the control-channel path and of every
	// capture the receiver's stages were measured on. A stream already at a
	// whole number of samples per symbol (any whole number) is left alone.
	demodSPS = 8
	// resampleMinOffset is the rate offset from a whole number of samples
	// per symbol above which the stream is resampled. Below it the timing
	// loop takes the exact period instead, and an on-rate stream is
	// processed exactly as before.
	resampleMinOffset = 200e-6
	// resampleMaxTerm bounds both terms of the resampling ratio. A
	// whole-number SDR rate divided by a whole number reduces to an exact
	// one (2.4 and 3 MS/s: 24/25; 2.048 MS/s: 63/64; 2.5 MS/s: 612/625;
	// 10 MS/s: 621/625; a 48 kHz tap: 3/1).
	resampleMaxTerm = 8192
	// resampleTapsPerBranch and resampleKaiserBeta shape the resampler's
	// prototype (the P25 Phase 2 receiver's values). Its passband must
	// reach the channel edge, 12.15 kHz: at 3/1 from 48 kHz, the tightest
	// case, it is flat to about 17 kHz and the first image starts at 36.
	resampleTapsPerBranch = 16
	resampleKaiserBeta    = 7.0
)

// Options configures a Receiver.
type Options struct {
	// SampleRateHz is the IQ sample rate after any upstream
	// channelization. Required; must be ≥ 2 × SymbolRate (36 kHz). It need
	// not be a whole number of samples per symbol: the receiver resamples a
	// stream that is not (see the channel-rate const block).
	SampleRateHz float64
	// DibitSink receives the raw dibit stream the receiver decodes
	// from IQ. Required.
	DibitSink tetra.DibitSink
	// PulseSpanSymbols overrides the RRC half-span. <= 0 uses
	// PulseSpanSymbols.
	PulseSpanSymbols int
	// Alpha overrides the RRC roll-off. <= 0 uses RolloffAlpha.
	Alpha float64
	// ClockMode selects the symbol-time recovery strategy. See
	// the ClockMode type doc for the trade-offs. Zero value is
	// ClockNaive (matches the receiver's pre-Gardner behaviour).
	ClockMode ClockMode
	// GardnerGain overrides the Gardner loop step (default 0.03,
	// applied only when ClockMode is ClockGardner).
	GardnerGain float64
	// EnableAFC turns on the residual-carrier AFC (carrierAFC) between
	// symbol-timing recovery and differential decode. The live DDC has
	// no AFC, so a channel that is not perfectly centred leaves a
	// constant per-symbol phase offset that biases every dibit; the AFC
	// removes it. Off by default so sample-aligned synthesized fixtures
	// (zero offset) are byte-unchanged. Recommended for live / replayed
	// captures.
	EnableAFC bool
	// EnableChannelFilter inserts a ≈±ChannelCutoffHz channel-select
	// low-pass ahead of the matched filter, rejecting adjacent carriers
	// that the wide channelised passband admits. Off by default (a
	// near-noop on a clean single-carrier synth); recommended for live /
	// replayed captures. See ChannelCutoffHz.
	EnableChannelFilter bool
	// SoftSink, when non-nil, receives the complex π/4-DQPSK differential
	// (s·conj(last)) for each symbol, aligned 1:1 with the dibits emitted
	// to DibitSink and carrying the same baseIdx. It is the soft
	// information for soft-decision channel decoding (the two on-air bits'
	// LLRs are Im and Re of the differential). Emitted just before the
	// matching DibitSink call. nil ⇒ no soft emission, zero overhead.
	SoftSink func(diffs []complex64, baseIdx int)
	// SymbolSink, when non-nil, receives the RAW post-timing/AFC/equalizer
	// complex symbols (before the differential decode), aligned 1:1 with the
	// dibits emitted to DibitSink and carrying the same baseIdx. Unlike the
	// SoftSink differential (a nonlinear product s·conj(last), in which the
	// channel is no longer a clean convolution), the symbol stream is where a
	// linear channel IS a convolution — so it is the input a training-sequence
	// equalizer (tetra.TrafficExtractor.EnableLMSEqualizer / equalizer.SnapshotLMS)
	// must train on and equalize per burst. Emitted just before the matching
	// DibitSink call. nil ⇒ no symbol emission, zero overhead. See issue #1001.
	SymbolSink func(symbols []complex64, baseIdx int)
	// EnableDCBlock inserts a first-order complex DC-removal high-pass at the
	// very top of Process, ahead of the channel filter, to strip the front-end
	// DC spur that sits on a same-carrier TETRA voice channel (0 Hz offset) and
	// biases the π/4-DQPSK differential decode under heavy multislot load. Safe
	// for TETRA because π/4-DQPSK has a spectral null at DC; off by default and
	// intended for the VOICE receivers only — never the control-channel path,
	// which must not disturb steady-state CC decode. See dcblock.go.
	EnableDCBlock bool
	// EnableEqualizer inserts a blind CMA adaptive equalizer between symbol-
	// timing recovery and the differential decoder. It inverts the linear
	// channel (multipath / ISI / band-edge group delay) that smears the
	// π/4-DQPSK constellation on real captures — the demod-side gap that made
	// otherwise-clean concurrent-load recordings garble. On the reporter's
	// captures it roughly doubles CRC-valid TCH/S burst yield with no regression
	// on clean captures. Off by default (a near-noop on a clean single-carrier
	// synth, but non-zero cost); recommended for live / replayed captures. See
	// internal/dsp/equalizer.SnapshotCMA.
	EnableEqualizer bool
	// EqualizerTaps overrides the CMA tap count (forced odd; <=0 ⇒ default).
	EqualizerTaps int
	// EqualizerMu overrides the CMA step size (<=0 ⇒ default).
	EqualizerMu float64
	// TimingAcquisition arms the feed-forward symbol-timing acquisition
	// (timing_acq.go) at New and again after every Reset, so a receiver
	// started at an unlucky sub-symbol phase does not wait for the timing
	// loop to crawl out of it. ClockGardner only. Off by default: an unarmed
	// receiver is byte-identical to one without it.
	TimingAcquisition bool
	// EqualizerSnapshot overrides the symbols between frozen-tap snapshots
	// (<=0 ⇒ default). Trades convergence speed against phase continuity: the
	// applied filter is frozen between snapshots so each burst decodes with a
	// constant phase, and the one symbol straddling a snapshot is absorbed by
	// the FEC. See equalizer.go.
	EqualizerSnapshot int
}

// ClockMode selects how the receiver decimates the matched-filter
// output to one sample per symbol. Same enum / semantics as the
// P25 Phase 2 receiver's ClockMode:
//
//   - ClockNaive (default): every sps-th sample. Matches the
//     receiver's pre-Gardner behaviour exactly.
//   - ClockGardner: routes through the Gardner symbol-timing-
//     recovery loop in internal/dsp/sync. Recommended for noisier
//     on-air captures.
type ClockMode uint8

const (
	ClockNaive ClockMode = iota
	ClockGardner
)

// ParseClockMode maps a config / user-facing string into a
// ClockMode. Recognised values (case-insensitive): "" / "gardner" /
// "on" / "true" / "1" → ClockGardner (the new default — Gardner
// timing-recovery loop, recommended for live SDR captures); "naive"
// / "off" / "false" / "0" → ClockNaive (pre-Gardner behaviour,
// preserved for tests using sample-aligned synthesized IQ
// fixtures). Unknown strings return ClockGardner with `ok = false`.
func ParseClockMode(s string) (ClockMode, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "":
		return ClockGardner, true
	case "gardner", "on", "true", "1":
		return ClockGardner, true
	case "naive", "off", "false", "0":
		return ClockNaive, true
	default:
		return ClockGardner, false
	}
}

// Receiver is the composed IQ → dibit pipeline.
type Receiver struct {
	dq        *demod.PiOver4DQPSK
	sps       int
	dibitSink tetra.DibitSink
	dibitBase int
	rxOffset  int

	clockMode  ClockMode
	gardner    *sync.Gardner
	afc        *carrierAFC
	chanFilt   *filter.FIR
	softSink   func(diffs []complex64, baseIdx int)
	symbolSink func(symbols []complex64, baseIdx int)
	eq         *equalizer.SnapshotCMA
	equalized  []complex64
	dcBlk      *dcBlock
	dcBuf      []complex64

	// rs resamples a stream that is not a whole number of samples per
	// symbol to one that is (nil otherwise; see the channel-rate const
	// block). fs is the rate after rs, the rate every stage below runs at.
	rs    *dsp.Resampler
	rsBuf []complex64
	fs    float64

	matched   []complex64
	filtered  []complex64
	dibits    []uint8
	diffs     []complex64
	symbols   []complex64
	derotated []complex64
	pending   []complex64

	// emitEnd is one past the last dibit delivered (or being delivered) to
	// the DibitSink: the fence a sync-burst AFC step sets from inside the
	// sink. step holds the sync-burst evidence (syncstep.go); both restart
	// with the dibit numbering on Reset.
	emitEnd int
	step    syncStepper
	// afcReprimed is set when the AFC re-primed its estimate during this
	// Process call (or an earlier one that delivered no dibits); the next
	// delivery fences the stepper behind it (syncStepper.reprimed).
	afcReprimed bool

	// acq is the feed-forward timing acquisition (timing_acq.go); armOnReset
	// re-arms it after every Reset (Options.TimingAcquisition).
	acq        timingAcq
	armOnReset bool
	symbols2   []complex64
}

// New constructs a Receiver. Panics if SampleRateHz or DibitSink are
// unset, or the resulting samples-per-symbol is below 2.
func New(opts Options) *Receiver {
	if opts.SampleRateHz <= 0 {
		panic("receiver: SampleRateHz is required")
	}
	if opts.DibitSink == nil {
		panic("receiver: DibitSink is required")
	}
	spsIn := opts.SampleRateHz / SymbolRate
	if spsIn < 2 {
		panic("receiver: SampleRateHz must be >= 2*SymbolRate (36000 Hz)")
	}
	// A stream that is not a whole number of samples per symbol is resampled
	// to demodSPS (issue #1438); fs is the rate everything below runs at.
	sps := int(spsIn + 0.5)
	fs := opts.SampleRateHz
	var rs *dsp.Resampler
	if math.Abs(spsIn/float64(sps)-1) > resampleMinOffset {
		const whole = demodSPS * SymbolRate
		if l, m := dsp.NearRatio(whole/opts.SampleRateHz, resampleMaxTerm); l != m {
			sps = demodSPS
			rs = dsp.NewResampler(l, m, resampleTapsPerBranch, resampleKaiserBeta)
			fs = opts.SampleRateHz * float64(l) / float64(m)
			// An exact ratio lands on the whole number but for rounding.
			if math.Abs(fs/whole-1) < 1e-9 {
				fs = whole
			}
		}
	}
	span := opts.PulseSpanSymbols
	if span <= 0 {
		span = PulseSpanSymbols
	}
	alpha := opts.Alpha
	if alpha <= 0 {
		alpha = RolloffAlpha
	}
	r := &Receiver{
		dq:         demod.NewPiOver4DQPSK(sps, span, alpha, Rotation),
		sps:        sps,
		dibitSink:  opts.DibitSink,
		softSink:   opts.SoftSink,
		symbolSink: opts.SymbolSink,
		clockMode:  opts.ClockMode,
		rs:         rs,
		fs:         fs,
	}
	// The matched and channel filters are the largest per-sample cost of a
	// wideband TETRA tap (#1321: ~29% of a 5-cell Airspy pump). Both are
	// linear-phase, so each tap pair shares one multiply.
	r.dq.FoldMatchedFilter()
	if r.clockMode == ClockGardner {
		gain := opts.GardnerGain
		if gain <= 0 {
			gain = 0.03
		}
		// The loop's nominal period is the exact one. It is r.sps on a
		// stream at a whole number of samples per symbol; a stream left a
		// few ppm off one (under resampleMinOffset, or the resampling
		// ratio's remainder) is then followed with no standing rate error.
		r.gardner = sync.NewGardner(fs/SymbolRate, gain)
	}
	if opts.EnableDCBlock {
		r.dcBlk = &dcBlock{}
	}
	if opts.EnableAFC {
		r.afc = newCarrierAFC(r.sps)
	}
	if opts.EnableChannelFilter {
		fc := ChannelCutoffHz / fs
		taps := 2*channelFilterSpanSymbols*r.sps + 1 // delay = span*sps = whole symbols
		r.chanFilt = filter.NewFIR(filter.LowpassKaiser(taps, fc, channelFilterBeta))
		r.chanFilt.EnableFolded()
	}
	if opts.EnableEqualizer {
		taps := opts.EqualizerTaps
		if taps <= 0 {
			taps = DefaultEqualizerTaps
		}
		mu := opts.EqualizerMu
		if mu <= 0 {
			mu = DefaultEqualizerMu
		}
		snap := opts.EqualizerSnapshot
		if snap <= 0 {
			snap = DefaultEqualizerSnapshot
		}
		r.eq = equalizer.NewSnapshotCMA(taps, float32(mu), snap)
	}
	if opts.TimingAcquisition {
		r.armOnReset = true
		r.ArmTimingAcquisition()
	}
	return r
}

// Process pushes one chunk of complex64 IQ samples through the
// matched filter, decimates to symbol time, and emits dibits via
// DibitSink.
func (r *Receiver) Process(iq []complex64) {
	if len(iq) == 0 {
		return
	}
	if r.rs != nil {
		r.rsBuf = r.rs.Process(r.rsBuf, iq)
		if iq = r.rsBuf; len(iq) == 0 {
			return
		}
	}
	if r.dcBlk != nil {
		// Strip the front-end DC spur before any filtering so it never enters the
		// matched filter / AFC / differential decode. TETRA-only (voice path); a
		// no-op numerically on a clean, DC-free synthetic fixture.
		r.dcBuf = r.dcBlk.process(r.dcBuf, iq)
		iq = r.dcBuf
	}
	if r.chanFilt != nil {
		// Reject adjacent carriers in the wide channelised passband
		// before matched filtering (issue #553).
		r.filtered = r.chanFilt.Process(r.filtered, iq)
		iq = r.filtered
	}
	r.matched = r.dq.MatchedFilter(r.matched, iq)
	r.dibits = r.dibits[:0]
	r.symbols = r.symbols[:0]

	// Remove the residual carrier offset BEFORE timing recovery: a
	// spinning constellation corrupts the Gardner timing metric (issue
	// #553). The AFC buffers into fixed blocks, so it may emit fewer
	// matched samples than it consumed.
	matched := r.matched
	if r.afc != nil {
		// The AFC's coarse (wide-range) stage reads the pre-matched-filter
		// stream, which is only free of adjacent carriers when the channel
		// filter ran; without it, pass nil so the AFC stays fine-only rather
		// than risk locking the coarse estimate onto a neighbour. When the
		// filter is on, iq still holds that channel-filtered stream here,
		// sample-aligned with r.matched.
		var wide []complex64
		if r.chanFilt != nil {
			wide = iq
		}
		// Sync-burst evidence (ObserveSyncBurst) marks the alias bucket
		// proven; never set when nothing feeds that evidence.
		r.afc.bucketProven = r.step.proven(r.emitEnd)
		reprimes := r.afc.reprimes
		r.derotated = r.afc.Process(r.derotated, r.matched, wide)
		if r.afc.reprimes != reprimes {
			r.afcReprimed = true
		}
		matched = r.derotated
		if len(matched) == 0 {
			return
		}
	}

	if r.clockMode == ClockGardner {
		// An armed acquisition seeds the loop between the two halves of
		// the chunk, so every symbol after the window is timed from the
		// estimate (timing_acq.go).
		k, mu, seed := r.observeTimingAcq(matched)
		r.acq.sampleBase += len(matched)
		if seed {
			r.symbols = r.gardner.Process(r.symbols, matched[:k])
			r.gardner.SetPhase(mu)
			r.symbols2 = r.gardner.Process(r.symbols2[:0], matched[k:])
			r.symbols = append(r.symbols, r.symbols2...)
		} else {
			r.symbols = r.gardner.Process(r.symbols, matched)
		}
	} else {
		r.pending = append(r.pending, matched...)
		for r.rxOffset < len(r.pending) {
			r.symbols = append(r.symbols, r.pending[r.rxOffset])
			r.rxOffset += r.sps
		}
		drop := r.rxOffset - r.sps
		if drop < 0 {
			drop = 0
		}
		if drop > len(r.pending) {
			drop = len(r.pending)
		}
		if drop > 0 {
			copy(r.pending, r.pending[drop:])
			r.pending = r.pending[:len(r.pending)-drop]
			r.rxOffset -= drop
			if r.rxOffset < 0 {
				r.rxOffset = 0
			}
		}
	}
	if len(r.symbols) == 0 {
		return
	}
	if r.eq != nil {
		r.equalized = r.equalized[:0]
		for _, s := range r.symbols {
			r.equalized = append(r.equalized, r.eq.Process(s))
		}
		r.symbols = r.equalized
	}
	if r.softSink != nil {
		// Emit the complex differential (soft info) just before the
		// matching dibits, both keyed by r.dibitBase.
		r.dibits, r.diffs = r.dq.DecodeBoth(r.dibits, r.diffs, r.symbols)
		r.softSink(r.diffs, r.dibitBase)
	} else {
		r.dibits = r.dq.Decode(r.dibits, r.symbols)
	}
	if r.symbolSink != nil {
		// Emit the raw pre-differential symbols (the linear-channel domain a
		// training-sequence equalizer works in), aligned 1:1 with the dibits and
		// keyed by the same base. DecodeBoth/Decode do not mutate r.symbols, so it
		// is still the symbol stream that produced these dibits. Fired before the
		// DibitSink so the extractor's StashSymbols lands before Process consumes
		// the matching dibit block.
		r.symbolSink(r.symbols, r.dibitBase)
	}
	r.emitEnd = r.dibitBase + len(r.dibits)
	if r.afcReprimed {
		// The dibits in this delivery straddle the re-prime; every sync
		// burst that starts in or before them is stale evidence.
		r.afcReprimed = false
		r.step.reprimed(r.emitEnd + syncStepFenceMarginDibits)
	}
	r.dibitSink(r.dibits, r.dibitBase)
	r.dibitBase += len(r.dibits)
}

// CarrierOffsetHz reports the residual carrier-frequency offset the AFC most
// recently estimated, in Hz. Zero when the AFC is disabled (EnableAFC off).
// Diagnostic only — surfaced in the connector's periodic decode-status line so
// an operator can see how far off-centre the tuned control channel sits.
func (r *Receiver) CarrierOffsetHz() float64 {
	if r.afc == nil {
		return 0
	}
	return r.afc.OffsetHz(SymbolRate)
}

// DemodRateHz is the rate of the stream the receiver demodulates: the rate
// it was handed, or, for a stream that was not a whole number of samples
// per symbol, the rate it resamples that stream to (issue #1438).
func (r *Receiver) DemodRateHz() float64 { return r.fs }

// Reset returns the receiver to its initial state. Call on stream
// re-sync (control-channel hunt success, IQ underrun recovery) so
// the matched filter + differential decoder shed their history and
// the DibitSink baseIdx restarts at 0.
func (r *Receiver) Reset() {
	r.dibitBase = 0
	r.emitEnd = 0
	r.step.reset()
	r.afcReprimed = false
	r.dq.Reset()
	r.pending = r.pending[:0]
	r.rxOffset = 0
	if r.rs != nil {
		r.rs.Reset()
	}
	if r.dcBlk != nil {
		r.dcBlk.Reset()
	}
	if r.gardner != nil {
		r.gardner.Reset()
	}
	if r.afc != nil {
		r.afc.Reset()
	}
	if r.chanFilt != nil {
		r.chanFilt.Reset()
	}
	if r.eq != nil {
		r.eq.Reset()
	}
	r.acq.sampleBase = 0
	r.acq.pending = false
	if r.armOnReset {
		r.ArmTimingAcquisition()
	}
}
