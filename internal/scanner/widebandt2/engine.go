// Package widebandt2 monitors several trunked / conventional carriers
// with a single SDR dongle. The dongle is pinned to a configured centre
// frequency; an internal/dsp/tuner.Bank extracts one narrow-band IQ
// stream per channel inside the dongle's IQ band; each stream feeds a
// protocol-specific receiver and per-channel state machine that
// publishes cc.locked / grant events on the bus.
//
// Supported channel state machines:
//
//   - DMR Tier II conventional (config protocol "dmr-tier2"). Each
//     channel is a per-repeater carrier; the state machine
//     (radio/dmr/tier2) emits a grant on every Voice LC Header burst.
//
//   - DMR Tier III trunked control channel (config protocol "dmr").
//     The channel frequency must match one of the system's
//     control_channels; the state machine (radio/dmr/tier3) emits
//     grants from the CSBK chain.
//
//   - P25 Phase 1 trunked control channel (config protocol "p25").
//     The channel frequency must match one of the system's
//     control_channels; the state machine (radio/p25/phase1) emits
//     grants from the TSBK chain. C4FM vs CQPSK / LSM is selected
//     via the system's p25_phase1_demod_mode key.
//
//   - P25 Phase 2 trunked control channel (config protocol
//     "p25-phase2"). The channel frequency must match one of the
//     system's control_channels; the state machine
//     (radio/p25/phase2) consumes superframes assembled by the
//     receiver and emits grants from the MAC PDU chain.
//
//   - Conventional analog FM (ChannelConfig.Conventional, issue #1288).
//     No receiver or state machine: the tap only fans its 48 kHz IQ out
//     to subscribers, where a per-channel conventional.Scanner gates and
//     records calls (see SubscribeChannelIQ / ChannelVoiceSource).
//
// Published grants flow through the trunking engine's existing
// voice-pool allocator, which binds each to either a physical
// role: voice dongle or a virtual voice tap (a per-grant DDC on this
// same wideband IQ stream — see internal/sdr/wbvoice, enabled per
// dongle via voice_taps). So a wideband dongle can decode its own
// voice grants without a separate voice SDR, and falls back to a
// physical voice SDR when the grant lands outside its IQ window or
// every tap is busy. DMR Tier III grants reference channels by LCN,
// so the system needs a dmr_band_plan to resolve LCN → frequency;
// without it those grants are dropped (decode.error stage=no-bandplan).
//
// One Engine owns one wideband SDR. Multiple wideband dongles each
// get their own Engine; they run independently and share only the
// events.Bus and the metrics surface.
package widebandt2

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/iqpower"
	dsync "github.com/MattCheramie/GopherTrunk/internal/dsp/sync"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/tuner"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/radio/dmr"
	dmrrx "github.com/MattCheramie/GopherTrunk/internal/radio/dmr/receiver"
	"github.com/MattCheramie/GopherTrunk/internal/radio/dmr/tier2"
	"github.com/MattCheramie/GopherTrunk/internal/radio/dmr/tier3"
	"github.com/MattCheramie/GopherTrunk/internal/radio/nxdn"
	nxdnrx "github.com/MattCheramie/GopherTrunk/internal/radio/nxdn/receiver"
	p25phase1 "github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase1"
	p25phase1rx "github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase1/receiver"
	p25phase2 "github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2"
	p25phase2rx "github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2/receiver"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// narrowbandRateHz is the per-tap sample rate the bank decimates to.
// 48 kHz matches the rate the DMR receiver's matched filter +
// Mueller-Müller clock loop are sized for (≈10 samples/symbol at
// 4800 baud), the same rate the existing single-channel ccdecoder
// down-converter targets.
const narrowbandRateHz = 48_000.0

// Per-protocol receiver constants mirror the per-pipeline settings the
// single-frequency CC decoder uses, so wideband-channelized streams
// behave identically to the dedicated-dongle path.
//
// DMR (ETSI TS 102 361-1 §6.3): peak deviation 1944 Hz at symbol ±3.
// T2's harder symbol distribution (mean transition magnitude 1.27 vs
// T3's 0.90) needs a more conservative loop gain.
//
// P25 Phase 1 (TIA-102.BAAA-A): nominal peak deviation 1800 Hz at
// symbol ±3. Only consulted on the C4FM path; the CQPSK / LSM path
// is amplitude-invariant after the matched filter.
//
// P25 Phase 2 (TIA-102.BBAC): H-DQPSK at 6000 symbols/s. The
// pipeline factory's tuned Gardner gain (0.005) matches PR #154's
// observation that π/4-DQPSK family signals slip differently than
// C4FM at the receiver's default gain.
const (
	dmrDeviationHz       = 1944.0
	dmrClockGainTier2    = 0.015 // matches newDMRTier2Pipeline in ccdecoder
	dmrClockGainTier3    = 0.025 // matches newDMRTier3Pipeline in ccdecoder
	p25Phase1DeviationHz = 1800.0
	p25Phase2GardnerGain = 0.005
)

// guardFrac is the fraction of the IQ band the tuner reserves at
// each edge as a guard against alias roll-off. Mirrors the value
// the config validator uses to reject out-of-band channels.
const guardFrac = 0.05

// sampleRateAdvisoryFactor is how far above the plan's minimum required rate the
// capture rate must sit before New advises lowering it. 1.5× leaves comfortable
// headroom (front-end roll-off, retune slack) before flagging genuine waste.
const sampleRateAdvisoryFactor = 1.5

// strategyAutoThreshold is the channel-count cutoff for the "auto"
// tuner strategy: at or below it, DDCBank wins on simplicity;
// above it, ChannelizerBank's shared wide-band filter pays off.
const strategyAutoThreshold = 6

// channelizerBinWidthHz is the target per-bin width the polyphase
// channelizer aims for. 16 bins across a 2.4 MS/s IQ band gives 150 kHz
// per bin — wide enough that 12.5 kHz DMR repeater spacing maps to
// distinct bins, narrow enough that the shared anti-alias filter is sharp.
// channelizerBinsFor keeps this width roughly constant as the sample rate
// rises, so a 10 MS/s band gets ~64 bins instead of 16 (625 kHz) bins that
// collapse adjacent carriers together (issue #764).
const channelizerBinWidthHz = 150_000.0

// channelizerBinsFor returns the channelizer bin count for an IQ sample
// rate: the power of two that lands closest to channelizerBinWidthHz per
// bin, floored at 16 so low rates behave exactly as before.
func channelizerBinsFor(sampleRateHz uint32) int {
	bins := 16
	for float64(sampleRateHz)/float64(bins*2) >= channelizerBinWidthHz {
		bins *= 2
	}
	return bins
}

// channelizerTapsPerBranch and channelizerKaiserBeta match the
// channelizer package's own test defaults — wideband-clean
// passband, ~70 dB peak sidelobe.
const channelizerTapsPerBranch = 16
const channelizerKaiserBeta = 9.0

// channelizerEdgeResidualFrac is the |residual|/binRate above which a tap
// sits on a channelizer bin edge. The channelizer is 2x oversampled, so a
// bin-edge tap decodes exactly like a centred one (the critically-sampled
// predecessor rolled off to −6 dB there and folded the channel across the
// edge — the 10 Sep IPSC "losing calls" report, pinned by
// TestDMRIPSCWidebandReplay on the operator's capture); New now only logs the
// layout at DEBUG so a dense plan's geometry stays visible in a log.
const channelizerEdgeResidualFrac = 0.40

// ChannelConfig binds one repeater frequency to the trunking system
// it belongs to. The Engine creates one DMR state machine per entry,
// dispatched by the referenced system's protocol (dmr-tier2 →
// tier2.ConventionalChannel; dmr → tier3.ControlChannel).
type ChannelConfig struct {
	FrequencyHz uint32
	SystemName  string

	// P25Phase1DemodMode optionally overrides the parent system's
	// P25Phase1DemodMode for this one tap (issue #935). A P25 system can
	// span sites of differing modulation — a genuinely CQPSK/LSM site
	// and a C4FM site under one system name — and each tap must pick its
	// symbol-recovery path independently before the CC locks. (Simulcast
	// alone does not imply CQPSK — most simulcast systems are C4FM.)
	// Empty inherits sys.P25Phase1DemodMode; any value the system-level
	// key accepts (c4fm/fm/cqpsk/lsm/linear) is valid here. Ignored for
	// non-P25-Phase-1 channels.
	P25Phase1DemodMode string

	// Conventional marks an analog FM channel (issue #1288): the engine
	// gives it a 48 kHz tap and an IQ fan-out but no receiver, state
	// machine or trunking system (SystemName is ignored). The squelch and
	// the call live in whatever subscribes to the channel's IQ.
	Conventional bool
	// ConventionalAM tags a Conventional channel as AM (am-conv) rather
	// than FM. The tap is the same; only the protocol tag in the startup
	// log and the channel-power events differs.
	ConventionalAM bool
	// ConventionalTag overrides the protocol tag of a Conventional channel
	// (a digital conventional channel, issue #1288: "p25-conv", "dmr-conv",
	// …). Empty uses fm-conv / am-conv by ConventionalAM.
	ConventionalTag string
}

// conventionalProtoTag is the protocol tag of a Conventional channel, and
// conventionalAMProtoTag that of a ConventionalAM one.
const (
	conventionalProtoTag   = "fm-conv"
	conventionalAMProtoTag = "am-conv"
)

// IQPowerObserver is the minimal metrics surface the engine uses to
// publish its per-channel window-averaged dBFS gauge plus the whole-capture
// power / clip diagnostics (issue #749). internal/metrics.Metrics satisfies
// it; nil disables the gauges while leaving the throttled WARNs and the DEBUG
// decode-activity summary in place. Declared locally (rather than imported
// from ccdecoder) so this scanner package doesn't depend on another.
type IQPowerObserver interface {
	RecordIQPowerDbFS(system string, dbfs float64)
	ClearIQPowerDbFS(system string)
	// Whole-capture diagnostics, labelled by dongle serial. The per-tap
	// gauge above can't surface front-end overload (a strong site clipping
	// the shared ADC raises the floor for every tap) — these can.
	RecordWidebandInputPowerDbFS(serial string, dbfs float64)
	RecordWidebandInputClipRatio(serial string, ratio float64)
	ClearWidebandInput(serial string)
}

// ControlHuntSpec is one system's independent retunable control tap on a
// multi-hunt wideband device. Dwell <= 0 falls back to the legacy
// ControlHuntDwell, then the engine default.
type ControlHuntSpec struct {
	System string
	Dwell  time.Duration
}

// Options bundles the inputs Engine needs at construction time.
type Options struct {
	Log *slog.Logger
	Bus *events.Bus

	// Metrics, if non-nil, receives each channel's window-averaged dBFS
	// gauge (labelled by "system @ <freqMHz>" so per-channel readings
	// don't collide) plus the whole-capture power / clip-ratio gauges
	// (labelled by Serial). Nil-safe: the throttled WARNs and the DEBUG
	// decode-activity summary still fire without it.
	Metrics IQPowerObserver

	// Serial labels this dongle's whole-capture power/clip gauges
	// (issue #749). Empty is tolerated (labelled "unknown").
	Serial string

	// Device is the wideband SDR. It is set to CenterFreqHz, then
	// streamed continuously until Run's context cancels.
	Device sdr.Device
	// SampleRateHz is the dongle's IQ sample rate.
	SampleRateHz uint32
	// CenterFreqHz is the wide-band centre frequency.
	CenterFreqHz uint32

	// TunerStrategy picks the Bank implementation. "" / "auto"
	// auto-selects by channel count; "ddc" forces DDCBank;
	// "polyphase" forces ChannelizerBank; "ols" the overlap-save bank
	// (opt-in: auto never picks it), falling back to DDC when the rates
	// do not fit.
	TunerStrategy string

	// Gain is this wideband dongle's configured tuner gain string,
	// verbatim from sdr.devices[].gain. "" / "auto" selects AGC; any
	// other value is a fixed gain (tenths of dB). When more than one
	// channel shares this one front end and the gain is pinned to a
	// fixed value, New emits a one-shot startup WARN suggesting
	// gain: auto — a single fixed gain can only be right for one site,
	// so the strongest co-tenant sets the level and a weaker site sits
	// below the shared ADC floor and never decodes (issue #749).
	// Empty (the zero value) is treated as AGC, so callers that don't
	// set it get no warning.
	Gain string

	// StreamStallTimeout is how long Run waits on an IQ stream that is open
	// but delivers nothing before it gives the stream up as dead (see
	// ErrIQStreamStalled). Zero selects DefaultStreamStallTimeout; negative
	// turns the check off.
	StreamStallTimeout time.Duration

	// AllowNoChannels lets an engine run with an empty Channels list. An
	// sdr.groups member the planner placed only for voice-grant coverage or
	// the stitched spectrum view has nothing to decode, but something must
	// still own its IQ stream (tune the dongle, StreamIQ the broker) so the
	// virtual voice taps and the spectrum view that Subscribe to it get IQ.
	// Such an engine streams and drains, doing no per-channel work.
	AllowNoChannels bool

	// Group names the sdr.groups entry this engine's dongle belongs to
	// ("" for a standalone wideband dongle). Reporting only.
	Group string

	// ControlHunt gives one system ONE retunable control tap that walks
	// its control_channels (#1412), instead of a fixed tap per candidate:
	// the tap dwells ControlHuntDwell on each candidate, parks on the first
	// that decodes, and moves on when the parked one stops decoding for
	// ControlHuntLossTimeout. Needs the DDC strategy (forced), a P25 Phase 1
	// / Phase 2 system, every candidate inside the IQ window, and no fixed
	// channel for the same system.
	ControlHunt bool
	// ControlHuntSystem names the hunted system; "" picks the only one.
	ControlHuntSystem string
	// ControlHuntDwell / ControlHuntLossTimeout default to 5 s / 10 s,
	// measured in signal time.
	ControlHuntDwell       time.Duration
	ControlHuntLossTimeout time.Duration

	// ControlHunts is the multi-system form of ControlHunt: one
	// independent retunable control tap per entry, all on this device.
	// Each tap walks only its system's control_channels. Mutually
	// exclusive with ControlHunt/ControlHuntSystem/ControlHuntDwell.
	ControlHunts []ControlHuntSpec

	// Channels is the list of per-repeater carriers to monitor.
	// All FrequencyHz values must fall inside the dongle's IQ
	// band (CenterFreqHz ± SampleRateHz/2 minus guardFrac).
	Channels []ChannelConfig

	// Systems is the trunking-system table. The Engine looks up
	// each ChannelConfig.SystemName here to decide whether the
	// channel is a Tier II conventional carrier (protocol
	// "dmr-tier2") or a Tier III control channel (protocol "dmr").
	// Required when Channels is non-empty.
	Systems []trunking.System

	// Now overrides the wall clock the per-channel state machines
	// use for Grant.At timestamps. nil ⇒ time.Now.
	Now func() time.Time
}

// Engine owns the per-dongle IQ pump goroutine and the per-channel
// receiver + state-machine fan-out.
type Engine struct {
	log         *slog.Logger
	bus         *events.Bus
	device      sdr.Device
	centerHz    uint32
	sampleRate  uint32
	bank        tuner.Bank
	channels    []*engineChannel
	strategyTag string

	// metrics is the optional per-channel dBFS gauge sink (nil-safe).
	metrics IQPowerObserver
	// serial labels the whole-capture power/clip gauges (issue #749).
	serial string
	group  string
	// now is the clock the diagnostics window uses; injectable for tests.
	now func() time.Time
	// nowOpt is Options.Now verbatim (may be nil), for channels the control
	// hunt builds after New.
	nowOpt func() time.Time
	// hunts are the control hunts (#1412), one per hunted system, nil
	// when the engine has none.
	hunts []*controlHunt
	// chanMu guards the channel fields API goroutines read (Channels,
	// ChannelProtocolTags, channel, ChannelHealth) against the control
	// hunt's in-place channel rebuild. The pump reads them without it: it
	// is the only writer.
	chanMu sync.RWMutex
	// lastDiagAt is the wall-clock time the per-channel diagnostics were
	// last flushed. Owned by the Run pump goroutine.
	lastDiagAt time.Time
	// widebandPwr accumulates the raw wideband input power (before
	// channelization) across one diagnostics window, drained alongside the
	// per-channel powers. It distinguishes a dead front end (wideband input
	// also low ⇒ antenna/gain/cable) from a misplaced channel (wideband input
	// healthy but this channel low ⇒ carrier outside the captured passband or
	// the wrong frequency) when a low-power WARN fires. Owned by the Run pump.
	widebandPwr iqpower.Accumulator
	// wbClipped / wbClipSamples count rail-pinned wideband input samples over
	// the same window (issue #749). A strong site clipping the shared ADC is
	// the front-end-overload failure mode the per-tap power gauge can't see —
	// it raises the noise floor for every tap. Owned by the Run pump.
	wbClipped     int
	wbClipSamples int
	// wbClipLogAt throttles the overload WARN. Owned by the Run pump.
	wbClipLogAt time.Time

	// streamStall is the resolved Options.StreamStallTimeout (<= 0: off).
	streamStall time.Duration

	// suspended, when set, makes the Run pump drain its IQ stream without
	// processing it: no channelization, no per-channel decode, no grants, no
	// diagnostics. It exists so a live hunt that borrows this engine's SDR can
	// retune it away without the engine decoding the off-frequency IQ — which
	// otherwise floods the log with "channel iq power very low" WARNs and emits
	// spurious grants whose voice taps capture no audio (empty TG folders).
	// Read on the pump goroutine; set via Suspend/Resume from another goroutine.
	suspended atomic.Bool

	// sharedTaps counts the open shared taps (OpenSharedTap) on the
	// overlap-save bank; bankIdle is set by the pump while a channel-less
	// engine skipped the bank, so the first chunk after a shared tap opens
	// starts the bank from a clean history (Reset) instead of a stale one.
	sharedTaps atomic.Int64
	bankIdle   bool
	// suspendedChunks counts the chunks the pump drained unprocessed while
	// suspended. A shared tap open across a suspend gets no IQ for that
	// stretch and reports it as missed (SharedTap.Missed).
	suspendedChunks atomic.Uint64

	// health is the per-channel decode-health snapshot ChannelHealth serves
	// (the web console's decode chip). Written by the pump once per
	// diagnostics window, read from the API goroutine under its mutex.
	health healthTracker
}

// Serial returns the dongle serial this engine decodes on (the value passed as
// Options.Serial). It lets a coordinator — e.g. the daemon's hunt acquirer —
// match a running engine to the SDR a hunt is about to borrow.
func (e *Engine) Serial() string { return e.serial }

// Group is the sdr.groups entry this engine's dongle is a member of, or "".
func (e *Engine) Group() string { return e.group }

// CenterFreqHz is the frequency the engine tunes its dongle to.
func (e *Engine) CenterFreqHz() uint32 { return e.centerHz }

// SampleRateHz is the IQ rate the engine's down-converter bank was built for:
// the rate the dongle streams (its own sdr.devices[].sample_rate when set).
func (e *Engine) SampleRateHz() uint32 { return e.sampleRate }

// Suspend pauses decoding: the Run pump keeps draining the IQ stream (so the
// SDR/broker never blocks) but processes nothing until Resume. Idempotent and
// safe to call from any goroutine. Used while a hunt borrows this engine's SDR.
func (e *Engine) Suspend() {
	if e.suspended.Swap(true) {
		return
	}
	e.log.Info("widebandt2: decode suspended (SDR borrowed by hunt)", "serial", e.serial)
}

// Resume re-enables decoding after a Suspend. Because the borrower retuned the
// shared SDR, Resume first reprograms it back to this engine's centre frequency
// so the next chunk is on-channel again; it then clears the suspend flag.
// Idempotent and safe to call from any goroutine.
func (e *Engine) Resume() {
	if !e.suspended.Load() {
		return
	}
	if err := e.device.SetCenterFreq(e.centerHz); err != nil {
		// Log and clear anyway: leaving the engine suspended on a retune error
		// would strand it decoding nothing, which is strictly worse.
		e.log.Warn("widebandt2: resume retune failed; resuming anyway",
			"serial", e.serial, "center_freq_hz", e.centerHz, "err", err)
	}
	e.suspended.Store(false)
	e.log.Info("widebandt2: decode resumed (SDR returned by hunt)", "serial", e.serial)
}

// iqClipThreshold is the normalized magnitude at or above which an I or Q
// component counts as ADC rail-clipping; mirrors ccdecoder's value.
const iqClipThreshold = 0.98

// inputClipWarnRatio is the per-window clipped fraction above which the engine
// warns that the shared front end is overloaded (issue #749). Mirrors
// ccdecoder's iqClipWarnRatio.
const inputClipWarnRatio = 0.002

// meterInput folds one wideband chunk into the input power window and counts
// its rail-pinned samples, in one pass over the chunk. It runs on every
// sample the SDR delivers, before anything is decimated (#1321).
func (e *Engine) meterInput(chunk []complex64) {
	e.wbClipped += e.widebandPwr.AddCountingRail(chunk, iqClipThreshold)
	e.wbClipSamples += len(chunk)
}

// channelProcessor is the per-channel control-channel state machine (DMR
// Tier II's ConventionalChannel, DMR Tier III's, P25 Phase 1's and Phase 2's,
// NXDN's and TETRA's ControlChannel). The engine never feeds it dibits
// itself: each build function wires the receiver's dibit sink to the
// channel's own entry point (Process, or ProcessAir / ProcessAirSoft for
// P25 Phase 2's TDMA air framer). The engine reaches it only through
// optional interfaces (MarkLost), so any type will do.
type channelProcessor any

// narrowbandReceiver consumes the per-channel narrowband IQ stream.
// Every protocol's receiver (DMR, P25 Phase 1, P25 Phase 2) implements
// Process([]complex64) — the engine doesn't care which one it holds,
// only that the receiver's DibitSink is already wired to the channel's
// channelProcessor at construction.
type narrowbandReceiver interface {
	Process(iq []complex64)
}

type engineChannel struct {
	freqHz    uint32
	sysName   string
	protoTag  string // e.g. "dmr-tier2", "dmr-tier3", "p25-phase1", "p25-phase2"
	processor channelProcessor
	receiver  narrowbandReceiver
	// rateHz is the tap's ACTUAL output rate (the DDC bank's realised rate
	// for this channel's protocol), reported through Engine.ChannelRateHz to
	// the same-carrier voice source.
	rateHz float64
	// fan distributes this channel's post-DDC IQ to same-carrier voice
	// subscribers (ChannelVoiceSource). No-op with zero subscribers.
	fan *channelFanout
	// conventional marks a tap-only analog FM channel (issue #1288): no
	// receiver, and silence between transmissions is its normal state.
	conventional bool
	// sysProto is the channel's system protocol, reported by ChannelHealth
	// in trunking.Protocol.String() spelling. Unset on conventional channels.
	sysProto trunking.Protocol
	// dmrTier3 is the typed Tier III control channel for "dmr-tier3"
	// channels (nil otherwise). Exposed via DMRTier3ControlChannel so the
	// DMR LCN autoconfig learner can hot-swap a learned band-plan resolver.
	dmrTier3 *tier3.ControlChannel

	// pwr accumulates this channel's narrowband IQ power across one
	// diagnostics window. Folded in the tap sink, drained by
	// maybeLogDiagnostics — both on the single pump goroutine.
	pwr iqpower.Accumulator
	// tier2Cnt is the typed Tier II channel whose decode-activity counters
	// feed the diagnostics summary (nil for non-dmr-tier2 channels).
	tier2Cnt *tier2.ConventionalChannel
	// lastCnt is the previous window's counter snapshot, so the summary
	// can report per-window deltas instead of lifetime totals.
	lastCnt tier2.Counters
	// pwLowLogAt throttles the "iq power very low" WARN for this channel.
	pwLowLogAt time.Time
	// lowPowerWarned records that the "iq power very low" WARN has fired at
	// least once for this channel. Used only for conventional-DMR channels
	// (tier2Cnt != nil): a repeater that has never decoded is warned about
	// ONCE (genuine mistune / dead carrier) rather than every
	// lowPowerWarnInterval, because an idle conventional carrier that simply
	// isn't transmitting is normal, not a fault — unlike an always-on trunked
	// control channel. See maybeLogDiagnostics.
	lowPowerWarned bool

	// tsbkCounts, set on a P25 Phase 1 control channel, returns the CC's
	// cumulative TSBK decoded / failed counts. checkTSBKHealth diffs them
	// over tsbkHealthWindow and WARNs when the control channel is losing a
	// large share of its TSBKs (#1242); tsbkWin* hold the window baseline
	// and tsbkWarnAt throttles the WARN.
	tsbkCounts  func() (decoded, failed int64)
	tsbkWinAt   time.Time
	tsbkWinDec  int64
	tsbkWinFail int64
	tsbkWarnAt  time.Time

	// deafWindows counts consecutive diagnostics windows in which a Tier II
	// channel that HAS synced before saw no sync at all while its power stayed
	// within tier2DeafHealMarginDb of the level it last decoded at — the
	// signature of a receiver whose state has latched, not of an idle repeater
	// (whose carrier drops away). decodeDbFS is that reference level;
	// deafHeals counts the receiver resets the guard performed.
	deafWindows int
	decodeDbFS  float64
	everSynced  bool
	deafHeals   uint64
	// deafWarnAt throttles the deaf-tap WARN: one per tier2DeafHealWarnInterval
	// per channel, later heals at DEBUG (deaf_heals in the activity line
	// counts them). A repeater whose idle gap keeps a −49 dBFS neighbour in
	// the tap healed every 15 s and WARNed every time (15 Sep IPSC log).
	deafWarnAt time.Time
	// acqPrevHz / acqConfirmed / acqConfirmedHz track the receiver's coarse
	// carrier-offset correction against decode evidence: an offset that was
	// in force for a whole diagnostics window in which the channel synced is
	// confirmed as the wanted signal's; an engage that never saw a sync
	// before the tap went deaf is rejected at the heal
	// (dmrrx.Receiver.RejectCoarseCarrierOffset) so the same neighbour cannot
	// re-engage the stage — and deafen the tap — on the next idle gap.
	acqPrevHz      float64
	acqConfirmed   bool
	acqConfirmedHz float64
	// strongNoSyncWindows counts consecutive diagnostics windows in which
	// this channel carried a strong signal yet produced zero sync/FEC — the
	// signature of an uncorrected tuner frequency offset (issue #836). It
	// resets the moment any sync is seen or the signal drops.
	strongNoSyncWindows int
	// noSyncLogAt throttles the "strong signal but no sync" hint WARN.
	noSyncLogAt time.Time

	// decoded returns this channel's lifetime decoded-frame count from the
	// underlying protocol state machine — Tier II FECPass, Tier III CSBKs,
	// Phase 1 TSBKs, Phase 2 MAC PDUs. maybeLogDiagnostics diffs it against
	// lastDecoded each window to gate the power-log event on real decode
	// activity (delta > 0). Set per protocol in buildChannel.
	decoded     func() uint64
	lastDecoded uint64
	// carrier reports the carrier offset the channel's receiver is tracking
	// from the channel frequency, and clock fits its recovered symbol rate
	// (health.go, issue #1438). Nil where the receiver measures neither.
	carrier func() float64
	clock   *channelClock
	// frameCounts returns the channel's cumulative (decoded, failed) frame
	// counts where the protocol counts its failures (P25 Phase 1 TSBKs,
	// TETRA BSCH), so ChannelHealth can bucket a frame-error rate; nil
	// elsewhere. healthRing/healthNext/healthCount hold the last
	// healthSpanWindows windows of it, and decodingSince is when the current
	// decoding stretch began. All pump-owned (see health.go).
	frameCounts   func() (decoded, failed int64)
	healthRing    [healthSpanWindows + 1]frameTally
	healthNext    int
	healthCount   int
	decodingSince time.Time
	// lastDecodeAt is when the channel last showed a positive decode delta.
	// It gates the low-power WARN: a channel with live decode evidence within
	// lowPowerDecodeGrace is healthy whatever its absolute dBFS reads, so the
	// "carrier likely outside the passband" WARN must not fire against it.
	lastDecodeAt time.Time

	// Parked-diagnostics state: the per-window DEBUG lines log immediately on
	// a state change and otherwise summarise at parkedLogInterval instead of
	// repeating every window (the IPSC log-spam fix). lastLogCnt is the
	// counter snapshot at the last EMITTED activity line (deltas in that line
	// cover everything since, so nothing is lost while parked); activityCls
	// is the class of that line; pwDebugLogAt/lastLoggedDbFS drive the power
	// line the same way.
	lastLogCnt     tier2.Counters
	activityCls    int
	activityLogAt  time.Time
	pwDebugLogAt   time.Time
	lastLoggedDbFS float64
}

// fixedGainTenthDB interprets a configured gain string the same way the
// daemon's parseGain does, but reports only whether it is a *fixed* gain
// (and its value in tenths of a dB). "" / "auto" (any case) is AGC and
// returns fixed=false; an unparseable value is treated as not-fixed so a
// typo never trips the multi-channel gain WARN. Kept local to avoid a
// dependency on the cmd package from this decoder package.
func fixedGainTenthDB(s string) (tenthDB int, fixed bool) {
	s = strings.TrimSpace(s)
	if s == "" || strings.EqualFold(s, "auto") {
		return 0, false
	}
	if strings.ContainsAny(s, ".,") {
		f, err := strconv.ParseFloat(strings.ReplaceAll(s, ",", "."), 64)
		if err != nil {
			return 0, false
		}
		return int(f*10 + 0.5), true
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	return n, true
}

// New constructs an Engine. The device is not opened or streamed
// here; that happens in Run. Returns an error if construction
// inputs are invalid (offset out of band, colliding channelizer
// bins, etc.).
func New(opts Options) (*Engine, error) {
	if opts.Device == nil {
		return nil, errors.New("widebandt2: Device is required")
	}
	if opts.Bus == nil {
		return nil, errors.New("widebandt2: Bus is required")
	}
	if opts.SampleRateHz == 0 {
		return nil, errors.New("widebandt2: SampleRateHz is required")
	}
	if opts.CenterFreqHz == 0 {
		return nil, errors.New("widebandt2: CenterFreqHz is required")
	}
	if len(opts.Channels) == 0 && !opts.AllowNoChannels && !opts.ControlHunt && len(opts.ControlHunts) == 0 {
		return nil, errors.New("widebandt2: at least one channel is required")
	}
	if len(opts.Systems) == 0 && !allConventional(opts.Channels) {
		return nil, errors.New("widebandt2: Systems table is required (used to resolve T2 vs T3 per channel)")
	}
	systemsByName := make(map[string]trunking.System, len(opts.Systems))
	for _, s := range opts.Systems {
		systemsByName[s.Name] = s
	}
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}

	// Control hunts (#1412, multi-system): each hunt gets its own tap, first
	// in the plan (taps 0..N-1), starting on that system's first candidate.
	specs, err := controlHuntSpecs(opts)
	if err != nil {
		return nil, err
	}
	var huntSystems []trunking.System
	var huntDwells []time.Duration
	if len(specs) > 0 {
		// A hunt retunes its tap in place: the DDC bank and the
		// overlap-save bank can, the polyphase channelizer cannot.
		switch opts.TunerStrategy {
		case "", "auto", "ddc":
			opts.TunerStrategy = "ddc"
		case "ols":
		default:
			return nil, fmt.Errorf("widebandt2: control hunt needs tuner_strategy ddc or ols (it retunes one tap per hunt), not %q", opts.TunerStrategy)
		}
		seen := make(map[string]bool, len(specs))
		huntChannels := make([]ChannelConfig, 0, len(specs))
		for _, spec := range specs {
			sys, err := controlHuntSystem(spec.System, opts, systemsByName)
			if err != nil {
				return nil, err
			}
			if seen[sys.Name] {
				return nil, fmt.Errorf("widebandt2: control hunt system %q is listed more than once", sys.Name)
			}
			seen[sys.Name] = true
			huntSystems = append(huntSystems, sys)
			huntDwells = append(huntDwells, spec.Dwell)
			huntChannels = append(huntChannels, ChannelConfig{FrequencyHz: sys.ControlChannels[0], SystemName: sys.Name})
		}
		opts.Channels = append(huntChannels, opts.Channels...)
	}

	// Pre-compute every channel's offset from the dongle centre so the
	// strategy picker can see the actual plan (how close taps sit to bin
	// edges, how wide the set spans) and so the DDC fallback can size its
	// shared decimator to keep the widest tap in band.
	offsets := make([]float64, len(opts.Channels))
	var maxAbsOffset float64
	for i, ch := range opts.Channels {
		offsets[i] = float64(ch.FrequencyHz) - float64(opts.CenterFreqHz)
		if a := math.Abs(offsets[i]); a > maxAbsOffset {
			maxAbsOffset = a
		}
	}
	// The shared decimator must keep every hunt candidate in band, not only
	// the one each tap starts on.
	for _, sys := range huntSystems {
		for _, cc := range sys.ControlChannels {
			if a := math.Abs(float64(cc) - float64(opts.CenterFreqHz)); a > maxAbsOffset {
				maxAbsOffset = a
			}
		}
	}

	// Advise when the capture is materially oversampled for the plan. The DSP
	// and network cost scale with the capture rate, but the only rate the plan
	// needs is the one whose usable half-band (rate·(0.5−guard)) covers the
	// widest channel offset: minRate = maxAbsOffset/(0.5−guard). Running well
	// above that buys nothing and is a leading cause of the host failing to keep
	// up (overruns → dropped samples → glitchy audio). Reported config: 71 DMR
	// carriers spanning ±1.95 MHz captured at 10 MS/s, ~2.4× the ~4.3 MS/s the
	// span needs. maxAbsOffset==0 (a single centred channel) has no meaningful
	// minimum, so skip it.
	if maxAbsOffset > 0 {
		minRateHz := maxAbsOffset / (0.5 - guardFrac)
		if float64(opts.SampleRateHz) >= minRateHz*sampleRateAdvisoryFactor {
			log.Warn("widebandt2: capture is oversampled for the channel plan — the carriers span less than half the captured band, so a lower sdr.sample_rate (or sdr.input_sample_rate, for a front end that cannot stream slower) would cut USB / network load and overrun pressure for no loss of coverage; the DDC strategy already decimates the shared stream to what the plan needs before its per-tap work",
				"serial", opts.Serial,
				"sample_rate_hz", opts.SampleRateHz,
				"channel_span_hz", uint64(2*maxAbsOffset),
				"min_sample_rate_hz", uint64(math.Ceil(minRateHz)),
			)
		}
	}

	// A multi-channel wideband plan pinned to a single fixed gain can't
	// serve sites at different signal strengths off one shared front end:
	// the strongest co-tenant sets the level, and a weaker site sits below
	// the shared ADC floor with "iq power very low" and never decodes
	// (issue #749). AGC ("gain: auto") lets the front end run hot enough
	// for the weak site to clear while the strong one still fits. Warn once
	// at startup — before any traffic — so the operator sees the fix without
	// having to wait for and correlate the per-channel runtime WARN.
	if len(opts.Channels) > 1 {
		if tenthDB, fixed := fixedGainTenthDB(opts.Gain); fixed {
			log.Warn("widebandt2: multi-channel wideband device is pinned to a fixed gain — one gain can't serve sites at different signal strengths off a shared front end, so a weaker co-tenant site may sit below the ADC floor and never decode; try 'gain: auto' (AGC) on this dongle (issue #749)",
				"serial", opts.Serial,
				"channels", len(opts.Channels),
				"gain_db", fmt.Sprintf("%.1f", float64(tenthDB)/10),
			)
		}
	}

	strategy, tag := pickStrategy(opts.TunerStrategy, len(opts.Channels))
	// A TETRA channel needs a 144 kHz tap; the polyphase channelizer emits one
	// bank-global rate and can't, so force the per-tap DDC strategy when any TETRA
	// channel is present. Warn when this overrides a polyphase choice so the CPU
	// trade-off (per-tap DDC is heavier at high channel counts) isn't silent.
	if anyTETRA(opts.Channels, systemsByName) && strategy == "polyphase" {
		log.Warn("widebandt2: forcing DDC tuner strategy — a TETRA channel needs a 144 kHz tap the polyphase channelizer cannot emit; per-tap DDC costs more CPU at high channel counts",
			"serial", opts.Serial, "channels", len(opts.Channels), "requested_strategy", tag)
		strategy, tag = "ddc", "ddc(tetra-forced)"
	}
	var bank tuner.Bank
	if strategy == "ols" {
		// The overlap-save bank needs every rate to fit its block geometry
		// (input rate/40 and each tap rate/40 whole numbers with only 2/3/5
		// factors); anything else falls back to the per-tap DDC.
		ols, err := tuner.NewOverlapSaveBank(float64(opts.SampleRateHz), narrowbandRateHz, guardFrac)
		if err == nil {
			for _, ch := range opts.Channels {
				r := narrowbandRateHz
				if sys, ok := systemsByName[ch.SystemName]; ok && !ch.Conventional {
					r = channelOutRateHz(sys.Protocol)
				}
				if !ols.SupportsRate(r) {
					err = fmt.Errorf("tap rate %.0f Hz does not fit the block geometry", r)
					break
				}
			}
		}
		if err != nil {
			log.Warn("widebandt2: overlap-save tuner strategy does not fit this plan (sample_rate/40 must be a whole number with only factors 2, 3 and 5); falling back to DDC",
				"serial", opts.Serial, "sample_rate", opts.SampleRateHz, "err", err)
			strategy, tag = "ddc", "ddc(overlap-save-fallback)"
		} else {
			bank = ols
		}
	}
	switch strategy {
	case "ols":
		// built above
	case "ddc":
		// Span-aware: a 70-channel DMR plan spread across ±1.9 MHz of a
		// 10 MS/s capture exceeds the default ±1.1 MHz reduced-band floor,
		// which would reject the outer taps. Sizing the shared decimator to
		// maxAbsOffset keeps every tap in band (issue: 70-DMR stress test).
		// Plan-aware: with the widest tap rate known up front the shared
		// decimator may take the stream well below the 2.5 MS/s floor when the
		// plan is narrow — an Airspy Mini's 3 MS/s minimum carrying two TETRA
		// cells runs its taps off 375 kHz instead of 3 MS/s (#1321).
		var maxTapRateHz float64
		for _, ch := range opts.Channels {
			r := narrowbandRateHz
			if sys, ok := systemsByName[ch.SystemName]; ok && !ch.Conventional {
				r = channelOutRateHz(sys.Protocol)
			}
			if r > maxTapRateHz {
				maxTapRateHz = r
			}
		}
		bank = tuner.NewDDCBankForPlan(float64(opts.SampleRateHz), narrowbandRateHz, guardFrac, maxAbsOffset, maxTapRateHz)
	case "polyphase":
		bank = tuner.NewChannelizerBank(float64(opts.SampleRateHz), narrowbandRateHz, guardFrac,
			channelizerBinsFor(opts.SampleRateHz), channelizerTapsPerBranch, channelizerKaiserBeta)
	default:
		return nil, fmt.Errorf("widebandt2: unknown tuner strategy %q", strategy)
	}

	if len(huntSystems) > 0 {
		rb, ok := bank.(retunableBank)
		if !ok { // the strategy switch above admits only retunable banks
			return nil, fmt.Errorf("widebandt2: control hunt: %s bank cannot retune a tap", tag)
		}
		for _, sys := range huntSystems {
			for _, cc := range sys.ControlChannels {
				if off := float64(cc) - float64(opts.CenterFreqHz); !rb.OffsetInBand(off) {
					return nil, fmt.Errorf("widebandt2: control hunt candidate %d Hz of %q (offset %.0f Hz) is outside this dongle's IQ window",
						cc, sys.Name, off)
				}
			}
		}
	}

	now := opts.Now
	if now == nil {
		now = time.Now
	}
	engine := &Engine{
		log:         log,
		bus:         opts.Bus,
		device:      opts.Device,
		centerHz:    opts.CenterFreqHz,
		sampleRate:  opts.SampleRateHz,
		bank:        bank,
		strategyTag: tag,
		metrics:     opts.Metrics,
		serial:      opts.Serial,
		group:       opts.Group,
		now:         now,
		nowOpt:      opts.Now,
		streamStall: opts.StreamStallTimeout,
	}
	if engine.streamStall == 0 {
		engine.streamStall = DefaultStreamStallTimeout
	}

	for i, ch := range opts.Channels {
		var sys trunking.System
		if !ch.Conventional {
			var ok bool
			if sys, ok = systemsByName[ch.SystemName]; !ok {
				return nil, fmt.Errorf("widebandt2: channel freq=%d references unknown system %q",
					ch.FrequencyHz, ch.SystemName)
			}
		}
		offset := offsets[i]
		// Per-tap output rate: the DDC bank gives each channel its protocol's rate
		// (144 kHz TETRA vs 48 kHz DMR/P25) so mixed protocols share one SDR. The
		// channelizer path (no TETRA present here) has a single bank-global rate.
		// A conventional channel's zero-value Protocol takes the 48 kHz rate.
		outRateHz := bank.OutputRateHz()
		ddc, isDDC := bank.(perTapRateBank)
		if isDDC {
			outRateHz = ddc.ActualRateFor(channelOutRateHz(sys.Protocol))
		}
		var ec *engineChannel
		if ch.Conventional {
			tag := conventionalProtoTag
			if ch.ConventionalAM {
				tag = conventionalAMProtoTag
			}
			if ch.ConventionalTag != "" {
				tag = ch.ConventionalTag
			}
			ec = &engineChannel{freqHz: ch.FrequencyHz, sysName: "conventional", protoTag: tag, conventional: true}
		} else {
			var err error
			if ec, err = buildChannel(sys, ch, outRateHz, opts.Bus, log, opts.Now); err != nil {
				return nil, err
			}
			ec.sysProto = sys.Protocol
		}
		ec.rateHz = outRateHz
		ec.fan = newChannelFanout(log, opts.Serial, ch.FrequencyHz, outRateHz)
		if ch.Conventional {
			ec.fan.enablePreroll(int(math.Ceil(convPrerollSeconds * outRateHz)))
		}
		sink := func(ec *engineChannel) tuner.SinkFunc {
			return func(out []complex64) {
				if len(out) == 0 {
					return
				}
				ec.pwr.Add(out)
				// Same-carrier voice taps see the chunk before the control
				// receiver consumes it (mirrors ccdecoder's voiceFan ordering);
				// a no-op while nothing is subscribed.
				ec.fan.broadcast(out)
				if ec.receiver != nil {
					ec.receiver.Process(out)
					if ec.clock != nil {
						ec.clock.sample(sdr.IQDropCount(opts.Serial))
					}
				}
			}
		}(ec)
		if isDDC {
			if _, err := ddc.AddTapAtRate(offset, channelOutRateHz(sys.Protocol), sink); err != nil {
				return nil, fmt.Errorf("widebandt2: AddTapAtRate freq=%d offset=%.0f Hz: %w",
					ch.FrequencyHz, offset, err)
			}
		} else if err := bank.AddTap(offset, sink); err != nil {
			return nil, fmt.Errorf("widebandt2: AddTap freq=%d offset=%.0f Hz: %w",
				ch.FrequencyHz, offset, err)
		}
		engine.channels = append(engine.channels, ec)
	}

	if len(huntSystems) > 0 {
		engine.hunts = make([]*controlHunt, 0, len(huntSystems))
		for i, sys := range huntSystems {
			dwellIn, lossIn := controlHuntDurations(opts, huntDwells[i])
			h := &controlHunt{
				sys:        sys,
				candidates: append([]uint32(nil), sys.ControlChannels...),
				tapIndex:   i,
				dwellIn:    dwellIn,
				lossIn:     lossIn,
				state:      ControlHuntHunting,
				status: ControlHuntStatus{
					System:     sys.Name,
					Candidates: append([]uint32(nil), sys.ControlChannels...),
				},
			}
			h.publish()
			engine.hunts = append(engine.hunts, h)
			log.Info("widebandt2: control hunt: one retunable control tap for the system's control channels",
				"system", sys.Name, "candidates", len(sys.ControlChannels),
				"dwell", dwellOf(opts, huntDwells[i]), "serial", opts.Serial)
		}
	}

	if cb, ok := bank.(*tuner.ChannelizerBank); ok {
		if frac := cb.MaxResidualFrac(); frac > channelizerEdgeResidualFrac {
			log.Debug("widebandt2: plan places taps near channelizer bin edges (oversampled channelizer: no SNR penalty)",
				"serial", opts.Serial, "worst_residual_frac", fmt.Sprintf("%.2f", frac))
		}
		// Fan the per-tap fine-tune loop out across CPU cores. A dense plan's
		// 71 NCO+resampler+receiver chains are the bulk of the per-chunk cost
		// and are independent (each tap owns its state, reads the shared bins
		// read-only), so parallelizing them is what lets the host keep up with
		// the live pump at high sample rates instead of back-pressuring the SDR
		// into overruns. No-op below parallelTapThreshold taps. Run's defer
		// closes the pool on teardown.
		cb.EnableWorkers(tuner.DefaultTapWorkers())
	}
	if ols, ok := bank.(*tuner.OverlapSaveBank); ok {
		ols.EnableWorkers(tuner.DefaultTapWorkers())
	}
	if ddc, ok := bank.(*tuner.DDCBank); ok {
		// A DDC tap resamples the whole reduced-rate stream, so two taps are
		// already worth two cores: the reporter's Pi 4 ran one thread at 90 %
		// beside idle cores (#1321). Run's defer closes the pool.
		ddc.EnableWorkers(tuner.DefaultTapWorkers())
	}
	return engine, nil
}

// buildChannel instantiates the right per-protocol receiver and state
// machine for a wideband channel. Trunked control-channel protocols
// (DMR Tier III, P25 Phase 1, P25 Phase 2) require the channel
// frequency to match one of the system's declared control_channels;
// DMR Tier II is conventional and accepts any per-repeater carrier.
//
// The returned engineChannel has its receiver's DibitSink already wired
// to the per-channel state machine — the caller just pumps IQ into
// receiver.Process and the bus picks up cc.locked / grant events as
// the protocol's framer locks on.
func buildChannel(sys trunking.System, ch ChannelConfig, outRateHz float64, bus *events.Bus, log *slog.Logger, now func() time.Time) (*engineChannel, error) {
	freqHz := ch.FrequencyHz
	switch sys.Protocol {
	case trunking.ProtocolDMR:
		if err := requireControlChannel(sys, freqHz, "dmr / Tier III"); err != nil {
			return nil, err
		}
		cc := tier3.New(tier3.Options{
			Bus:         bus,
			Log:         log.With("system", sys.Name, "freq_hz", freqHz, "tier", 3),
			SystemName:  sys.Name,
			FrequencyHz: freqHz,
			// The LCN→downlink resolver comes from the system's
			// dmr_band_plan. Without it every T3 voice grant drops with
			// decode.error stage=no-bandplan; the daemon already warns
			// at load time. See internal/radio/dmr/tier3.ResolverFromPlan.
			Resolver:         tier3.ResolverFromPlan(sys.DMRBandPlan),
			Now:              now,
			InterleavedVoice: sys.DMRInterleavedVoice,
		})
		rx := dmrrx.New(dmrrx.Options{
			SampleRateHz: outRateHz,
			DibitSink:    dmr.DibitSink(func(d []uint8, b int) { cc.Process(d, b) }),
			DeviationHz:  dmrDeviationHz,
			ClockGain:    dmrClockGainTier3,
			// Channel-select low-pass ahead of the FM discriminator: the tap's
			// 48 kHz stream passes two DMR channels either side, and an FM
			// discriminator cannot separate co-passband carriers of comparable
			// power — the 15/16 Sep IPSC "deaf tap" (a −20.1 kHz emitter at the
			// tap's own level through every idle gap). See dmrrx.ChannelCutoffHz.
			EnableChannelFilter: true,
		})
		// Decode-drought watchdog, mirroring the ccdecoder dmrPipeline: the
		// CC's burst buffer keys on absolute dibit indices, so the receiver
		// reset must drop it in step (ResyncReset) or every post-reset sync
		// match lands below the stale bufStart and is discarded for ever.
		rcv := &droughtGuardReceiver{
			rx: rx, activity: cc.LastActivityNano,
			reacquire: func() { rx.Reset(); cc.ResyncReset() },
			log:       log, system: sys.Name, label: "dmr-tier3",
			rateHz: outRateHz, window: dmrTier3ResyncWindow,
		}
		return &engineChannel{freqHz: freqHz, sysName: sys.Name, protoTag: "dmr-tier3", processor: cc, receiver: rcv, dmrTier3: cc,
			decoded: func() uint64 { return cc.DecodedFrames() }}, nil

	case trunking.ProtocolDMRTier2:
		cc := tier2.New(tier2.Options{
			Bus:              bus,
			Log:              log.With("system", sys.Name, "freq_hz", freqHz, "tier", 2),
			SystemName:       sys.Name,
			FrequencyHz:      freqHz,
			Now:              now,
			ColorCodeFilter:  sys.DMRColorCode,
			InterleavedVoice: sys.DMRInterleavedVoice,
		})
		rx := dmrrx.New(dmrrx.Options{
			SampleRateHz: outRateHz,
			DibitSink:    dmr.DibitSink(func(d []uint8, b int) { cc.Process(d, b) }),
			DeviationHz:  dmrDeviationHz,
			ClockGain:    dmrClockGainTier2,
			// Channel-select low-pass ahead of the FM discriminator: the tap's
			// 48 kHz stream passes two DMR channels either side, and an FM
			// discriminator cannot separate co-passband carriers of comparable
			// power — the 15/16 Sep IPSC "deaf tap" (a −20.1 kHz emitter at the
			// tap's own level through every idle gap). See dmrrx.ChannelCutoffHz.
			EnableChannelFilter: true,
		})
		return &engineChannel{freqHz: freqHz, sysName: sys.Name, protoTag: "dmr-tier2", processor: cc, receiver: rx, tier2Cnt: cc,
			decoded: func() uint64 { return cc.Counters().FECPass }}, nil

	case trunking.ProtocolP25:
		if err := requireControlChannel(sys, freqHz, "p25 / Phase 1"); err != nil {
			return nil, err
		}
		// Per-site demod override (issue #935): a single P25 system can
		// span a genuinely CQPSK/LSM site and a C4FM site (simulcast
		// alone does not imply CQPSK — most simulcast systems are C4FM),
		// so an empty per-channel value inherits the system default while
		// a non-empty one overrides it for this tap only. The mode must be
		// chosen here, before the CC locks — it is what lets it lock — so
		// it is keyed per control-channel frequency, not by the RFSS/Site
		// the CC only reveals once decoded.
		demodStr := sys.P25Phase1DemodMode
		if ch.P25Phase1DemodMode != "" {
			demodStr = ch.P25Phase1DemodMode
		}
		demodMode, ok := p25phase1rx.ParseDemodMode(demodStr)
		if !ok {
			log.Warn("widebandt2: unrecognised p25_phase1_demod_mode; falling back to c4fm",
				"system", sys.Name, "freq_hz", freqHz, "value", demodStr)
		}
		// C4FM has only two physical rotations (identity, polarity
		// flip); the CQPSK / LSM path has the full four-fold QPSK
		// ambiguity. Mirrors the ccdecoder pipeline.
		rotations := p25phase1.RotationsAll
		if demodMode == p25phase1rx.DemodC4FM {
			rotations = p25phase1.RotationsC4FM
		}
		var bandPlan *p25phase1.BandPlan
		if len(sys.P25BandPlan) > 0 {
			bandPlan = &p25phase1.BandPlan{}
			for _, e := range sys.P25BandPlan {
				bandPlan.Apply(p25phase1.IdentifierUpdateFromSeed(e))
			}
		}
		// A Phase 1 CC can issue Phase 2 TDMA voice grants (hybrid
		// systems such as Victorian MMR — issue #882). Forward the same
		// Phase 2 traffic-channel receiver knobs the ccdecoder pipeline
		// does so those grants build the receiver the system asks for.
		p2SoftDecision, p2Equalizer, p2DCBlock := parseP25Phase2ReceiverModes(sys, log)
		// rx is forward-declared so the control channel's CarrierOffsetHz
		// provider can close over it, as the ccdecoder pipeline does; the
		// control channel calls it from inside rx.Process (the lock line,
		// site updates), after rx is assigned below (issues #815, #1438).
		var rx *p25phase1rx.Receiver
		cc := p25phase1.New(p25phase1.Options{
			Bus:         bus,
			Log:         log.With("system", sys.Name, "freq_hz", freqHz, "phase", 1),
			SystemName:  sys.Name,
			FrequencyHz: freqHz,
			BandPlan:    bandPlan,
			Rotations:   rotations,
			// The tap is centred on the configured frequency and nothing
			// corrects it ahead of the receiver, so what the receiver tracks is
			// the whole offset from it: the C4FM AFC's, or the CQPSK
			// carrier loop's (each reads 0 in the other mode).
			CarrierOffsetHz: func() float64 { return rx.AFCOffsetHz() + rx.CQPSKCarrierOffsetHz() },
			// Stamp the resolved demod mode onto every voice grant this CC
			// publishes so the composer decodes the traffic channel on the
			// same path — an LSM site's grants must run the LSM voice chain
			// too, or they lock the CC yet never decode an LDU (issue #935 /
			// #356 follow-up). The wideband path previously left this unset,
			// so grants always defaulted to c4fm regardless of the CC's mode.
			P25Phase1DemodMode:    demodStr,
			QuietNonControlDUID:   sys.P25QuietNonControlDUID,
			P25Phase2SoftDecision: p2SoftDecision,
			P25Phase2Equalizer:    p2Equalizer,
			P25Phase2DCBlock:      p2DCBlock,
		})
		p1SoftDecision, p1SoftOK := p25phase1rx.ParseSoftDecision(sys.P25Phase1SoftDecision)
		if !p1SoftOK {
			log.Warn("widebandt2: unrecognised p25_phase1_soft_decision; falling back to off",
				"system", sys.Name, "value", sys.P25Phase1SoftDecision)
		}
		p1ChannelFilter, p1FilterOK := p25phase1rx.ParseChannelFilter(sys.P25Phase1ChannelFilter)
		if !p1FilterOK {
			log.Warn("widebandt2: unrecognised p25_phase1_channel_filter; keeping the filter on",
				"system", sys.Name, "value", sys.P25Phase1ChannelFilter)
		}
		p1RxOpts := p25phase1rx.Options{
			SampleRateHz: outRateHz,
			DeviationHz:  p25Phase1DeviationHz,
			DemodMode:    demodMode,
			// Channel-select ahead of the discriminator, as the ccdecoder
			// pipeline does: the DDC tap passes two neighbour channels
			// either side. p25_phase1_channel_filter: off switches it off.
			EnableChannelFilter: p1ChannelFilter,
			DibitSink: p25phase1.DibitSink(func(d []uint8, b int) {
				cc.Process(d, b)
			}),
		}
		if p1SoftDecision && demodMode == p25phase1rx.DemodC4FM {
			// Soft TSBK path, mirroring the ccdecoder pipeline (C4FM only).
			p1RxOpts.BitLLRSink = cc.StashSoft
		}
		rx = p25phase1rx.New(p1RxOpts)
		// Decode-drought watchdog, mirroring the ccdecoder p25Phase1Pipeline.
		// The CC's Process handles the non-contiguous dibit index a receiver
		// reset produces (its buffer resync path), so rx.Reset alone suffices.
		rcv := &droughtGuardReceiver{
			rx: rx, activity: cc.LastActivityNano,
			reacquire: func() { rx.Reset() },
			log:       log, system: sys.Name, label: "p25-phase1",
			rateHz: outRateHz, window: p25Phase1ResyncWindow,
		}
		tsbkCounts := func() (int64, int64) {
			st := cc.Stats()
			return st.TSBKDecoded, st.TSBKTrellisFailed + st.TSBKCRCFailed
		}
		// The carrier and symbol-rate readings for ChannelHealth (issue
		// #1438). A decoded TSBK is the evidence that the timing loop is on
		// the carrier.
		evidence := dsync.NewFrameEvidence(outRateHz)
		clock := newChannelClock(outRateHz, rx.SamplesPerSymbol(), rx.SymbolClock, nil,
			func(pos float64) bool { return evidence.OnCarrier(cc.Stats().TSBKDecoded, pos) })
		return &engineChannel{freqHz: freqHz, sysName: sys.Name, protoTag: "p25-phase1", processor: cc, receiver: rcv,
			decoded:    func() uint64 { return uint64(cc.Stats().TSBKDecoded) },
			tsbkCounts: tsbkCounts, frameCounts: tsbkCounts,
			carrier: func() float64 { return rx.AFCOffsetHz() + rx.CQPSKCarrierOffsetHz() },
			clock:   clock}, nil

	case trunking.ProtocolP25Phase2:
		if err := requireControlChannel(sys, freqHz, "p25-phase2 / Phase 2"); err != nil {
			return nil, err
		}
		cc := p25phase2.New(p25phase2.Options{
			Bus:         bus,
			Log:         log.With("system", sys.Name, "freq_hz", freqHz, "phase", 2),
			SystemName:  sys.Name,
			FrequencyHz: freqHz,
		})
		applyP25Phase2Modes(cc, sys, log)
		clockMode, ok := p25phase2rx.ParseClockMode(sys.P25Phase2ClockMode)
		if !ok {
			log.Warn("widebandt2: unrecognised p25_phase2_clock_mode; falling back to gardner",
				"system", sys.Name, "value", sys.P25Phase2ClockMode)
		}
		// Soft path: the same hard dibits plus their reliabilities, which
		// the signalling decode uses to retry a burst it cannot correct
		// with its least reliable symbols erased (issue #1364).
		var rel []float32
		rx := p25phase2rx.New(p25phase2rx.Options{
			SampleRateHz: outRateHz,
			SoftDecision: true,
			SoftSink: p25phase2.SoftDibitSink(func(d []uint8, soft []complex64, b int) {
				rel = p25phase2.SoftReliability(soft, rel)
				cc.ProcessAirSoft(d, rel, b)
			}),
			ClockMode:   clockMode,
			GardnerGain: p25Phase2GardnerGain,
		})
		// Seed the symbol timing feed-forward at every start, as the
		// ccdecoder p25Phase2Pipeline does (issue #1364): the engine starts on
		// a carrier that is already up, at an arbitrary sub-symbol phase.
		rx.ArmTimingAcquisition()
		// Decode-drought watchdog, mirroring the ccdecoder p25Phase2Pipeline:
		// the air framer re-hunts on the receiver's restarted dibit count.
		rcv := &droughtGuardReceiver{
			rx: rx, activity: cc.LastActivityNano,
			reacquire: func() { rx.Reset(); rx.ArmTimingAcquisition() },
			log:       log, system: sys.Name, label: "p25-phase2",
			rateHz: outRateHz, window: p25Phase2ResyncWindow,
		}
		clock := newChannelClock(outRateHz, rx.SamplesPerSymbol(), rx.SymbolClock,
			func() int { return rx.TimingSeeds() + cc.AirGridChanges() },
			func(float64) bool { return cc.OnAirGrid() })
		return &engineChannel{freqHz: freqHz, sysName: sys.Name, protoTag: "p25-phase2", processor: cc, receiver: rcv,
			decoded: func() uint64 { return cc.DecodedFrames() },
			carrier: rx.CarrierOffsetHz, clock: clock}, nil

	case trunking.ProtocolNXDN:
		if err := requireControlChannel(sys, freqHz, "nxdn"); err != nil {
			return nil, err
		}
		clog := log.With("system", sys.Name, "freq_hz", freqHz, "proto", "nxdn")
		cc := nxdn.NewControlChannel(bus, clog, freqHz, nxdn.Rate9600)
		viterbiMode, ok := nxdn.ParseViterbiMode(sys.NXDNViterbiMode)
		if !ok {
			clog.Warn("widebandt2: unrecognised nxdn_viterbi_mode; falling back to spec",
				"value", sys.NXDNViterbiMode)
		}
		cc.SetViterbiMode(viterbiMode)
		cc.SetSystemName(sys.Name)
		cc.SetBandPlan(nxdn.ResolverFromPlan(sys.NXDNBandPlan))
		deviationHz := 1800.0
		if sys.NXDNDeviationHz > 0 {
			deviationHz = sys.NXDNDeviationHz
		}
		softDecision, softOK := nxdnrx.ParseSoftDecision(sys.NXDNSoftDecision)
		if !softOK {
			clog.Warn("widebandt2: unrecognised nxdn_soft_decision; falling back to off",
				"value", sys.NXDNSoftDecision)
		}
		enableAFC, afcOK := nxdnrx.ParseAFC(sys.NXDNAFC)
		if !afcOK {
			clog.Warn("widebandt2: unrecognised nxdn_afc; falling back to off",
				"value", sys.NXDNAFC)
		}
		nxdnRxOpts := nxdnrx.Options{
			SampleRateHz: outRateHz,
			DeviationHz:  deviationHz,
			EnableAFC:    enableAFC,
			// As the ccdecoder pipeline: the real control channel is
			// scrambled, so the pre-discriminator carrier tracker applies
			// (#1261).
			EnableCarrierTracking: true,
		}
		if softDecision {
			nxdnRxOpts.SoftDecision = true
			nxdnRxOpts.SoftDibitSink = func(d []uint8, soft []float32, b int) {
				cc.ProcessSoft(d, soft, b)
			}
		} else {
			nxdnRxOpts.DibitSink = func(d []uint8, b int) { cc.Process(d, b) }
		}
		rx := nxdnrx.New(nxdnRxOpts)
		// Decode-drought watchdog, mirroring the ccdecoder nxdnPipeline: the
		// CC's sync/partial-frame state is dropped alongside the receiver
		// reset so a stale mid-frame countdown can't splice across the
		// dibit-index restart.
		rcv := &droughtGuardReceiver{
			rx: rx, activity: cc.LastActivityNano,
			reacquire: func() { rx.Reset(); cc.ResyncReset() },
			log:       log, system: sys.Name, label: "nxdn",
			rateHz: outRateHz, window: nxdnResyncWindow,
		}
		return &engineChannel{freqHz: freqHz, sysName: sys.Name, protoTag: "nxdn", processor: cc, receiver: rcv,
			decoded: cc.DecodedFrames}, nil

	case trunking.ProtocolTETRA:
		return buildTETRAChannel(sys, ch, outRateHz, bus, log, now)

	default:
		return nil, fmt.Errorf(
			"widebandt2: system %q has protocol %q; wideband supports dmr-tier2, dmr, p25, p25-phase2, nxdn, and tetra",
			sys.Name, sys.Protocol.String())
	}
}

// requireControlChannel rejects a wideband channel that doesn't sit on
// one of the system's declared control_channels. Used by every trunked
// protocol case in buildChannel — the protocol's state machine only
// makes sense on a CC frequency, and the config validator already
// enforces the same rule at load time.
func requireControlChannel(sys trunking.System, freqHz uint32, label string) error {
	for _, cc := range sys.ControlChannels {
		if cc == freqHz {
			return nil
		}
	}
	return fmt.Errorf("widebandt2: channel freq=%d on system %q (protocol %s) "+
		"must match one of the system's control_channels %v",
		freqHz, sys.Name, label, sys.ControlChannels)
}

// parseP25Phase2ReceiverModes parses the per-system Phase 2
// traffic-channel receiver knobs the p25phase1.Options block carries,
// mirroring ccdecoder's newP25Phase1Pipeline. A Phase 1 CC on a hybrid
// system stamps them onto its Phase 2 TDMA voice grants (issue #882).
// Unrecognised values warn then fall back to off, as the ccdecoder path
// does.
func parseP25Phase2ReceiverModes(sys trunking.System, log *slog.Logger) (softDecision, equalizer, dcBlock bool) {
	p2SoftDecision, ok := p25phase2rx.ParseSoftDecision(sys.P25Phase2SoftDecision)
	if !ok {
		log.Warn("widebandt2: unrecognised p25_phase2_soft_decision; falling back to off",
			"system", sys.Name, "value", sys.P25Phase2SoftDecision)
	}
	p2Equalizer, eqOK := p25phase2rx.ParseEqualizer(sys.P25Phase2Equalizer)
	if !eqOK {
		log.Warn("widebandt2: unrecognised p25_phase2_equalizer; falling back to off",
			"system", sys.Name, "value", sys.P25Phase2Equalizer)
	}
	p2DCBlock, dcOK := p25phase2rx.ParseDCBlock(sys.P25Phase2DCBlock)
	if !dcOK {
		log.Warn("widebandt2: unrecognised p25_phase2_dc_block; falling back to off",
			"system", sys.Name, "value", sys.P25Phase2DCBlock)
	}
	return p2SoftDecision, p2Equalizer, p2DCBlock
}

// applyP25Phase2Modes mirrors newP25Phase2Pipeline's per-system receiver
// knob wiring so a wideband Phase 2 CC tap stamps its grants identically
// to the dedicated ccdecoder path. The air format fixes the channel
// coding, so the p25_phase2_{trellis,rs,interleave,scrambler}_mode keys
// are not read (the daemon warns that they are ignored).
func applyP25Phase2Modes(cc *p25phase2.ControlChannel, sys trunking.System, log *slog.Logger) {
	// No descramble seed is installed here: the seed is (WACN, System ID,
	// Color Code = NAC), the configuration carries none of them, and a seed
	// built from the system's Site (8 bits, not the 12-bit Color Code) only
	// ever named a sequence no site sends. The control channel installs the
	// real seed from the clear LCCH's Network Status Broadcast, and until
	// then its grants carry no seed rather than a wrong one (issue #1364).
	softDecision, softOK := p25phase2rx.ParseSoftDecision(sys.P25Phase2SoftDecision)
	if !softOK {
		log.Warn("widebandt2: unrecognised p25_phase2_soft_decision; falling back to off",
			"system", sys.Name, "value", sys.P25Phase2SoftDecision)
	}
	cc.SetSoftDecision(softDecision)
	equalizer, eqOK := p25phase2rx.ParseEqualizer(sys.P25Phase2Equalizer)
	if !eqOK {
		log.Warn("widebandt2: unrecognised p25_phase2_equalizer; falling back to off",
			"system", sys.Name, "value", sys.P25Phase2Equalizer)
	}
	dcBlock, dcOK := p25phase2rx.ParseDCBlock(sys.P25Phase2DCBlock)
	if !dcOK {
		log.Warn("widebandt2: unrecognised p25_phase2_dc_block; falling back to off",
			"system", sys.Name, "value", sys.P25Phase2DCBlock)
	}
	cc.SetDCBlock(dcBlock)
	cc.SetEqualizer(equalizer)
}

// Channels returns the per-channel frequencies the engine is
// monitoring. Used by callers (the daemon, tests) for logging and
// status snapshots.
func (e *Engine) Channels() []uint32 {
	e.chanMu.RLock()
	defer e.chanMu.RUnlock()
	out := make([]uint32, 0, len(e.channels))
	for _, c := range e.channels {
		out = append(out, c.freqHz)
	}
	return out
}

// ChannelProtocolTags returns a frequency → protocol-tag map for the
// channels this engine drives ("dmr-tier2", "dmr-tier3", "p25-phase1",
// or "p25-phase2"). Used by the daemon's startup log and by tests to
// verify the dispatcher picked the right state machine per channel.
func (e *Engine) ChannelProtocolTags() map[uint32]string {
	e.chanMu.RLock()
	defer e.chanMu.RUnlock()
	out := make(map[uint32]string, len(e.channels))
	for _, c := range e.channels {
		out[c.freqHz] = c.protoTag
	}
	return out
}

// Strategy reports which tuner strategy the engine resolved at
// construction ("ddc" or "polyphase"). Used for diagnostics /
// startup logging.
func (e *Engine) Strategy() string { return e.strategyTag }

// DMRTier3ControlChannel returns the Tier III control channel monitoring
// the given frequency, or nil if no such "dmr-tier3" channel exists. The
// daemon uses it to bind a dmrlcn.Learner's resolver hot-swap to the
// running control channel.
func (e *Engine) DMRTier3ControlChannel(freqHz uint32) *tier3.ControlChannel {
	e.chanMu.RLock()
	defer e.chanMu.RUnlock()
	for _, c := range e.channels {
		if c.freqHz == freqHz && c.dmrTier3 != nil {
			return c.dmrTier3
		}
	}
	return nil
}

// Run programs the dongle's centre frequency, opens its IQ stream,
// and pumps chunks through the tuner bank until ctx cancels. Within a
// chunk the per-tap fine-tune chains may run concurrently across worker
// goroutines (see ChannelizerBank.EnableWorkers), but bank.Process
// barriers before returning, so successive chunks — and the post-Process
// diagnostics below — never overlap a running tap and each receiver still
// sees its chunks in order.
// ErrIQStreamClosed is returned by Run when the SDR's IQ channel closed
// unexpectedly — the USB reaper died (a physical disconnect, or the macOS
// stall watchdog aborting a silently-frozen Airspy endpoint; see
// internal/sdr/rtlsdr/usb.ErrStreamStalled) — rather than the engine being
// asked to stop via ctx cancellation. The daemon's runWidebandWithRetry
// supervisor treats it as a signal to reacquire the dongle and restart,
// mirroring the control-channel decoder's retry loop (issue #345). A clean
// ctx-cancel shutdown still returns nil.
var ErrIQStreamClosed = errors.New("widebandt2: IQ stream closed unexpectedly")

// ErrIQStreamStalled is the cause Run gives when the IQ stream stayed open
// and delivered nothing for the stall timeout. It is always wrapped with
// ErrIQStreamClosed: for the engine a stream that will never deliver is as
// dead as one that closed, and only as the latter does the daemon's
// supervisor reopen the SDR.
//
// A stream is expected to end when its device goes away. Issue #1613 was one
// that did not: the SDR's handle was closed under the engine, the driver left
// the stream's channel open, and the engine waited on it for hours with the
// daemon up and nothing in the log. That driver is fixed; this is for the
// next thing that hangs a stream.
var ErrIQStreamStalled = errors.New("the stream stayed open and delivered no IQ")

// DefaultStreamStallTimeout is Options.StreamStallTimeout when unset. Every
// SDR delivers IQ many times a second, a borrowed one included (the pump
// drains a suspended engine's stream), so this long without a chunk is not a
// pause. It is set past the 30 s after which the network drivers (rtl_tcp,
// SoapyRemote, ka9q-radio) end a quiet stream themselves and the ESP-SDR
// driver restarts one, so that it never acts before a driver's own handling
// has had its turn; it is still short beside the hours the alternative took.
const DefaultStreamStallTimeout = 45 * time.Second

// stallChecks is the number of checks the stall timeout is divided into: the
// stream is given up after this many in a row found no new chunk.
const stallChecks = 4

// StreamStallTimeout reports how long Run waits on a silent stream before it
// returns ErrIQStreamStalled; zero when the check is off.
func (e *Engine) StreamStallTimeout() time.Duration {
	if e.streamStall <= 0 {
		return 0
	}
	return e.streamStall
}

// streamDeadCauser is the optional extension a driver (airspy, rtlsdr-purego,
// or the iqtap broker that wraps them) implements to report the concrete USB
// error that killed its last bulk-IN stream.
type streamDeadCauser interface{ StreamDeadCause() error }

// streamClosedErr returns ErrIQStreamClosed, wrapping the device's concrete
// stream-death cause when it exposes one, so the daemon's "IQ stream died" log
// names e.g. "usb: bulk-IN stream stalled ..." instead of a bare message. The
// result still satisfies errors.Is(err, ErrIQStreamClosed), so the retry loop's
// classification is unchanged.
func streamClosedErr(dev sdr.Device) error {
	if c, ok := dev.(streamDeadCauser); ok {
		if cause := c.StreamDeadCause(); cause != nil {
			return fmt.Errorf("%w: %w", ErrIQStreamClosed, cause)
		}
	}
	return ErrIQStreamClosed
}

func (e *Engine) Run(ctx context.Context) error {
	if err := e.device.SetCenterFreq(e.centerHz); err != nil {
		return fmt.Errorf("widebandt2: SetCenterFreq %d Hz: %w", e.centerHz, err)
	}
	e.log.Info("widebandt2: starting",
		"center_freq_hz", e.centerHz,
		"sample_rate_hz", e.sampleRate,
		"channels", len(e.channels),
		"strategy", e.strategyTag,
	)
	// The stream gets a context of its own, ended when Run returns: a stream
	// Run gives up on (see the stall check below) has not closed by itself,
	// and must not be left running behind the SDR's next stream.
	streamCtx, endStream := context.WithCancel(ctx)
	defer endStream()
	stream, err := e.device.StreamIQ(streamCtx)
	if err != nil {
		return fmt.Errorf("widebandt2: StreamIQ: %w", err)
	}
	// Stall check: count the chunks, and look at the count a few times per
	// timeout. No clock is read per chunk.
	var (
		stallTick  <-chan time.Time
		chunks     uint64
		seenChunks uint64
		quiet      int
	)
	if e.streamStall > 0 {
		t := time.NewTicker(e.streamStall / stallChecks)
		defer t.Stop()
		stallTick = t.C
	}
	// Drop this dongle's whole-capture series on teardown so stale values
	// don't linger in Prometheus after the engine stops (issue #749).
	if e.metrics != nil {
		defer e.metrics.ClearWidebandInput(e.serial)
	}
	// Stop the bank's tap worker pool (if any) on teardown so its goroutines
	// don't outlive the engine when an SDR is retuned/recreated.
	if c, ok := e.bank.(interface{ Close() }); ok {
		defer c.Close()
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-stallTick:
			if chunks != seenChunks {
				seenChunks, quiet = chunks, 0
				continue
			}
			if quiet++; quiet < stallChecks {
				continue
			}
			return fmt.Errorf("%w: %w for %s", ErrIQStreamClosed, ErrIQStreamStalled, e.streamStall)
		case chunk, ok := <-stream:
			chunks++
			if !ok {
				// The driver closed the IQ channel. A concurrent
				// ctx-cancel means a clean shutdown; otherwise the
				// stream died under us (USB reaper death or the stall
				// watchdog aborting a frozen endpoint) and the daemon
				// supervisor should reacquire the dongle and restart.
				if ctx.Err() != nil {
					return nil
				}
				return streamClosedErr(e.device)
			}
			if e.suspended.Load() {
				// SDR borrowed by a hunt and retuned: drop the off-frequency
				// chunk (keeping the stream drained) without decoding it.
				e.suspendedChunks.Add(1)
				continue
			}
			e.meterInput(chunk)
			if len(e.channels) == 0 {
				// A channel-less group member: it streams only for the
				// subscribers on its broker (voice taps, spectrum), and
				// for shared taps on its overlap-save bank when any are
				// open.
				if e.sharedTaps.Load() == 0 {
					e.bankIdle = true
					continue
				}
				if e.bankIdle {
					e.bank.Reset()
					e.bankIdle = false
				}
			}
			e.bank.Process(chunk)
			e.stepControlHunts(len(chunk))
			e.maybeLogDiagnostics(e.now())
		}
	}
}

// lowPowerWarnInterval throttles the per-channel "iq power very low"
// WARN so a genuinely dead stream logs once every few seconds instead
// of every window. Matches the ccdecoder cadence (decoder.go).
const lowPowerWarnInterval = 5 * time.Second

// TSBK-health check on a wideband P25 Phase 1 control channel (#1242): over
// each tsbkHealthWindow, a channel that attempted at least
// tsbkHealthMinAttempts TSBKs and failed more than tsbkHealthErrPct of them
// gets a WARN, repeated at most every tsbkHealthWarnInterval while it lasts.
// The thresholds match ccdecoder's zero-IF / impaired-CC check.
const (
	tsbkHealthWindow       = 30 * time.Second
	tsbkHealthMinAttempts  = 100
	tsbkHealthErrPct       = 20
	tsbkHealthWarnInterval = 10 * time.Minute
)

// checkTSBKHealth WARNs when a P25 Phase 1 control channel on this engine
// is locked onto its carrier yet losing a large share of its TSBKs. Before
// #1242 nothing said so: the operator saw ~59 % TSBK errors only as a
// percentage in event_log and had to infer "weak signal" from a dBFS figure
// in power_log. The level is reported for context and never gates the WARN
// (an absolute dBFS threshold is a gain-staging trap); decode evidence is
// the verdict.
func (e *Engine) checkTSBKHealth(ec *engineChannel, now time.Time, dbfs float64, wbOverloaded bool) {
	if ec.tsbkCounts == nil {
		return
	}
	dec, fail := ec.tsbkCounts()
	if ec.tsbkWinAt.IsZero() {
		ec.tsbkWinAt, ec.tsbkWinDec, ec.tsbkWinFail = now, dec, fail
		return
	}
	if now.Sub(ec.tsbkWinAt) < tsbkHealthWindow {
		return
	}
	dDec, dFail := dec-ec.tsbkWinDec, fail-ec.tsbkWinFail
	ec.tsbkWinAt, ec.tsbkWinDec, ec.tsbkWinFail = now, dec, fail
	attempts := dDec + dFail
	if attempts < tsbkHealthMinAttempts || dFail*100 <= int64(tsbkHealthErrPct)*attempts {
		return
	}
	if !ec.tsbkWarnAt.IsZero() && now.Sub(ec.tsbkWarnAt) < tsbkHealthWarnInterval {
		return
	}
	ec.tsbkWarnAt = now
	hint := "check, one at a time while watching tsbk_err_pct: gain in both directions (too little buries the channel in noise, too much overloads the front end), the antenna, and IQ loss (\"dropping live IQ\" or host_drops lines)"
	if wbOverloaded {
		hint = "the wideband front end is clipping in this window — reduce gain or add attenuation first, do NOT raise gain"
	}
	e.log.Warn("widebandt2: P25 control channel is failing a large share of its TSBKs — the signal reaching the decoder is impaired, so grants will be missed and voice will decode badly; "+hint+". A clean control channel fails a few percent or less.",
		"freq_hz", ec.freqHz, "system", ec.sysName,
		"tsbk_err_pct", int(dFail*100/attempts), "tsbk_attempts", attempts,
		"dbfs", math.Round(dbfs*10)/10)
}

// noSyncHintDbFS is the per-channel IQ power (dBFS) at or above which a
// channel is treated as carrying a real signal for the "strong signal but
// no sync" diagnostic. Sits ~10 dB above the low-power floor
// (iqpower.LowPowerThresholdDbFS = -55) so ordinary noise never trips it,
// while a keyed handheld — the issue #836 capture peaked near -16 dBFS —
// clears it comfortably.
const noSyncHintDbFS = -45.0

// strongNoSyncWindowsNeeded is how many consecutive diagnostics windows
// (~1 s each) a channel must show strong power with zero sync AND zero FEC
// before the "strong signal but no sync" hint fires. Requiring a sustained
// run keeps a brief adjacent-carrier splatter or a one-window glitch from
// tripping it; a real mistuned transmission holds for seconds.
const strongNoSyncWindowsNeeded = 3

// tier2DeafHealWindows / tier2DeafHealMarginDb gate the conventional-DMR
// self-heal (see healDeafTier2). The 12 Sep IPSC field log showed the
// 442.3875 MHz wideband tap going deaf for ~3-minute stretches, six times in
// 30 min, at a steady -51 dBFS (its normal decoding level) while the other
// tap on the same channelizer decoded throughout and offline replays of the
// same IQ (DDC, channelizer, live-sized chunks) decode every transmission —
// state accumulated inside the live receiver chain, not RF and not the tuner.
// Three consecutive windows (~15 s) with no sync at a power within 6 dB of
// the level the channel last synced at ⇒ reset the receiver and the Tier II
// stream state, which is exactly what a fresh offline receiver does. An
// unkeyed repeater drops well below that level, so idle silence never trips
// it; a keyed foreign/analog carrier trips it every 15 s, harmlessly.
const (
	tier2DeafHealWindows  = 3
	tier2DeafHealMarginDb = 6.0
)

// tier2DeafRefDecayDb bounds how far ONE synced window can pull the channel's
// decoding-level reference (engineChannel.decodeDbFS) down. A diagnostics
// window is ~1 s and a beacon train ends wherever it ends, so the window that
// straddles the train's tail carries a few syncs at a mean power that is
// mostly the idle gap (17 Sep IPSC log: decode_dbfs −63/−61 on a tap whose
// trains sit at −48.4 dBFS). Taken at face value that made the next three gap
// windows (−65 dBFS, within the 6 dB margin) read as "deaf at its decoding
// level" and reset a healthy receiver every idle gap — six false heals in
// three minutes, each costing the next train its re-acquisition. The
// reference therefore only rises freely; it falls by at most this much per
// synced window, so a genuine level change is tracked within a few windows
// while a single edge window cannot move it into the gap.
const tier2DeafRefDecayDb = 1.0

// tier2DeafHealWarnInterval is the per-channel WARN cadence for the deaf-tap
// heal; heals inside the interval log at DEBUG. Every heal still resets the
// receiver and counts in deaf_heals — only the log level is throttled.
const tier2DeafHealWarnInterval = 10 * time.Minute

// lowPowerDecodeGrace suppresses the "iq power very low" WARN for a channel
// that produced protocol decodes (CSBKs / TSBKs / FEC passes) this recently.
// Absolute dBFS is a gain-staging number, not a health verdict: a Tier III /
// P25 control channel decoding every beacon at -56 dBFS is healthy, and
// warning "carrier likely outside the captured passband" against live decode
// evidence is exactly the absolute-power trap (never gate on dBFS — gate on
// decode/coherence). The grace covers short inter-decode gaps so the WARN
// doesn't flap between beacons.
const lowPowerDecodeGrace = 15 * time.Second

// parkedLogInterval is the cadence of the per-channel DEBUG diagnostics
// ("channel iq power" / "channel decode activity") once a channel's state is
// steady. Both lines used to repeat every iqpower.Window (~1 s) per channel
// forever, which buried a debug log in identical lines (field report: DMR
// IPSC "endless spam"). A steady channel now logs a summary at this cadence;
// any state change (activity class flip, power step) still logs immediately.
const parkedLogInterval = 30 * time.Second

// parkedPowerStepDb is the change in per-channel power (dB) that counts as a
// state change and re-triggers an immediate "channel iq power" DEBUG line
// while parked.
const parkedPowerStepDb = 3.0

// activityClass buckets a window's decode-activity deltas so the parked
// DEBUG summary can log immediately on a state transition (idle → syncing →
// decoding and back) while staying quiet through a steady state.
func activityClass(syncDelta, fecPassDelta, beaconDelta uint64) int {
	switch {
	case fecPassDelta > 0 || beaconDelta > 0:
		return 2 // decoding
	case syncDelta > 0:
		return 1 // sync but no FEC
	default:
		return 0 // idle
	}
}

// maybeLogDiagnostics flushes per-channel signal-power and decode-activity
// diagnostics once per iqpower.Window. It runs inline on the Run pump
// goroutine — the same goroutine that fed the tap sinks this window — so
// it reads the accumulators and Tier II counters without a lock and in
// chunk order. Cost is a wall-clock compare per chunk until the window
// elapses; the DEBUG activity summary is gated by slog.Enabled so it
// allocates nothing when DEBUG is off. The low-power WARN fires regardless
// of log level — that operator feedback is the whole point (a single
// wideband DMR channel that silently decodes nothing, issue: field report
// VE5XAM).
func (e *Engine) maybeLogDiagnostics(now time.Time) {
	if e.lastDiagAt.IsZero() {
		e.lastDiagAt = now
		return
	}
	if now.Sub(e.lastDiagAt) < iqpower.Window {
		return
	}
	e.lastDiagAt = now

	// Drain the wideband input power once per window. When a per-channel WARN
	// fires, a healthy wideband input localises the fault for the operator: the
	// front end is fine, so the dead channel is outside the captured passband
	// (CenterFreqHz ± SampleRateHz/2) or tuned to the wrong frequency — not an
	// antenna/gain/cable problem.
	wbDbFS, wbSamples := e.widebandPwr.MeanDbFSAndReset()
	wbHealthy := wbSamples > 0 && wbDbFS >= iqpower.LowPowerThresholdDbFS

	// Whole-capture clip ratio over the same window (issue #749). A non-zero
	// value means a strong site is pinning the shared ADC rail — front-end
	// overload, which raises the noise floor and buries the weaker taps. This
	// is the "only one site decodes" failure mode the per-tap power gauge
	// can't surface on its own.
	var wbClip float64
	if e.wbClipSamples > 0 {
		wbClip = float64(e.wbClipped) / float64(e.wbClipSamples)
	}
	wbOverloaded := wbClip > inputClipWarnRatio
	e.wbClipped, e.wbClipSamples = 0, 0
	if e.metrics != nil && wbSamples > 0 {
		e.metrics.RecordWidebandInputPowerDbFS(e.serial, wbDbFS)
		e.metrics.RecordWidebandInputClipRatio(e.serial, wbClip)
	}
	if wbOverloaded && now.Sub(e.wbClipLogAt) >= lowPowerWarnInterval {
		// The fix is less RF, not more: reduce gain or add attenuation.
		e.log.Warn("widebandt2: wideband front end overloaded — IQ pinned to the ADC rail; a strong site is clipping the shared ADC and burying weaker taps. Reduce gain or add attenuation (do NOT raise gain). issue #749",
			"serial", e.serial, "clip_ratio", wbClip, "wideband_input_dbfs", wbDbFS)
		e.wbClipLogAt = now
	}

	debug := e.log.Enabled(context.Background(), slog.LevelDebug)
	for i, ec := range e.channels {
		if ec.pwr.Samples() == 0 {
			continue
		}
		dbfs, _ := ec.pwr.MeanDbFSAndReset()
		prevDecodeAt := ec.lastDecodeAt
		if e.metrics != nil {
			e.metrics.RecordIQPowerDbFS(ec.powerLabel(), dbfs)
		}

		// Decode-activity-gated power event. When the channel decoded at
		// least one frame this window, publish a per-window signal-level
		// snapshot for the optional power log. Gating on the decode delta
		// keeps idle / off-band channels out of the log entirely; the
		// LowPower flag lets the subscriber default to "decoding but weak"
		// windows only. Publish is non-blocking (bus drops to slow subs),
		// so this never stalls the pump goroutine.
		if ec.decoded != nil {
			total := ec.decoded()
			if delta := total - ec.lastDecoded; delta > 0 {
				ec.lastDecoded = total
				ec.lastDecodeAt = now
				e.bus.Publish(events.Event{
					Kind:      events.KindChannelPower,
					Timestamp: now,
					Payload: events.ChannelPower{
						System:    ec.sysName,
						Protocol:  ec.protoTag,
						FreqHz:    ec.freqHz,
						PowerDbFS: dbfs,
						Decoded:   delta,
						LowPower:  dbfs < iqpower.LowPowerThresholdDbFS,
						At:        now,
					},
				})
			}
		}
		e.updateHealth(i, ec, now, dbfs, prevDecodeAt)
		e.checkTSBKHealth(ec, now, dbfs, wbOverloaded)

		// A channel with recent protocol decodes is healthy whatever its
		// absolute dBFS says — never warn "outside the passband / mistuned"
		// against live decode evidence (the Tier III CC field report: WARN
		// every 5 s at -56 dBFS while decoding every C_ALOHA). Absolute
		// power is a gain-staging number; decode output is the verdict.
		decodingRecently := !ec.lastDecodeAt.IsZero() &&
			now.Sub(ec.lastDecodeAt) <= lowPowerDecodeGrace

		if dbfs < iqpower.LowPowerThresholdDbFS && !decodingRecently {
			// Conventional-DMR carriers (tier2Cnt != nil) legitimately drop to
			// no carrier between transmissions — an idle repeater is normal,
			// not a mistune. Treating each idle window like a failed always-on
			// control channel produced the field-reported log flood (a parked
			// or unused listed frequency warning every lowPowerWarnInterval
			// forever). So for a conventional channel: stay silent once it has
			// ever decoded (FEC-valid header or CRC-valid beacon), and warn at
			// most ONCE for a channel that has never decoded (a genuinely dead
			// or wrong carrier still surfaces, but only once). Control-channel
			// protocols keep the repeating WARN — persistent low power there is
			// an ongoing fault worth repeating.
			// An analog conventional channel is silent between transmissions
			// by design and decodes nothing, so a low-power window says
			// nothing about the tap (issue #1288).
			suppressLowPower := ec.conventional
			if ec.tier2Cnt != nil {
				cc := ec.tier2Cnt.Counters()
				everDecoded := cc.FECPass > 0 || cc.Beacons > 0
				if everDecoded || ec.lowPowerWarned {
					suppressLowPower = true
				}
			}
			if !suppressLowPower && now.Sub(ec.pwLowLogAt) >= lowPowerWarnInterval {
				hint := "check antenna, gain, USB cable"
				switch {
				case wbOverloaded:
					// All taps share this front end, so don't blame the cable:
					// a stronger site is clipping the shared ADC and burying
					// this one (issue #749). Reduce gain, don't raise it.
					hint = "wideband front end is overloaded (clipping) — a stronger co-channel is burying this site; reduce gain or add attenuation, do NOT raise gain"
				case !ec.lastDecodeAt.IsZero():
					// This tap has decoded the carrier, so it is on frequency
					// and inside the passband by construction; decodes merely
					// stopped for longer than the grace. Blaming the tuning
					// here sent an operator with a weak indoor antenna after
					// the wrong fault (#1321).
					hint = "this carrier has decoded on this tap, so it is tuned correctly, but it is now too weak to hold; improve the antenna or its position, or raise this site's level (on a shared front end 'gain: auto' lets a weaker site clear the ADC floor)"
				case wbHealthy:
					// The shared capture is healthy and other taps may be
					// decoding, yet this one sits at the floor. Most often the
					// carrier is off-passband / mistuned; but on a multi-tap
					// device a single fixed gain can also under-amplify a weaker
					// co-tenant site below the ADC floor — try 'gain: auto' so
					// the front end runs hot enough for it to clear (issue #749).
					hint = "wideband input is healthy — this carrier is likely outside the captured passband or tuned to the wrong frequency; if other taps on this dongle decode, try 'gain: auto' (AGC) so a weaker co-tenant site can clear the shared ADC floor"
				}
				args := []any{"freq_hz", ec.freqHz, "system", ec.sysName, "proto", ec.protoTag,
					"dbfs", dbfs, "wideband_input_dbfs", wbDbFS}
				if !ec.lastDecodeAt.IsZero() {
					args = append(args, "last_decode_ago", now.Sub(ec.lastDecodeAt).Round(time.Second))
				}
				e.log.Warn("widebandt2: channel iq power very low — "+hint, args...)
				ec.pwLowLogAt = now
				ec.lowPowerWarned = true
			}
		} else if debug {
			// Parked power line: a steady channel logs a summary every
			// parkedLogInterval instead of every window; a real power step
			// (≥ parkedPowerStepDb) logs immediately. Kills the per-second
			// identical-line flood while keeping transitions visible.
			if ec.pwDebugLogAt.IsZero() ||
				math.Abs(dbfs-ec.lastLoggedDbFS) >= parkedPowerStepDb ||
				now.Sub(ec.pwDebugLogAt) >= parkedLogInterval {
				e.log.Debug("widebandt2: channel iq power",
					"freq_hz", ec.freqHz, "system", ec.sysName, "proto", ec.protoTag, "dbfs", dbfs)
				ec.pwDebugLogAt = now
				ec.lastLoggedDbFS = dbfs
			}
		}

		// Per-window decode-activity deltas (Tier II conventional / Tier I).
		// Lets an operator tell no-signal / signal-but-no-sync /
		// sync-but-FEC-fail / decoding apart at a glance, and drives the
		// "strong signal but no sync" tuner-offset hint below. The deltas are
		// computed whenever the typed counters exist (not just under DEBUG) so
		// the hint works at the default log level.
		if ec.tier2Cnt != nil {
			c := ec.tier2Cnt.Counters()
			syncDelta := c.SyncHits - ec.lastCnt.SyncHits
			fecPassDelta := c.FECPass - ec.lastCnt.FECPass
			if debug {
				// Parked activity line: log immediately when the channel's
				// activity CLASS changes (idle ↔ syncing ↔ decoding), else
				// summarise at parkedLogInterval with deltas covering
				// everything since the last emitted line — so a steady
				// channel is one line per interval, not one per second, and
				// no counts are lost while parked.
				cls := activityClass(syncDelta, fecPassDelta, c.Beacons-ec.lastCnt.Beacons)
				if ec.activityLogAt.IsZero() || cls != ec.activityCls ||
					now.Sub(ec.activityLogAt) >= parkedLogInterval {
					e.log.Debug("widebandt2: channel decode activity",
						"freq_hz", ec.freqHz, "system", ec.sysName,
						"dibits", c.Dibits-ec.lastLogCnt.Dibits,
						"sync_hits", c.SyncHits-ec.lastLogCnt.SyncHits,
						"bursts", c.Bursts-ec.lastLogCnt.Bursts,
						"fec_pass", c.FECPass-ec.lastLogCnt.FECPass,
						"fec_fail", c.FECFail-ec.lastLogCnt.FECFail,
						"beacons", c.Beacons-ec.lastLogCnt.Beacons,
						"late_entries", c.LateEntries-ec.lastLogCnt.LateEntries,
						"csbk_crc_fail", c.CSBKCRCFail-ec.lastLogCnt.CSBKCRCFail,
						"rekeys", c.Rekeys-ec.lastLogCnt.Rekeys,
						"ras_blocks", c.RASBlocks-ec.lastLogCnt.RASBlocks,
						"locks_total", c.Locks,
						"deaf_heals", ec.deafHeals)
					ec.activityLogAt = now
					ec.activityCls = cls
					ec.lastLogCnt = c
				}
			}
			// The beacon delta must be taken BEFORE the snapshot moves on —
			// it used to be computed after `ec.lastCnt = c` and so was
			// always 0 (latent: a beacon always comes with a sync hit).
			beaconDelta := c.Beacons - ec.lastCnt.Beacons
			ec.lastCnt = c

			e.healDeafTier2(ec, now, dbfs, syncDelta, fecPassDelta, beaconDelta)

			// Strong-signal-but-no-sync hint (issue #836). A real transmission
			// that never produces a single burst-sync match is the classic
			// signature of an uncorrected tuner frequency error: the narrowband
			// 4-level demod tolerates only a tiny carrier offset (~±75 Hz),
			// while SDR++ still yields FM audio because audio is offset-immune.
			// Fire only after a sustained run so a brief splatter doesn't trip
			// it, and reset the instant any sync appears or the signal drops.
			if dbfs >= noSyncHintDbFS && syncDelta == 0 && fecPassDelta == 0 {
				ec.strongNoSyncWindows++
				if ec.strongNoSyncWindows >= strongNoSyncWindowsNeeded &&
					now.Sub(ec.noSyncLogAt) >= lowPowerWarnInterval {
					if wbOverloaded {
						// The front end is clipping: that alone explains the
						// missing sync (a rail-pinned burst carries no
						// recoverable modulation), and the ppm hint would send
						// the operator chasing the wrong knob. The 14 Sep #836
						// log alternated the two WARNs every few seconds while
						// `gain: auto` drove a nearby handheld into the rail.
						e.log.Warn("widebandt2: strong in-channel signal but no sync — and the wideband front end is OVERLOADED (IQ pinned to the ADC rail), which by itself explains it: a clipped burst cannot be decoded by any receiver. Reduce gain (with gain: auto the tuner AGC drives a strong nearby transmitter straight into the rail — pin a fixed gain, e.g. \"200\", and step down until the overload WARN stops) or add attenuation; do NOT chase sdr.ppm until the clipping is gone. issue #836",
							"freq_hz", ec.freqHz, "system", ec.sysName, "proto", ec.protoTag,
							"dbfs", dbfs, "clip_ratio", wbClip)
					} else {
						e.log.Warn("widebandt2: strong in-channel signal but no sync — the classic symptom of an uncorrected tuner frequency error on a narrowband carrier. Measure and set sdr.ppm for this dongle; even ~100 Hz of offset stops a DMR/P25/NXDN decode while SDR++ still produces FM audio. Also verify the carrier frequency and that this protocol/mode is supported. issue #836",
							"freq_hz", ec.freqHz, "system", ec.sysName, "proto", ec.protoTag,
							"dbfs", dbfs)
					}
					ec.noSyncLogAt = now
				}
			} else {
				ec.strongNoSyncWindows = 0
			}
		}
	}
}

// allConventional reports whether every channel is a Conventional one, which
// needs no trunking system table.
func allConventional(channels []ChannelConfig) bool {
	for _, ch := range channels {
		if !ch.Conventional {
			return false
		}
	}
	return true
}

// powerLabel is the metrics label for this channel's dBFS gauge:
// "<system> @ <freqMHz>" so multiple channels sharing one system name
// don't collide on the system-keyed gauge.
func (ec *engineChannel) powerLabel() string {
	return fmt.Sprintf("%s @ %.4f MHz", ec.sysName, float64(ec.freqHz)/1e6)
}

// pickStrategy resolves the user-facing strategy choice into the internal
// bank kind. "" / "auto" auto-selects by channel count: a small fleet favours
// DDCBank (linear, no bin-alignment constraint); a larger fleet favours the
// shared polyphase channelizer, whose amortised wide-band filter is the only
// thing that stays real-time at high tap counts. A dense 71-DMR plan benches
// ~4x cheaper on the (2x oversampled) channelizer than on a per-tap DDC (one
// shared FFT vs 71 reduced-rate resamplers — BenchmarkDense71* in
// internal/dsp/tuner), so auto keeps high counts on the channelizer; since the
// oversampling a tap on a bin edge decodes like one at a centre, so the plan's
// geometry no longer argues for the DDC. Explicit "ddc"/"polyphase" are
// honoured verbatim.
func pickStrategy(requested string, channelCount int) (kind, tag string) {
	switch requested {
	case "ols":
		return "ols", "ols(overlap-save)"
	case "ddc":
		return "ddc", "ddc"
	case "polyphase":
		return "polyphase", "polyphase"
	case "", "auto":
		if channelCount <= strategyAutoThreshold {
			return "ddc", "auto(ddc)"
		}
		return "polyphase", "auto(polyphase)"
	default:
		return requested, requested
	}
}

// retunableBank is a bank that can move a tap in place: what a control hunt
// needs (DDCBank, and the overlap-save bank). Taps are addressed by AddTap
// order; a hunt's taps are the bank's first, and the overlap-save bank's
// shared taps (added later, possibly removed) come after them, so the
// hunts' indices never move.
type retunableBank interface {
	RetuneTap(index int, offsetHz float64) error
	OffsetInBand(offsetHz float64) bool
}

// perTapRateBank is a bank whose taps each emit their own rate (DDCBank, and
// the overlap-save bank), so a TETRA tap can share it with 48 kHz taps.
type perTapRateBank interface {
	ActualRateFor(outRateHz float64) float64
	AddTapAtRate(offsetHz, outRateHz float64, sink tuner.SinkFunc) (float64, error)
}

// tier2Diag is the receiver-internals view the deaf-tap self-heal logs before
// it resets a Tier II receiver (dmrrx.Receiver satisfies it), so the next field
// log shows the latched state rather than only the fact of the reset.
type tier2Diag interface {
	CoarseCarrierOffsetHz() float64
	AGCLevel() float64
	MMClockMu() float64
	MMClockSPS() float64
}

// coarseRejecter is the receiver hook the deaf-tap heal uses to rule out a
// coarse carrier-offset engage that decode evidence contradicts
// (dmrrx.Receiver.RejectCoarseCarrierOffset).
type coarseRejecter interface {
	RejectCoarseCarrierOffset(hz float64) bool
}

// healDeafTier2 is the conventional-DMR deaf-tap guard (constants above): a
// channel that has synced before, now seeing no sync for tier2DeafHealWindows
// consecutive windows at a power within tier2DeafHealMarginDb of its last
// decoding level, gets its receiver reset together with the Tier II stream
// state (tier2.ResyncReset — the receiver's dibit index restarts at 0, so the
// adapter's absolute-index buffer must go with it). Gated on the channel's OWN
// decoding level, never an absolute dBFS: a -51 dBFS tap is healthy when it
// decodes there and deaf when it stops, and an idle repeater's carrier falls
// well below either. Runs inline on the pump goroutine like the rest of the
// diagnostics, so the reset never races the receiver's Process.
//
// The coarse carrier-offset acquirer (dmrrx coarse_carrier.go) is the one
// receiver stage that can deafen a tap on its own: it freezes on two agreeing
// discriminator-mean windows, and by frequency alone it cannot tell a
// mistuned wanted carrier from a neighbour that dominates the tap whenever
// the wanted one is silent (15 Sep IPSC log: a −20.1 kHz engage on every
// idle gap of the 442.3875 MHz tap, 21 heals in 6 min, on a GPSDO-locked
// X310 that decodes at 0 Hz). Decode evidence settles it: an offset in force
// for a whole window in which the channel synced is the wanted signal's
// (confirmed); an engage the channel never synced under before going deaf is
// rejected at the heal, so that neighbour cannot re-engage the stage again.
func (e *Engine) healDeafTier2(ec *engineChannel, now time.Time, dbfs float64, syncDelta, fecPassDelta, beaconDelta uint64) {
	if ec.tier2Cnt == nil {
		return
	}
	var offHz float64
	diag, hasDiag := ec.receiver.(tier2Diag)
	if hasDiag {
		offHz = diag.CoarseCarrierOffsetHz()
	}
	// The correction was in force for this whole window only if it already
	// read the same at the previous tick (a frozen offset is exactly
	// constant); an engage part-way through a window that also carried the
	// tail of a decoding train must not be confirmed by those syncs.
	held := offHz == ec.acqPrevHz
	ec.acqPrevHz = offHz
	if syncDelta > 0 || fecPassDelta > 0 || beaconDelta > 0 {
		// The reference rises to any synced window's level at once, but a
		// window straddling a train's tail (a few syncs, gap-level mean
		// power) may only lower it by tier2DeafRefDecayDb — see that const.
		if !ec.everSynced || dbfs > ec.decodeDbFS {
			ec.decodeDbFS = dbfs
		} else if ec.decodeDbFS-dbfs > tier2DeafRefDecayDb {
			ec.decodeDbFS -= tier2DeafRefDecayDb
		} else {
			ec.decodeDbFS = dbfs
		}
		ec.everSynced = true
		ec.deafWindows = 0
		if held {
			ec.acqConfirmed = true
			ec.acqConfirmedHz = offHz
		}
		return
	}
	if !ec.everSynced || dbfs < ec.decodeDbFS-tier2DeafHealMarginDb {
		ec.deafWindows = 0
		return
	}
	ec.deafWindows++
	if ec.deafWindows < tier2DeafHealWindows {
		return
	}
	ec.deafWindows = 0
	ec.deafHeals++
	attrs := []any{"freq_hz", ec.freqHz, "system", ec.sysName, "dbfs", dbfs,
		"decode_dbfs", ec.decodeDbFS, "heals", ec.deafHeals}
	if hasDiag {
		attrs = append(attrs, "coarse_offset_hz", offHz,
			"agc_level", diag.AGCLevel(), "mm_mu", diag.MMClockMu(), "mm_sps", diag.MMClockSPS())
	}
	// An engaged coarse offset the channel never synced under is a false
	// engage on whatever dominated the tap while the wanted carrier was
	// silent — rule it out for good, not just for this reset.
	rejected := false
	if offHz != 0 && !(ec.acqConfirmed && ec.acqConfirmedHz == offHz) {
		if rj, ok := ec.receiver.(coarseRejecter); ok {
			rj.RejectCoarseCarrierOffset(offHz)
			rejected = true
		}
	}
	if hasDiag {
		attrs = append(attrs, "coarse_offset_rejected", rejected)
	}
	const msg = "widebandt2: conventional DMR tap deaf at its decoding level — resetting the receiver (field report: 3-minute deaf stretches at a steady -51 dBFS; the receiver internals logged here are the instrument for pinning the latch)"
	if ec.deafWarnAt.IsZero() || now.Sub(ec.deafWarnAt) >= tier2DeafHealWarnInterval {
		e.log.Warn(msg, attrs...)
		ec.deafWarnAt = now
	} else {
		e.log.Debug(msg+" (repeat within the WARN interval; deaf_heals in the activity line counts them)", attrs...)
	}
	if r, ok := ec.receiver.(interface{ Reset() }); ok {
		r.Reset()
	}
	ec.tier2Cnt.ResyncReset()
}
