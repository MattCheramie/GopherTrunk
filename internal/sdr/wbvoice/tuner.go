// Package wbvoice puts P25 / DMR voice grants on the same SDR that's
// hosting a trunked control channel via the wideband channelizer.
//
// A wideband dongle is pinned to a centre frequency that spans the
// system's IQ band (typically 2.4 MS/s ≈ ±1.08 MHz). The control
// channel is already decoded by internal/scanner/widebandt2 from a
// fixed-offset tap on that band. Voice grants land on different
// frequencies — but, on most P25 / DMR systems, the same band the
// CC sits in covers the voice carriers too. A VirtualTuner is the
// glue that lets the trunking voice pool follow a grant by allocating
// a per-call DDC tap on the wideband IQ stream instead of retuning
// a separate role: voice dongle.
//
// Each VirtualTuner implements both trunking.Tuner (SetCenterFreq)
// and the composer's IQSource (StreamIQ + SampleRateHz) — so it
// plugs into the existing voice-pool + composer machinery as if it
// were a physical SDR with a sample rate of 48 kHz. The voice pool's
// engine calls SetCenterFreq once at grant binding; the composer's
// per-call chain then opens StreamIQ and consumes the decimated
// narrow-band stream until the call ends.
//
// When the wideband engine on the same SDR runs the overlap-save bank
// (tuner_strategy: ols), the daemon gives each VirtualTuner a
// SharedTapProvider and the call's stream is a tap on that bank instead of a
// DDC of the tuner's own: the engine has already transformed the block, so
// the call costs one small inverse FFT per 20 ms block.
//
// Out-of-window grants (the requested centre frequency falls outside
// the wideband dongle's IQ band, minus a 5 % guard) return
// ErrOutOfBand from SetCenterFreq. The trunking engine treats that
// as a non-fatal "wrong tuner for this grant" signal and tries the
// next free device — so a daemon configured with one wideband
// dongle plus a backup physical role: voice SDR still follows the
// out-of-window grants on the physical SDR.
package wbvoice

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/tuner"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/iqtap"
)

// NarrowbandRateHz is the per-tap sample rate the virtual tuner emits.
// 48 kHz matches the rate every composer voice chain (DMR, P25 Phase
// 1, P25 Phase 2) targets after decimation — so the composer's
// existing decimator collapses to a no-op when the source IS a
// virtual tuner. See composer.runP25Phase1VoiceChain etc.
const NarrowbandRateHz = 48_000

// GuardFrac mirrors the constant the wideband config validator uses
// (5 % of the IQ band at each edge) so a frequency that's accepted
// here also makes it past load-time validation in nearby code paths.
const GuardFrac = 0.05

// ErrOutOfBand is returned by SetCenterFreq when the requested centre
// frequency lies outside the wideband dongle's usable IQ window.
// The trunking engine surfaces this sentinel to fall back to a
// physical voice SDR instead of dropping the grant.
var ErrOutOfBand = errors.New("wbvoice: target frequency out of wideband window")

// VirtualTuner is one per-grant DDC tap on a shared wideband SDR's
// IQ stream. It is safe for concurrent use by the trunking engine
// (SetCenterFreq) and the composer (StreamIQ); the two interact
// through targetHz under tunerMu.
type VirtualTuner struct {
	serial     string
	log        *slog.Logger
	broker     *iqtap.Broker
	widebandHz uint32
	inRateHz   uint32

	// actualOutHz is the per-tap rate the DDC *actually* emits for the
	// current target, which is not always exactly NarrowbandRateHz: the
	// rational resampler can only hit the nearest representable L/M ratio,
	// so e.g. a reduced rate whose 48000/red ratio trips the resampler's
	// L≤64 / M≤8192 caps lands a fraction of a percent off 48 kHz (issue
	// #550). It is reported via SampleRateExactHz so the composer clocks the
	// voice symbol-recovery loop at the true rate instead of the nominal
	// target; a nominal-rate symbol clock drifts off the true symbol phase
	// and periodically slips, which surfaces as voice spikes/glitches.
	//
	// The exact rate depends on how far the shared decimator halves the
	// stream, which the span-aware bank sizes from the tap offset (a far
	// tap keeps the band wider, so it decimates less and lands a different
	// fractional rate). The offset isn't known until SetCenterFreq, so this
	// is (re)computed there from the same NewDDCBankForSpan args StreamIQ
	// builds the live bank with, and guarded by tunerMu. New seeds it with
	// the no-offset default for the pre-SetCenterFreq window.
	actualOutHz float64 // guarded by tunerMu

	tunerMu  sync.Mutex
	targetHz uint32 // 0 ⇒ no SetCenterFreq yet

	// clockPPM reports the SDR's measured clock error (Options.ClockErrorPPM);
	// nil when the tap is never corrected. corrHz and corrPPM are what
	// SetCenterFreq took from it for the current target (guarded by tunerMu).
	clockPPM func() (ppm float64, ok bool)
	corrHz   float64
	corrPPM  float64

	// shared, when set, serves the stream from a tap on the wideband
	// engine's own overlap-save bank instead of a DDC of this tuner's own
	// (guarded by tunerMu; see SharedTapProvider).
	shared SharedTapProvider
}

// SharedTap is a narrowband stream on a wideband engine's bank (the
// widebandt2 overlap-save shared tap): C delivers IQ at RateHz, Dropped
// counts deliveries lost to a full C, Missed counts input chunks the engine
// drained without channelizing while the tap was open (a hunt borrowing the
// SDR), Close removes the tap and closes C.
type SharedTap interface {
	C() <-chan []complex64
	Dropped() uint64
	Missed() uint64
	RateHz() float64
	Close()
}

// SharedTapProvider opens taps on the wideband engine that already
// channelizes this tuner's SDR. When a VirtualTuner has one, its stream is a
// shared tap (one small inverse FFT per block on the engine's bank) instead
// of a DDC over the raw wideband IQ, and its reported rate is the shared
// tap's. Defined here so wbvoice does not depend on widebandt2.
type SharedTapProvider interface {
	// SharedTapRateHz is the exact rate OpenSharedTap(…, outRateHz) will
	// emit, or why it cannot open one.
	SharedTapRateHz(outRateHz float64) (float64, error)
	// OpenSharedTap opens a tap offsetHz from the SDR's centre.
	OpenSharedTap(offsetHz, outRateHz float64) (SharedTap, error)
}

// Options bundle the per-tap inputs the daemon supplies at startup.
type Options struct {
	// Serial uniquely identifies this virtual tuner across the
	// daemon's voice pool + composer.FindBySerial lookups. Picked
	// by the caller (typically "<wideband-serial>:tap-N").
	Serial string
	// Broker wraps the underlying wideband SDR's IQ stream. The
	// virtual tuner subscribes per StreamIQ call; chunks delivered
	// to subscribers are the same wide-band IQ the channelizer
	// sees, stamped with the dongle's centre frequency.
	Broker *iqtap.Broker
	// WidebandCenterHz is the centre frequency the wideband dongle
	// is pinned to. The DDC mixes by (target − wideband) Hz to
	// shift the voice carrier to baseband before decimation.
	WidebandCenterHz uint32
	// SDRSampleRateHz is the chunk rate the broker delivers. Used
	// to size the DDC's decimation ratio and to validate the
	// requested centre frequency against the usable IQ window.
	SDRSampleRateHz uint32
	// ClockErrorPPM, when set, reports the wideband SDR's measured clock
	// error in parts per million (positive: the SDR receives every carrier
	// above its nominal frequency), and false while none is established.
	// An SDR whose reference is off puts every channel it receives off
	// frequency by the same ppm, so the tap mixes by that much more and
	// the voice chain is handed a centred carrier instead of having to
	// find one a few kHz away at every key-up (issue #1438). Asked once
	// per SetCenterFreq. Optional: nil never corrects.
	ClockErrorPPM func() (ppm float64, ok bool)
	// SharedTaps, when set, serves every stream from a tap on the wideband
	// engine's overlap-save bank (see SharedTapProvider). Optional: nil
	// runs this tuner's own DDC, as before. SetSharedTaps sets it later.
	SharedTaps SharedTapProvider
	// Log labels diagnostics. Optional; defaults to slog.Default().
	Log *slog.Logger
}

// New validates opts and returns a VirtualTuner ready to plug into
// the voice pool. Returns an error when opts are obviously invalid
// (zero rates, nil broker) — that's a daemon wiring bug, not an
// operator config one.
func New(opts Options) (*VirtualTuner, error) {
	if opts.Broker == nil {
		return nil, errors.New("wbvoice: Broker is required")
	}
	if opts.WidebandCenterHz == 0 {
		return nil, errors.New("wbvoice: WidebandCenterHz is required")
	}
	if opts.SDRSampleRateHz == 0 {
		return nil, errors.New("wbvoice: SDRSampleRateHz is required")
	}
	if opts.Serial == "" {
		return nil, errors.New("wbvoice: Serial is required")
	}
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	// Seed the reported rate with the no-offset default for the window
	// before SetCenterFreq lands. SetCenterFreq recomputes it from the tap
	// offset (the span-aware bank decimates by an amount that depends on the
	// offset, see actualOutHz). A no-tap DDCBank only reduces the L/M ratio
	// and stores it; the expensive Kaiser FIR prototype is built per-tap in
	// AddTap, which we don't call here — so this is cheap and allocation-light.
	actualOutHz := tuner.NewDDCBank(
		float64(opts.SDRSampleRateHz), float64(NarrowbandRateHz), GuardFrac,
	).OutputRateHz()
	if opts.SharedTaps != nil {
		if r, err := opts.SharedTaps.SharedTapRateHz(NarrowbandRateHz); err == nil {
			actualOutHz = r
		}
	}

	return &VirtualTuner{
		serial:      opts.Serial,
		log:         log.With("wbvoice", opts.Serial),
		broker:      opts.Broker,
		widebandHz:  opts.WidebandCenterHz,
		inRateHz:    opts.SDRSampleRateHz,
		actualOutHz: actualOutHz,
		clockPPM:    opts.ClockErrorPPM,
		shared:      opts.SharedTaps,
	}, nil
}

// SetSharedTaps switches the tuner's later streams to taps on a wideband
// engine's overlap-save bank (nil: back to its own DDC). The daemon calls it
// once the engine is built, which is after the tuner (the voice pool needs
// the tuner first). A stream already open is not affected. It returns the
// provider's error, and leaves the tuner unchanged, when the provider cannot
// open a tap at NarrowbandRateHz.
func (v *VirtualTuner) SetSharedTaps(p SharedTapProvider) error {
	var rate float64
	if p != nil {
		r, err := p.SharedTapRateHz(NarrowbandRateHz)
		if err != nil {
			return err
		}
		rate = r
	}
	v.tunerMu.Lock()
	defer v.tunerMu.Unlock()
	v.shared = p
	switch {
	case p != nil:
		v.actualOutHz = rate
	case v.targetHz != 0:
		offset := float64(v.targetHz) - float64(v.widebandHz) + v.corrHz
		v.actualOutHz = v.ddcBankFor(offset).OutputRateHz()
	default:
		v.actualOutHz = tuner.NewDDCBank(float64(v.inRateHz), float64(NarrowbandRateHz), GuardFrac).OutputRateHz()
	}
	return nil
}

// UsesSharedTaps reports whether the tuner's streams come from a shared tap.
func (v *VirtualTuner) UsesSharedTaps() bool {
	v.tunerMu.Lock()
	defer v.tunerMu.Unlock()
	return v.shared != nil
}

// Serial returns the virtual tuner's identity. Matches the serial the
// daemon registered with the voice pool + composer.FindBySerial.
func (v *VirtualTuner) Serial() string { return v.serial }

// SampleRateHz reports the per-tap rate this source emits, rounded to an
// integer. The composer reads it once per call to size its decimator; for
// a virtual tuner the rate is ~48 kHz (the chain's intermediate rate), so
// the composer's decimation collapses to a pass-through. The rate is
// usually exactly NarrowbandRateHz but can land a fraction of a percent
// off when the resampler can't hit the target exactly (see actualOutHz);
// callers that clock a symbol-recovery loop should use SampleRateExactHz
// instead so they don't drift on the fractional part.
func (v *VirtualTuner) SampleRateHz() uint32 {
	v.tunerMu.Lock()
	defer v.tunerMu.Unlock()
	return uint32(math.Round(v.actualOutHz))
}

// SampleRateExactHz reports the per-tap rate this source actually emits,
// with the fractional part preserved. This is the rate the DDC's rational
// resampler truly produces (DDCBank.OutputRateHz), which is not always
// exactly NarrowbandRateHz. Voice chains clock their symbol-recovery loop
// from this so the loop tracks the true symbol phase instead of drifting
// off a rounded nominal — the parity fix the control-channel path already
// has (issue #550; widebandt2 builds its receivers from OutputRateHz).
func (v *VirtualTuner) SampleRateExactHz() float64 {
	v.tunerMu.Lock()
	defer v.tunerMu.Unlock()
	return v.actualOutHz
}

// TapGeometry reports where the tap sits for the frequency SetCenterFreq last
// stored: the wideband SDR it reads, the target, the offset the DDC (or the
// shared tap on the engine's overlap-save bank) mixes by, and the rates in
// and out of it. The composer's per-call voice diagnostic
// record carries it (issue #1438). Before SetCenterFreq the target and offset
// read 0.
func (v *VirtualTuner) TapGeometry() sdr.TapGeometry {
	v.tunerMu.Lock()
	target, outHz := v.targetHz, v.actualOutHz
	corrHz, corrPPM := v.corrHz, v.corrPPM
	shared := v.shared != nil
	v.tunerMu.Unlock()
	g := sdr.TapGeometry{
		PhysicalSerial:   v.broker.Info().Serial,
		PhysicalCenterHz: v.widebandHz,
		TargetHz:         target,
		InRateHz:         float64(v.inRateHz),
		OutRateHz:        outHz,
	}
	if shared {
		// The engine's bank opens the tap at the same offset + correction
		// and emits the rate actualOutHz already holds (SetCenterFreq took
		// it from the provider); only the converter differs.
		g.Converter = sdr.ConverterOverlapSave
	}
	if target != 0 {
		g.OffsetHz = float64(target) - float64(v.widebandHz)
		g.ClockCorrectionHz, g.ClockPPM = corrHz, corrPPM
	}
	return g
}

// ddcBankFor builds the span-aware single-tap DDC arguments for a target
// offset. SetCenterFreq (to report the exact rate) and StreamIQ (to build the
// live stream) both call this so the reported rate is exactly the rate the
// stream is clocked at. requiredHalf = |offset| keeps the shared decimator
// from halving past the point where this tap would fall out of band — the same
// span-awareness the wideband control-channel path uses (widebandt2 sizes its
// bank from the widest channel offset). Without it the default ±1.1 MHz floor
// rejects voice grants on the outer carriers of a wideband plan.
func (v *VirtualTuner) ddcBankFor(offsetHz float64) *tuner.DDCBank {
	return tuner.NewDDCBankForSpan(
		float64(v.inRateHz), float64(NarrowbandRateHz), GuardFrac, math.Abs(offsetHz),
	)
}

// CanTune reports whether hz lies inside the wideband dongle's usable
// IQ window. The trunking pool consults this before calling
// SetCenterFreq so an out-of-window voice grant falls through to a
// physical voice SDR (if configured) without producing a Bind error.
func (v *VirtualTuner) CanTune(hz uint32) bool {
	return v.inWindow(float64(hz) - float64(v.widebandHz))
}

// inWindow reports whether a tap offset lies inside the usable IQ window.
func (v *VirtualTuner) inWindow(offsetHz float64) bool {
	half := float64(v.inRateHz) * (0.5 - GuardFrac)
	return offsetHz >= -half && offsetHz <= half
}

// SetCenterFreq stores the desired tap centre. Returns ErrOutOfBand
// when hz falls outside the wideband dongle's usable IQ window
// (centre_freq_hz ± sample_rate/2 with a 5 % guard at each edge);
// the trunking engine treats that as a non-fatal "wrong tuner"
// signal and tries another free device.
//
// The actual DDC NCO offset isn't applied until the next StreamIQ
// call — see StreamIQ. Per-grant lifecycle: the engine calls
// SetCenterFreq once at bind, then the composer immediately opens
// StreamIQ. SetCenterFreq during an active stream isn't expected
// from the voice pool (voice grants don't re-bind mid-call) and
// would not retune an already-open stream.
func (v *VirtualTuner) SetCenterFreq(hz uint32) error {
	if !v.CanTune(hz) {
		return ErrOutOfBand
	}
	offset := float64(hz) - float64(v.widebandHz)
	// The SDR's clock error moves this channel by its own frequency times
	// the error, whatever the tap's offset from the SDR's centre: a
	// reference that is off mistunes the SDR and stretches its sample
	// clock by the same fraction, and the two add up to that (issue #1438).
	// Taken once here, so the call's stream and its reported geometry agree.
	corrHz, corrPPM := v.clockCorrection(hz)
	if !v.inWindow(offset + corrHz) {
		// A channel at the very edge of the window: the nominal offset
		// passed CanTune, so the call goes ahead uncorrected.
		corrHz, corrPPM = 0, 0
	}
	v.tunerMu.Lock()
	shared := v.shared
	v.tunerMu.Unlock()
	var outHz float64
	if shared != nil {
		// A shared tap's rate does not depend on the offset.
		r, err := shared.SharedTapRateHz(NarrowbandRateHz)
		if err != nil {
			return fmt.Errorf("wbvoice: shared tap: %w", err)
		}
		outHz = r
	} else {
		// Recompute the exact emitted rate for this offset from the same
		// span-aware bank StreamIQ will build, so the composer clocks
		// symbol recovery at the true rate (issue #550). The bank build is
		// cheap (no per-tap Kaiser prototype until AddTap, which we skip
		// here).
		outHz = v.ddcBankFor(offset + corrHz).OutputRateHz()
	}
	v.tunerMu.Lock()
	v.targetHz = hz
	v.actualOutHz = outHz
	v.corrHz, v.corrPPM = corrHz, corrPPM
	v.tunerMu.Unlock()
	return nil
}

// maxClockCorrectionPPM bounds the clock error a tap will act on. Crystals
// are tens of ppm off at worst; anything past this is not a clock error and
// is ignored.
const maxClockCorrectionPPM = 100.0

// clockCorrection is the shift, in whole Hz, the SDR's measured clock error
// puts on a channel at hz, and the error it comes from; zeros when no error
// is established (or the tap has no source for one).
func (v *VirtualTuner) clockCorrection(hz uint32) (corrHz, ppm float64) {
	if v.clockPPM == nil {
		return 0, 0
	}
	ppm, ok := v.clockPPM()
	if !ok || math.IsNaN(ppm) || math.Abs(ppm) > maxClockCorrectionPPM {
		return 0, 0
	}
	corrHz = math.Round(float64(hz) * ppm * 1e-6)
	if corrHz == 0 {
		return 0, 0
	}
	return corrHz, ppm
}

// StreamIQ subscribes to the wideband broker, builds a single-tap
// DDCBank at the (target − wideband) offset, and returns a channel
// of decimated 48 kHz IQ chunks centred on the previously-set
// target. The returned channel closes on ctx cancellation (the
// composer's per-call chain context).
//
// Each call opens a fresh subscription + DDC: a previous call's
// resampler state and the previous subscriber's drop counter both
// reset. The DDC tap is rebuilt rather than retuned in place
// because the upstream tuner.DDCBank doesn't expose a per-tap
// retune helper; rebuilds at call-start are cheap (the Kaiser FIR
// prototype is a few thousand floats).
func (v *VirtualTuner) StreamIQ(ctx context.Context) (<-chan []complex64, error) {
	out, _, err := v.StreamIQWithLoss(ctx)
	return out, err
}

// StreamIQWithLoss is StreamIQ plus a func reporting the IQ chunks this
// call's stream has lost so far: chunks the broker dropped to this tap's
// subscription, plus chunks the wideband SDR's driver dropped upstream since
// the call began. The composer reads it at call end to mark the recording
// partial (issue #1288).
func (v *VirtualTuner) StreamIQWithLoss(ctx context.Context) (<-chan []complex64, func() uint64, error) {
	v.tunerMu.Lock()
	target, corrHz := v.targetHz, v.corrHz
	shared, wantHz := v.shared, v.actualOutHz
	v.tunerMu.Unlock()
	if target == 0 {
		return nil, nil, errors.New("wbvoice: StreamIQ called before SetCenterFreq")
	}
	// The tap sits where the SDR receives the channel: its nominal offset
	// plus what the SDR's clock error adds (0 when none is established).
	offset := float64(target) - float64(v.widebandHz) + corrHz
	if shared != nil {
		return v.streamShared(ctx, shared, target, offset, wantHz)
	}

	out := make(chan []complex64, 16)

	bank := v.ddcBankFor(offset)
	if err := bank.AddTap(offset, func(narrow []complex64) {
		if len(narrow) == 0 {
			return
		}
		cp := make([]complex64, len(narrow))
		copy(cp, narrow)
		// Blocking send so back-pressure flows back to the
		// broker subscription (which itself drops at its
		// bounded buffer when the consumer falls behind). The
		// ctx check lets the goroutine unwind when the call
		// ends.
		select {
		case out <- cp:
		case <-ctx.Done():
		}
	}); err != nil {
		close(out)
		return nil, nil, fmt.Errorf("wbvoice: AddTap offset=%.0f Hz: %w", offset, err)
	}

	physical := v.broker.Info().Serial
	base := sdr.IQDropCount(physical)
	sub := v.broker.Subscribe()
	go func() {
		defer close(out)
		defer sub.Close()
		// Every dropped chunk is a hole in this call's IQ: the voice chain
		// loses frame alignment across it and the LDU / burst it lands in
		// decodes as garbage. It used to be silent — the #1242 captures were
		// missing 2–3.5 % of their samples with nothing in the log saying
		// so — so report it once per call, when the stream ends.
		defer func() {
			if d := sub.Dropped(); d > 0 {
				v.log.Warn("wbvoice: voice tap dropped wideband IQ — the call's audio has gaps; the tap's DDC fell behind the stream (reduce CPU load: fewer channels / voice_taps, or a lower sdr.sample_rate)",
					"target_hz", target, "dropped_chunks", d)
			}
		}()
		for {
			select {
			case <-ctx.Done():
				return
			case chunk, ok := <-sub.C:
				if !ok {
					return
				}
				bank.Process(chunk)
			}
		}
	}()
	return out, func() uint64 { return sub.Dropped() + (sdr.IQDropCount(physical) - base) }, nil
}

// streamShared is StreamIQWithLoss on a shared tap: the engine's bank already
// channelizes the SDR, so the tap's blocks are forwarded as they come. It
// never falls back to a DDC: the rate the composer was told (wantHz) is the
// shared tap's, and a DDC would emit a different one, so a tap that cannot
// open is an error.
func (v *VirtualTuner) streamShared(ctx context.Context, p SharedTapProvider, target uint32, offset, wantHz float64) (<-chan []complex64, func() uint64, error) {
	physical := v.broker.Info().Serial
	base := sdr.IQDropCount(physical)
	tap, err := p.OpenSharedTap(offset, NarrowbandRateHz)
	if err != nil {
		return nil, nil, fmt.Errorf("wbvoice: shared tap offset=%.0f Hz: %w", offset, err)
	}
	if got := tap.RateHz(); got != wantHz {
		tap.Close()
		return nil, nil, fmt.Errorf("wbvoice: shared tap emits %.3f Hz, the tuner reported %.3f Hz", got, wantHz)
	}
	out := make(chan []complex64, 16)
	go func() {
		defer close(out)
		defer tap.Close()
		defer func() {
			if d := tap.Dropped(); d > 0 {
				v.log.Warn("wbvoice: voice tap dropped narrowband IQ — the call's audio has gaps; the voice chain fell behind its shared tap (reduce CPU load)",
					"target_hz", target, "dropped_blocks", d)
			}
		}()
		in := tap.C()
		for {
			select {
			case <-ctx.Done():
				return
			case chunk, ok := <-in:
				if !ok {
					return
				}
				select {
				case out <- chunk:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	// Loss: what the call's own reader could not keep up with, what the
	// engine skipped while a hunt borrowed the SDR, and what the driver
	// dropped upstream of everything.
	return out, func() uint64 { return tap.Dropped() + tap.Missed() + (sdr.IQDropCount(physical) - base) }, nil
}
