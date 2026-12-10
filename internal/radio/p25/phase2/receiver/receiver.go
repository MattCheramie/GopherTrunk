// Package receiver wires the IQ → H-DQPSK dibit chain that feeds the
// P25 Phase 2 control-channel state machine.
//
//	IQ samples
//	  → RRC matched filter (internal/dsp/demod.PiOver4DQPSK)
//	  → naive decimation to one sample per symbol (offset by the
//	    RRC group delay so the centre tap lands on the eye)
//	  → π/8-rotated differential decode → 0..3 dibit
//	  → canonicalise to TIA-102 dibit convention (issue #813)
//	  → phase2.DibitSink
//
// P25 Phase 2 uses H-DQPSK at 6000 sym/s with α = 0.20 RRC pulse
// shaping. The constellation is rotated by π/8 from the standard
// π/4-DQPSK reference, which is what the `rotation` argument on the
// PiOver4DQPSK helper compensates for.
//
// The receiver is intentionally minimal: it composes the matched
// filter + decoder and emits one dibit per `sps` complex samples
// from the matched-filter output. Symbol-time clock recovery
// (Gardner-style on complex IQ, or eye-tracking on |y|² envelope)
// is a follow-up — the connector that lands later wraps a proper
// timing-recovery loop around this when a real-air capture is
// available to calibrate against.
//
// The receiver is stateful and not safe for concurrent Process
// calls. Instantiate one per tuned frequency / per call chain.
package receiver

import (
	"math"
	"strings"

	"github.com/MattCheramie/GopherTrunk/internal/dsp"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/sync"
	"github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2"
)

// P25 Phase 2 H-DQPSK on-air parameters (TIA-102.BBAB).
const (
	// SymbolRate is the channel symbol rate. Each symbol carries
	// one dibit (2 bits) for a total channel capacity of 12 kbps
	// before TDMA slot multiplexing.
	SymbolRate = 6000.0
	// RolloffAlpha is the RRC pulse-shape roll-off.
	RolloffAlpha = 0.20
	// PulseSpanSymbols is the half-span of the RRC pulse on each
	// side of the symbol time.
	PulseSpanSymbols = 8
	// Rotation is the constellation offset for H-DQPSK. The
	// PiOver4DQPSK helper subtracts this from each phase delta
	// before quadrant classification, so a clean +π/8 phase delta
	// lands squarely in the 0b00 quadrant.
	Rotation = math.Pi / 8
)

// Carrier-frequency recovery for the ClockGardner path (issue #813). The
// differential decoder removes a constant carrier *phase* but not the
// per-symbol *rotation* (2π·Δf/SymbolRate) a real (non-TCXO) tuner's
// residual offset Δf imposes; at 6000 baud ~750 Hz already rotates every
// symbol a full π/4 into the wrong quadrant, so the 20-dibit outbound sync
// never correlates and superframes never lock. This mirrors the carrier
// recovery the Phase 1 CQPSK path gained in issue #492 (the C4FM path has
// CoarseAFC for the same reason): a coarse seed, measured once a window holds
// a carrier, removes the bulk offset with the NCO, then a fine Costas loop
// tracks the residual + drift.
//
// On a clean, zero-offset stream the seed estimates ~0 Hz, the NCO is an
// identity mix, the AGC is a unit scalar and Costas drives to zero — so the
// path is a no-op and the synthesized ClockGardner fixtures are unaffected.
const (
	// seedMinSamples is the window the coarse carrier estimate is measured
	// on. Production feeds ~160-200 samples per Process call, so a window
	// accumulates across calls rather than keying off one chunk; 4096
	// samples (~512 symbols) gives the autocorrelation estimate a
	// low-variance average.
	seedMinSamples = 4096
	// seedMaxSeconds bounds how long the receiver keeps measuring windows
	// that hold no usable carrier (issue #1438). A voice chain starts at the
	// grant, before the transmitter keys up, so its first windows are noise:
	// the seed used to be measured once, on those, rejected, and left at
	// 0 Hz for good, which the Costas loop's ±SymbolRate/8 pull-in cannot
	// recover from on a tuner a few ppm off. Each window is now measured in
	// turn until one holds a carrier. After seedMaxSeconds of stream without
	// one the receiver gives up at 0 Hz, as the one-shot seed did, which
	// bounds the cost (a rejected window runs the multipath gate's matched
	// filter) on a carrier the gates never accept.
	seedMaxSeconds = 3.0
	// seedMaxLag is the largest sub-symbol autocorrelation lag the coarse
	// estimator fits a phase-ramp slope through. Lags must stay well below
	// sps (8) so the pairs are within-symbol; 4 matches the CQPSK path.
	seedMaxLag = 4
	// seedMinCoherence is the minimum lag-1 autocorrelation coherence for the
	// coarse estimate to be trusted; below it the stream is too weak/noisy to
	// seed from and the NCO is left identity for the Costas loop to acquire.
	seedMinCoherence = 0.30
	// seedClampHz bounds the applied coarse seed to ±6 kHz of DC — the
	// channel passband; a larger residual is a mis-tuned / un-channelised
	// stream the upstream DDC + PPM correction should have handled.
	seedClampHz = 6000.0
	// seedMaxModulusCV is the multipath gate on the coarse seed, ported from
	// the Phase 1 CQPSK path (issue #492): a simulcast / multipath channel
	// shifts the autocorrelation angle so the estimator reads a spurious
	// offset (measured: a near-spectral-null echo reads ~1 kHz on a 0 Hz
	// carrier), but de-rotating by it and matched-filtering leaves the
	// H-DQPSK symbol modulus blurred by ISI — which a true carrier offset,
	// a pure rotation of the constant-modulus constellation, never does.
	// Above this coefficient of variation the seed is rejected and the NCO
	// left identity, exactly the existing weak-coherence fallback: the
	// Costas loop then acquires the (necessarily in-range) true offset.
	// Same threshold as cqpskSeedMaxModulusCV.
	seedMaxModulusCV = 0.24
	// agc* normalise the matched-filter output ahead of the amplitude-
	// sensitive Gardner timing-error detector (the issue #275 lesson on the
	// CQPSK path). Same values as the CQPSK path — gain normalisation is
	// baud-independent.
	agcReference = 0.95
	agcRate      = 1e-3
	agcMaxGain   = 1e4
	// costas* tune the fine carrier-tracking loop. The CQPSK path used
	// 120 Hz at 4800 baud (~2.5% of baud); 6000·0.025 = 150 Hz keeps the
	// same normalised loop bandwidth. The loop's pull-in is only
	// ±SymbolRate/8 = ±750 Hz, which is why the coarse seed must precede it.
	costasLoopBWHz = 150.0
	costasDamping  = 0.707
)

// Channel-rate handling (issue #1438). Everything below the top of Process
// is built on a whole number of samples per symbol: the matched filter, the
// timing acquisition's windows, the stride of the carrier seed's modulus
// gate. The rate the receiver is handed is not always one. A dedicated voice
// SDR's front end divides the SDR rate by a whole number, so 2.048, 2.5, 3
// and 10 MS/s give 48762, 48077, 48387 and 48077 Hz (8.127, 8.013 and 8.065
// samples per symbol), and a wideband tap whose resampling ratio had to be
// approximated lands a fraction of a percent off 48 kHz. Such a stream used
// to be demodulated as if it had the rounded count: the timing loop, which
// holds about 40 ppm of rate error at the voice chain's gain, slipped
// continuously and at 3 MS/s no burst was framed. It is now resampled, first
// thing, to the nearest whole number of samples per symbol, so every stage
// below runs as it does at 48 kHz.
const (
	// resampleMinOffset is the rate offset from a whole number of samples
	// per symbol above which the stream is resampled. Below it the whole-
	// number stages are unaffected (the modulus gate's 512-symbol window
	// drifts under a sample) and the timing loop takes the exact period
	// instead, so an on-rate stream is processed exactly as before.
	resampleMinOffset = 200e-6
	// resampleMaxTerm bounds both terms of the resampling ratio. Every
	// offset above resampleMinOffset has a ratio within it (the nearest
	// (n+1)/n needs n ≤ 5000), and a whole-number SDR rate divided by a
	// whole number reduces to an exact one (3 MS/s: 124/125; 2.048 MS/s:
	// 63/64; 2.5, 5 and 10 MS/s: 624/625).
	resampleMaxTerm = 8192
	// resampleTapsPerBranch and resampleKaiserBeta shape the resampler's
	// prototype. Measured flat within 0.001 dB across the H-DQPSK channel
	// (±3.6 kHz) at 124/125 and 63/64, and at 5/6 and 6/5 near the 12 kHz
	// minimum rate.
	resampleTapsPerBranch = 16
	resampleKaiserBeta    = 7.0
)

// nearRatio is dsp.NearRatio, where it moved when the TETRA receiver came to
// need it too.
func nearRatio(x float64, limit int) (l, m int) { return dsp.NearRatio(x, limit) }

// Options configures a Receiver.
type Options struct {
	// SampleRateHz is the IQ sample rate after any upstream
	// channelization. Required; must be ≥ 2 × SymbolRate (12 kHz). It need
	// not be a whole number of samples per symbol: the receiver resamples a
	// stream that is not (see the channel-rate const block).
	SampleRateHz float64
	// DibitSink receives the raw dibit stream the receiver decodes
	// from IQ. Required.
	DibitSink phase2.DibitSink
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
	// SoftDecision enables soft-decision output: alongside the hard dibits the
	// receiver emits, per dibit, the complex differential in the diagonal frame
	// (b0 = Re<0, b1 = Im<0) via SoftSink, so the Phase 2 MAC path can run a
	// true per-bit soft Viterbi (~1.5-2 dB of coding gain the hard slicer
	// discards; issue #915). Requires SoftSink; the hard DibitSink is not
	// called on the soft path. Default false ⇒ the hard path runs
	// byte-identically. ClockGardner only.
	SoftDecision bool
	// SoftSink receives the (dibits, soft, baseIdx) stream when SoftDecision is
	// set. Required in that case.
	SoftSink phase2.SoftDibitSink
	// Equalizer enables a blind constant-modulus (CMA) adaptive equalizer on
	// the recovered symbol stream, after carrier recovery and before the
	// differential decode (issue #915). It removes the residual inter-symbol
	// interference a real channel leaves on the absolute symbols — RRC
	// pulse-shape mismatch, a fractional Gardner timing error, mild multipath —
	// which widens the differential-phase decision and costs the outer
	// RS(24,16,9) symbol errors on an otherwise-decodable burst. CMA is used
	// (not decision-directed) because the H-DQPSK absolute constellation spins
	// π/8 per symbol and has no fixed phase grid; CMA is rotation-invariant.
	// ClockGardner only. Default false ⇒ the symbol stream is untouched (an
	// AWGN-limited channel gains nothing from equalization, so this stays
	// opt-in). See sync.LMSEqualizer.CMAUpdate.
	Equalizer bool
	// EqualizerTaps overrides the equalizer tap count (forced odd). <= 0 uses
	// eqDefaultTaps. Only meaningful when Equalizer is set.
	EqualizerTaps int
	// EqualizerMu overrides the equalizer NLMS/CMA step. <= 0 uses eqDefaultMu.
	// Only meaningful when Equalizer is set.
	EqualizerMu float64
	// EnableDCBlock inserts a first-order complex DC-removal high-pass at the
	// very top of Process, ahead of the NCO / matched filter — the same stage
	// the P25 Phase 1 and TETRA voice receivers run. A zero-IF front end's LO
	// self-mixing leaves a static DC spur at 0 Hz that sits directly on an
	// on-channel voice DDC; the constant complex bias shifts every absolute
	// symbol identically, which does NOT cancel in the differential decode
	// and closes the H-DQPSK decision regions on a weak signal. Corner ≈1 Hz
	// at 48 kHz, decades below the 6000-baud modulation, so a DC-free stream
	// is essentially untouched. Default false — opt-in via
	// p25_phase2_dc_block, voice-receiver only (never the CC path).
	EnableDCBlock bool
	// SyncFramer is the AirFramer the receiver's dibits feed, when the
	// receiver is to steer its carrier from the frame sync (issue #1438;
	// see stepFromSync and trackCarrier). The caller still feeds the framer
	// from its sink; the receiver only reads it and reports carrier steps
	// to it. Reset leaves the framer alone: the restarted dibit count is a
	// discontinuity to it, and it re-hunts. nil keeps the receiver exactly
	// as it was without it. ClockGardner only.
	SyncFramer *phase2.AirFramer
}

// Equalizer defaults. A modest step keeps CMA's noise enhancement low on a
// weak channel while still opening a moderately closed eye within a burst.
const (
	eqDefaultTaps = 11
	eqDefaultMu   = 0.05
)

// ClockMode selects how the receiver decimates the matched-filter
// output to one sample per symbol.
//
//   - ClockNaive (default): picks every sps-th sample starting at
//     an offset advanced by sps each emission. Works on
//     synthesized signals whose symbol-time peaks fall at fixed
//     sample positions; matches the receiver's pre-Gardner
//     behaviour exactly.
//
//   - ClockGardner: routes the matched-filter output through the
//     Gardner symbol-timing-recovery loop in internal/dsp/sync —
//     non-data-aided, complex-valued, with cross-call state for
//     chunked streams. Useful for noisier on-air captures where
//     the symbol clock isn't perfectly aligned with the SDR
//     sample clock.
//
// Wiring Gardner into the pipeline is the follow-up the Gardner
// primitive PR (#128) called out; the choice is per-receiver and
// runtime-configurable so the existing test fixtures (which
// depend on fixed sample alignment) keep passing under
// ClockNaive while ClockGardner becomes the recommended default
// for live SDR captures.
type ClockMode uint8

const (
	ClockNaive ClockMode = iota
	ClockGardner
)

// ParseSoftDecision maps a config / user-facing string into the
// Options.SoftDecision boolean. Recognised values (case-insensitive):
// "" / "off" / "false" / "0" → false (the default — the hard slicer,
// byte-for-byte the historical behaviour); "on" / "true" / "1" → true
// (feed the demodulator's soft differentials into the per-bit soft
// Viterbi on the MAC trellis, recovering the ~1.5-2 dB of coding gain
// the hard slicer discards; issue #915). Unknown strings return false
// with `ok = false` so callers can warn and fall back.
func ParseSoftDecision(s string) (on bool, ok bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "off", "false", "0":
		return false, true
	case "on", "true", "1":
		return true, true
	default:
		return false, false
	}
}

// ParseEqualizer maps a config / user-facing string into the
// Options.Equalizer boolean. Recognised values (case-insensitive): "" /
// "off" / "false" / "0" → false (the default — no equalization, the symbol
// stream is untouched); "on" / "true" / "1" / "cma" → true (blind CMA
// adaptive equalizer on the traffic-channel symbol stream, removing residual
// ISI ahead of the differential decode; issue #915). Unknown strings return
// false with `ok = false` so callers can warn and fall back.
func ParseEqualizer(s string) (on bool, ok bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "off", "false", "0":
		return false, true
	case "on", "true", "1", "cma":
		return true, true
	default:
		return false, false
	}
}

// ParseDCBlock maps a config / user-facing string into the
// Options.EnableDCBlock boolean. Recognised values (case-insensitive): "" /
// "off" / "false" / "0" → false (the default — the IQ stream is untouched);
// "on" / "true" / "1" → true (first-order DC-removal high-pass ahead of the
// demod, removing a zero-IF front end's LO leakage spur from an on-channel
// voice DDC). Unknown strings return false with `ok = false` so callers can
// warn and fall back.
func ParseDCBlock(s string) (on bool, ok bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "off", "false", "0":
		return false, true
	case "on", "true", "1":
		return true, true
	default:
		return false, false
	}
}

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
	dq           *demod.PiOver4DQPSK
	sps          int
	span         int     // RRC half-span, kept for the seed's multipath gate
	alpha        float64 // RRC roll-off, kept for the seed's multipath gate
	dibitSink    phase2.DibitSink
	softSink     phase2.SoftDibitSink
	softDecision bool
	dibitBase    int
	// rxOffset is the absolute sample index where the next symbol
	// centre should be picked from the matched-filter output. It
	// advances by sps each time we emit a dibit, and wraps when the
	// pending matched-filter buffer is consumed.
	rxOffset int

	clockMode ClockMode
	gardner   *sync.Gardner
	// symCount is how many symbols the Gardner loop has emitted since New
	// or the last Reset (SymbolClock). spsExact is the symbol period in
	// samples at the configured rate; the loop is built for it rounded.
	symCount int64
	spsExact float64
	// eq is the optional blind CMA equalizer applied to the post-Costas
	// symbol stream before the differential decode (ClockGardner only; nil
	// when Options.Equalizer is unset). See Options.Equalizer and issue #915.
	eq *sync.LMSEqualizer
	// dcBlk is the optional DC-removal high-pass applied to the raw IQ at
	// the top of Process (nil when Options.EnableDCBlock is unset). See
	// Options.EnableDCBlock.
	dcBlk *dcBlock
	dcBuf []complex64 // dcBlk scratch, reused across calls

	// Carrier-frequency recovery (ClockGardner only; nil under ClockNaive).
	// nco removes the coarse seed from the raw IQ; costas tracks the residual
	// on the symbol stream; agc normalises ahead of Gardner. See the
	// carrier-recovery const block and issue #813.
	nco    *dsp.NCO
	agc    *dsp.AGC
	costas *sync.QPSKCostas
	// costasFed is true once the Costas loop has seen a symbol, from which
	// point its offset includes the convention's rotationHz.
	costasFed bool
	fs        float64 // rate of the stream being demodulated: the NCO seed, Hz reporting
	// rs resamples a stream that is not a whole number of samples per symbol
	// to one that is (nil for one that is; see the channel-rate const
	// block). inRate is the rate the caller feeds, fs the rate after rs.
	rs      *dsp.Resampler
	rsBuf   []complex64
	inRate  float64
	seeded  bool    // coarse carrier seed decided (measured, or given up)
	seedHz  float64 // coarse carrier offset the NCO removes (Hz)
	seedBuf []complex64
	// seedMeasured is true when the seed came from a window that held a
	// carrier, false when the receiver gave up and left the NCO at 0 Hz.
	// seedAt is the raw IQ sample at which the seed was decided, rawSamples
	// the raw IQ samples processed since New / Reset.
	seedMeasured bool
	seedAt       int64
	rawSamples   int64

	// Carrier steering from the frame sync (Options.SyncFramer; nil framer:
	// none of this runs). est* is the running carrier estimate on
	// half-overlapping seed windows of raw IQ: estHz the last window that
	// held an estimate, estPrevOK whether the window just before the
	// current one did. reseedWait counts windows left in the hold-off after
	// a re-seed; stepFence is the dibit index before which a rotated sync is
	// not taken as evidence after a step.
	framer         *phase2.AirFramer
	estBuf         []complex64
	estHz          float64
	estHave        bool
	estPrevOK      bool
	reseedWait     int
	stepFence      int
	carrierSteps   int
	carrierReseeds int

	// Feed-forward symbol-timing acquisition (ArmTimingAcquisition;
	// ClockGardner only). sampleBase counts the matched-filter samples
	// processed before the current chunk.
	acqPending  bool
	acqSkip     int
	acqBuf      []complex64
	acqStart    int
	acqHaveCand bool
	acqCandInst float64
	acqWindows  int // windows with an eye that did not confirm
	acqIdle     int // windows with no eye (noise before the key-up)
	sampleBase  int
	timingSeeds int
	symbols2    []complex64 // Gardner output after a mid-chunk seed

	// Scratch buffers reused across calls.
	rotated []complex64 // NCO-de-rotated IQ, fed to the matched filter
	matched []complex64
	dibits  []uint8
	diffs   []complex64 // soft path: per-symbol differential from DecodeBoth
	soft    []complex64 // soft path: differential rotated into the diagonal frame
	symbols []complex64
	// pending holds matched-filter samples from prior Process calls
	// that didn't align with a symbol centre and are needed for the
	// next decimation step (ClockNaive). Under ClockGardner the
	// Gardner loop manages its own cross-call tail internally.
	pending []complex64
}

// New constructs a Receiver. Panics if SampleRateHz or DibitSink are
// unset, or the resulting samples-per-symbol is below 2.
func New(opts Options) *Receiver {
	if opts.SampleRateHz <= 0 {
		panic("receiver: SampleRateHz is required")
	}
	if opts.SoftDecision {
		if opts.SoftSink == nil {
			panic("receiver: SoftSink is required when SoftDecision is set")
		}
	} else if opts.DibitSink == nil {
		panic("receiver: DibitSink is required")
	}
	spsIn := opts.SampleRateHz / SymbolRate
	if spsIn < 2 {
		panic("receiver: SampleRateHz must be >= 2*SymbolRate (12000 Hz)")
	}
	// A stream that is not a whole number of samples per symbol is resampled
	// to one that is (issue #1438); fs is the rate everything below runs at.
	sps := int(spsIn + 0.5)
	fs := opts.SampleRateHz
	var rs *dsp.Resampler
	if math.Abs(spsIn/float64(sps)-1) > resampleMinOffset {
		if l, m := nearRatio(float64(sps)/spsIn, resampleMaxTerm); l != m {
			rs = dsp.NewResampler(l, m, resampleTapsPerBranch, resampleKaiserBeta)
			fs = opts.SampleRateHz * float64(l) / float64(m)
			// An exact ratio lands on the whole number but for rounding.
			if whole := float64(sps) * SymbolRate; math.Abs(fs/whole-1) < 1e-9 {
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
		dq:  demod.NewPiOver4DQPSK(sps, span, alpha, Rotation),
		sps: sps,
		// The demodulated stream's period: SymbolClock() counts that
		// stream's samples, not the input's.
		spsExact:     fs / SymbolRate,
		span:         span,
		alpha:        alpha,
		dibitSink:    opts.DibitSink,
		softSink:     opts.SoftSink,
		softDecision: opts.SoftDecision,
		clockMode:    opts.ClockMode,
		fs:           fs,
		rs:           rs,
		inRate:       opts.SampleRateHz,
	}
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
		r.nco = dsp.NewNCO(0, fs)
		r.agc = dsp.NewAGC(agcReference, agcRate, agcMaxGain)
		// Rotation-aware: H-DQPSK's π/8 constellation locks the detector to
		// 4·(π/8) = π/2, not the π/4 family's π. The wrong constant would
		// settle a π/8 per-symbol bias that halves the decision margin.
		r.costas = sync.NewQPSKCostasForRotation(SymbolRate, costasLoopBWHz, costasDamping, Rotation)
		r.framer = opts.SyncFramer
		if opts.Equalizer {
			taps := opts.EqualizerTaps
			if taps <= 0 {
				taps = eqDefaultTaps
			}
			mu := opts.EqualizerMu
			if mu <= 0 {
				mu = eqDefaultMu
			}
			r.eq = sync.NewLMSEqualizer(taps, mu)
		}
	}
	if opts.EnableDCBlock {
		r.dcBlk = &dcBlock{}
	}
	return r
}

// Process pushes one chunk of complex64 IQ samples through the
// matched filter, decimates to symbol time, and emits dibits via
// DibitSink.
func (r *Receiver) Process(iq []complex64) {
	if r.framer == nil {
		r.process(iq)
		return
	}
	// The framer's evidence arrives with the dibits, so a step taken at the
	// end of each caller's chunk would land wherever the caller cut the
	// stream. Once the seed is decided the stream is cut here into blocks
	// fixed in stream time and the framer is read at each block's end, so
	// the steps do not depend on how the caller chunks its IQ. Until then
	// chunks go through whole, as without a framer: the gated seed is
	// applied at the end of a caller's chunk, and cutting them would move it.
	blk := int64(r.sps * syncCheckSymbols)
	for len(iq) > 0 {
		whole := !r.seeded
		n := len(iq)
		if !whole {
			n = min(int(blk-r.rawSamples%blk), n)
		}
		r.process(iq[:n])
		iq = iq[n:]
		if whole || r.rawSamples%blk == 0 {
			r.stepFromSync()
		}
	}
}

func (r *Receiver) process(iq []complex64) {
	if len(iq) == 0 {
		return
	}
	// Bring a stream that is not a whole number of samples per symbol to one
	// that is (issue #1438). nil (no-op) at 48 kHz.
	if r.rs != nil {
		r.rsBuf = r.rs.Process(r.rsBuf, iq)
		if iq = r.rsBuf; len(iq) == 0 {
			return
		}
	}
	// Strip a zero-IF front end's static DC spur first, so every downstream
	// stage — the coarse-seed accumulator included — sees a DC-free stream.
	// nil (no-op) unless Options.EnableDCBlock.
	if r.dcBlk != nil {
		r.dcBuf = r.dcBlk.process(r.dcBuf, iq)
		iq = r.dcBuf
	}
	r.dibits = r.dibits[:0]
	r.symbols = r.symbols[:0]

	if r.clockMode == ClockGardner {
		// Coarse carrier seed (issue #813): a real tuner's residual offset
		// spins the differential constellation so the sync never correlates.
		// Measure it on accumulated raw IQ, window by window until one holds
		// a carrier (feedCarrierSeed), and tune it out with the NCO before
		// the matched filter; the Costas loop below then tracks the residual
		// and drift. Until then the NCO is an identity mix, so a
		// centred/zero-offset stream is unaffected.
		if !r.seeded {
			r.feedCarrierSeed(iq)
			if r.framer != nil && r.seeded && r.seedHz != 0 {
				r.fenceSync()
			}
		}
		if r.framer != nil {
			r.trackCarrier(iq)
		}
		r.rawSamples += int64(len(iq))
		r.rotated = r.nco.Mix(r.rotated, iq)
		r.matched = r.dq.MatchedFilter(r.matched, r.rotated)
		// The armed acquisition measures the raw matched-filter output: its
		// statistic is scale-free, and the AGC's start-up ramp would only
		// blur it.
		k, mu, seed := r.observeTimingAcq()
		r.sampleBase += len(r.matched)
		// Normalise amplitude ahead of the gain-sensitive Gardner TED.
		r.matched = r.agc.Process(r.matched, r.matched)
		// Gardner manages its own cross-call tail state, so the
		// receiver hands each matched-filter chunk straight in. A confirmed
		// acquisition seeds the loop between the two halves of the chunk,
		// so every symbol after the window is timed from the estimate.
		if seed {
			r.symbols = r.gardner.Process(r.symbols, r.matched[:k])
			r.gardner.SetPhase(mu)
			r.symbols2 = r.gardner.Process(r.symbols2, r.matched[k:])
			r.symbols = append(r.symbols, r.symbols2...)
		} else {
			r.symbols = r.gardner.Process(r.symbols, r.matched)
		}
		r.symCount += int64(len(r.symbols))
		// Fine carrier tracking: de-rotate each symbol so the residual
		// per-symbol rotation the coarse seed left behind is removed before
		// the differential decode. The loop locks the phase steps onto the
		// π/8-rotated grid (lockPhase 4·Rotation), so it runs rotationHz
		// past the carrier, and the downstream Decode applies the static
		// π/8 subtraction that takes it back out.
		for i, y := range r.symbols {
			r.symbols[i] = r.costas.Update(y)
		}
		if len(r.symbols) > 0 {
			r.costasFed = true
		}
		// Blind CMA equalization (issue #915): remove residual ISI on the
		// carrier-corrected absolute symbols before the differential decode.
		// CMA (not decision-directed) because the H-DQPSK constellation spins
		// π/8/symbol and has no fixed phase grid; the centre-spike init makes
		// this transparent on a clean signal. Opt-in via Options.Equalizer.
		if r.eq != nil {
			for i, y := range r.symbols {
				r.symbols[i] = r.eq.CMAUpdate(y)
			}
		}
	} else {
		r.matched = r.dq.MatchedFilter(r.matched, iq)
		// Naive decimation: pick every sps-th sample starting at
		// rxOffset, preserving cross-call state in r.pending.
		r.pending = append(r.pending, r.matched...)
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
	if r.softDecision {
		// Soft path: recover the hard dibit AND the complex differential
		// (DecodeBoth, as the TETRA receiver does). The differential's ideal
		// points sit at π/8 + k·π/2; rotating by +π/8 puts them on the
		// diagonals, so the two on-air bits become the signs of Re and Im —
		// the frame framing.DecodeP25TrellisSoftC expects (issue #915).
		r.dibits, r.diffs = r.dq.DecodeBoth(r.dibits, r.diffs, r.symbols)
		if cap(r.soft) < len(r.diffs) {
			r.soft = make([]complex64, len(r.diffs))
		}
		r.soft = r.soft[:len(r.diffs)]
		const c, s = float32(0.9238795325112867), float32(0.3826834323650898) // cos/sin(π/8)
		for i, d := range r.dibits {
			r.dibits[i] = canonicalDibitRemap[d&3]
			re, im := real(r.diffs[i]), imag(r.diffs[i])
			r.soft[i] = complex(re*c-im*s, re*s+im*c)
		}
		r.softSink(r.dibits, r.soft, r.dibitBase)
		r.dibitBase += len(r.dibits)
		return
	}
	r.dibits = r.dq.Decode(r.dibits, r.symbols)
	// Canonicalise the dibit convention (issue #813). demod.DQPSK.Decode
	// assigns the two negative-phase symbols the dibit values 3 and 2 where
	// the P25 standard (TIA-102.BBAC; SDRtrunk Dibit.java) uses 2 and 3 —
	// i.e. its quadrant slicer emits 2 and 3 swapped for a real, standard
	// π/4-DQPSK-family transmitter. Left uncorrected, every downstream stage
	// (20-dibit outbound sync correlation, ISCH Golay, and the MAC
	// trellis/RS FEC) sees a 2↔3-transposed stream and never decodes real
	// air, so `algorithm_id`/`key_id` never populate. The swap is an
	// involution, so remapping [0,1,3,2] converts DQPSK.Decode's output to
	// the canonical TIA-102 dibits the whole superframe/MAC chain and the
	// authoritative OutboundSyncHex (0x575D57F7FF) are written against. This
	// mirrors the verified P25 Phase 1 CQPSK path, which applies the
	// identical lsmDibitRemap (issue #492); Phase 2 was missing it.
	for i, d := range r.dibits {
		r.dibits[i] = canonicalDibitRemap[d&3]
	}
	r.dibitSink(r.dibits, r.dibitBase)
	r.dibitBase += len(r.dibits)
}

// feedCarrierSeed adds one chunk of raw IQ to the coarse carrier seed's
// measurement (issue #813), in windows of seedMinSamples whatever the chunk
// size, and applies the seed once a window holds a carrier. The NCO mixes the
// whole chunk at the offset decided.
func (r *Receiver) feedCarrierSeed(iq []complex64) {
	for off := 0; off < len(iq) && !r.seeded; {
		n := min(seedMinSamples-len(r.seedBuf), len(iq)-off)
		r.seedBuf = append(r.seedBuf, iq[off:off+n]...)
		off += n
		if len(r.seedBuf) < seedMinSamples {
			return
		}
		hz, ok := estimateCarrierSeed(r.seedBuf, r.fs, seedMaxLag)
		// Multipath gate (issue #492, ported from the Phase 1 CQPSK path):
		// reject a seed whose de-rotation leaves the symbol modulus
		// ISI-blurred — that offset is channel bias, not a carrier error, and
		// applying it would spin the stream past the Costas loop's
		// ±SymbolRate/8 pull-in for good. Receiver noise fails the same gate
		// (its modulus is Rayleigh), which is what tells a window before the
		// key-up from one after it.
		if ok && r.seedModulusCV(r.seedBuf, 2*math.Pi*hz/r.fs) > seedMaxModulusCV {
			ok = false
		}
		at := r.rawSamples + int64(off)
		// A window with no usable carrier is not the answer: measure the next
		// one (issue #1438). The windows overlap by half, so the first one
		// wholly after the key-up ends at most half a window after it. Only
		// after seedMaxSeconds does the receiver settle on 0 Hz, leaving the
		// NCO identity for the fine loop to acquire an in-range offset.
		if !ok && float64(at) < seedMaxSeconds*r.fs {
			keep := seedMinSamples / 2
			r.seedBuf = r.seedBuf[:copy(r.seedBuf, r.seedBuf[len(r.seedBuf)-keep:])]
			continue
		}
		if !ok {
			hz = 0
		}
		hz = max(-seedClampHz, min(seedClampHz, hz))
		r.seedHz = hz
		r.seeded = true
		r.seedMeasured = ok
		r.seedAt = at
		r.seedBuf = nil
		if hz != 0 {
			r.nco.SetOffset(hz, r.fs)
			// The pre-seed samples ran through an identity NCO, so the Costas
			// frequency integrator wound toward the uncorrected offset; reset
			// it to re-acquire on the now-centred signal. Gardner is left
			// running — it re-locks within a few symbols and resetting it
			// would discard symbol timing. When the NCO stays at 0 Hz the loop
			// is left alone: it may already have acquired an in-range offset
			// during the windows measured.
			r.costas.Reset()
		}
	}
}

// Carrier steering from the frame sync (Options.SyncFramer, issue #1438).
//
// The gated seed above is measured on one window and can be wrong two ways
// the receiver cannot see by itself: no window passes its gate on a weak
// carrier (the seed stays at 0 Hz and an SDR a few kHz off never decodes),
// and the fourth-power Costas loop can lock k·SymbolRate/4 off the carrier,
// where the constellation maps onto itself and every dibit comes out turned
// by k quarter turns. The framer sees both: it finds the S-ISCH under the
// rotation, or not at all. Two additions use that:
//
//   - stepFromSync: an S-ISCH grid confirmed under rotation r says the
//     carrier is r·SymbolRate/4 above the loop's lock, modulo SymbolRate.
//     The NCO steps by the candidate nearest the running window estimate
//     (which needs to be within ±SymbolRate/2 of the carrier; before the
//     first window ends, an estimate of the samples so far), the Costas
//     loop is left alone (its frequency state is right modulo the step), and
//     the framer stops turning the stream. A step fences off rotation
//     evidence for stepFenceDibits, so bursts decoded before it took effect
//     cannot step it again.
//
//   - trackCarrier: while the framer holds no grid (Locked is false: never
//     locked, or no recognized ISCH for two superframes), two consecutive
//     windows that agree within reseedAgreeHz and sit more than
//     reseedMinMoveHz from where the receiver is tuned (CarrierOffsetHz:
//     the NCO plus the loop's lock) re-seed the NCO and reset the loop, then
//     hold off reseedHoldWindows windows. The candidate must look like a
//     carrier (modulus CV at most reseedPresenceCV, looser than the seed's
//     multipath gate) AND leave a clearly tighter modulus than the tuning in
//     use (at most reseedBetterRatio of its CV): a two-ray channel biases
//     the window estimate by ~1 kHz with a CV that reads as a carrier, but
//     no better than the true tuning's. This is the way back from a wrong
//     step or a wrong seed, and the seed for a carrier too weak for the gate.
//
// Nothing moves the carrier while the framer has its grid, except a
// confirmed rotated sync. The thresholds were set on the nine Phase 2 call
// captures attached to issue #1438 with white noise added: the decode is
// flat within ~1 % over CV 0.35-0.45, agreement 150-600 Hz and a hold of
// 1-4 windows.
const (
	// syncCheckSymbols is how often (in symbols of stream time) the
	// receiver reads the framer's rotation.
	syncCheckSymbols = 48
	// stepFenceDibits: four 180-dibit packets (two S-ISCH at least).
	stepFenceDibits   = 4 * phase2.AirPacketDibits
	reseedAgreeHz     = 300.0
	reseedMinMoveHz   = 300.0
	reseedPresenceCV  = 0.42
	reseedBetterRatio = 0.9
	reseedHoldWindows = 4
)

// trackCarrier measures the carrier on half-overlapping seed windows of raw
// IQ for the whole stream and re-seeds the NCO from them while the framer
// holds no grid (see the block above).
func (r *Receiver) trackCarrier(iq []complex64) {
	for off := 0; off < len(iq); {
		n := min(seedMinSamples-len(r.estBuf), len(iq)-off)
		r.estBuf = append(r.estBuf, iq[off:off+n]...)
		off += n
		if len(r.estBuf) < seedMinSamples {
			return
		}
		hz, ok := estimateCarrierSeed(r.estBuf, r.fs, seedMaxLag)
		if r.reseedWait > 0 {
			r.reseedWait--
		}
		if ok {
			hz = max(-seedClampHz, min(seedClampHz, hz))
			if !r.framer.Locked() && r.reseedWait == 0 && r.estPrevOK && math.Abs(hz-r.estHz) <= reseedAgreeHz {
				cand := (hz + r.estHz) / 2
				if math.Abs(cand-r.CarrierOffsetHz()) > reseedMinMoveHz && r.reseedLooksBetter(cand) {
					r.seedHz, r.seeded, r.seedMeasured = cand, true, true
					r.seedAt = r.rawSamples + int64(off)
					r.seedBuf = nil
					r.nco.SetOffset(cand, r.fs)
					r.costas.Reset()
					r.reseedWait = reseedHoldWindows
					r.carrierReseeds++
					r.fenceSync()
				}
			}
			r.estHz, r.estHave = hz, true
		}
		r.estPrevOK = ok
		keep := seedMinSamples / 2
		r.estBuf = r.estBuf[:copy(r.estBuf, r.estBuf[len(r.estBuf)-keep:])]
	}
}

// reseedLooksBetter reports whether the window estimate cand looks like a
// carrier and fits the current window clearly better than the tuning in use
// (the NCO plus the loop's lock).
func (r *Receiver) reseedLooksBetter(cand float64) bool {
	cv := r.seedModulusCV(r.estBuf, 2*math.Pi*cand/r.fs)
	if cv > reseedPresenceCV {
		return false
	}
	return cv <= reseedBetterRatio*r.seedModulusCV(r.estBuf, 2*math.Pi*r.CarrierOffsetHz()/r.fs)
}

// stepFromSync steps the NCO when the framer has confirmed its grid under a
// rotation (see the block above trackCarrier).
func (r *Receiver) stepFromSync() {
	if r.nco == nil {
		return
	}
	rot, ok := r.framer.Rotation()
	if !ok || rot == 0 || r.dibitBase < r.stepFence {
		return
	}
	// The rotation gives the carrier modulo SymbolRate; the window estimate
	// picks which. A step can come before the first tracked window ends (a
	// carrier already up when the stream starts gives the framer its second
	// S-ISCH about 80 ms in, the window ends at 85 ms), and at rotation 2
	// the candidates are ±3000 Hz: with no estimate, the one that leaves the
	// tuning nearer 0 Hz is the wrong one for any carrier more than 3 kHz
	// off. So with no window yet, measure the last half window of raw IQ:
	// the framer has just seen two packets on its grid there.
	lock := r.CarrierOffsetHz()
	coarse := 0.0
	if r.estHave {
		coarse = r.estHz
	} else if hz, ok := estimateCarrierSeed(r.estBuf[max(0, len(r.estBuf)-seedMinSamples/2):], r.fs, seedMaxLag); ok {
		coarse = max(-seedClampHz, min(seedClampHz, hz))
	}
	step := float64(rot) * SymbolRate / 4
	if alt := step - SymbolRate; math.Abs(lock+alt-coarse) < math.Abs(lock+step-coarse) {
		step = alt
	}
	r.seedHz += step
	r.seeded = true
	r.seedBuf = nil
	r.nco.SetOffset(r.seedHz, r.fs)
	// The matched filter still holds span symbols mixed before the step.
	r.framer.CarrierStepped(r.dibitBase + r.span)
	r.fenceSync()
	r.carrierSteps++
}

// fenceSync stops the framer's rotation from counting as evidence until the
// dibits decoded after the NCO last moved (a step, a re-seed or the gated
// seed) have had stepFenceDibits to replace what the framer saw before it:
// a rotation measured against the old NCO would step the new one wrong.
func (r *Receiver) fenceSync() {
	r.stepFence = r.dibitBase + r.span + stepFenceDibits
}

// CarrierSteps is the number of times a rotated frame sync stepped the
// carrier (Options.SyncFramer).
func (r *Receiver) CarrierSteps() int { return r.carrierSteps }

// CarrierReseeds is the number of times the receiver re-seeded the carrier
// while the framer held no grid (Options.SyncFramer).
func (r *Receiver) CarrierReseeds() int { return r.carrierReseeds }

// canonicalDibitRemap converts demod.DQPSK.Decode's π/4-DQPSK quadrant
// output to the canonical TIA-102 dibit convention. The decoder lands the
// four differential phases at dibits {+π/4→0, +3π/4→1, −π/4→3, −3π/4→2};
// the P25 standard assigns −π/4→2 and −3π/4→3, so the last two are swapped.
// Swapping 2↔3 is its own inverse. Identical to the Phase 1 CQPSK path's
// lsmDibitRemap (issue #492); see the remap comment in Process (issue #813).
var canonicalDibitRemap = [4]uint8{0, 1, 3, 2}

// Reset returns the receiver to its initial state. Call on stream
// re-sync (control-channel hunt success, IQ underrun recovery) so
// the matched filter + differential decoder shed their history and
// the DibitSink baseIdx restarts at 0.
func (r *Receiver) Reset() {
	r.dibitBase = 0
	if r.rs != nil {
		r.rs.Reset()
	}
	r.dq.Reset()
	r.pending = r.pending[:0]
	r.rxOffset = 0
	if r.gardner != nil {
		r.gardner.Reset()
	}
	if r.nco != nil {
		r.nco.Reset()
		r.nco.SetOffset(0, r.fs) // identity until the seed re-fires
	}
	if r.agc != nil {
		r.agc.Reset()
	}
	if r.costas != nil {
		r.costas.Reset()
	}
	r.costasFed = false
	if r.eq != nil {
		r.eq.Reset()
	}
	if r.dcBlk != nil {
		r.dcBlk.Reset()
	}
	r.seeded = false
	r.seedHz = 0
	r.seedBuf = nil
	r.seedMeasured = false
	r.seedAt = 0
	r.rawSamples = 0
	r.estBuf = r.estBuf[:0]
	r.estHz, r.estHave, r.estPrevOK = 0, false, false
	r.reseedWait, r.stepFence = 0, 0
	r.carrierSteps, r.carrierReseeds = 0, 0
	r.acqPending = false
	r.acqBuf = r.acqBuf[:0]
	r.acqHaveCand = false
	r.sampleBase = 0
	r.symCount = 0
}

// SymbolClock reports where the timing loop stands, for a measurement of the
// received symbol rate (sync.ClockRate, issue #1438): symbols, how many it
// has emitted since New or the last Reset, and pos, the matched-filter
// sample position of its next symbol instant. ok is false without a timing
// loop (ClockNaive). The pair is only a line on one locked stretch: a
// caller must start a new stretch when TimingSeeds changes (the loop was
// re-seeded), when symbols goes backwards (Reset), and whenever the
// carrier was not there.
func (r *Receiver) SymbolClock() (symbols int64, pos float64, ok bool) {
	if r.gardner == nil {
		return 0, 0, false
	}
	return r.symCount, float64(r.sampleBase) + r.gardner.Mu(), true
}

// SamplesPerSymbol is the nominal symbol period in samples at the configured
// sample rate. It is not rounded: a source whose rate is a fraction of a
// percent off 48 kHz (a DDC ratio that could not be hit exactly) has a
// period that is not a whole number of samples, and the symbol-rate
// measurement is taken against this, not against the loop's rounded one.
func (r *Receiver) SamplesPerSymbol() float64 { return r.spsExact }

// Feed-forward symbol-timing acquisition, the DMR (#836) and YSF (#1261)
// receivers' on the Phase 2 H-DQPSK stream (issue #1364). The Gardner loop
// pulls a bad start phase in at gain·error per symbol, and from near a half
// symbol (its unstable equilibrium) that takes a long time: on the real
// Phase 2 carrier in samples/mmr (MMR, 420.65 MHz), started at the eight
// sub-symbol phases of each of the nine captures, the first S-ISCH came
// 8–100 ms in at most phases but 0.15–1.0 s in at about one in four, and
// not within the 1.09 s capture at two. A voice chain starts at the grant,
// and MAC_PTT, the burst that names the call's source radio, is sent at
// key-up, so a slow start phase costs exactly that. A caller that starts
// the receiver on a carrier that may already be up arms an acquisition:
// the next timingAcqSkipSymbols symbols are skipped (the matched filter's
// transient), then windows of timingAcqSymbols symbols of matched-filter
// output are measured with sync.EstimateSymbolPhaseCM, and the Gardner
// loop is seeded (Gardner.SetPhase) once two consecutive windows agree
// within timingAcqAgreeSamples. After timingAcqMaxWindows windows without
// that it gives up and the loop pulls in on its own, as before. A window with
// no eye at all (EstimateSymbolPhaseCM not ok: receiver noise before the
// transmitter keys up) does not count towards that: a voice chain starts at
// the grant, and four windows are only 64 ms, so the acquisition used to be
// spent on the noise before the carrier arrived (issue #1438). Those windows
// are bounded separately, by timingAcqMaxIdleSeconds. Off unless armed, and
// ClockGardner only, so every existing stream is byte-identical.
const (
	timingAcqSkipSymbols    = 10
	timingAcqSymbols        = 96
	timingAcqAgreeSamples   = 1.0
	timingAcqMaxWindows     = 4
	timingAcqMaxIdleSeconds = 3.0
)

// ArmTimingAcquisition schedules a feed-forward symbol-timing acquisition
// on the samples that follow. Call after New and after each Reset when the
// stream may already carry a transmission. A no-op on ClockNaive, which has
// no timing loop to seed.
func (r *Receiver) ArmTimingAcquisition() {
	if r.gardner == nil {
		return
	}
	r.acqPending = true
	r.acqSkip = timingAcqSkipSymbols * r.sps
	r.acqBuf = r.acqBuf[:0]
	r.acqHaveCand = false
	r.acqWindows = 0
	r.acqIdle = 0
}

// TimingSeeds is the number of feed-forward timing seeds applied so far.
func (r *Receiver) TimingSeeds() int { return r.timingSeeds }

// observeTimingAcq fills the armed acquisition window from this chunk's
// matched-filter output. When a window completes and its estimate is
// confirmed it returns the chunk index k at which the loop must be seeded
// (samples [0,k) are timed as before, [k,…) after the seed) and the seed
// value mu: the loop's next symbol instant, in samples past chunk sample
// k−1, on the estimated phase's grid.
func (r *Receiver) observeTimingAcq() (k int, mu float64, seed bool) {
	if !r.acqPending {
		return 0, 0, false
	}
	sps := float64(r.sps)
	window := timingAcqSymbols * r.sps
	for i := range r.matched {
		if r.acqSkip > 0 {
			r.acqSkip--
			continue
		}
		if len(r.acqBuf) == 0 {
			r.acqStart = r.sampleBase + i
		}
		r.acqBuf = append(r.acqBuf, r.matched[i])
		if len(r.acqBuf) < window {
			continue
		}
		tau, ok := sync.EstimateSymbolPhaseCM(r.acqBuf, sps)
		start := r.acqStart
		r.acqBuf = r.acqBuf[:0]
		if !ok {
			r.acqIdle++
			if float64(r.acqIdle*window) >= timingAcqMaxIdleSeconds*r.fs {
				r.acqPending, r.acqHaveCand = false, false
				return 0, 0, false
			}
			continue
		}
		r.acqWindows++
		// The symbol instants sit at start + tau + n·sps. Confirm the
		// estimate against the previous window's before touching the loop.
		inst := float64(start) + tau
		if !r.acqHaveCand {
			r.acqHaveCand = true
			r.acqCandInst = inst
			continue
		}
		d := math.Mod(inst-r.acqCandInst, sps)
		if d > sps/2 {
			d -= sps
		} else if d < -sps/2 {
			d += sps
		}
		if math.Abs(d) > timingAcqAgreeSamples {
			r.acqCandInst = inst
			if r.acqWindows >= timingAcqMaxWindows {
				r.acqPending, r.acqHaveCand = false, false
				return 0, 0, false
			}
			continue
		}
		r.acqPending, r.acqHaveCand = false, false
		// The loop's next instant must be the first of those past the last
		// sample it will have processed before the seed, chunk sample i.
		last := float64(r.sampleBase + i)
		if inst <= last {
			inst += math.Ceil((last-inst)/sps) * sps
			if inst <= last {
				inst += sps
			}
		}
		r.timingSeeds++
		return i + 1, inst - last, true
	}
	return 0, 0, false
}

// rotationHz is the carrier offset the receiver's π/8 constellation
// convention adds to what its loops remove: the Costas loop locks the phase
// steps onto π/8 + k·π/2 (lockPhase 4·Rotation), which the differential
// decoder takes back out (Rotation), so the NCO + Costas total runs
// SymbolRate·Rotation/2π = 375 Hz above the carrier on air, whose steps are
// ±π/4, ±3π/4 (issue #1438: the real MMR carrier, +43.9 Hz by its 4th- and
// 8th-power lines, read +419 Hz).
var rotationHz = SymbolRate * Rotation / (2 * math.Pi)

// CarrierOffsetHz reports the carrier-recovery loop's current estimate of
// the carrier-frequency offset in Hz, positive above the tuned frequency: the
// coarse NCO seed plus the fine Costas loop's tracked residual, less the
// constellation convention's rotationHz once the loop has seen a symbol. Returns 0 on the ClockNaive path
// (no carrier recovery). Field diagnostic for issues #813 and #1438 — a
// stable small value with sync still not locking points away from carrier
// offset (e.g. spectral inversion) and toward a different root cause, and on
// a decoding carrier it is the SDR's frequency error at this channel.
func (r *Receiver) CarrierOffsetHz() float64 {
	if r.costas == nil {
		return 0
	}
	if !r.costasFed {
		return r.seedHz
	}
	return r.seedHz + r.costas.OffsetHz() - rotationHz
}

// estimateCarrierSeed estimates the residual carrier offset (Hz) of an
// oversampled H-DQPSK stream from its sub-symbol-lag autocorrelation. A pure
// carrier offset Δf rotates the stream by a constant k·Δω at autocorrelation
// lag k (in samples), so angle(R_k) = k·Δω is linear in k; a least-squares
// slope through lags 1..maxLag is a lower-variance estimate than a single lag.
// The lags are sub-symbol (< sps), so most sample pairs fall within one
// RRC-real-pulse symbol where the only per-sample phase difference is the
// carrier rotation: the per-symbol π/8 constellation rotation and the
// zero-mean random data contribute only at the 1-in-sps symbol boundaries and
// largely average out. This is the estimator the CQPSK path uses (issue #492);
// a periodogram reads the rotation-shifted spectral centroid of a modulated
// signal instead and mis-estimates it. ok is false on empty / incoherent
// input, which holds no estimate.
func estimateCarrierSeed(x []complex64, fs float64, maxLag int) (hz float64, ok bool) {
	if len(x) <= maxLag || fs <= 0 || maxLag < 1 {
		return 0, false
	}
	var energy float64
	for _, s := range x {
		energy += float64(real(s))*float64(real(s)) + float64(imag(s))*float64(imag(s))
	}
	if energy == 0 {
		return 0, false
	}
	ang := make([]float64, maxLag+1)
	var coh float64
	for k := 1; k <= maxLag; k++ {
		var accR, accI float64
		for n := k; n < len(x); n++ {
			ar, ai := float64(real(x[n])), float64(imag(x[n]))
			br, bi := float64(real(x[n-k])), float64(imag(x[n-k]))
			accR += ar*br + ai*bi
			accI += ai*br - ar*bi
		}
		if k == 1 {
			coh = math.Hypot(accR, accI) / energy
		}
		ang[k] = math.Atan2(accI, accR)
	}
	if coh < seedMinCoherence {
		return 0, false
	}
	// Unwrap each lag's angle around k·(lag-1 angle), then least-squares fit a
	// slope θ (rad/sample) through (k, angle_k) constrained through the origin.
	a1 := ang[1]
	var num, den float64
	for k := 1; k <= maxLag; k++ {
		ak := float64(k)*a1 + math.Remainder(ang[k]-float64(k)*a1, 2*math.Pi)
		num += float64(k) * ak
		den += float64(k * k)
	}
	slope := num / den
	return slope * fs / (2 * math.Pi), true
}

// seedModulusCV de-rotates x by the candidate per-sample carrier rotation
// slopeRadPerSample, runs the H-DQPSK RRC matched filter, decimates at the
// best of sps timing phases (max mean modulus), and returns the coefficient
// of variation (std/mean) of the symbol modulus. It is the multipath gate
// for the coarse carrier seed, mirroring the Phase 1 CQPSK path's
// seedModulusCV (issue #492): a correct carrier estimate centres the channel
// and leaves the constant-modulus H-DQPSK symbols at low CV, whereas a
// multipath-biased estimate leaves the ISI that blurs the modulus (high CV).
func (r *Receiver) seedModulusCV(x []complex64, slopeRadPerSample float64) float64 {
	der := make([]complex64, len(x))
	for n := range x {
		ph := -slopeRadPerSample * float64(n)
		cs, sn := math.Cos(ph), math.Sin(ph)
		xr, xi := float64(real(x[n])), float64(imag(x[n]))
		der[n] = complex(float32(xr*cs-xi*sn), float32(xr*sn+xi*cs))
	}
	mf := demod.NewPiOver4DQPSK(r.sps, r.span, r.alpha, Rotation)
	y := mf.MatchedFilter(nil, der)
	if len(y) < r.sps {
		return 0
	}
	bestPhase, bestMean := 0, -1.0
	for ph := 0; ph < r.sps; ph++ {
		var sum float64
		var n int
		for i := ph; i < len(y); i += r.sps {
			sum += math.Hypot(float64(real(y[i])), float64(imag(y[i])))
			n++
		}
		if n > 0 && sum/float64(n) > bestMean {
			bestMean, bestPhase = sum/float64(n), ph
		}
	}
	var sum, sum2 float64
	var n int
	for i := bestPhase; i < len(y); i += r.sps {
		m := math.Hypot(float64(real(y[i])), float64(imag(y[i])))
		sum += m
		sum2 += m * m
		n++
	}
	if n == 0 {
		return 0
	}
	mean := sum / float64(n)
	if mean == 0 {
		return 0
	}
	varr := sum2/float64(n) - mean*mean
	if varr < 0 {
		varr = 0
	}
	return math.Sqrt(varr) / mean
}

// CarrierSeed reports the coarse carrier seed: hz, the offset the NCO
// removes; measured, true when hz was measured on a window that held a
// carrier and false when the receiver gave up and left the NCO at 0 Hz
// (seedMaxSeconds); decided, false while it is still measuring. With a
// SyncFramer, a carrier step or a re-seed (CarrierSteps, CarrierReseeds)
// moves the NCO after the seed, and hz then reports where it sits; a
// re-seed is a measurement and sets measured, a step does not. ClockNaive
// has no carrier recovery and reports zeros.
func (r *Receiver) CarrierSeed() (hz float64, measured, decided bool) {
	return r.seedHz, r.seedMeasured, r.seeded
}

// CarrierSeedAtSample is the raw IQ sample (counted from New or the last
// Reset, at the rate the caller feeds) at which the carrier seed was decided,
// or last re-seeded; 0 while it is undecided.
func (r *Receiver) CarrierSeedAtSample() int64 {
	if r.rs == nil {
		return r.seedAt
	}
	return int64(math.Round(float64(r.seedAt) * r.inRate / r.fs))
}

// DemodRateHz is the rate of the stream the receiver demodulates: the rate
// it was built for when that is a whole number of samples per symbol, else
// the nearest such rate, which it resamples to (issue #1438).
func (r *Receiver) DemodRateHz() float64 { return r.fs }
