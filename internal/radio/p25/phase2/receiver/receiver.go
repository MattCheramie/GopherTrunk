// Package receiver wires the IQ → H-DQPSK dibit chain that feeds the
// P25 Phase 2 control-channel state machine.
//
//	IQ samples
//	  → RRC matched filter (internal/dsp/demod.PiOver4DQPSK)
//	  → naive decimation to one sample per symbol (offset by the
//	    RRC group delay so the centre tap lands on the eye)
//	  → differential decode (steps ±π/4, ±3π/4) → 0..3 dibit
//	  → canonicalise to TIA-102 dibit convention (issue #813)
//	  → phase2.DibitSink
//
// P25 Phase 2 uses H-DQPSK at 6000 sym/s. The transmit filter is a raised
// cosine (α = 1), 6 dB down at 3.6 kHz (TIA-102.BBAB 4.2.1); see
// RolloffAlpha for the receive filter. Each symbol advances the carrier
// phase by ±π/4 or ±3π/4, the π/4-DQPSK step set, so the `rotation`
// argument on the PiOver4DQPSK helper is π/4.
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
	"math/cmplx"
	"strings"

	"github.com/MattCheramie/GopherTrunk/internal/dsp"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/filter"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/sync"
	"github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2"
)

// P25 Phase 2 H-DQPSK on-air parameters (TIA-102.BBAB).
const (
	// SymbolRate is the channel symbol rate. Each symbol carries
	// one dibit (2 bits) for a total channel capacity of 12 kbps
	// before TDMA slot multiplexing.
	SymbolRate = 6000.0
	// RolloffAlpha is the roll-off of the receive filter, a root-raised-
	// cosine at the symbol rate. It was 0.20, the Phase 1 C4FM value.
	//
	// TIA-102.BBAB 4.2.1 shapes the transmitter with one filter, a raised
	// cosine (α = 1) in amplitude, 6 dB down at 3.6 kHz and zero at 7.2 kHz
	// (equation 6). The real carrier in samples/mmr follows its square
	// within 0.1 dB from 4 to 6 kHz. That pulse already has almost no
	// intersymbol interference at 6000 symbols/s (2.7 % at the neighbouring
	// symbols), so the standard names no receive filter and this one only
	// has to limit noise without adding interference. Against that pulse a
	// 0.20 root-raised-cosine cuts the signal off at 3.6 kHz (0.46 dB below
	// the matched-filter bound) and adds 16 % peak interference; 1.0 loses
	// 0.02 dB and adds 6 %.
	//
	// With white noise in the 48 kHz channel 1 dB above the carrier's power
	// (nine files, three seeds) the 1.0 filter decodes 107 of 135 signalling
	// bursts CRC-valid, 0.75 105, 0.20 56 of 137, and the clean captures
	// decode the same. The span, not the roll-off, sets the filter length,
	// so the cost per sample is unchanged.
	RolloffAlpha = 1.0
	// PulseSpanSymbols is the half-span of the RRC pulse on each
	// side of the symbol time.
	PulseSpanSymbols = 8
	// Rotation is the H-DQPSK constellation offset. TIA-102.BBAB 4.2.1
	// (equation 5) advances the phase by π/4 times the symbol, and Table 1
	// gives the symbols +1, +3, -1, -3: steps of ±π/4 and ±3π/4, plain
	// π/4 DQPSK. The PiOver4DQPSK helper subtracts Rotation before quadrant
	// classification, so a +π/4 step lands in the middle of the 0b00
	// quadrant. It was π/8 (the standard's only π/8 is the informative
	// annex's H-D8PSK, another waveform), and the carrier loop then held a
	// π/8-per-symbol ramp to make up the difference. Decode still worked,
	// but the loop ran 375 Hz above the carrier (issue #1438 took that out
	// of the reported offset) and its pull-in was -1125 to +375 Hz, not
	// ±750 Hz.
	Rotation = math.Pi / 4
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
	// seedMaxSeconds is how long the receiver measures every window for a
	// carrier (issue #1438). A voice chain starts at the grant, before the
	// transmitter keys up, so its first windows are noise: the seed used to
	// be measured once, on those, rejected, and left at 0 Hz for good,
	// which the Costas loop's pull-in cannot recover from on a tuner a few
	// ppm off. Each window is now measured in turn until one holds a
	// carrier. After seedMaxSeconds without one the seed counts as decided
	// (CarrierSeed) and the NCO stays at 0 Hz, but the receiver keeps
	// looking, one window every seedRetrySeconds, for the life of the
	// stream: a carrier that keys up late, or is too weak for the gates in
	// its first seconds, is seeded when a window first holds it. Giving up
	// for good at seedMaxSeconds left such a call at 0 Hz, decoding
	// nothing, however strong the carrier became. The slower cadence
	// bounds the cost (a coherent window runs the multipath gate's matched
	// filter) on a stream that never carries one.
	seedMaxSeconds   = 3.0
	seedRetrySeconds = 0.25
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
	// seedMaxModulusCV is the seed's noise gate: the coefficient of
	// variation of the symbol modulus after de-rotating a window by its
	// estimate. H-DQPSK symbols have one modulus; receiver noise's is
	// Rayleigh, far above this. Same threshold as cqpskSeedMaxModulusCV,
	// where it was set as a multipath gate too (issue #492). It does not do
	// that job here: on the synthetic simulcast channel (a half-symbol
	// echo, 70°, 0.4 to 0.95 of the main path) a transmitter shaped by the
	// standard's filter (TIA-102.BBAB 4.2.1) reads 0.16-0.19, every window
	// under it, while its clean windows read 0.10-0.14. Only the 0.20
	// root-raised-cosine the fixtures used to transmit read 0.24-0.27 behind
	// the 0.95 echo, and then not in every window. seedMaxResidualHz is the
	// multipath gate.
	seedMaxModulusCV = 0.24
	// seedMaxResidualHz is the seed's multipath gate: how far the symbols'
	// own reading of the carrier left after de-rotating a window by its
	// estimate (seedGateStats) may be from zero. Measured on 92 windows per
	// case: with the standard's transmitter every clean window agrees at
	// offsets 0, +400, -1500 and +3000 Hz down to 4 dB SNR (worst reading
	// 22 Hz), and no window does behind the simulcast echo of 0.4 to 0.95,
	// whose estimates carry its 1 kHz bias. Same value as
	// cqpskSeedMaxResidualHz.
	seedMaxResidualHz = 200.0
	// seedResidualGateHz is how far from the tuned frequency an estimate
	// may be for the residual gate to judge it. Further out, a channel
	// filter that cuts the carrier's far edge (the voice front end's
	// ±6.25 kHz at 48 kHz, where the receiver has no select of its own)
	// pulls the estimate toward 0 Hz: by 300-480 Hz at 3.4 kHz, 560-680 Hz
	// at 4 kHz, and the symbols read that error correctly. A multipath
	// error over SymbolRate/8 reads in the same range, because the reading
	// repeats every SymbolRate/4 (1500 Hz): a window 1 kHz off behind the
	// echo reads as 500 Hz off the other way. Nothing in the window tells
	// the two apart (the symbols look cleaner at the echo's alias than at
	// the true carrier), so out there the seed takes the modulus gate
	// alone, as it always did, and the Costas loop takes up the edge bias.
	// The echo put its estimates at 0.8-1.25 kHz for carriers at 0 and
	// +400 Hz; the edge bias passes 200 Hz from about 2.5 kHz out.
	seedResidualGateHz = 2000.0
	// seedGateAlpha is the roll-off of the filter the gates measure the
	// symbols through. It stays at 0.20 whatever the receive filter's
	// roll-off is; both gates read the same through a 1.0 filter on the
	// cases above. A real carrier's modulus reads 0.11 through this filter
	// and 0.10 through 1.0.
	seedGateAlpha = 0.20
	// agc* normalise the matched-filter output ahead of the amplitude-
	// sensitive Gardner timing-error detector (the issue #275 lesson on the
	// CQPSK path). Same values as the CQPSK path — gain normalisation is
	// baud-independent.
	agcReference = 0.95
	agcRate      = 1e-3
	agcMaxGain   = 1e4
	// costas* tune the fine carrier loop, a frequency-only loop on the
	// differential (sync.QPSKCostas): it tracks the per-symbol rotation the
	// seed left, not the carrier phase, which the differential decode does
	// not need. The CQPSK path uses 120 Hz at 4800 baud (~2.5% of baud);
	// 6000·0.025 = 150 Hz keeps the same normalized setting, a frequency
	// estimate with a time constant of ~414 symbols (~69 ms). The loop's
	// pull-in is only ±SymbolRate/8 = ±750 Hz, which is why the coarse seed
	// must precede it.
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
	// Alpha overrides the receive filter's RRC roll-off. <= 0 uses
	// RolloffAlpha. The coarse carrier seed's multipath gate has its own
	// filter (seedGateAlpha).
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
	// (not decision-directed) because the H-DQPSK absolute symbols step ±π/4 or
	// ±3π/4 each symbol and have no fixed phase grid; CMA is rotation-invariant.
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
	// ChannelSelectHz, when > 0, low-passes the stream to ±ChannelSelectHz
	// after the coarse carrier seed is mixed out and ahead of the matched
	// filter (ClockGardner only), and measures the seed through the same
	// filter (issue #1438). A caller whose stream is band-limited only to
	// its sample rate's Nyquist sets it: the voice chain on a dedicated SDR,
	// whose decimating front end passes everything within ±24 kHz, where an
	// adjacent 12.5 kHz channel at the wanted carrier's power drew the seed
	// onto itself (or to the ±6 kHz clamp) and the call decoded little
	// or nothing.
	// Filtering on the receiver's side of the seed keeps a carrier the tuner
	// put 3–5 kHz off centered in the select instead of cutting its edge, and
	// filtering the seed's windows keeps the neighbor out of the estimate.
	// Zero (the default) leaves every stream byte-identical.
	ChannelSelectHz float64
	// SyncFramer is the AirFramer the caller feeds from the receiver's
	// dibits, when the receiver is to steer its carrier from the frame sync
	// (issue #1438; see stepFromSync and trackCarrier). The gated seed
	// (feedCarrierSeed) can be wrong two ways the receiver cannot see by
	// itself — no window passes the gate on a weak carrier, or the
	// fourth-power Costas loop locks k·SymbolRate/4 off, where the
	// constellation maps onto itself — and the framer sees both. The caller
	// still feeds the framer from its sink; the receiver only reads its
	// rotation and reports carrier steps to it. Reset leaves the framer
	// alone (the restarted dibit count is a discontinuity to it, and it
	// re-hunts). nil keeps the receiver exactly as it was without it, and so
	// does ClockNaive. When ChannelSelectHz is also set the carrier
	// estimates and the step's gate run through the select, so a neighbour
	// that keys up first never moves the carrier.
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
	span         int // RRC half-span, kept for the seed's multipath gate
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

	// sel is the optional channel select applied after the NCO (nil unless
	// Options.ChannelSelectHz is set); selTaps are its taps, which the seed
	// also runs over each measured window. See Options.ChannelSelectHz.
	sel     *filter.FIR
	selTaps []float32
	selBuf  []complex64
	// selGateMaxHz bounds where the seed's modulus gate centers its select:
	// see seedGateWindow.
	selGateMaxHz float64

	// Carrier-frequency recovery (ClockGardner only; nil under ClockNaive).
	// nco removes the coarse seed from the raw IQ; costas tracks the residual
	// on the symbol stream; agc normalises ahead of Gardner. See the
	// carrier-recovery const block and issue #813.
	nco    *dsp.NCO
	agc    *dsp.AGC
	costas *sync.QPSKCostas
	fs     float64 // rate of the stream being demodulated: the NCO seed, Hz reporting
	// rs resamples a stream that is not a whole number of samples per symbol
	// to one that is (nil for one that is; see the channel-rate const
	// block). inRate is the rate the caller feeds, fs the rate after rs.
	rs      *dsp.Resampler
	rsBuf   []complex64
	inRate  float64
	seeded  bool    // coarse carrier seed measured and applied
	seedHz  float64 // coarse carrier offset the NCO removes (Hz)
	seedBuf []complex64
	// seedMeasured is true when the seed came from a window that held a
	// carrier, false while the NCO is at 0 Hz for want of one. seedLate is
	// true once seedMaxSeconds passed with no such window; seedSkip counts
	// the samples to the next retry window after that. seedAt is the raw
	// IQ sample at which the seed was applied (or, until one is,
	// seedMaxSeconds ran out), rawSamples the raw IQ samples processed
	// since New / Reset.
	seedMeasured bool
	seedLate     bool
	seedSkip     int
	seedAt       int64
	rawSamples   int64

	// Carrier steering from the frame sync (Options.SyncFramer; nil framer:
	// none of this runs). framer is the AirFramer the caller feeds from the
	// receiver's dibits; the receiver only reads its rotation and reports
	// steps to it. estBuf holds raw IQ in half-overlapping seed windows:
	// estHz the last window that held an estimate, estPrevOK whether the
	// window just before did. reseedWait counts windows left in the hold-off
	// after a re-seed; stepFence is the dibit index before which a rotated
	// sync is not taken as step evidence. The estimate and the gate run
	// through the channel select when the receiver has one (estimateSeed,
	// seedGateWindow), so a neighbour never reaches them.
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
		// The detector locks to 4·Rotation = π. With π/2 it held a constant
		// π/8-per-symbol ramp: 375 Hz in OffsetHz, and a pull-in range
		// 375 Hz off center.
		r.costas = sync.NewQPSKCostasForRotation(SymbolRate, costasLoopBWHz, costasDamping, Rotation)
		r.framer = opts.SyncFramer
		if opts.ChannelSelectHz > 0 {
			r.selTaps = filter.LowpassKaiser(channelSelectTaps, opts.ChannelSelectHz/fs, channelSelectBeta)
			r.sel = filter.NewFIR(r.selTaps)
			r.selGateMaxHz = max(0, opts.ChannelSelectHz-seedOccupiedHz)
		}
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
//
// With a SyncFramer (issue #1438) the receiver reads the framer's rotation
// to steer its carrier. The framer's evidence arrives with the dibits, so a
// step taken at the end of each caller's chunk would land wherever the
// caller cut the stream. Once the seed is decided the stream is cut here
// into blocks fixed in stream time and the framer is read at each block's
// end, so the steps do not depend on how the caller chunks its IQ. Until
// then chunks go through whole, as without a framer: the gated seed is
// applied at the end of a caller's chunk, and cutting them would move it.
func (r *Receiver) Process(iq []complex64) {
	if r.framer == nil || r.clockMode != ClockGardner {
		r.process(iq)
		return
	}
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
		if r.sel != nil {
			// Channel select on the carrier, now that the seed has mixed it
			// to DC (Options.ChannelSelectHz).
			r.selBuf = r.sel.Process(r.selBuf, r.rotated)
			r.rotated, r.selBuf = r.selBuf, r.rotated
		}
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
		// the differential decode, which then sees the differential phases
		// on their nominal ±π/4, ±3π/4 grid.
		for i, y := range r.symbols {
			r.symbols[i] = r.costas.Update(y)
		}
		// Blind CMA equalization (issue #915): remove residual ISI on the
		// carrier-corrected absolute symbols before the differential decode.
		// CMA (not decision-directed) because the H-DQPSK absolute symbols
		// step ±π/4 or ±3π/4 each symbol and have no fixed phase grid; the
		// centre-spike init makes this transparent on a clean signal. Opt-in
		// via Options.Equalizer.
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
		// points sit on the diagonals (±π/4, ±3π/4), so the two on-air bits
		// are the signs of Re and Im, the frame the soft consumers expect
		// (issue #915), with no further rotation.
		r.dibits, r.diffs = r.dq.DecodeBoth(r.dibits, r.diffs, r.symbols)
		for i, d := range r.dibits {
			r.dibits[i] = canonicalDibitRemap[d&3]
		}
		r.softSink(r.dibits, r.diffs, r.dibitBase)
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
		if r.seedSkip > 0 {
			n := min(r.seedSkip, len(iq)-off)
			r.seedSkip -= n
			off += n
			continue
		}
		n := min(seedMinSamples-len(r.seedBuf), len(iq)-off)
		r.seedBuf = append(r.seedBuf, iq[off:off+n]...)
		off += n
		if len(r.seedBuf) < seedMinSamples {
			return
		}
		hz, ok := r.estimateSeed(r.seedBuf)
		if ok && r.sel != nil {
			hz = r.refineSeed(r.seedBuf, hz)
		}
		// Two gates on the window, measured on its own symbols after
		// de-rotating by the estimate. The modulus gate rejects receiver
		// noise (its modulus is Rayleigh), which is what tells a window
		// before the key-up from one after it. The residual gate rejects
		// the multipath bias of issue #492: a simulcast-like channel moves
		// the autocorrelation's phase, so the estimate reads an offset the
		// carrier does not have, and applying it would spin the stream past
		// the Costas loop's ±SymbolRate/8 pull-in for good; the symbols,
		// de-rotated by that estimate, show it as a residual rotation. It
		// applies only to an estimate within seedResidualGateHz of the
		// tuned frequency (see there).
		if ok {
			cv, residual := r.seedGateStats(r.seedGateWindow(r.seedBuf, hz), 2*math.Pi*hz/r.fs)
			if cv > seedMaxModulusCV ||
				(math.Abs(hz) < seedResidualGateHz && math.Abs(residual) > seedMaxResidualHz) {
				ok = false
			}
		}
		at := r.rawSamples + int64(off)
		// A window with no usable carrier is not the answer: measure the next
		// one (issue #1438). The windows overlap by half, so the first one
		// wholly after the key-up ends at most half a window after it. After
		// seedMaxSeconds the NCO stays identity, for the fine loop to acquire
		// an in-range offset, and the receiver measures one window every
		// seedRetrySeconds from then on. The first of those to hold a
		// carrier is applied like any seed, even when the fine loop already
		// sits near it: the loop's own estimate cannot tell an in-range lock
		// from a lock on the alias SymbolRate/2 away (a π turn per symbol,
		// which maps the constellation onto itself), and re-acquiring after
		// the seed costs a call that was already decoding next to nothing.
		// As with a seed found in time, measuring then stops for the life of
		// the stream.
		if !ok && float64(at) < seedMaxSeconds*r.fs {
			keep := seedMinSamples / 2
			r.seedBuf = r.seedBuf[:copy(r.seedBuf, r.seedBuf[len(r.seedBuf)-keep:])]
			continue
		}
		if !ok {
			if !r.seedLate {
				r.seedLate = true
				r.seedAt = at
			}
			r.seedBuf = r.seedBuf[:0]
			r.seedSkip = max(0, int(seedRetrySeconds*r.fs)-seedMinSamples)
			continue
		}
		hz = max(-seedClampHz, min(seedClampHz, hz))
		r.seedHz = hz
		r.seeded = true
		r.seedMeasured = true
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
//     The NCO steps by the candidate nearest the running window estimate,
//     the Costas loop is left alone (its frequency state is right modulo the
//     step), and the framer stops turning the stream. The step must still
//     pass the seed's gate at the new offset (seedGatePasses, through the
//     channel select): a neighbour up first, with the tuner a few kHz off,
//     gives the framer a grid under a rotation whose carrier is not where
//     the step would tune, and the gate rejects it. A step fences off
//     rotation evidence for stepFenceDibits, so bursts decoded before it
//     took effect cannot step it again.
//
//   - trackCarrier: while the framer holds no grid (Locked is false), two
//     consecutive windows that agree within reseedAgreeHz and sit more than
//     reseedMinMoveHz from where the receiver is tuned (CarrierOffsetHz)
//     re-seed the NCO and reset the loop, then hold off reseedHoldWindows
//     windows. The candidate must pass the same seed gate. This is the way
//     back from a wrong step or a wrong seed, and the seed for a carrier too
//     weak for the first windows' gate.
//
// Nothing moves the carrier while the framer has its grid, except a
// confirmed rotated sync. The estimate and the gate run through the channel
// select when the receiver has one (estimateSeed, seedGateWindow), so an
// adjacent channel never reaches them.
const (
	// syncCheckSymbols is how often (in symbols of stream time) the receiver
	// reads the framer's rotation.
	syncCheckSymbols = 48
	// stepFenceDibits: four 180-dibit packets (two S-ISCH at least).
	stepFenceDibits   = 4 * phase2.AirPacketDibits
	reseedAgreeHz     = 300.0
	reseedMinMoveHz   = 300.0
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
		// Nothing reads the estimate while the framer holds its grid at
		// rotation 0: a re-seed needs no grid, and a later rotated step
		// measures the tail on demand (estHave false). Skip the two select
		// passes there — 4.1 % of a core at 48 kHz with the channel select,
		// some of these chains run on a Pi — but keep estBuf rolling so the
		// step's gate still has a window.
		if rot, _ := r.framer.Rotation(); r.framer.Locked() && rot == 0 {
			r.estHave, r.estPrevOK = false, false
			if r.reseedWait > 0 {
				r.reseedWait--
			}
			keep := seedMinSamples / 2
			r.estBuf = r.estBuf[:copy(r.estBuf, r.estBuf[len(r.estBuf)-keep:])]
			continue
		}
		hz, ok := r.estimateSeed(r.estBuf)
		if ok && r.sel != nil {
			hz = r.refineSeed(r.estBuf, hz)
		}
		if r.reseedWait > 0 {
			r.reseedWait--
		}
		if ok {
			hz = max(-seedClampHz, min(seedClampHz, hz))
			if !r.framer.Locked() && r.reseedWait == 0 && r.estPrevOK && math.Abs(hz-r.estHz) <= reseedAgreeHz {
				cand := (hz + r.estHz) / 2
				if math.Abs(cand-r.CarrierOffsetHz()) > reseedMinMoveHz && r.seedGatePasses(cand) {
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

// seedGatePasses reports whether a carrier at offset hz passes the seed's
// gates on the current estBuf window — the modulus gate (a carrier, not
// receiver noise) and the multipath residual gate — exactly as
// feedCarrierSeed gates the first seed, and through the channel select
// (seedGateWindow) so an adjacent channel's energy never reaches it.
func (r *Receiver) seedGatePasses(hz float64) bool {
	// trackCarrier rolls estBuf down to seedMinSamples/2 between its full
	// windows, and a step is read at a block boundary that can fall anywhere
	// in that cycle; half a window (256 symbols) is enough for the CV and
	// the residual.
	if len(r.estBuf) < seedMinSamples/2 {
		return false
	}
	cv, residual := r.seedGateStats(r.seedGateWindow(r.estBuf, hz), 2*math.Pi*hz/r.fs)
	if cv > seedMaxModulusCV {
		return false
	}
	if math.Abs(hz) < seedResidualGateHz && math.Abs(residual) > seedMaxResidualHz {
		return false
	}
	return true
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
	// S-ISCH about 80 ms in, the window ends at 85 ms), and at rotation 2 the
	// candidates are ±3000 Hz: with no estimate, the one that leaves the
	// tuning nearer 0 Hz is the wrong one for any carrier more than 3 kHz off.
	// So with no window yet, measure the last half window of raw IQ: the
	// framer has just seen two packets on its grid there.
	lock := r.CarrierOffsetHz()
	coarse := 0.0
	if r.estHave {
		coarse = r.estHz
	} else if tail := r.estBuf[max(0, len(r.estBuf)-seedMinSamples/2):]; len(tail) >= seedMaxLag+1 {
		if hz, ok := r.estimateSeed(tail); ok {
			if r.sel != nil {
				hz = r.refineSeed(tail, hz)
			}
			coarse = max(-seedClampHz, min(seedClampHz, hz))
		}
	}
	step := float64(rot) * SymbolRate / 4
	if alt := step - SymbolRate; math.Abs(lock+alt-coarse) < math.Abs(lock+step-coarse) {
		step = alt
	}
	newHz := r.seedHz + step
	// Gate where the carrier will sit, lock+step, not the NCO's new seed
	// seedHz+step. lock already holds what the Costas loop tracked, so within
	// 2 kHz of tuned the residual gate on seedHz+step reads the loop's own
	// offset as a multipath residual and refuses a real step; and a neighbour
	// up first with the tuner a few kHz off gives the framer a grid under a
	// rotation but leaves no carrier where the step would land.
	if !r.seedGatePasses(lock + step) {
		return
	}
	r.seedHz = newHz
	r.seeded = true
	r.seedBuf = nil
	r.nco.SetOffset(r.seedHz, r.fs)
	// The matched filter still holds span symbols mixed before the step.
	r.framer.CarrierStepped(r.dibitBase + r.span)
	r.fenceSync()
	r.carrierSteps++
}

// fenceSync holds off the next rotation-driven step until stepFenceDibits of
// dibits have been emitted, so bursts decoded before a step or re-seed took
// effect cannot drive another.
func (r *Receiver) fenceSync() { r.stepFence = r.dibitBase + stepFenceDibits }

// CarrierSteps and CarrierReseeds count the carrier moves the frame sync
// drove (Options.SyncFramer): steps that turned the stream back onto the
// carrier, and re-seeds while the framer held no grid. Zero without a
// SyncFramer.
func (r *Receiver) CarrierSteps() int   { return r.carrierSteps }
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
	if r.eq != nil {
		r.eq.Reset()
	}
	if r.dcBlk != nil {
		r.dcBlk.Reset()
	}
	if r.sel != nil {
		r.sel.Reset()
	}
	r.seeded = false
	r.seedHz = 0
	r.seedBuf = nil
	r.seedMeasured = false
	r.seedLate = false
	r.seedSkip = 0
	r.seedAt = 0
	r.rawSamples = 0
	// Carrier steering from the frame sync (Options.SyncFramer): drop the
	// window state and the fence (dibitBase restarts at 0). The framer is
	// left alone — the restarted dibit count is a discontinuity it re-hunts.
	r.estBuf = r.estBuf[:0]
	r.estHz = 0
	r.estHave = false
	r.estPrevOK = false
	r.reseedWait = 0
	r.stepFence = 0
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

// CarrierOffsetHz reports the carrier-recovery loop's current estimate of
// the carrier-frequency offset in Hz, positive above the tuned frequency: the
// coarse NCO seed plus the fine Costas loop's tracked residual. Returns 0 on
// the ClockNaive path (no carrier recovery). Field diagnostic for issues #813
// and #1438 — a stable small value with sync still not locking points away
// from carrier offset (e.g. spectral inversion) and toward a different root
// cause, and on a decoding carrier it is the SDR's frequency error at this
// channel.
//
// While Rotation was π/8 the loop held a π/8-per-symbol ramp and this sum ran
// 375 Hz above the carrier; issue #1438 took that back out of the report.
// With Rotation at the standard's π/4 there is no ramp and nothing to take
// out.
func (r *Receiver) CarrierOffsetHz() float64 {
	if r.costas == nil {
		return 0
	}
	return r.seedHz + r.costas.OffsetHz()
}

// estimateCarrierSeed estimates the residual carrier offset (Hz) of an
// oversampled H-DQPSK stream from its sub-symbol-lag autocorrelation. A pure
// carrier offset Δf rotates the stream by a constant k·Δω at autocorrelation
// lag k (in samples), so angle(R_k) = k·Δω is linear in k; a least-squares
// slope through lags 1..maxLag is a lower-variance estimate than a single lag.
// The lags are sub-symbol (< sps), so most sample pairs fall within one
// RRC-real-pulse symbol where the only per-sample phase difference is the
// carrier rotation: the zero-mean ±π/4, ±3π/4 data steps contribute only at
// the 1-in-sps symbol boundaries and largely average out. This is the
// estimator the CQPSK path uses (issue #492); a periodogram centroid would
// carry the data's mean phase step instead (+76 Hz on a synthetic
// FACCH/SACCH stream). ok is false on empty / incoherent input, which holds
// no estimate.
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

// seedGateStats de-rotates x by the candidate per-sample carrier rotation
// slopeRadPerSample, runs the H-DQPSK matched filter, decimates at the best
// of sps timing phases (max mean modulus) and returns two readings of the
// symbols for the seed's gates:
//
//   - cv, the coefficient of variation (std/mean) of the symbol modulus,
//     the noise gate (seedMaxModulusCV).
//   - residual, the carrier offset the symbols still carry, in Hz, the
//     multipath gate (seedMaxResidualHz). H-DQPSK moves the phase by ±π/4
//     or ±3π/4 a symbol, so the fourth power of every differential symbol
//     is -1 on the right carrier, and a residual Δf turns it by
//     4·2π·Δf/SymbolRate: unambiguous within ±SymbolRate/8 (±750 Hz). The
//     Phase 1 CQPSK seed takes the same reading
//     (cqpskDemod.seedSymbolResidualHz). It does not share the estimator's
//     failure mode: a multipath channel tilts the spectrum, which moves the
//     autocorrelation's phase, but does not turn the symbols' decision
//     points by a constant step.
func (r *Receiver) seedGateStats(x []complex64, slopeRadPerSample float64) (cv, residual float64) {
	der := make([]complex64, len(x))
	for n := range x {
		ph := -slopeRadPerSample * float64(n)
		cs, sn := math.Cos(ph), math.Sin(ph)
		xr, xi := float64(real(x[n])), float64(imag(x[n]))
		der[n] = complex(float32(xr*cs-xi*sn), float32(xr*sn+xi*cs))
	}
	mf := demod.NewPiOver4DQPSK(r.sps, r.span, seedGateAlpha, Rotation)
	y := mf.MatchedFilter(nil, der)
	if len(y) < r.sps {
		return 0, 0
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
	var sum, sum2, d4r, d4i float64
	var n int
	for i := bestPhase; i < len(y); i += r.sps {
		m := math.Hypot(float64(real(y[i])), float64(imag(y[i])))
		sum += m
		sum2 += m * m
		n++
		if i >= r.sps {
			cur, prev := complex128(y[i]), complex128(y[i-r.sps])
			d := cur * complex(real(prev), -imag(prev))
			d2 := d * d
			d4 := d2 * d2
			d4r += real(d4)
			d4i += imag(d4)
		}
	}
	if n == 0 {
		return 0, 0
	}
	if d4r != 0 || d4i != 0 {
		// On the right carrier d⁴ = -|d|⁴; arg(-Σd⁴) = 4·2π·Δf/SymbolRate.
		residual = math.Atan2(-d4i, -d4r) / 4 * SymbolRate / (2 * math.Pi)
	}
	mean := sum / float64(n)
	if mean == 0 {
		return 0, residual
	}
	varr := sum2/float64(n) - mean*mean
	if varr < 0 {
		varr = 0
	}
	return math.Sqrt(varr) / mean, residual
}

// CarrierSeed reports the coarse carrier seed: hz, the offset the NCO
// removes; measured, true when hz was measured on a window that held a
// carrier and false while the NCO is at 0 Hz for want of one; decided,
// true once hz was measured or seedMaxSeconds passed without a carrier.
// A decided, unmeasured seed can still become measured later: the receiver
// keeps looking at a slower cadence (seedRetrySeconds). ClockNaive has no
// carrier recovery and reports zeros.
func (r *Receiver) CarrierSeed() (hz float64, measured, decided bool) {
	return r.seedHz, r.seedMeasured, r.seeded || r.seedLate
}

// CarrierSeedAtSample is the raw IQ sample (counted from New or the last
// Reset, at the rate the caller feeds) at which the carrier seed was measured
// and applied, or, while it is decided but unmeasured, at which seedMaxSeconds
// ran out; 0 while it is undecided.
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

// Channel select (Options.ChannelSelectHz). The taps are the voice front
// end's design (81-tap Kaiser, β 8.6), so the select is the same filter a
// wideband tap's stream already gets, applied on the carrier.
const (
	channelSelectTaps = 81
	channelSelectBeta = 8.6
	// seedOccupiedHz is the H-DQPSK carrier's one-sided width at its
	// transmit filter's −6 dB point (TIA-102.BBAB 4.2.1: a raised cosine
	// in amplitude that ends at 7.2 kHz).
	seedOccupiedHz = 3600.0
	// seedRefinePasses and seedRefineMaxHz bound the seed's refinement: the
	// first estimate is measured through the select centered on the tuned
	// frequency, which cuts the far edge of a carrier 3–5 kHz off and pulls
	// the estimate towards DC; each pass re-measures through the select
	// centered on the last estimate, never more than seedRefineMaxHz from
	// the first one, so a neighbor whose edge is inside the first window
	// cannot walk the seed onto itself.
	seedRefinePasses = 3
	seedRefineMaxHz  = 2000.0
)

// estimateSeed measures the carrier seed on one window: through the channel
// select when the receiver has one, so an adjacent channel's energy never
// reaches the estimate.
func (r *Receiver) estimateSeed(x []complex64) (float64, bool) {
	if r.sel == nil {
		return estimateCarrierSeed(x, r.fs, seedMaxLag)
	}
	return estimateCarrierSeed(r.selectAt(x, 0), r.fs, seedMaxLag)
}

// refineSeed re-measures a seed through the select centered on it (see
// seedRefinePasses).
func (r *Receiver) refineSeed(x []complex64, hz0 float64) float64 {
	hz := hz0
	for range seedRefinePasses {
		h, ok := estimateCarrierSeed(r.selectAt(x, hz), r.fs, seedMaxLag)
		if !ok {
			break
		}
		hz = max(hz0-seedRefineMaxHz, min(hz0+seedRefineMaxHz, h))
	}
	return hz
}

// seedGateWindow is the window the seed's modulus gate measures. With a
// channel select it is the window through the select centered on the seed,
// but never further than selGateMaxHz (ChannelSelectHz − seedOccupiedHz,
// 2650 Hz for a 6250 Hz select) from the tuned frequency: the select then
// reaches at most 2·ChannelSelectHz − seedOccupiedHz from it, the inner edge
// of a carrier one 12.5 kHz channel away, so a window holding only the
// neighbor (before the wanted transmitter keys up) sees part of its
// spectrum, fails the gate, and is not taken as the seed. A wanted carrier
// up to 5 kHz off still lies wholly inside.
func (r *Receiver) seedGateWindow(x []complex64, hz float64) []complex64 {
	if r.sel == nil {
		return x
	}
	return r.selectAt(x, max(-r.selGateMaxHz, min(r.selGateMaxHz, hz)))
}

// selectAt returns x through the channel select centered on hz, at x's own
// frequencies (mixed down, filtered, mixed back), without the filter's
// start-up transient: len(x) − len(selTaps) samples, sample k standing for
// x[k+len(selTaps)].
func (r *Receiver) selectAt(x []complex64, hz float64) []complex64 {
	y := make([]complex64, len(x))
	mixPhasor(y, x, -hz, r.fs, 0)
	y = filter.NewFIR(r.selTaps).Process(nil, y)[len(r.selTaps):]
	mixPhasor(y, y, hz, r.fs, len(r.selTaps))
	return y
}

// mixPhasor writes src·e^{j2π·hz·(n+start)/fs} to dst (which may alias src),
// by a phasor recurrence renormalized every 1024 samples.
func mixPhasor(dst, src []complex64, hz, fs float64, start int) {
	w := 2 * math.Pi * hz / fs
	step := complex(math.Cos(w), math.Sin(w))
	ph := complex(math.Cos(w*float64(start)), math.Sin(w*float64(start)))
	for n, v := range src {
		if n&1023 == 0 && n > 0 {
			ph /= complex(cmplx.Abs(ph), 0)
		}
		dst[n] = complex64(complex128(v) * ph)
		ph *= step
	}
}
